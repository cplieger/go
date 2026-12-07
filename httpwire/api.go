package httpwire

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/textproto"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/sealed"
)

// API serves one checked table under its Prefix. It is safe for concurrent
// use.
type API struct {
	table  *Table
	mux    *http.ServeMux
	logger *slog.Logger
	sealer *sealed.Sealer
	idem   *keyedRuns
	// scripts answer named rows in place of the binder: httpwiretest's own
	// tests set them, through wirelink, to hold Contract to answers no
	// binder writes.
	scripts map[string]http.Handler
	version string
	o       options
}

// New checks t against its bindings and options and builds its API. Its
// error lists every refusal at once, Derive's among them, so an app fails
// at start and never at a request.
func New(t *Table, bs []Binding, opts ...Option) (*API, error) {
	if t == nil {
		return nil, errors.New("httpwire: New of a nil table")
	}
	o := options{keyed: keyedServed}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	var guardCodes func(Access) []httpserver.ErrorCode
	if o.guard != nil {
		guardCodes = o.guard.Codes
	}
	d, errs := derive(t, guardCodes)
	c := &newChecker{t: d, o: &o, errs: errs}
	bound := c.bindings(bs)
	c.options()
	c.document()
	s := c.sealer()
	lim, keyed := c.idempotency()
	if len(c.errs) > 0 {
		return nil, errors.Join(c.errs...)
	}
	mark, err := bindKeyedStore(keyed, &o)
	if err != nil {
		return nil, err
	}
	a := &API{
		table: d, logger: o.logger, sealer: s, version: WireVersion(o.schema), o: o, mux: http.NewServeMux(),
		idem: newKeyedRuns(o.idem, lim, mark),
	}
	for i := range d.Endpoints {
		ep := &d.Endpoints[i]
		a.mux.Handle(pattern(d.Prefix, ep), &route{Handler: a.rowHandler(ep, bound[ep.Name]), ep: ep})
	}
	return a, nil
}

// Table answers a copy of the checked table, each row's Errors filled.
func (a *API) Table() *Table { return cloneTable(a.table) }

// route marks a handler the API registered, so ServeHTTP can tell a row
// from the mux's own not-found, redirect and 405 answers.
type route struct {
	http.Handler
	ep *Endpoint
}

// ServeHTTP answers upgrade_required for a client below the floor, before
// routing, then a row, or method_not_allowed with Allow when the path is a
// row's under another method or a HEAD would reach a SetsCredential row,
// or not_found. Every answer goes through commitWriter.
func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r, id := requestIDOf(r)
	r = withMark(r)
	cw := &commitWriter{ResponseWriter: w, hint: &hintCell{}, version: a.version, id: id}
	cw.log = func(msg string) { a.log().ErrorContext(r.Context(), msg) }
	w = cw
	r = r.WithContext(context.WithValue(r.Context(), hintKey{}, cw.hint))
	if a.logger != nil {
		r = r.WithContext(context.WithValue(r.Context(), loggerKey{}, a.logger))
	}
	if a.o.floor != nil && a.belowFloor(w, r) {
		return
	}
	h, _ := a.mux.Handler(r)
	if rt, ok := h.(*route); ok && !headToCredential(r, rt) {
		cw.hint.setsCredential = rt.ep.SetsCredential
		m := markOf(r)
		m.set(stageWire, nil)
		m.unkeyed = !rt.ep.Keyed
		if s := a.scripts[rt.ep.Name]; s != nil {
			markRan(r)
			s.ServeHTTP(w, r)
		} else {
			a.mux.ServeHTTP(w, r)
		}
		cw.end()
		return
	}
	if allow := a.allowed(r); allow != "" {
		w.Header().Set("Allow", allow)
		a.table.Catalog.WriteError(w, r, &Error{Code: codeMethod, Message: "the path does not take this method"})
		return
	}
	a.table.Catalog.WriteError(w, r, &Error{Code: codeNotFound, Message: "no route matches the path"})
}

