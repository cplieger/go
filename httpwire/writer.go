package httpwire

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/go/httpserver/v3"
)

const (
	headerWireVersion   = "Wire-Version"
	headerFeedPosition  = "Feed-Position"
	headerAccountExpect = "Account-Expect"
	headerAccountHint   = "Account-Hint"
	headerAuthorization = "Authorization"
	headerContentType   = "Content-Type"
	headerContentLength = "Content-Length"

	headerTransferEncoding = "Transfer-Encoding"
)

// maxHeldWhole bounds an answer held whole: a Redirect's and a
// SetsCredential row's are small by nature, and nothing spills to disk.
const maxHeldWhole = 1 << 20

var errHeldTooLarge = errors.New("httpwire: an answer held whole is over 1 MiB")

// wireWriter is the one writer an API answers through. At the final status
// it sends it sets, over any value a handler or wrapper left, Wire-Version,
// the request's X-Request-Id, the resolved principal's Account-Hint and
// Cache-Control: no-store (RFC 9111 sections 3 and 5.2.2.5). For a Raw or
// Redirect producer it holds whatever would make the answer read as whole
// until the producer returned nil, so a failed one is replaced while held
// and aborted once started. It has no Unwrap or Hijack.
type wireWriter struct {
	w         http.ResponseWriter // the server's
	committed http.Header         // a held answer's header, taken at its final status
	pre       http.Header         // the header before the row's handler ran
	hint      *hintCell
	report    *hintReport  // a SetsCredential producer's, nil elsewhere
	refusal   *owedRefusal // the RefusalAuditor's, handed when its answer is sent
	a         *API
	r         *http.Request
	ep        *Endpoint
	body      *cappedBody
	log       func(msg string)
	version   string
	link      string // added at the final status, never set
	id        string
	position  string
	last      []byte // a declared length's last byte, once written
	held      bytes.Buffer
	left      int64 // bytes to the declared length
	status    int
	own       bool // a producer writes the status
	hold      bool // a Raw or Redirect producer's answer
	head      bool // a HEAD: the final headers wait for finish
	whole     bool // the whole answer waits for finish
	declared  bool // the answer declared its Content-Length
	sent      bool // the final headers went out
	dropped   bool // the answer was replaced, so the handler's writes go nowhere
	over      bool // a whole answer passed maxHeldWhole
	past      bool // a write went past the declared length
	broken    bool // a write beneath failed
}

// rowWriter answers the API's writer w is or unwraps to, else nil.
func rowWriter(w http.ResponseWriter) *wireWriter {
	for w != nil {
		if ww, ok := w.(*wireWriter); ok {
			return ww
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return nil
		}
		w = u.Unwrap()
	}
	return nil
}

// route ties w to ep's request r before any of the row's stages answer.
func (w *wireWriter) route(a *API, r *http.Request, ep *Endpoint) {
	w.a, w.r, w.ep = a, r, ep
	w.pre = w.w.Header().Clone()
}

// produce readies w for a producer, holding a Raw or Redirect row's
// answer: its end, a HEAD's final headers, and a Redirect, SetsCredential
// or 3xx answer whole.
func (w *wireWriter) produce(r *http.Request) {
	w.own = true
	if w.ep.Kind == Stream {
		return
	}
	w.hold, w.head = true, r.Method == http.MethodHead
	w.whole = w.ep.Kind == Redirect || w.ep.SetsCredential
}

// committedHeaders are the fields the writer owns, by canonical key.
var committedHeaders = []string{headerWireVersion, http.CanonicalHeaderKey(httpserver.HeaderRequestID), headerAccountHint, "Cache-Control"}

// framingFields frame an answer's body, so no trailer carries one (RFC
// 9110 section 6.5.1), and net/http's client refuses an answer that
// declares one as a trailer.
var framingFields = []string{headerContentLength, headerTransferEncoding}

func (w *wireWriter) Header() http.Header { return w.w.Header() }

// WriteHeader sends no informational answer, since its fields would leave
// before the owned ones are set, and logs a 101: no row switches protocols.
func (w *wireWriter) WriteHeader(code int) {
	switch {
	case w.dropped || w.status != 0:
	case code == http.StatusSwitchingProtocols:
		w.log("httpwire: a handler wrote 101 Switching Protocols, which no row takes; not sent")
	case code < http.StatusOK:
	case w.body != nil && w.body.over:
		w.replace(overCap(w.body.limit))
	default:
		w.take(code)
	}
}

// take fixes the answer's framing at its final status: a held answer's
// header is copied, so later edits change nothing that goes out.
func (w *wireWriter) take(code int) {
	w.status = code
	h := w.w.Header()
	if w.position != "" && code/100 == 2 {
		setField(h, headerFeedPosition, w.position)
	}
	if w.own {
		w.checkStatus(code)
	}
	if !w.hold {
		w.send()
		return
	}
	n, declared := oneLength(h)
	w.committed = h.Clone()
	w.whole = w.whole || code/100 == 3
	if declared && !w.head && bodyAllowed(code) {
		w.left, w.declared = n, true
		w.over = w.whole && n > maxHeldWhole
	}
}

