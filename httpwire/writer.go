package httpwire

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/textproto"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/slogx"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire/internal/field"
)

const (
	headerWireVersion   = "Wire-Version"
	headerListVersion   = "List-Version"
	headerAccountExpect = "Account-Expect"
	headerAccountHint   = "Account-Hint"
	headerAuthorization = "Authorization"
	headerContentType   = "Content-Type"
	headerContentLength = "Content-Length"
	headerETag          = "ETag"
	headerLocation      = "Location"
	headerRetryAfter    = "Retry-After"
	headerChallenge     = "WWW-Authenticate"

	headerTransferEncoding   = "Transfer-Encoding"
	headerConnection         = "Connection"
	headerUpgrade            = "Upgrade"
	headerContentTypeOptions = "X-Content-Type-Options"

	// nosniff is the X-Content-Type-Options value every answer httpwire
	// types itself sends alone.
	nosniff = "nosniff"
)

// maxHeldWhole bounds an answer held whole: a Redirect's and one that sets a
// credential are small by nature, and nothing spills to disk.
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
	mark      *handlerMark // the request's
	// outer is the mark of an outer API's request whose handler dispatched
	// this one, nil for none, and passed what send named there.
	outer  *handlerMark
	passed []string
	// refusal is the RefusalAuditor's record of the refusal the answer is,
	// handed when the answer is sent.
	refusal *owedRefusal
	// code is the answer's refusal code, "" for none, for the access line.
	code errcode.Code
	// in is the request as it reached the API; its context holds the
	// access line.
	in       *http.Request
	a        *API
	r        *http.Request
	ep       *Endpoint
	body     *cappedBody
	log      func() (context.Context, *slog.Logger) // for a line about the request as it is then
	ends     []func()                               // what a guard and a hold wait to do (onEnd)
	version  string
	link     string // added at the final status, never set
	id       string
	versions string // List-Version's value, on a read that names lists
	// replaced is the code of the answer replace wrote in place of the
	// row's, "" while the row's stands: what the handler writes after it
	// goes nowhere, and a later exit reads why the answer was replaced.
	replaced errcode.Code
	last     []byte // a declared length's last byte, once written
	held     bytes.Buffer
	left     int64         // bytes to the declared length
	lifted   time.Duration // the server's WriteTimeout, which a Held row's wait has not
	status   int
	answered int  // the token of the refusal the answer is, 0 for none
	audits   bool // the API's guard is a RefusalAuditor
	own      bool // a producer writes the status
	hold     bool // a Raw or Redirect producer's answer
	head     bool // a HEAD: the final headers wait for finish
	whole    bool // the whole answer waits for finish
	declared bool // the answer declared its Content-Length
	sent     bool // the final headers went out
	over     bool // a whole answer passed maxHeldWhole
	past     bool // a write went past the declared length
	broken   bool // a write beneath failed
	taken    bool // a Socket row's library has the connection, or answered itself
	running  bool // a producer or a socket's function has not returned
	// replacing is set while replace writes the replacement, the writer's
	// own answer, which no mark fails.
	replacing bool
}

// maxUnwrap bounds rowWriter's walk, so a writer whose Unwrap leads back
// to itself ends it.
const maxUnwrap = 64

// rowWriter answers the API's writer w is or unwraps to within maxUnwrap
// steps, else nil.
func rowWriter(w http.ResponseWriter) *wireWriter {
	for range maxUnwrap {
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			break
		}
		w = u.Unwrap()
	}
	ww, _ := w.(*wireWriter)
	return ww
}

