package httpwire

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"net/http"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/httpserver/v2"
)

// keyedRun is one admitted Keyed run, which KeepAnswer and KeepWritten
// read from the handler's context.
type keyedRun struct {
	a    *API
	ep   *Endpoint
	r    *http.Request
	d    *decoded
	call IdempotencyCall
	kept atomic.Bool
}

var errCapture = errors.New("httpwire: the answer's capture failed")

// answerBuffer holds what a Keyed run's handler writes until settlement
// decides the answer, so none of it reaches the network first. It has no
// Unwrap and no Hijack, and Flush sends nothing. A write that fails, passes
// a JSON row's bound or meets an ended context latches it: every later
// write fails and its answer is never kept. A Raw row's body past the
// bound is marked over and kept whole for its leader only.
type answerBuffer struct {
	ctx    context.Context
	run    *keyedRun
	header http.Header
	sum    hash.Hash
	code   httpserver.ErrorCode // the code of a refusal the catalog wrote
	body   bytes.Buffer
	status int
	limit  int
	raw    bool
	over   bool
	failed bool
	frozen bool
	typed  bool // the typed stage's refusal, kept though its code is a library one
}

func newAnswerBuffer(ctx context.Context, run *keyedRun, raw bool) *answerBuffer {
	return &answerBuffer{ctx: ctx, run: run, header: http.Header{}, sum: sha256.New(), limit: run.a.idem.lim.maxAnswer, raw: raw}
}

func (b *answerBuffer) Header() http.Header { return b.header }

func (b *answerBuffer) WriteHeader(code int) {
	b.mustOpen()
	if b.status == 0 && code >= http.StatusOK {
		b.status = code
	}
}

func (b *answerBuffer) Write(p []byte) (int, error) {
	b.mustOpen()
	switch {
	case b.failed:
		return 0, errCapture
	case b.ctx.Err() != nil:
		b.failed = true
		return 0, b.ctx.Err()
	}
	if b.status == 0 {
		b.status = http.StatusOK
	}
	if b.body.Len()+len(p) > b.limit {
		if !b.raw {
			b.failed = true
			return 0, errCapture
		}
		b.over = true
	}
	b.sum.Write(p)
	b.body.Write(p)
	return len(p), nil
}

// Flush sends nothing: the answer leaves only after settlement.
func (*answerBuffer) Flush() {}

func (b *answerBuffer) mustOpen() {
	if b.frozen {
		panic(fmt.Sprintf("httpwire: row %q wrote to its answer after KeepWritten", b.run.ep.Name))
	}
}

// answer is what b holds as a kept answer, with its fingerprint, Expires
// and run id; ok is false for a failed capture.
func (b *answerBuffer) answer() (ans KeptAnswer, ok bool) {
	if b.failed {
		return KeptAnswer{}, false
	}
	h := b.header
	ans = KeptAnswer{
		Status: cmpStatus(b.status), ContentType: h.Get("Content-Type"), ETag: h.Get("ETag"), Location: h.Get("Location"),
		Body: bytes.Clone(b.body.Bytes()), Oversize: b.over,
		Fingerprint: b.run.call.Fingerprint, Expires: b.run.call.Expires, RunID: httpserver.RequestIDFromContext(b.run.r.Context()),
	}
	copy(ans.BodySum[:], b.sum.Sum(nil))
	if b.over {
		ans.Body = nil
	}
	if ans.Status < http.StatusBadRequest {
		return ans, true
	}
	ans.Code = b.code
	if ans.Code == "" {
		if env, err := DecodeEnvelope(b.body.Bytes()); err == nil {
			ans.Code = env.Code
		}
	}
	if s, err := strconv.ParseInt(h.Get("Retry-After"), 10, 32); err == nil && s > 0 {
		ans.RetryAfter = time.Duration(s) * time.Second
	}
	return ans, true
}

// keepable is the kept rule: a success, the typed stage's refusal, a Raw
// handler's own refusal with no code, and a refusal whose code is in the
// row's union and is not a library code. A library code a handler returns
// is never kept, so its run settles as an unknown outcome.
func keepable(ep *Endpoint, ans *KeptAnswer, typed bool) bool {
	switch {
	case ans.Status < http.StatusBadRequest, typed:
		return true
	case ans.Code == "":
		return ep.Kind != JSON
	}
	return slices.Contains(ep.Errors, ans.Code) && !isLibraryCode(ans.Code)
}