// requestIDOf answers r's request id, the context's, else a valid inbound
// X-Request-Id, else a fresh one, and r carrying it in its context.
func requestIDOf(r *http.Request) (out *http.Request, id string) {
	if id = httpserver.RequestIDFromContext(r.Context()); httpserver.ValidRequestID(id) {
		return r, id
	}
	if id = r.Header.Get(httpserver.HeaderRequestID); !httpserver.ValidRequestID(id) {
		id = httpserver.NewRequestID()
	}
	return r.WithContext(httpserver.WithRequestID(r.Context(), id)), id
}

// headToCredential reports a HEAD the mux routes to a SetsCredential GET
// row: HEAD never sets a credential.
func headToCredential(r *http.Request, rt *route) bool {
	return r.Method == http.MethodHead && rt.ep.SetsCredential
}

// allowMethods is sorted, as Allow lists them.
var allowMethods = []string{http.MethodDelete, http.MethodGet, http.MethodHead, http.MethodPatch, http.MethodPost, http.MethodPut}

// allowed lists the methods some row answers on r's path; the mux matches
// a GET pattern for HEAD too.
func (a *API) allowed(r *http.Request) string {
	var allow []string
	for _, m := range allowMethods {
		probe := r.WithContext(r.Context())
		probe.Method = m
		h, _ := a.mux.Handler(probe)
		if rt, ok := h.(*route); ok && !headToCredential(probe, rt) {
			allow = append(allow, m)
		}
	}
	return strings.Join(allow, ", ")
}

// rowHandler is ep's handler under the binder's order: the cross-origin
// check on a write, the guard, the principal's credential, the key rate, the held-request cap, then the
// wire version on a write, decoding and the handler. So a refused
// principal is never decoded and a key over its rate costs no decode.
func (a *API) rowHandler(ep *Endpoint, b *Binding) http.Handler {
	h := a.decoded(ep, b)
	if isWrite(ep.Method) {
		h = a.wireCheck(ep.Keyed, h)
	}
	if ep.Held {
		h = a.o.hold(h)
	}
	if admitsKey(ep.Access.Class) {
		h = a.keyRate(h)
	}
	h = a.scoped(ep, h)
	switch {
	case ep.Access.Class == Public && a.o.guard == nil:
		h = a.anonymous(a.expected(ep, h))
	default:
		h = a.expected(ep, h)
		if a.o.guard != nil {
			h = guarded(a.o.guard, ep, a.table.Catalog, a.table.Schemes, h)
		}
	}
	if isWrite(ep.Method) {
		h = httpserver.CrossOrigin(h, a.table.Catalog.Responder())
	}
	return h
}

// decoded decodes ep's parts and runs its binding, reading the feed
// position before the handler so a change it commits is seen as newer. A
// handler reads its row's body kind only: a JSON body handed back unread to
// a Raw or Stream handler, a bytes body held to the row's cap, and no body
// otherwise.
func (a *API) decoded(ep *Endpoint, b *Binding) http.Handler {
	own := b.kind != bindJSON
	held := own && ep.Kind != Stream
	upload := len(ep.RequestTypes) > 0
	limit := cmp.Or(ep.MaxBody, a.table.MaxBody)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out := w
		if held {
			out = &heldWriter{w: w, stage: ep.SetsCredential, head: r.Method == http.MethodHead}
		}
		aw := &answerWriter{ResponseWriter: out, a: a, r: r, ep: ep, own: own, pre: w.Header().Clone()}
		defer a.recoverRow(aw)
		if !ep.Keyed {
			// No slot exists to report on, so every refusal from here is the row's.
			markSlot(r)
		}
		d, body, e := a.wire(r, ep)
		if e == nil && upload {
			e = uploadPresent(r, limit)
		}
		if e == nil && !ep.Keyed {
			e = a.typed(r, ep, d)
		}
		if e != nil {
			a.table.Catalog.WriteError(w, r, e)
			return
		}
		if len(ep.Changes) > 0 {
			aw.position = a.o.feed.Position(r, ep.Changes)
		}
		handBody(aw, w, r, d, body, upload, limit)
		a.run(aw, r, b, d)
	})
}