// route ties w to ep's request r (ServeHTTP says when). The row starts
// from a header with no mark, which replace restores: a mark on it is no
// refusal of the row's.
func (w *wireWriter) route(a *API, r *http.Request, ep *Endpoint) {
	w.a, w.r, w.ep = a, r, ep
	w.mark.routed(r, ep)
	takeMark(w.w.Header())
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

func (w *wireWriter) Header() http.Header { return w.w.Header() }

// WriteHeader sends no informational answer, since its fields would leave
// before the owned ones are set, and logs a 101: no row switches protocols.
// A final status judges the mark the header holds (refusalMark), on the
// writer's own goroutine: a late refusal fails the row, and one that
// arrives with its own status is the answer, whose auditor record send
// hands. A producer's first final status with no mark meets the rules of a
// refusal by its code: a 401 after admission fails the row (unchallenged),
// and a 403 owes the auditor a refusal with no code. An upload read past
// its cap is the answer while nothing went out (capped).
func (w *wireWriter) WriteHeader(code int) {
	if code < http.StatusOK {
		if code == http.StatusSwitchingProtocols {
			ctx, log := w.log()
			log.ErrorContext(ctx, "httpwire.handler.switch_dropped", "detail", "The handler tried to write the status 101, which was not sent: only the function of a Socket row changes the protocol, on the connection it takes.")
		}
		return
	}
	f, refused := w.mark.unmark(w.w.Header(), code)
	switch {
	case w.replaced != "":
	case w.capped():
		w.replace(overCap(w.body.limit))
	// Before route no row answers, and replace's own answer is never late.
	case refused && w.ep != nil && !w.replacing && f.late(w.status, w.answered, code):
		w.a.failRow(w, "httpwire.refusal.late", "detail", "The handler tried to write a refusal that is not the whole answer, since the answer had begun, has another status or holds a second refusal: write one refusal and nothing else.")
	case w.status != 0:
	case w.own && !refused && w.mark.unchallenged(code):
		w.a.failRow(w, nameUnchallenged, "detail", textUnchallenged)
	default:
		w.refusal, w.answered, w.code = f.owed, f.token, f.code
		if w.own && !refused {
			w.refusal = w.mark.owed(w.r, code, "", &Error{}, false)
		}
		w.take(code)
	}
}

// take fixes the answer's framing at its final status: every spelling of
// each field the handler or a wrapper set is merged into its canonical key,
// before the ETag check, the length and net/http's own Content-Type check
// read it, and a held answer's header is copied, so later edits change
// nothing that goes out. An answer that is not held is sent at once.
func (w *wireWriter) take(code int) {
	w.status = code
	h := w.w.Header()
	field.Canonicalize(h)
	// What is not there can come back, so whoever asked hears of that too.
	if w.versions != "" && (code/100 == 2 || code == http.StatusNotFound || code == http.StatusGone) {
		put(h, fieldValue{headerListVersion, w.versions})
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
	w.whole = w.whole || code/100 == 3 || w.admittedWhole(h)
	if declared && !w.head && bodyAllowed(code) {
		w.left, w.declared = n, true
		w.over = w.whole && n > maxHeldWhole
	}
}

// admittedWhole reports whether an admitted row's answer with header h is
// held whole: any of its rows may set a cookie, which must not go out before
// the handler returned, and an HTTP/1.0 client reads a broken answer's end
// as a whole one's.
func (w *wireWriter) admittedWhole(h http.Header) bool {
	return w.a.table.AdmittedBy(w.ep) != "" && (len(h["Set-Cookie"]) > 0 || !w.r.ProtoAtLeast(1, 1))
}

// oneLength is the length a held answer's producer declares (takeOver
// cleared any set in front of the API): the first Content-Length value
// alone, trimmed by textproto.TrimString, as digits within 63 bits (RFC 9110
// section 8.6). It leaves that length as the one Content-Length and clears
// any other, so no two go out, which net/http's client refuses when they
// differ.
func oneLength(h http.Header) (int64, bool) {
	vs := h[headerContentLength]
	if len(vs) == 0 {
		return 0, false
	}
	n, err := strconv.ParseUint(textproto.TrimString(vs[0]), 10, 63)
	if err != nil {
		put(h, fieldValue{headerContentLength, ""})
		return 0, false
	}
	put(h, fieldValue{headerContentLength, strconv.FormatUint(n, 10)})
	return int64(n), true
}

// capped reports an upload read past its cap while nothing of the answer
// went out, so the cap answers in its place.
func (w *wireWriter) capped() bool { return w.readOverCap() && !w.sent }

// readOverCap reports whether the upload body the writer holds was read
// past its cap; replace drops the body, so it is false after one.
func (w *wireWriter) readOverCap() bool { return w.body != nil && w.body.over.Load() }

// Write judges a header that names a refusal as WriteHeader does, also
// after the final status, for a wrapper that passes the body on but not a
// second status, and answers a latched cap first.
func (w *wireWriter) Write(p []byte) (int, error) {
	if w.status == 0 || marked(w.w.Header()) || w.capped() {
		w.WriteHeader(http.StatusOK)
	}
	switch {
	case w.replaced != "" || w.head:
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
// stamped fields and the framing, with no trailer (dropTrailers). The
// auditor record of the refusal this answer is goes to the guard's
// RefusalAuditor first, and its code onto the access line (logCode), so a
// refusal replaced before it went out is never named there.
func (w *wireWriter) send() {
	if w.sent {
		return
	}
	w.sent = true
	if f := w.refusal; f != nil {
		w.refusal = nil
		f.hand()
	}
	if w.code != "" {
		logCode(w.in, w.code)
	}
	// Behind the auditor's record, whose context a guard may end here.
	if !w.running {
		w.free()
	}
	h := w.w.Header()
	if w.committed != nil {
		clear(h)
		maps.Copy(h, w.committed)
	}
	w.stamp(h)
	// A producer's Transfer-Encoding could make the answer close-delimited,
	// whose abort reads as a clean end; net/http chunks it instead.
	put(h, fieldValue{headerTransferEncoding, ""})
	switch {
	case w.status == http.StatusNoContent, w.stream():
		// RFC 9110 section 8.6: a 204 carries no Content-Length, and a
		// stream has no length to declare.
		put(h, fieldValue{headerContentLength, ""})
	case w.whole && !w.head && bodyAllowed(w.status):
		put(h, fieldValue{headerContentLength, strconv.Itoa(w.held.Len() + len(w.last))})
	}
	if closesAfter(w.in, w.status) {
		put(h, fieldValue{headerConnection, "close"})
	}
	dropTrailers(h)
	takeMark(h)
	w.passOn(h)
	if w.lifted > 0 {
		_ = w.SetWriteDeadline(time.Now().Add(w.lifted))
	}
	w.w.WriteHeader(w.status)
}

// passOn marks a refusal that was judged here, so the outer row's writer takes it as it is.
func (w *wireWriter) passOn(h http.Header) {
	if w.outer != nil && (w.status == http.StatusUnauthorized || w.status == http.StatusForbidden && w.audits) {
		w.outer.mark(h, markedRefusal{status: w.status, passed: true})
		w.passed = h[refusalMark]
	}
}

// onEnd has f run once the row's handler has returned, or the request ended
// without it, in front of the bytes that make the answer whole: a caller that
// has it and asks again at once finds its place free.
func (w *wireWriter) onEnd(fs ...func()) {
	for _, f := range fs {
		if f != nil {
			w.ends = append(w.ends, f)
		}
	}
}

// returnedFrom runs as a producer or a socket's function returns or panics. An
// answer that has not started is still to be judged, and send runs the ends in
// front of it.
func (w *wireWriter) returnedFrom() {
	w.running = false
	if w.sent {
		w.free()
	}
}

// free runs what onEnd was given, the last first. A panic in one is logged and
// changes neither the next nor the answer.
func (w *wireWriter) free() {
	for len(w.ends) > 0 {
		last := len(w.ends) - 1
		f := w.ends[last]
		w.ends = w.ends[:last]
		func() {
			defer func() {
				if v := recover(); v != nil {
					ctx, log := w.log()
					log.ErrorContext(ctx, "httpwire.release.panicked", logArgs(slogx.PanicAttrs(v), "detail", "The function that a guard or a hold runs at the end of a call panicked, and the answer stands: what it was to give back may still be held.")...)
				}
			}()
			f()
		}()
	}
}

// closesAfter reports whether httpwire puts Connection: close on the
// answer of status to r: a 413 to an HTTP/1.x request, which refuses the
// body for its size (RFC 9110 section 15.5.14), so net/http sends it
// without first reading what is left of the body, which a client still
// sending would wait on. HTTP/2 has no connection field.
func closesAfter(r *http.Request, status int) bool {
	return status == http.StatusRequestEntityTooLarge && r != nil && r.ProtoMajor == 1
}

// stamp sets the fields the writer owns on every answer: Wire-Version, the
// request's X-Request-Id, the resolved principal's Account-Hint, and
// Cache-Control, whose no-transform on a stream (RFC 9111 section
// 5.2.2.6) forbids a compliant intermediary to transform its events; one
// may still buffer them.
func (w *wireWriter) stamp(h http.Header) {
	hint, ok := w.hint.current()
	if named, has := w.report.reported(); has && w.status < http.StatusBadRequest {
		hint, ok = named, true
	}
	accountHint := ""
	if ok {
		accountHint = sfString(hint)
	}
	cache := "no-store"
	if w.stream() {
		cache = "no-store, no-transform"
	}
	put(h, fieldValue{headerWireVersion, w.version}, fieldValue{httpserver.HeaderRequestID, w.id},
		fieldValue{headerAccountHint, accountHint}, fieldValue{"Cache-Control", cache})
	if w.link != "" {
		h.Add("Link", w.link)
	}
}

func (w *wireWriter) stream() bool { return w.own && w.ep.Kind == Stream }

// FlushError and Flush send what is written past what the answer holds;
// a flush never starts a held answer. A flush judges a marked header and
// an upload read past its cap as Write does, so a refusal or the cap fares
// the same whether the producer flushes or writes first; a flush after a
// replacement passes the bytes it wrote to the server's writer.
func (w *wireWriter) FlushError() error {
	if w.status == 0 || marked(w.w.Header()) || w.capped() {
		w.WriteHeader(http.StatusOK)
	}
	if !w.sent {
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

// lift takes the server's WriteTimeout away for as long as a Held row waits.
// It runs from the request's start, so it would cut a wait that is longer. The
// answer gets it whole (send), so a slow reader keeps no connection.
func (w *wireWriter) lift() {
	if srv, ok := w.in.Context().Value(http.ServerContextKey).(*http.Server); ok && srv.WriteTimeout > 0 && w.SetWriteDeadline(time.Time{}) == nil {
		w.lifted = srv.WriteTimeout
	}
}

func (w *wireWriter) EnableFullDuplex() error {
	return http.NewResponseController(w.w).EnableFullDuplex()
}

// complete sends a held answer whose producer returned nil, reporting
// false, with nothing more sent, for one past maxHeldWhole, or short of or
// written past its declared length; a failed write aborts.
func (w *wireWriter) complete() bool {
	switch {
	case w.replaced != "":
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

// returned runs as the handler returns: a mark still on the header names
// a refusal no output carried, one a wrapper discarded, so it goes before
// any byte the writer still holds is released. An answer with no final
// status takes the 200 net/http would give it; a held one's headers go
// out later.
func (w *wireWriter) returned() {
	takeMark(w.w.Header())
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
}

// end runs once the API's handler returned: it sends the 200 for an answer
// with no final status (returned) and drops every trailer set after the
// headers went out (dropTrailers).
func (w *wireWriter) end() {
	if w.taken {
		return
	}
	w.returned()
	dropTrailers(w.w.Header())
}

// replace answers e in place of the row's answer, from the header the row
// started with; e's status is at least 400, so a producer's hint report
// does not count. What the handler writes afterwards goes nowhere.
func (w *wireWriter) replace(e *Error) {
	w.restore()
	w.status, w.committed, w.last, w.left, w.body, w.refusal, w.answered, w.code = 0, nil, nil, 0, nil, nil, 0, ""
	w.held.Reset()
	w.own, w.hold, w.head, w.whole, w.declared, w.over = false, false, false, false, false, false
	w.replacing = true
	w.a.table.Catalog.WriteError(w, w.r, e)
	w.replacing, w.replaced = false, e.Code
}

// restore puts back the header the row started with.
func (w *wireWriter) restore() {
	h := w.w.Header()
	clear(h)
	maps.Copy(h, w.pre)
}

// untouched reports whether a Raw or Redirect producer has written nothing yet,
// so that its error is an answer like a JSON handler's.
func (w *wireWriter) untouched() bool {
	return w.ep.Kind != Stream && w.status == 0 && w.replaced == "" && !w.sent
}

// checkStatus logs a status a Raw, Stream or Redirect producer writes off
// its row, off the conditional rule or undeclared, and a 429 that says no
// time to come back.
func (w *wireWriter) checkStatus(code int) {
	ctx := w.r.Context()
	if p := w.conditionalProblem(code); p != "" {
		w.a.log().ErrorContext(ctx, "httpwire.answer.condition_broken", "detail", "The producer chose this status against the rule for a 304 or an ETag that the problem names.", "row", w.ep.Name, "status", code, "problem", p)
		return
	}
	if code == http.StatusTooManyRequests && w.Header().Get(headerRetryAfter) == "" {
		w.a.log().ErrorContext(ctx, "httpwire.producer.retry_after_missing", "detail", "The producer wrote the status 429 without a Retry-After, which was sent as it is, so the caller cannot tell when to come back: set the header.", "row", w.ep.Name)
	}
	if w.undeclared(code) {
		w.a.log().ErrorContext(ctx, "httpwire.producer.status_undeclared", "detail", "The producer chose a success status that the row does not declare: answer the Status of the row or one of its Successes.", "row", w.ep.Name, "status", code)
	}
}

// conditionalProblem says why code breaks the conditional rule: a 304 only
// on a Conditional row and only to a request carrying If-None-Match, and an
// ETag on each of its 200s (RFC 9110 section 13.1.2).
func (w *wireWriter) conditionalProblem(code int) string {
	switch {
	case code == http.StatusNotModified && !w.ep.Conditional:
		return "a 304 on a row that is not Conditional"
	case code == http.StatusNotModified && !field.Given(w.r.Header, headerIfNoneMatch):
		return "a 304 to a request with no If-None-Match"
	case code == http.StatusOK && w.ep.Conditional && w.Header().Get(headerETag) == "":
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
// it to. over is atomic: a producer a wrapper runs on a goroutine of its
// own reads the body there, while the row's writer reads over on its own.
type cappedBody struct {
	io.ReadCloser
	limit int
	over  atomic.Bool
}

func (b *cappedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		b.over.Store(true)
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