// oneLength is the length a held answer declares: the first Content-Length
// under any spelling, digits alone within 63 bits as net/http's client
// reads one (RFC 9110 section 8.6), which it leaves as the one
// Content-Length, under the canonical key. Any other is cleared, so the
// answer carries no length the writer does not hold the producer to.
func oneLength(h http.Header) (int64, bool) {
	vs := fieldValues(h, headerContentLength)
	if len(vs) == 0 {
		return 0, false
	}
	n, err := strconv.ParseUint(vs[0], 10, 63)
	if err != nil {
		clearFields(h, []string{headerContentLength})
		return 0, false
	}
	setField(h, headerContentLength, strconv.FormatUint(n, 10))
	return int64(n), true
}

func (w *wireWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	switch {
	case w.dropped || w.head:
		return len(p), nil
	case len(p) == 0:
		// net/http's own writer takes an empty write as nothing written.
		return 0, nil
	case !w.hold:
		return w.out(p)
	case !bodyAllowed(w.status):
		return 0, http.ErrBodyNotAllowed
	case !w.declared:
		return w.release(p)
	case w.left == 0:
		w.past = true
		return 0, http.ErrContentLength
	case int64(len(p)) < w.left:
		w.left -= int64(len(p))
		return w.release(p)
	}
	// w.left is at most len(p) here; slicing by it and taking the length
	// keeps the count an int without a narrowing conversion.
	k := len(p[:w.left]) - 1
	if n, err := w.release(p[:k]); err != nil {
		return n, err
	}
	w.last, w.left = []byte{p[k]}, 0
	if k+1 < len(p) {
		w.past = true
		return k + 1, http.ErrContentLength
	}
	return len(p), nil
}

// release passes p on, starting the answer, or holds it in a whole one.
// An empty p starts nothing, so an answer whose only byte is held stays
// replaceable.
func (w *wireWriter) release(p []byte) (int, error) {
	switch {
	case len(p) == 0:
		return 0, nil
	case w.whole && w.held.Len()+len(p) > maxHeldWhole:
		w.over = true
		return 0, errHeldTooLarge
	case w.whole:
		return w.held.Write(p)
	}
	w.send()
	return w.out(p)
}

func (w *wireWriter) out(p []byte) (int, error) {
	n, err := w.w.Write(p)
	if err != nil && w.hold {
		w.broken = true
	}
	return n, err
}

// send writes the final headers once: a held answer's as taken, then the
// owned fields. The refusal this answer carries is handed to the guard's
// RefusalAuditor first.
func (w *wireWriter) send() {
	if w.sent {
		return
	}
	w.sent = true
	if f := w.refusal; f != nil {
		w.refusal = nil
		if f.status == w.status {
			f.hand()
		}
	}
	h := w.w.Header()
	if w.committed != nil {
		clear(h)
		maps.Copy(h, w.committed)
	}
	w.stamp(h)
	// No framing field goes out as a trailer, and a producer's
	// Transfer-Encoding could make the answer close-delimited, whose abort
	// reads as a clean end; net/http chunks it instead.
	withdrawTrailers(h, framingFields)
	deleteField(h, headerTransferEncoding)
	switch {
	case w.status == http.StatusNoContent:
		// RFC 9110 section 8.6: a 204 carries no Content-Length.
		deleteField(h, headerContentLength)
	case w.whole && !w.head && bodyAllowed(w.status):
		setField(h, headerContentLength, strconv.Itoa(w.held.Len()+len(w.last)))
	}
	w.w.WriteHeader(w.status)
}

// stamp sets the owned fields after clearFields removed every spelling a
// handler or a writer before it set.
func (w *wireWriter) stamp(h http.Header) {
	clearFields(h, committedHeaders)
	h.Set(headerWireVersion, w.version)
	h.Set(httpserver.HeaderRequestID, w.id)
	hint, ok := w.hint.current()
	if named, has := w.report.reported(); has && w.status < http.StatusBadRequest {
		hint, ok = named, true
	}
	if ok {
		h.Set(headerAccountHint, sfString(hint))
	}
	h.Set("Cache-Control", "no-store")
	if w.link != "" {
		h.Add("Link", w.link)
	}
}

// FlushError and Flush send what is written past what the answer holds;
// a flush never starts a held answer.
func (w *wireWriter) FlushError() error {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if w.dropped || !w.sent {
		return nil
	}
	return http.NewResponseController(w.w).Flush()
}

func (w *wireWriter) Flush() { _ = w.FlushError() }