// uploadPresent refuses an upload over limit by its declared length, and
// one with no body, announced (Content-Length: 0) or found empty on its
// first read, since a bytes row's body is required.
func uploadPresent(r *http.Request, limit int) *Error {
	empty := &Error{Code: codeBadBody, Message: msgEmptyBody, Fields: []FieldError{{Path: "", Code: FieldCodeRequired, Message: msgEmptyBody}}}
	switch {
	case r.ContentLength > int64(limit):
		return tooLarge(limit)
	case r.ContentLength == 0 || r.Body == nil || r.Body == http.NoBody:
		return empty
	case r.ContentLength > 0:
		return nil
	}
	var first [1]byte
	n, _ := io.ReadFull(r.Body, first[:])
	if n == 0 {
		return empty
	}
	r.Body = readCloser{io.MultiReader(bytes.NewReader(first[:n]), r.Body), r.Body}
	return nil
}

type readCloser struct {
	io.Reader
	io.Closer
}

// headerValues is every value of the field name under any spelling of its
// key, the canonical one first: net/http canonicalizes the wire's names,
// but a middleware can set a map key in another case.
func headerValues(h http.Header, name string) []string {
	canon := textproto.CanonicalMIMEHeaderKey(name)
	out := slices.Clone(h[canon])
	for _, k := range slices.Sorted(maps.Keys(h)) {
		if k != canon && strings.EqualFold(k, name) {
			out = append(out, h[k]...)
		}
	}
	return out
}

// handBody sets the body the handler reads: the JSON bytes the wire stage
// read, an upload held to limit, or none.
func handBody(aw *answerWriter, w http.ResponseWriter, r *http.Request, d *decoded, body []byte, upload bool, limit int) {
	switch {
	case body != nil:
		r.Body = io.NopCloser(bytes.NewReader(body))
	case upload:
		aw.body = &cappedBody{ReadCloser: http.MaxBytesReader(w, r.Body, int64(limit)), limit: limit}
		r.Body, d.upload = aw.body, aw.body
	default:
		r.Body = http.NoBody
	}
}

// run runs b's handler on ep's decoded parts.
func (a *API) run(aw *answerWriter, r *http.Request, b *Binding, d *decoded) {
	if b.kind == bindJSON {
		a.runJSON(aw, r, aw.ep, b, d)
		return
	}
	a.runOwn(aw, r, b)
}

// recoverRow, deferred, answers a row's panic through failRow, passing
// http.ErrAbortHandler untouched (net/http's silent abort).
func (a *API) recoverRow(aw *answerWriter) {
	switch v := recover(); v {
	case nil:
	case http.ErrAbortHandler:
		panic(v)
	default:
		if _, held := aw.ResponseWriter.(*heldWriter); held && answerOverCap(aw) {
			a.log().ErrorContext(aw.r.Context(), "httpwire: a row's handler panicked after reading past its upload cap", "row", aw.ep.Name, "code", codeUploadOverCap, "panic_type", errType(v), "stack", panicStack())
			return
		}
		a.failRow(aw, "httpwire: a row's handler panicked", "panic_type", errType(v), "stack", panicStack())
	}
}

// failRow answers a row whose handler failed: internal_error while nothing
// of the answer went out, else an abort, so a client never reads a cut
// answer as whole.
func (a *API) failRow(aw *answerWriter, msg string, args ...any) {
	hw, held := aw.ResponseWriter.(*heldWriter)
	if held && !hw.discard() || !held && aw.wrote {
		a.log().ErrorContext(aw.r.Context(), msg, append([]any{attrRow, aw.ep.Name, "aborted", true}, args...)...)
		panic(http.ErrAbortHandler)
	}
	a.log().ErrorContext(aw.r.Context(), msg, append([]any{attrRow, aw.ep.Name, attrCode, codeInternal}, args...)...)
	aw.restoreHeader()
	aw.wrote, aw.dropped = true, true
	a.table.Catalog.WriteError(aw.ResponseWriter, aw.r, &Error{Code: codeInternal})
	if held {
		hw.finish()
	}
}