// handlerLibraryCodes are the library codes a handler decides itself: an
// IfMatch row's handler compares the tag inside its transaction.
var handlerLibraryCodes = []httpserver.ErrorCode{codeStale}

var serverCodes = httpserver.CodeSpecs()

func isLibraryCode(code httpserver.ErrorCode) bool {
	_, lib := libraryCodes[code]
	_, srv := serverCodes[code]
	return (lib || srv) && !slices.Contains(handlerLibraryCodes, code)
}

func runOf(ctx context.Context) (*keyedRun, bool) {
	kr, ok := ctx.Value(idemCallKey{}).(*keyedRun)
	return kr, ok
}

func (kr *keyedRun) keepOnce() {
	if kr.kept.Swap(true) {
		panic(fmt.Sprintf("httpwire: row %q kept its answer twice", kr.ep.Name))
	}
}

// KeepAnswer encodes, inside a Keyed JSON row's handler, the answer its
// binder would write for resp and err, for the handler to commit in its
// effect's transaction when kept is true. kept is false for an answer the
// kept rule does not keep and outside a Keyed handler. A second
// KeepAnswer or KeepWritten in one run panics.
func KeepAnswer(ctx context.Context, resp any, err error) (ans KeptAnswer, kept bool) {
	kr, ok := runOf(ctx)
	if !ok {
		return KeptAnswer{}, false
	}
	kr.keepOnce()
	b := newAnswerBuffer(context.WithoutCancel(ctx), kr, false)
	r := kr.r.WithContext(ctx)
	if err != nil {
		kr.a.writeError(b, r, kr.ep, err)
	} else {
		code, body := 0, resp
		if s, isStatus := resp.(statusAnswer); isStatus {
			code, body = s.answer()
		}
		kr.a.writeAnswer(b, r, kr.ep, kr.d, code, body)
	}
	if ans, ok = b.answer(); !ok || !keepable(kr.ep, &ans, false) {
		return KeptAnswer{}, false
	}
	return ans, true
}

// KeepWritten freezes, inside a Keyed Raw row's handler, what it wrote to
// w, for the handler to commit as KeepAnswer's answer is; a later write
// panics. A producer calls it only once its source completed. kept is
// false for a failed capture, an answer the kept rule does not keep, and a
// w that is not a Keyed run's.
func KeepWritten(w http.ResponseWriter) (ans KeptAnswer, kept bool) {
	b, ok := bufferOf(w)
	if !ok {
		return KeptAnswer{}, false
	}
	b.run.keepOnce()
	b.frozen = true
	if ans, ok = b.answer(); !ok || !keepable(b.run.ep, &ans, b.typed) {
		return KeptAnswer{}, false
	}
	return ans, true
}

// bufferOf finds the answerBuffer under w through each wrapper's Unwrap.
func bufferOf(w http.ResponseWriter) (*answerBuffer, bool) {
	for w != nil {
		if b, ok := w.(*answerBuffer); ok {
			return b, true
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return nil, false
		}
		w = u.Unwrap()
	}
	return nil, false
}

// noteCode tells the answerBuffer under w the code of the refusal about to
// be written, unless the answer has already started.
func noteCode(w http.ResponseWriter, code httpserver.ErrorCode) {
	if b, ok := bufferOf(w); ok && b.status == 0 {
		b.code = code
	}
}

// writeKept writes a kept answer's status, kept headers and body, which
// is the whole body of an Oversize answer for its leader, with its length
// where the status permits one (RFC 9110 section 8.6).
func writeKept(w http.ResponseWriter, ans *KeptAnswer, body []byte) {
	h := w.Header()
	if ans.ContentType != "" {
		h.Set("Content-Type", ans.ContentType)
		h.Set("X-Content-Type-Options", "nosniff")
	}
	if ans.ETag != "" {
		h.Set("ETag", ans.ETag)
	}
	if ans.Location != "" {
		h.Set("Location", ans.Location)
	}
	if ans.RetryAfter > 0 {
		h.Set("Retry-After", strconv.FormatInt(int64((ans.RetryAfter+time.Second-1)/time.Second), 10))
	}
	if ans.Status != http.StatusNoContent && ans.Status != http.StatusNotModified {
		h.Set("Content-Length", strconv.Itoa(len(body)))
	}
	w.WriteHeader(ans.Status)
	if len(body) > 0 {
		_, _ = w.Write(body)
	}
}