func (w *wireWriter) SetReadDeadline(t time.Time) error {
	return http.NewResponseController(w.w).SetReadDeadline(t)
}

func (w *wireWriter) SetWriteDeadline(t time.Time) error {
	return http.NewResponseController(w.w).SetWriteDeadline(t)
}

func (w *wireWriter) EnableFullDuplex() error {
	return http.NewResponseController(w.w).EnableFullDuplex()
}

// complete sends a held answer whose producer returned nil, reporting
// false, with nothing more sent, for one past maxHeldWhole, or short of or
// written past its declared length; a failed write aborts.
func (w *wireWriter) complete() bool {
	switch {
	case w.dropped:
		return true
	case w.broken:
		panic(http.ErrAbortHandler)
	case w.over || w.past || w.declared && w.left > 0:
		return false
	case !w.hold:
		return true
	}
	w.send()
	if w.held.Len() > 0 {
		_, _ = w.out(w.held.Bytes())
	}
	if w.last != nil {
		_, _ = w.out(w.last)
	}
	if w.broken {
		panic(http.ErrAbortHandler)
	}
	return true
}

// end runs once the API's handler returned: it sends the 200 net/http
// would for an answer with no final status, and drops an owned or framing
// field set as a trailer after the headers went out.
func (w *wireWriter) end() {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	h := w.w.Header()
	for k := range h {
		if name, trailer := strings.CutPrefix(k, http.TrailerPrefix); trailer {
			if name = http.CanonicalHeaderKey(name); slices.Contains(committedHeaders, name) || slices.Contains(framingFields, name) {
				delete(h, k)
			}
		}
	}
}

// replace answers e in place of the row's answer, from the header the row
// started with; e's status is at least 400, so a producer's hint report
// does not count. What the handler writes afterwards goes nowhere.
func (w *wireWriter) replace(e *Error) {
	h := w.w.Header()
	clear(h)
	maps.Copy(h, w.pre)
	w.status, w.committed, w.last, w.left, w.body = 0, nil, nil, 0, nil
	w.held.Reset()
	w.own, w.hold, w.head, w.whole, w.declared, w.over = false, false, false, false, false, false
	w.a.table.Catalog.WriteError(w, w.r, e)
	w.dropped = true
}

// checkStatus logs a status a Raw, Stream or Redirect producer writes off
// its row: off the conditional rule, else undeclared.
func (w *wireWriter) checkStatus(code int) {
	ctx := w.r.Context()
	if p := w.conditionalProblem(code); p != "" {
		w.a.log().ErrorContext(ctx, "httpwire: a handler's answer breaks its row's conditional rule", "row", w.ep.Name, "status", code, "problem", p)
		return
	}
	if w.undeclared(code) {
		w.a.log().ErrorContext(ctx, "httpwire: a handler wrote a success status its row does not declare", "row", w.ep.Name, "status", code)
	}
}

// conditionalProblem says why code breaks the conditional rule: a 304 only
// on a Conditional row and only to a request carrying If-None-Match, and an
// ETag on each of its 200s (RFC 9110 section 13.1.2).
func (w *wireWriter) conditionalProblem(code int) string {
	switch {
	case code == http.StatusNotModified && !w.ep.Conditional:
		return "a 304 on a row that is not Conditional"
	case code == http.StatusNotModified && !fieldGiven(w.r.Header, headerIfNoneMatch):
		return "a 304 to a request with no If-None-Match"
	case code == http.StatusOK && w.ep.Conditional && fieldValue(w.Header(), "ETag") == "":
		return "a 200 with no ETag"
	}
	return ""
}

// undeclared reports a success status (a 2xx, and a 3xx on a Redirect
// row) the row does not declare.
func (w *wireWriter) undeclared(code int) bool {
	success := code/100 == 2 || w.ep.Kind == Redirect && code/100 == 3
	declared, _ := declaredStatus(w.ep, code)
	return success && !declared
}

// bodyAllowed reports whether a final status carries a body (RFC 9110
// sections 15.3.5 and 15.4.5).
func bodyAllowed(code int) bool {
	return code != http.StatusNoContent && code != http.StatusNotModified
}

// cappedBody notes when its reader hits the cap http.MaxBytesReader holds
// it to.
type cappedBody struct {
	io.ReadCloser
	limit int
	over  bool
}

func (b *cappedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		b.over = true
	}
	return n, err
}

func tooLarge(limit int) *Error {
	return &Error{Code: CodeBodyTooLarge, Message: "the body is over " + strconv.Itoa(limit) + " bytes"}
}

// overCap is the refusal of a body that passed its cap once the handler
// read it: the handler ran, so it is never NoEffect.
func overCap(limit int) *Error {
	return &Error{Code: CodeUploadOverCap, Message: "the body went over " + strconv.Itoa(limit) + " bytes while the request ran"}
}