// runOwn runs a Raw, Redirect or Stream producer. One that read past its
// upload cap is answered upload_over_cap in place of whatever it started,
// while nothing of it went out, else aborted.
func (a *API) runOwn(aw *answerWriter, r *http.Request, b *Binding) {
	markRan(r)
	err := b.produce(aw, r)
	if answerOverCap(aw) {
		return
	}
	if err != nil {
		a.failRow(aw, "httpwire: a row's producer failed", "error_type", errType(err))
		return
	}
	hw, held := aw.ResponseWriter.(*heldWriter)
	aw.finish()
	if !held {
		return
	}
	if aw.ep.SetsCredential && hw.status < http.StatusBadRequest && !hintOf(r).isNamed() {
		a.failRow(aw, "httpwire: a SetsCredential row's success named no account with SetAccountHint, answered internal_error")
		return
	}
	hw.finish()
}

// answerOverCap answers upload_over_cap for a producer that read past its upload
// cap, whatever it returned, while nothing of its answer went out, else
// aborts; it reports false for one that did not.
func answerOverCap(aw *answerWriter) bool {
	if aw.body == nil || !aw.body.over || aw.dropped {
		return false
	}
	hw, held := aw.ResponseWriter.(*heldWriter)
	if !held || !hw.discard() {
		panic(http.ErrAbortHandler)
	}
	aw.refuseBody()
	hw.finish()
	return true
}

// runJSON runs a JSON row's handler and writes its answer, once per
// Idempotency-Key on a Keyed row.
func (a *API) runJSON(w http.ResponseWriter, r *http.Request, ep *Endpoint, b *Binding, d *decoded) {
	run := func(w http.ResponseWriter, r *http.Request) {
		code, answer, err := b.run(r.Context(), d)
		if c, ok := d.upload.(*cappedBody); ok && c.over && err != nil {
			a.table.Catalog.WriteError(w, r, overCap(c.limit))
			return
		}
		if err != nil {
			a.writeError(w, r, ep, err)
			return
		}
		a.writeAnswer(w, r, ep, d, code, answer)
	}
	if ep.Keyed {
		a.keyed(w, r, ep, d, run)
		return
	}
	markRan(r)
	run(w, r)
}

