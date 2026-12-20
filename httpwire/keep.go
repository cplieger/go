package httpwire

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
)

// keyedRun is one admitted Keyed run, which KeepAnswer reads from the
// handler's context.
type keyedRun struct {
	a  *API
	ep *Endpoint
	r  *http.Request
	d  *decoded
	// keptAnswer is the buffer of the answer KeepAnswer kept, which
	// settlement may send in place of the one the handler returned.
	keptAnswer atomic.Pointer[answerBuffer]
	call       IdempotencyCall
	cred       [32]byte // credentialSum of the admitted principal
	kept       atomic.Bool
	// tooLarge latches KeepAnswer's ErrAnswerTooLarge, so the run settles
	// as internal_not_run whatever its handler returns.
	tooLarge atomic.Bool
}

var errCapture = errors.New("httpwire: the answer's capture failed")

// ErrAnswerTooLarge is the error KeepAnswer wraps for an answer past the
// row's MaxAnswer. The handler rolls its transaction back, so the attempt
// commits nothing.
var ErrAnswerTooLarge = errors.New("httpwire: the answer is larger than MaxAnswer")

// answerBuffer holds what a Keyed run's handler writes until settlement
// decides the answer, so none of it reaches the network first. It has no
// Unwrap and no Hijack, and Flush sends nothing. A write that fails,
// passes the bound or meets an ended context latches it: every later
// write fails and its answer is never kept; over marks the bound.
type answerBuffer struct {
	ctx     context.Context
	run     *keyedRun
	header  http.Header
	code    errcode.Code // the code of the refusal the answer is
	refusal *owedRefusal // the RefusalAuditor's record of the refusal the answer is
	body    bytes.Buffer
	status  int
	// answered is the token of the refusal the answer is, 0 for none.
	answered int
	limit    int
	over     bool
	failed   bool
	typed    bool // the typed stage's refusal, kept though its code is a library one
}

func newAnswerBuffer(ctx context.Context, run *keyedRun) *answerBuffer {
	return &answerBuffer{ctx: ctx, run: run, header: http.Header{}, limit: run.a.idem.lim.maxAnswer}
}

func (b *answerBuffer) Header() http.Header { return b.header }

// WriteHeader judges the mark the header holds at a final status as the
// row's writer does (refusalMark): a refusal that arrives with the
// answer's first final status as its own is the answer, whose code and
// auditor record settlement reads, and a late one fails the capture, so
// its answer is never kept. An informational status leaves the mark.
func (b *answerBuffer) WriteHeader(code int) {
	if code < http.StatusOK {
		return
	}
	f, refused := markIn(b.ctx).unmark(b.header)
	switch {
	case refused && f.late(b.status, b.answered, code):
		b.failed = true
	case b.status == 0:
		b.status, b.code, b.refusal, b.answered = code, f.code, f.owed, f.token
	}
}

func (b *answerBuffer) Write(p []byte) (int, error) {
	if b.status == 0 || marked(b.header) {
		b.WriteHeader(http.StatusOK)
	}
	switch {
	case b.failed:
		return 0, errCapture
	case b.ctx.Err() != nil:
		b.failed = true
		return 0, b.ctx.Err()
	}
	if b.body.Len()+len(p) > b.limit {
		b.failed, b.over = true, true
		return 0, errCapture
	}
	b.body.Write(p)
	return len(p), nil
}

// Flush sends nothing and implies no status, so it judges no mark: the
// answer leaves only after settlement, and the buffer's header never does.
func (*answerBuffer) Flush() {}