// wireCheck refuses a write built for another wire version. A Keyed write
// must name one, since its record is only meaningful under the document its
// client was built from; another write naming none passes.
func (a *API) wireCheck(keyed bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		vs := headerValues(r.Header, headerWireVersion)
		if keyed && len(vs) == 0 {
			a.table.Catalog.WriteError(w, r, &Error{Code: codeWire, Message: "a keyed write must name the version of this API it was built for"})
			return
		}
		for _, v := range vs {
			if v != a.version {
				a.table.Catalog.WriteError(w, r, &Error{Code: codeWire, Message: "the request was built for another version of this API"})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// wire reads what a request's fingerprint covers, refusing it only by its
// bytes: the path values, the query and declared headers as sent, the media
// type, the body to one I-JSON value, If-Match and the Idempotency-Key. It
// answers the body bytes it read.
func (a *API) wire(r *http.Request, ep *Endpoint) (*decoded, []byte, *Error) {
	d, e := a.sentParts(r, ep)
	if e != nil {
		return nil, nil, e
	}
	b, e := a.wireBody(r, ep, d)
	if e != nil {
		return nil, nil, e
	}
	if ep.IfMatch {
		if d.ifMatch, e = ifMatch(r); e != nil {
			return nil, nil, e
		}
	}
	if d.key, e = idempotencyKeyOf(r, ep); e != nil {
		return nil, nil, e
	}
	return d, b, nil
}

// sentParts reads the path values, the query and the declared headers as
// sent.
func (a *API) sentParts(r *http.Request, ep *Endpoint) (*decoded, *Error) {
	d := &decoded{}
	wildcards, _ := pathWildcards(ep.Path)
	for _, w := range wildcards {
		v := r.PathValue(w)
		// ServeMux cleans a literal dot segment but matches an escaped one
		// (%2E%2E) as the value; RFC 3986 section 5.2.4 removes it, so it
		// names no resource.
		if v == "" || v == "." || v == ".." {
			return nil, &Error{Code: codeNotFound, Message: "no resource matches the path"}
		}
		d.sent.path = append(d.sent.path, v)
	}
	if ep.Query != nil {
		d.sent.query = sentQuery(r)
	}
	if ep.Headers != nil {
		d.sent.headers = a.sentHeaders(r, ep)
	}
	return d, nil
}

// wireBody checks the body's media type and reads a JSON body, held to one
// I-JSON value, into d.
func (a *API) wireBody(r *http.Request, ep *Endpoint, d *decoded) ([]byte, *Error) {
	var e *Error
	if len(ep.RequestTypes) > 0 {
		if d.uploadType, e = uploadMediaType(r, ep); e != nil {
			return nil, e
		}
	}
	if ep.Request == nil {
		return nil, nil
	}
	if me := jsonMediaType(r); me != nil {
		return nil, me
	}
	b, e := readBody(r, cmp.Or(ep.MaxBody, a.table.MaxBody))
	if e != nil {
		return nil, e
	}
	if f := wireJSON(b); f != nil {
		return nil, &Error{Code: codeBadBody, Message: "the body does not match this request", Fields: []FieldError{*f}}
	}
	d.jsonBody = b
	return b, nil
}

// typed reads d's parts into the row's types, refusing what they or the
// row's schema do not hold: the path, the query, the headers, the body,
// then the cursor. On a Keyed row it runs after the lookup, so a body a
// later release refuses still replays its record.
func (a *API) typed(r *http.Request, ep *Endpoint, d *decoded) *Error {
	if ep.Params != nil {
		v, ok := decodePath(r, ep)
		if !ok {
			return &Error{Code: codeInvalidPath, Message: "no resource matches the path"}
		}
		d.params = v
	}
	if ep.Query != nil {
		v, fields := decodeQuery(r, ep)
		if len(fields) > 0 {
			return &Error{Code: "bad_query", Message: "the query does not match this request", Fields: fields}
		}
		d.query = v
	}
	if ep.Headers != nil {
		v, fields := a.decodeHeaders(r, ep)
		if len(fields) > 0 {
			return &Error{Code: codeBadHeader, Message: "the request headers do not match this request", Fields: fields}
		}
		d.headers = v
	}
	if ep.Request != nil {
		v, e := a.decodeBody(r.Context(), d.jsonBody, ep)
		if e != nil {
			return e
		}
		d.body = v
	}
	if ep.List {
		return a.openPage(r, ep, d)
	}
	return nil
}

// belowFloor refuses, and reports true for, a request whose client header
// names a version below the floor, or that lacks the header where the
// floor requires it.
func (a *API) belowFloor(w http.ResponseWriter, r *http.Request) bool {
	f := a.o.floor
	values := headerValues(r.Header, a.table.ClientHeader)
	if len(values) == 0 && f.Required != nil && f.Required(r) {
		a.table.Catalog.WriteError(w, r, &Error{Code: codeUpgrade, Message: f.Message("")})
		return true
	}
	for _, v := range values {
		if f.Below(v) {
			a.table.Catalog.WriteError(w, r, &Error{Code: codeUpgrade, Message: f.Message(v)})
			return true
		}
	}
	return false
}

// expected refuses, through accountExpected, a request built for another
// account than its principal's.
func (a *API) expected(ep *Endpoint, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.accountExpected(w, r, ep) {
			next.ServeHTTP(w, r)
		}
	})
}

// anonymous hands next the request with every credential it carries
// removed: Cookie, Authorization and each table Scheme's header. A Public
// row of an API with no guard runs so, since its principal is none.
func (a *API) anonymous(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.Clone(r.Context())
		deleteFold(r.Header, "Cookie")
		deleteFold(r.Header, "Authorization")
		for _, s := range a.table.Schemes {
			if s.Kind == SchemeAPIKeyHeader {
				deleteFold(r.Header, s.Param)
			}
		}
		next.ServeHTTP(w, r)
	})
}

// principalKind is what Account-Expect is compared with: "" names no
// principal, a session its own hint, and another principal, such as an API
// key, has no hint any expectation could name.
type principalKind uint8

const (
	principalNone principalKind = iota
	principalSession
	principalOther
)

// accountExpected resolves the request's principal and reports whether its
// Account-Expect passes, answering account_mismatch when it does not: a
// malformed or repeated field, one naming another account, any present
// field for a principal that is neither a session nor none, and none on a
// write by a session or to a SetsCredential row. So a screen built for one
// account never acts as another.
func (a *API) accountExpected(w http.ResponseWriter, r *http.Request, ep *Endpoint) bool {
	hint, kind, ok := a.resolveHint(w, r, ep)
	if !ok {
		return false
	}
	vs := headerValues(r.Header, headerAccountExpect)
	ok = len(vs) == 0 && (!isWrite(ep.Method) || kind != principalSession && !ep.SetsCredential)
	if len(vs) == 1 {
		got, parsed := parseSFString(strings.Trim(vs[0], " \t"))
		ok = parsed && (kind == principalSession && got == hint || kind == principalNone && got == "")
	}
	if !ok {
		a.table.Catalog.WriteError(w, r, &Error{Code: codeAccountMismatch, Message: "the request was built for another account than the one signed in"})
	}
	return ok
}

// resolveHint answers the principal's hint and kind, from the guard's
// AccountHint and Shape, and makes the hint, "" for any principal but a
// session, the answer's Account-Hint. With no guard every request has no
// principal. A session with an empty or unprintable hint is the Guard's bug:
// it answers internal_not_run and reports false.
func (a *API) resolveHint(w http.ResponseWriter, r *http.Request, ep *Endpoint) (hint string, kind principalKind, ok bool) {
	g := a.o.guard
	if g != nil {
		hint, session := g.AccountHint(r)
		switch {
		case session && !isAccountHint(hint):
			a.log().ErrorContext(r.Context(), "httpwire: Guard.AccountHint answered a session with a hint that is not 128 bits of base64url", "row", ep.Name)
			a.table.Catalog.WriteError(w, r, &Error{Code: codeNotRun})
			return "", principalNone, false
		case session:
			hintOf(r).resolve(hint)
			return hint, principalSession, true
		case g.Shape(r).Principal != ShapeAnonymous:
			kind = principalOther
		}
	}
	hintOf(r).resolve("")
	return "", kind, true
}

// scoped carries the admitted request's credential and cursor owner in its
// context, refusing, as the wiring bug it is, a row whose class is not
// Public where either answers "", so nothing is ever bound to "".
func (a *API) scoped(ep *Endpoint, next http.Handler) http.Handler {
	public := ep.Access.Class == Public
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := &scope{api: a, ep: ep, public: public}
		if !public {
			s.credential, s.owner = a.o.credential(r), a.o.cursorOwner(r)
			for _, got := range []struct{ value, name string }{{s.credential, "WithCredential"}, {s.owner, "WithCursorOwner"}} {
				if got.value == "" {
					a.log().ErrorContext(r.Context(), "httpwire: "+got.name+" answered \"\" for an admitted request on a row whose class is not Public", "row", ep.Name)
					a.table.Catalog.WriteError(w, r, &Error{Code: codeInternal})
					return
				}
			}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), scopeKey{}, s)))
	})
}