// answer is what b holds as a kept answer, with its fingerprint, Expires,
// run id and credential digest; ok is false for a failed capture.
func (b *answerBuffer) answer() (ans KeptAnswer, ok bool) {
	if b.failed {
		return KeptAnswer{}, false
	}
	h := b.header
	ans = KeptAnswer{
		Status: cmpStatus(b.status), ContentType: h.Get(headerContentType), ETag: h.Get(headerETag), Location: h.Get(headerLocation),
		Body:        bytes.Clone(b.body.Bytes()),
		Fingerprint: b.run.call.Fingerprint, Expires: b.run.call.Expires, RunID: httpserver.RequestIDFromContext(b.run.r.Context()),
		Credential: b.run.cred,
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
	if s, err := strconv.ParseInt(h.Get(headerRetryAfter), 10, 32); err == nil && s > 0 {
		ans.RetryAfter = time.Duration(s) * time.Second
	}
	return ans, true
}

// keepable is the kept rule: a success, the typed stage's refusal, and a
// refusal whose code is in the row's union and is neither a library code
// but handlerLibraryCodes nor one c flags PreLookup, a guard's code included,
// since the run was entered. Any other code a handler returns is never
// kept, so its run settles as an unknown outcome.
func keepable(c *Catalog, ep *Endpoint, ans *KeptAnswer, typed bool) bool {
	if ans.Status < http.StatusBadRequest || typed {
		return true
	}
	return slices.Contains(ep.Errors, ans.Code) && !isLibraryCode(ans.Code) && !c.PreLookup(ans.Code)
}

// handlerLibraryCodes are the library codes a handler may answer and that
// are kept: each is NoEffect and not PreLookup, and a handler decides it
// before any effect (a stale tag, no such item, a field, query or header
// check of its own, an earlier act unresolved). invalid_path is not one,
// since Derive refuses it as a handler's code.
var handlerLibraryCodes = []errcode.Code{
	CodeStaleVersion, CodeNotFound, CodeInvalidBody, CodeBadQuery, CodeBadHeader, CodeActionUnresolved,
}

var serverCodes = httpserver.CodeSpecs()

func isLibraryCode(code errcode.Code) bool {
	_, lib := libraryCodes[code]
	_, srv := serverCodes[code]
	return (lib || srv) && !slices.Contains(handlerLibraryCodes, code)
}

// runOf is the Keyed run ctx's handler serves; a RefusalAuditor's context
// holds a nil one.
func runOf(ctx context.Context) (*keyedRun, bool) {
	kr, _ := ctx.Value(idemCallKey{}).(*keyedRun)
	return kr, kr != nil
}

func (kr *keyedRun) keepOnce() {
	if kr.kept.Swap(true) {
		panic(fmt.Sprintf("httpwire: row %q kept its answer twice", kr.ep.Name))
	}
}

// KeepAnswer encodes, inside a Keyed row's handler, the answer its binder
// would write for resp and err, for the handler to commit in its effect's
// transaction when kept is true; a success or non-NoEffect refusal left
// uncommitted answers outcome_unknown. kept is false for an answer the
// kept rule does not keep and outside a Keyed handler. An answer past the row's
// MaxAnswer answers tooLarge, wrapping ErrAnswerTooLarge: the handler
// rolls back and returns it, and the run answers internal_not_run
// whatever the handler returns. A second KeepAnswer in one run panics.
func KeepAnswer(ctx context.Context, resp any, err error) (ans KeptAnswer, kept bool, tooLarge error) {
	kr, ok := runOf(ctx)
	if !ok {
		return KeptAnswer{}, false, nil
	}
	kr.keepOnce()
	b := newAnswerBuffer(context.WithoutCancel(ctx), kr)
	r := kr.r.WithContext(ctx)
	if err != nil {
		kr.a.writeError(b, r, kr.ep, err, cursorEnd{})
	} else {
		rep := reply{body: resp}
		if s, isAnswer := resp.(statusAnswer); isAnswer {
			if _, isStatus := statusBody(reflect.TypeOf(resp)); isStatus {
				rep = s.answer()
			}
		}
		kr.a.writeAnswer(b, r, kr.ep, kr.d, rep)
	}
	if b.over {
		kr.tooLarge.Store(true)
		return KeptAnswer{}, false, fmt.Errorf("httpwire: row %q: %w", kr.ep.Name, ErrAnswerTooLarge)
	}
	if ans, ok = b.answer(); !ok || !keepable(kr.a.table.Catalog, kr.ep, &ans, false) {
		return KeptAnswer{}, false, nil
	}
	kr.keptAnswer.Store(b)
	return ans, true, nil
}

// owedFor is the refusal the auditor is owed for rec, the record a first
// run sends: the one of the answer the handler returned, else of the one
// KeepAnswer kept, whichever capture rec matches on the wire, by status,
// code and body; the store's Confirm says no more. A failed capture lends
// none, and a record neither matches is sent with no record handed.
func (kr *keyedRun) owedFor(rec *KeptAnswer, buf *answerBuffer) *owedRefusal {
	for _, b := range []*answerBuffer{buf, kr.keptAnswer.Load()} {
		if b == nil || b.refusal == nil || b.failed {
			continue
		}
		if cmpStatus(b.status) == rec.Status && b.code == rec.Code && bytes.Equal(rec.Body, b.body.Bytes()) {
			return b.refusal
		}
	}
	return nil
}

// writeKept writes a kept answer's status, kept headers and body, with
// its length where the status permits one (RFC 9110 section 8.6). Each
// field the record keeps is the record's: one it holds none of goes out
// with none.
func writeKept(w http.ResponseWriter, ans *KeptAnswer, body []byte) {
	noSniff, retry, length := "", "", ""
	if ans.ContentType != "" {
		noSniff = nosniff
	}
	if ans.RetryAfter > 0 {
		retry = strconv.FormatInt(int64((ans.RetryAfter+time.Second-1)/time.Second), 10)
	}
	if ans.Status != http.StatusNoContent && ans.Status != http.StatusNotModified {
		length = strconv.Itoa(len(body))
	}
	put(w.Header(), fieldValue{headerContentType, ans.ContentType}, fieldValue{headerContentTypeOptions, noSniff}, fieldValue{headerETag, ans.ETag},
		fieldValue{headerLocation, ans.Location}, fieldValue{headerRetryAfter, retry}, fieldValue{headerContentLength, length})
	w.WriteHeader(ans.Status)
	if len(body) > 0 {
		_, _ = w.Write(body)
	}
}