// keyRate spends one token of the admitted key's bucket; a session or an
// anonymous request is never counted.
func (a *API) keyRate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, isKey := a.o.keyOf(r); isKey {
			if wait, ok := a.o.keyRate.Take(id); !ok {
				a.table.Catalog.WriteError(w, r, &Error{Code: "rate_limited", Message: "this API key is over its request rate", RetryAfter: max(wait, time.Second)})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (a *API) log() *slog.Logger {
	if a.logger != nil {
		return a.logger
	}
	return slog.Default()
}

// The log attribute names failRow and codeAttr build into their lines.
const (
	attrRow  = "row"
	attrCode = "code"
)

// errType names an error or a panic's value in a log line by its Go type:
// a driver's or encoder's error text can carry a connection string or the
// value it refused (access app-security-standard rule 10.2).
func errType(v any) string {
	return fmt.Sprintf("%T", v)
}

// panicStack answers the panicking goroutine's frames as function and
// file:line, without the argument words debug.Stack prints, which can hold
// a secret's bytes.
func panicStack() string {
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])
	var b strings.Builder
	for {
		f, more := frames.Next()
		fmt.Fprintf(&b, "%s\n\t%s:%d\n", f.Function, f.File, f.Line)
		if !more {
			return b.String()
		}
	}
}

type newChecker struct {
	t    *Table
	o    *options
	errs []error
}

func (c *newChecker) fail(format string, args ...any) {
	c.errs = append(c.errs, fmt.Errorf("httpwire: "+format, args...))
}

// bindings pairs each table row with its binding, refusing every miss.
func (c *newChecker) bindings(bs []Binding) map[string]*Binding {
	rows := map[string]*Endpoint{}
	for i := range c.t.Endpoints {
		rows[c.t.Endpoints[i].Name] = &c.t.Endpoints[i]
	}
	bound := map[string]*Binding{}
	for i := range bs {
		b := &bs[i]
		switch {
		case rows[b.name] == nil:
			c.fail("binding %q names no row", b.name)
		case bound[b.name] != nil:
			c.fail("row %q is bound twice", b.name)
		case b.nilHandler:
			c.fail("binding %q has a nil handler", b.name)
		default:
			own := *b // the caller's slice may change after New returns
			if own.document {
				own.produce = serve(documentHandler(c.o.schema))
			}
			bound[b.name] = &own
		}
	}
	for i := range c.t.Endpoints {
		ep := &c.t.Endpoints[i]
		b := bound[ep.Name]
		if b == nil {
			if !slices.ContainsFunc(bs, func(b Binding) bool { return b.name == ep.Name }) {
				c.fail("row %q has no binding", ep.Name)
			}
			continue
		}
		for _, p := range bindingProblems(ep, b) {
			c.fail("%s", p)
		}
	}
	return bound
}

func (c *newChecker) firstRow(pred func(*Endpoint) bool) *Endpoint {
	for i := range c.t.Endpoints {
		if pred(&c.t.Endpoints[i]) {
			return &c.t.Endpoints[i]
		}
	}
	return nil
}

// options refuses a feature the table uses with no option to serve it, and
// an option set with nothing to serve or half its parts.
func (c *newChecker) options() {
	c.principal()
	c.keyRate()
	c.floor()
	c.guardCodes()
	for i := range c.t.Endpoints {
		c.rowOptions(&c.t.Endpoints[i])
	}
}

// idempotency checks WithIdempotency's bounds and, on a table with a Keyed
// row, its store, answering the filled limits and whether a row is Keyed.
func (c *newChecker) idempotency() (l idemLimits, keyed bool) {
	l, problems := c.o.idem.limits()
	keyed = slices.ContainsFunc(c.t.Endpoints, func(ep Endpoint) bool { return ep.Keyed })
	if ep := c.firstRow(func(ep *Endpoint) bool { return ep.Keyed }); ep != nil && !c.o.keyed {
		c.fail("row %q is Keyed: this v1.0.0 dev tag serves no Keyed row, which a later dev tag ships", ep.Name)
	}
	if p := storeProblem(c.o.idem.Store); keyed && p != "" {
		problems = append(problems, p)
	}
	for _, p := range problems {
		c.fail("WithIdempotency: %s", p)
	}
	return l, keyed
}

// bindKeyedStore binds a Keyed table's store, answering its mark; a table
// with no Keyed row binds nothing.
func bindKeyedStore(keyed bool, o *options) (time.Time, error) {
	if !keyed {
		return time.Time{}, nil
	}
	return bindStore(o.idem.Store, time.Now(), cmp.Or(o.logger, slog.Default()))
}

// principal names the first row that needs a principal option missing.
func (c *newChecker) principal() {
	ep := c.firstRow(func(ep *Endpoint) bool { return ep.Access.Class != Public })
	if ep == nil {
		return
	}
	for _, need := range []struct {
		name    string
		missing bool
	}{{"WithGuard", c.o.guard == nil}, {"WithCredential", c.o.credential == nil}, {"WithCursorOwner", c.o.cursorOwner == nil}} {
		if need.missing {
			c.fail("row %q: a row whose class is not Public needs %s", ep.Name, need.name)
		}
	}
}

// guardCodes names each code the guard declares for a row that the catalog
// does not flag PreLookup: the guard answers before any slot is read.
func (c *newChecker) guardCodes() {
	if c.o.guard == nil || c.t.Catalog == nil {
		return
	}
	named := map[httpserver.ErrorCode]bool{}
	for i := range c.t.Endpoints {
		for _, code := range c.o.guard.Codes(cloneAccess(c.t.Endpoints[i].Access)) {
			if !named[code] && !c.t.Catalog.PreLookup(code) {
				named[code] = true
				c.fail("WithGuard: the guard declares %q, which the catalog does not flag PreLookup (Spec.PreLookup)", code)
			}
		}
	}
}

func (c *newChecker) keyRate() {
	switch o := c.o; {
	case o.keyRateSet && (o.keyRate == nil || o.keyOf == nil):
		c.fail("WithKeyRate needs a limiter and a key function")
	case !o.keyRateSet:
		if ep := c.firstRow(func(ep *Endpoint) bool { return admitsKey(ep.Access.Class) }); ep != nil {
			c.fail("row %q: a row whose class admits a key needs WithKeyRate", ep.Name)
		}
	}
}

func (c *newChecker) rowOptions(ep *Endpoint) {
	o := c.o
	if ep.Held && o.hold == nil {
		c.fail("row %q: a Held row needs WithHold", ep.Name)
	}
	if ep.SetsCredential && ep.Access.Class == Public && o.guard == nil {
		c.fail("row %q: a Public SetsCredential row needs WithGuard, which resolves the session its answer replaces", ep.Name)
	}
	if ep.Keyed && o.hold == nil {
		c.fail("row %q: a Keyed row needs WithHold, which holds its join waiters", ep.Name)
	}
	if len(ep.Changes) > 0 && o.feed == nil {
		c.fail("row %q: a row with Changes needs WithFeed, which seeds its Feed-Position", ep.Name)
	}
}

func (c *newChecker) floor() {
	f, header := c.o.floor, c.t.ClientHeader
	switch {
	case f == nil && header != "":
		c.fail("ClientHeader %q needs WithClientFloor", header)
	case f != nil && header == "":
		c.fail("WithClientFloor is set, but the table has no ClientHeader")
	case f != nil && (f.Below == nil || f.Message == nil):
		c.fail("WithClientFloor needs both Below and Message")
	}
}

// sealer answers WithSealer's sealer, else an ephemeral one.
func (c *newChecker) sealer() *sealed.Sealer {
	if !c.o.sealerSet {
		return sealed.NewEphemeral()
	}
	return c.o.sealer
}

// document refuses a New given no WithSchema: the document the API serves
// and hashes into its wire version.
func (c *newChecker) document() {
	if !c.o.schemaSet {
		c.fail("New needs WithSchema: the table's committed OpenAPI document")
	}
}
