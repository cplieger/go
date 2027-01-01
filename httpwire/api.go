package httpwire

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/core/slogx"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire/internal/field"
	"github.com/cplieger/go/httpwire/jsonshape"
)

// API serves one checked table, each row at its Table.Path: under the
// Prefix, or at the root for a /.well-known/ row. It is safe for concurrent
// use.
type API struct {
	sockets sockets
	table   *Table
	mux     *http.ServeMux
	logger  *slog.Logger
	sealer  *sealed.Sealer
	idem    *keyedRuns
	lists   *listCounts
	// unwatch ends what Adapter.Watch began.
	unwatch func()
	// scripts answer named rows in place of the binder: httpwiretest's own
	// tests set them, through wirelink, to hold Contract to answers no
	// binder writes.
	scripts map[string]http.Handler
	version APIVersion
	// strange are the codes of conditions that were logged for being in no list.
	strange sync.Map
	// link is the Link field line every answer carries, "" when the table
	// mounts no description row.
	link string
	o    options
}

// New checks t against its bindings and options and builds its API; its
// error joins the diagnostics its checks produce, Derive's among them.
func New(t *Table, bs []Binding, opts ...Option) (*API, error) {
	if t == nil {
		return nil, errors.New("httpwire: New of a nil table")
	}
	var o options
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	if o.guard != nil {
		o.guardCodes = readOnce(o.guard.Codes)
	}
	d, errs := derive(t, o.guardCodes)
	c := &newChecker{t: d, o: &o, errs: errs}
	bound := c.bindings(bs)
	c.options()
	c.appVersion(bound)
	c.document()
	c.reference(bound)
	link := c.descriptions(bound)
	s := c.sealer()
	lim := c.idempotency()
	if len(c.errs) > 0 {
		return nil, errors.Join(c.errs...)
	}
	a := &API{
		table: d, logger: o.logger, sealer: s, version: d.Version, link: link, o: o, mux: http.NewServeMux(),
		idem: newKeyedRuns(o.idem, lim), lists: newLists(d),
	}
	for i := range d.Endpoints {
		ep := &d.Endpoints[i]
		a.mux.Handle(pattern(d, ep), &route{Handler: a.rowHandler(ep, bound[ep.Name]), ep: ep, own: ownCodes(ep), version: bound[ep.Name].version})
	}
	a.watch()
	return a, nil
}

// Table answers a copy of the checked table, each row's Errors filled.
func (a *API) Table() *Table { return cloneTable(a.table) }

// route marks a row's handler, so ServeHTTP tells it from the mux's answers.
type route struct {
	http.Handler
	ep  *Endpoint
	own []errcode.Code // the row's handler and owner codes
	// version marks VersionRow.
	version bool
}

// ServeHTTP answers upgrade_required for a client below the floor, or one
// without Client-Version where the floor requires it, before routing but
// for VersionRow, then a row, or method_not_allowed with Allow when the path is a
// row's under another method or a HEAD would reach a SetsCredential row,
// or not_found. Every answer goes through one wireWriter. It sets
// r.Pattern to the row's pattern when a row answers, else to "", as
// http.ServeMux does, so a logger or metric holding r records the route.
func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	takeOver(w.Header())
	takeMark(w.Header())
	front, outer := w, markFor(w, r)
	// The copies below carry their own Pattern; a logger or metric outside
	// the API reads the caller's, also when a row panics.
	caller, pattern := r, ""
	defer func() { caller.Pattern = pattern }()
	r, id := requestIDOf(r)
	r = withMark(r, a.table.Catalog)
	cw := &wireWriter{w: w, hint: &hintCell{}, mark: markOf(r), version: a.version.String(), link: a.link, id: id, in: r, outer: outer}
	_, cw.audits = a.o.guard.(RefusalAuditor)
	defer func() {
		takeMark(front.Header())
		if cw.passed != nil {
			// For a buffering wrapper, which copies the header only now.
			front.Header()[refusalMark] = cw.passed
		}
	}()
	cw.log = func() (context.Context, *slog.Logger) { return r.Context(), a.log() }
	defer cw.free()
	w = cw
	r = r.WithContext(context.WithValue(r.Context(), hintKey{}, cw.hint))
	// A request dispatched from inside another API's producer run must not
	// inherit that run's report, which would let it set the credential.
	r = r.WithContext(context.WithValue(r.Context(), reportKey{}, (*hintReport)(nil)))
	r = withLogger(r, a.logger)
	if a.o.floor != nil && a.belowFloor(w, r) {
		return
	}
	h, p := a.mux.Handler(r)
	if rt, ok := h.(*route); ok && !refusedHead(r, rt) {
		pattern = p
		if rt.ep.Keyed {
			r, cw.id = a.runID(r, rt.ep, id)
		}
		m := markOf(r)
		m.set(stageWire)
		// The row is set now, so a refusal written before its decode, such
		// as the guard's or the hold's, is judged against it: its field
		// codes may be the row's own. The routed request is set as the
		// decode starts, so such a refusal keeps the request it was written
		// for as the source of its envelope's request id.
		m.unkeyed, m.own, m.ep = !rt.ep.Keyed, rt.own, rt.ep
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
		put(w.Header(), fieldValue{"Allow", allow})
		a.table.Catalog.WriteError(w, r, &Error{Code: CodeMethodNotAllowed, Message: "the path does not take this method"})
		return
	}
	a.table.Catalog.WriteError(w, r, &Error{Code: CodeNotFound, Message: "no route matches the path"})
}

// requestIDOf answers r's request id, the context's, else a valid inbound
// X-Request-Id, else a fresh one, and r carrying it in its context.
func requestIDOf(r *http.Request) (out *http.Request, id string) {
	if id = httpserver.RequestIDFromContext(r.Context()); httpserver.ValidRequestID(id) {
		return r, id
	}
	// Before admission the request is read as sent, every spelling of the
	// field counted: its first value.
	if vs := field.Values(r.Header, httpserver.HeaderRequestID); len(vs) == 0 || !httpserver.ValidRequestID(vs[0]) {
		id = httpserver.NewRequestID()
	} else {
		id = spelt(vs[0])
	}
	return r.WithContext(httpserver.WithRequestID(r.Context(), id)), id
}

// idLetters are those of httpserver.ValidRequestID.
const idLetters = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-"

// spelt is a valid id written anew from idLetters. GitHub's code scan takes an inbound text for
// a stranger's until then, whatever has checked it, and reports each log line that has it.
func spelt(id string) string {
	out := make([]byte, 0, len(id))
	for i := range len(id) {
		if at := strings.IndexByte(idLetters, id[i]); at >= 0 {
			out = append(out, idLetters[at])
		}
	}
	return string(out)
}

// runID mints a Keyed request's own id before its claim, since a kept body
// keeps its run's id and an inbound one is the caller's to choose; the
// INFO line joins it to the inbound id an access log names, which it
// carries only as the attribute client_request_id, never in its message.
func (a *API) runID(r *http.Request, ep *Endpoint, inbound string) (out *http.Request, id string) {
	id = httpserver.NewRequestID()
	a.log().InfoContext(r.Context(), "httpwire.idempotency.request_id_minted", "detail", "The API gave this arrival of a Keyed request a request id of its own, and client_request_id is the one it had until then.", "row", ep.Name, "request_id", id, "client_request_id", inbound)
	return r.WithContext(httpserver.WithRequestID(r.Context(), id)), id
}

// refusedHead reports a HEAD the mux routes to a GET row that has none: HEAD
// never sets a credential, and opens no socket.
func refusedHead(r *http.Request, rt *route) bool {
	return r.Method == http.MethodHead && (rt.ep.SetsCredential || rt.ep.Kind == Socket)
}

// allowMethods is sorted, as Allow lists them.
var allowMethods = []string{http.MethodDelete, http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut}

// allowed lists the methods some row answers on r's path; the mux matches
// a GET pattern for HEAD too.
func (a *API) allowed(r *http.Request) string {
	var allow []string
	for _, m := range allowMethods {
		probe := r.WithContext(r.Context())
		probe.Method = m
		h, _ := a.mux.Handler(probe)
		if rt, ok := h.(*route); ok && !refusedHead(probe, rt) {
			allow = append(allow, m)
		}
	}
	return strings.Join(allow, ", ")
}

// CredentialNames names the credentials a browser attaches to t's requests
// by itself: every SchemeAPIKeyCookie scheme's cookie, in table order, and
// EveryWrite when t has a SchemeMutualTLS or SchemeAmbient scheme, whose
// admission no cookie name can single out. It reads only t's Schemes,
// so it answers the same before and after New. An app merges it with its own
// names into httpserver's GateConfig.CredentialNames, so the gate checks
// those writes for cross-origin.
func (t *Table) CredentialNames() httpserver.CredentialNames {
	var n httpserver.CredentialNames
	for _, s := range t.Schemes {
		switch s.Kind {
		case SchemeAPIKeyCookie:
			n.Cookies = append(n.Cookies, s.Param)
		case SchemeMutualTLS, SchemeAmbient:
			n.EveryWrite = true
		default:
		}
	}
	return n
}

// gateChecksWrites reports whether t needs the gate to check its writes for
// cross-origin.
func gateChecksWrites(t *Table) bool {
	n := t.CredentialNames()
	return len(n.Cookies) > 0 || n.EveryWrite
}

// gated answers internal_not_run to a write the gate did not check for
// cross-origin over every credential the table names: one no gate passed,
// or one whose gate's check does not cover the names (httpserver's
// CrossOriginCovers: a gate whose names set EveryWrite covers every table).
// Each case is logged once for ep, the second naming the first credential
// the gate does not cover.
func (a *API) gated(ep *Endpoint, next http.Handler) http.Handler {
	names := a.table.CredentialNames()
	var ungated, uncovered sync.Once
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if httpserver.CrossOriginCovers(r, names) {
			next.ServeHTTP(w, r)
			return
		}
		if _, ok := httpserver.MatchedAuthority(r.Context()); !ok {
			ungated.Do(func() {
				a.log().ErrorContext(r.Context(), "httpwire.gate.missing", "detail", "A write or a WebSocket reached the API with no gate in front, so it was refused with internal_not_run: put an httpserver HTTPSGate or HTTPGate in front of the API.", attrRow, ep.Name, attrCode, CodeInternalNotRun)
			})
		} else {
			uncovered.Do(func() {
				a.log().ErrorContext(r.Context(), "httpwire.gate.credential_uncovered", "detail", "The gate does not check a write or a WebSocket for another origin over every credential the table names, so it was refused with internal_not_run: build GateConfig.CredentialNames from Table.CredentialNames.",
					attrRow, ep.Name, attrCode, CodeInternalNotRun, "credential", uncoveredCredential(r, names))
			})
		}
		a.table.Catalog.WriteError(w, r, &Error{Code: CodeInternalNotRun, Message: notRunMessage})
	})
}

// uncoveredCredential names the first of names that the gate that matched r
// does not cover: a cookie by its name, else every write, which names'
// EveryWrite asks for.
func uncoveredCredential(r *http.Request, names httpserver.CredentialNames) string {
	for _, c := range names.Cookies {
		if !httpserver.CrossOriginCovers(r, httpserver.CredentialNames{Cookies: []string{c}}) {
			return "cookie " + c
		}
	}
	return "every write"
}

// rowHandler is ep's handler under the binder's order: the gate check on a
// write when the gate checks the table's writes, admission, the
// expected account, the key rate, the hold on a row that is held, then the wire
// version on a write, decoding and the handler. So a refused principal is
// never decoded and a key over its rate costs no decode. On a row its
// adapter admits only the wire version is checked (handOver).
func (a *API) rowHandler(ep *Endpoint, b *Binding) http.Handler {
	if a.table.AdmittedBy(ep) != "" {
		h := a.handOver(ep, b)
		if isWrite(ep.Method) {
			h = a.wireCheck(false, h)
		}
		return h
	}
	h := a.decoded(ep, b)
	if isWrite(ep.Method) {
		h = a.wireCheck(ep.Keyed, h)
	}
	if rowHolds(ep) && a.o.hold != nil {
		h = a.hold(ep, h)
	}
	if admitsKey(ep.Access.Class) {
		h = a.keyRate(h)
	}
	h = a.admit(ep, a.expected(ep, h))
	if ep.Kind == Socket || isWrite(ep.Method) && gateChecksWrites(a.table) {
		h = a.gated(ep, h)
	}
	switch ep.Kind {
	case Raw:
		h = a.http11(h)
	case Socket:
		h = a.webSocket(h)
	default:
	}
	return h
}

// http11 refuses an HTTP/1.0 request to a Raw row before its admission:
// HTTP/1.0 has no chunking and reads a closed connection as the answer's
// end. RFC 9110 section 15.5.22 requires the Upgrade field and section 7.8
// its connection option; net/http drops a closing HTTP/1.0 reply's
// Connection field unless it holds "close".
func (a *API) http11(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoAtLeast(1, 1) {
			next.ServeHTTP(w, r)
			return
		}
		put(w.Header(), fieldValue{headerUpgrade, "HTTP/1.1"}, fieldValue{headerConnection, "Upgrade, close"})
		a.table.Catalog.WriteError(w, r, &Error{Code: CodeHTTP11Required, Message: "this answer needs HTTP/1.1 or HTTP/2"})
	})
}

// decoded decodes ep's parts and runs its binding, reading the versions of its
// lists before the handler, so none is above what the answer shows. A
// handler reads its row's body kind only: a JSON body handed back unread to
// a Raw or Stream handler, a bytes body held to the row's cap, and no body
// otherwise.
func (a *API) decoded(ep *Endpoint, b *Binding) http.Handler {
	upload := len(ep.RequestTypes) > 0
	limit := cmp.Or(ep.MaxBody, a.table.MaxBody)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		aw := rowWriter(w) // every row runs under ServeHTTP's writer
		aw.route(a, r, ep)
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
			a.refuseRequest(w, r, ep, e)
			return
		}
		if len(ep.Changes) > 0 {
			aw.versions = a.versionLine(ep, PrincipalOf(r.Context()))
		}
		handBody(aw, w, r, d, body, upload, limit)
		a.run(aw, r, b, d)
	})
}

// refuseRequest answers e, a refusal of r's bytes, or wire_mismatch to a
// Keyed write for a version not served, which explains e and is the one
// refusal a client built for that version reads.
func (a *API) refuseRequest(w http.ResponseWriter, r *http.Request, ep *Endpoint, e *Error) {
	if built, _, _ := builtFor(r.Header); ep.Keyed && !a.version.Serves(built) {
		a.misfit(w, r, built)
		return
	}
	a.table.Catalog.WriteError(w, r, e)
}

// uploadPresent refuses an upload over limit by its declared length, and
// one with no body, announced (Content-Length: 0) or found empty on its
// first read, since a bytes row's body is required.
func uploadPresent(r *http.Request, limit int) *Error {
	empty := &Error{Code: CodeBadBody, Message: msgEmptyBody}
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

// handBody sets the body the handler reads: the JSON bytes the wire stage
// read, an upload held to limit, or none.
func handBody(aw *wireWriter, w http.ResponseWriter, r *http.Request, d *decoded, body []byte, upload bool, limit int) {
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

func (a *API) run(aw *wireWriter, r *http.Request, b *Binding, d *decoded) {
	switch b.kind {
	case bindJSON:
		a.runJSON(aw, r, b, d)
	case bindSocket:
		a.runSocket(aw, r, b, d)
	default:
		a.runOwn(aw, r, b, d)
	}
}

// recoverRow, deferred, answers a row's panic as its upload cap does
// (answerOverCap), else through failRow, passing http.ErrAbortHandler
// untouched (net/http's silent abort).
func (a *API) recoverRow(aw *wireWriter) {
	switch v := recover(); v {
	case nil:
	case http.ErrAbortHandler:
		panic(v)
	default:
		pa := slogx.PanicAttrs(v)
		if answerOverCap(aw) {
			a.log().ErrorContext(aw.r.Context(), "httpwire.handler.panicked_over_cap", logArgs(pa, "detail", "The handler read past the upload limit of the row and then panicked, so the answer became upload_over_cap: return the error of the read.", attrRow, aw.ep.Name, attrCode, CodeUploadOverCap)...)
			return
		}
		a.failRow(aw, "httpwire.handler.panicked", logArgs(pa, "detail", "The code that serves this row panicked: the stack names the place.")...)
	}
}

// failRow answers a row whose handler failed: internal_error while nothing
// of the answer went out, else an abort, so a client never reads a cut
// answer as whole. An answer already replaced stands.
func (a *API) failRow(aw *wireWriter, name string, args ...any) {
	ctx := aw.r.Context()
	switch {
	case aw.replaced != "":
		a.log().ErrorContext(ctx, name, append([]any{attrRow, aw.ep.Name}, args...)...)
	case aw.sent:
		a.log().ErrorContext(ctx, name, append([]any{attrRow, aw.ep.Name, "aborted", true}, args...)...)
		panic(http.ErrAbortHandler)
	default:
		a.log().ErrorContext(ctx, name, append([]any{attrRow, aw.ep.Name, attrCode, CodeInternalError}, args...)...)
		aw.replace(&Error{Code: CodeInternalError})
	}
}

func (a *API) runOwn(aw *wireWriter, r *http.Request, b *Binding, d *decoded) {
	aw.produce(r)
	if aw.ep.SetsCredential {
		aw.report = &hintReport{open: true}
		r = r.WithContext(context.WithValue(r.Context(), reportKey{}, aw.report))
	}
	markRan(r)
	// net/http removes only the served request's temporary files, so a form
	// the producer parsed goes here. strip left it none; an admitted row can
	// carry one a middleware parsed, which stays the middleware's.
	given := r.MultipartForm
	defer func() {
		if r.MultipartForm != nil && r.MultipartForm != given {
			_ = r.MultipartForm.RemoveAll()
		}
	}()
	err := func() error {
		// The report closes first, so a call the producer left running cannot
		// change the hint the answer is sent with.
		defer func() { aw.report.close(); aw.returnedFrom() }()
		aw.running = true
		return b.produce(aw, r, d)
	}()
	switch {
	case answerOverCap(aw):
		return
	case aw.replaced == "" && aw.readOverCap():
		a.failRow(aw, "httpwire.producer.upload_over_cap", "detail", "The producer read past the upload limit of the row after its answer had begun, so the answer was cut off: read the upload before you write.")
		return
	case err != nil && !aw.untouched():
		a.failRow(aw, "httpwire.producer.failed", "detail", "The producer returned an error, so its answer does not count as whole.", "error_type", errType(err))
		return
	case err != nil:
		aw.restore()
		a.writeError(aw, r, aw.ep, err)
	}
	aw.returned()
	if !aw.complete() {
		a.failRow(aw, "httpwire.producer.answer_incomplete", "detail", "The producer wrote less than its Content-Length says, or tried to write more than that or more than httpwire holds back, so the answer does not count as whole.")
	}
}

// answerOverCap answers upload_over_cap for a row whose handler read past
// its upload cap, whatever it did next, while nothing of its answer went
// out. It reports whether the cap answers: true also once a status or
// write already replaced the answer with it (replace clears the body),
// false for an answer another cause replaced or one that started, which
// its caller hands to failRow.
func answerOverCap(aw *wireWriter) bool {
	switch {
	case aw.replaced == CodeUploadOverCap:
		return true
	case aw.replaced != "" || !aw.capped():
		return false
	}
	aw.replace(overCap(aw.body.limit))
	return true
}

// runJSON runs a JSON row's handler and writes its answer, once per
// Idempotency-Key on a Keyed row. An upload read past its cap answers
// before either return value is judged (answerOverCap); a Keyed row takes
// no upload.
func (a *API) runJSON(aw *wireWriter, r *http.Request, b *Binding, d *decoded) {
	ep := aw.ep
	run := func(w http.ResponseWriter, r *http.Request) {
		var opened bool
		rep, err := func() (reply, error) {
			defer func() { opened = d.list.close() }()
			return b.run(r.Context(), d)
		}()
		if answerOverCap(aw) {
			return
		}
		switch {
		case err != nil:
			a.writeError(w, r, ep, err)
		case d.list != nil && d.list.sent != "" && !opened:
			a.log().ErrorContext(r.Context(), "httpwire.cursor.unopened", "detail", "The handler of a List row answered without opening the cursor of the request, so the answer became internal_error: call OpenCursor and return its error.", "row", ep.Name)
			a.table.Catalog.WriteError(w, r, &Error{Code: CodeInternalError})
		default:
			a.writeAnswer(w, r, ep, d, rep)
		}
	}
	if ep.Held {
		aw.lift()
		ctx, done := a.sockets.open(r.Context())
		defer done()
		r = r.WithContext(ctx)
	}
	if ep.Keyed {
		d.result = b.result
		a.keyed(aw, r, ep, d, run)
		return
	}
	if s := scopeOf(r.Context()); s != nil && ResendOf(ep) == ResendTag {
		s.sent = d
		s.built, _, _ = builtFor(r.Header)
	}
	markRan(r)
	run(aw, r)
}

// wire reads what a request's fingerprint covers, refusing it only by its
// bytes: the path values, the query and declared headers as sent, the media
// type, the body to one strict JSON value, If-Match and the Idempotency-Key. It
// answers the body bytes it read.
func (a *API) wire(r *http.Request, ep *Endpoint) (*decoded, []byte, *Error) {
	d, e := sentParts(r, ep)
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
func sentParts(r *http.Request, ep *Endpoint) (*decoded, *Error) {
	d := &decoded{}
	wildcards, _ := pathWildcards(ep.Path)
	for _, w := range wildcards {
		v := r.PathValue(w)
		// ServeMux cleans a literal dot segment but matches an escaped one
		// (%2E%2E) as the value; RFC 3986 section 5.2.4 removes it, so it
		// names no resource.
		if v == "" || v == "." || v == ".." {
			return nil, &Error{Code: CodeNotFound, Message: "no resource matches the path"}
		}
		d.sent.path = append(d.sent.path, v)
	}
	if ep.Query != nil {
		d.sent.query, d.sent.rawQuery = sentQuery(r, ep.Query)
	}
	if ep.Headers != nil {
		d.sent.headers = sentHeaders(r, ep)
	}
	return d, nil
}

// wireBody checks the body's media type and reads a JSON body, held to one
// strict JSON value, into d.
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
	if len(b) == 0 {
		return nil, &Error{Code: CodeBadBody, Message: msgEmptyBody}
	}
	if f := wireJSON(b, ep.Request, jsonshape.SideRead); f != nil {
		return nil, &Error{Code: CodeBadBody, Message: "the body does not match this request", Fields: writable([]errcode.Field{*f})}
	}
	d.jsonBody = b
	return b, nil
}

// typed runs after a Keyed row's lookup, so a matching kept record replays
// whatever this release's decode would refuse.
func (a *API) typed(r *http.Request, ep *Endpoint, d *decoded) *Error {
	if ep.Params != nil {
		v, ok := decodePath(r, ep)
		if !ok {
			return &Error{Code: CodeInvalidPath, Message: "no resource matches the path"}
		}
		d.params = v
	}
	if ep.Query != nil {
		v, fields := decodeQuery(r, ep)
		if len(fields) > 0 {
			return &Error{Code: CodeBadQuery, Message: queryMessage(ep, fields), Fields: writable(fields)}
		}
		d.query = v
	}
	if ep.Headers != nil {
		v, ok := decodeHeaders(r, ep)
		if !ok {
			return &Error{Code: CodeBadHeader, Message: "the request headers do not match this request"}
		}
		d.headers = v
	}
	if ep.Request != nil {
		if e := a.typedBody(r, ep, d); e != nil {
			return e
		}
	}
	if ep.List {
		return a.openPage(r, ep, d)
	}
	return nil
}

// typedBody reads d's body into ep's Request. A check answers what is wrong
// with a form that nobody has finished, so there a field with a fault stays
// empty and the scope holds what is wrong with it.
func (a *API) typedBody(r *http.Request, ep *Endpoint, d *decoded) *Error {
	v, e := a.decodeBody(r.Context(), d.jsonBody, ep)
	if s := scopeOf(r.Context()); e != nil && ep.Checks != "" && s != nil {
		if rest, faults, ok := withoutFaults(ep.Request, d.jsonBody); ok {
			v, s.faults, e = rest, faults, nil
		}
	}
	if e != nil {
		return e
	}
	d.body = v
	return nil
}

// belowFloor refuses, and reports true for, a request whose Client-Version
// names a version below the floor, or that lacks the header where the
// floor requires it of the row it reaches.
func (a *API) belowFloor(w http.ResponseWriter, r *http.Request) bool {
	f := a.o.floor
	values := field.Values(r.Header, HeaderClientVersion)
	missing := len(values) == 0 && f.Required != nil && f.Required(r) && !a.followed(r)
	if !missing && !slices.ContainsFunc(values, f.Below) || a.asksVersion(r) {
		return false
	}
	a.table.Catalog.WriteError(w, r, &Error{Code: CodeUpgradeRequired, Message: f.Message})
	return true
}

// asksVersion reports whether r reaches VersionRow, where a client too old
// for this server learns what it has.
func (a *API) asksVersion(r *http.Request) bool {
	h, _ := a.mux.Handler(r)
	rt, ok := h.(*route)
	return ok && rt.version
}

// followed reports whether r reaches a row a browser calls by itself, a
// Redirect it follows a link to, a Socket or a /.well-known/ one: such a request
// carries no header of a page, whatever version of the page is open.
func (a *API) followed(r *http.Request) bool {
	h, _ := a.mux.Handler(r)
	rt, ok := h.(*route)
	return ok && (rt.ep.Kind == Redirect || rt.ep.Kind == Socket || isWellKnown(rt.ep.Path))
}

// hold runs next under the app's hold, writing the hold's refusal, or a
// failure in its place when the row may not answer it from the hold, which
// says that nothing ran only where the catalog holds the code with NoEffect.
// The refusal resolves before its code is judged, so an issued one is judged
// by its issued code.
func (a *API) hold(ep *Endpoint, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		release, e := a.o.hold(bodiless(r))
		if e != nil {
			e, _, _ = markFor(w, r).resolve(e)
			refused := e.Code
			if !a.holdMayAnswer(ep, refused) {
				a.log().ErrorContext(r.Context(), "httpwire.hold.code_undeclared", append([]any{attrDetail, "The hold refused with a code that a hold may not answer on this row, so the request was refused with internal_not_run, or with internal_error where the code does not say that nothing was done: refuse with a code that the row lists, which is held_limit or one of your own that is PreLookup, NoEffect and no 401.", attrRow, ep.Name}, a.table.Catalog.codeAttr(refused)...)...)
				e = &Error{Code: CodeInternalError}
				if !a.noEffect(refused) {
					// A hold's own internal_error, or no code, says nothing
					// of what it did, where failBefore reads that nothing ran.
					refused = CodeOutcomeUnknown
				}
			}
			a.table.Catalog.writeError(w, r, e, refused)
			return
		}
		rowWriter(w).onEnd(release)
		next.ServeHTTP(w, r)
	})
}

// holdMayAnswer reports whether a hold may refuse with code: a code of the
// row's union that is PreLookup and NoEffect, since a hold answers before
// the slot and the row's handler; each of httpwire's fixed codes but
// held_limit keeps the one meaning clients act on; a 401 needs a challenge
// a hold cannot give (RFC 9110 section 15.5.2).
func (a *API) holdMayAnswer(ep *Endpoint, code errcode.Code) bool {
	spec, _ := a.table.Catalog.Lookup(code)
	return slices.Contains(ep.Errors, code) && a.table.Catalog.PreLookup(code) && spec.NoEffect &&
		(code == CodeHeldLimit || !slices.Contains(preLookupCodes, code)) && spec.Status != http.StatusUnauthorized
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

// accountExpected reports whether the request's Account-Expect passes for
// its admitted principal by docs/concepts/accounts.md, answering
// account_mismatch when it does not, so a screen built for one account
// never acts as another.
func (a *API) accountExpected(w http.ResponseWriter, r *http.Request, ep *Endpoint) bool {
	if ep.Access.Class == Public {
		return true
	}
	p := PrincipalOf(r.Context())
	session := p.kind == ShapeSession
	var ok bool
	switch {
	case ep.Kind == Socket:
		ok = socketAccount(r, p.hint, session) && expectsAccount(r.Header, p.hint, false)
	case checksSocket(ep):
		ok = expectsAccount(r.Header, p.hint, session)
	default:
		ok = expectsAccount(r.Header, p.hint, isWrite(ep.Method) && (session || ep.SetsCredential))
	}
	if !ok {
		a.table.Catalog.WriteError(w, r, accountMismatch())
	}
	return ok
}

// keyRate spends one token of the admitted key's bucket; a session or an
// anonymous request is never counted.
func (a *API) keyRate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p := PrincipalOf(r.Context()); p.kind == ShapeKey {
			if wait, ok := a.o.keyRate.Take(p.credential); !ok {
				a.table.Catalog.WriteError(w, r, &Error{Code: CodeRateLimited, Message: "this API key is over its request rate", RetryAfter: max(wait, time.Millisecond)})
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

// The names of log attributes that stand in lists.
const (
	attrRow    = "row"
	attrCode   = "code"
	attrDetail = "detail"
)

// errType names an error or a panic's value in a log line by its Go type:
// a driver's or encoder's error text can carry a connection string or the
// value it refused (access app-security-standard rule 10.2).
func errType(v any) string {
	return fmt.Sprintf("%T", v)
}

func logArgs(attrs []slog.Attr, kv ...any) []any {
	for _, a := range attrs {
		kv = append(kv, a)
	}
	return kv
}

type newChecker struct {
	t    *Table
	o    *options
	errs []error
}

func (c *newChecker) fail(format string, args ...any) {
	c.errs = append(c.errs, fmt.Errorf("httpwire: "+format, args...))
}

// bindings pairs each table row with its binding, the app's from bs and a
// mounted adapter row's from its adapter, refusing every miss.
func (c *newChecker) bindings(app []Binding) map[string]*Binding {
	rows := map[string]*Endpoint{}
	for i := range c.t.Endpoints {
		rows[c.t.Endpoints[i].Name] = &c.t.Endpoints[i]
	}
	bs := c.adapterBindings(app, rows)
	bound := map[string]*Binding{}
	for i := range bs {
		b := &bs[i]
		switch {
		case rows[b.name] == nil:
			c.fail("binding %q names no row", b.name)
		case c.t.isListRow(rows[b.name]):
			c.fail("binding %q: httpwire binds the rows of the live lists itself", b.name)
		case checksSocket(rows[b.name]):
			c.fail("binding %q: the check of a Socket row runs the first function of BindSocket, and takes no binding", b.name)
		case bound[b.name] != nil:
			c.fail("row %q is bound twice", b.name)
		case b.nilHandler:
			c.fail("binding %q has a nil handler", b.name)
		default:
			own := *b // the caller's slice may change after New returns
			if own.document {
				own.produce = serve(documentHandler(c.o.schema))
			}
			if own.reference {
				own.produce = serve(referenceHandler(c.o.reference))
			}
			if own.version {
				own = versionBinding(VersionAnswer{API: c.t.Version.String(), App: c.o.appVersion})
			}
			bound[b.name] = &own
		}
	}
	c.socketChecks(bound)
	c.listBindings(bound)
	c.checkBound(bs, bound)
	return bound
}

// checkBound refuses a row of the app's with no binding, and each bound
// row's binding problems; Derive refuses an adapter row with no binding.
func (c *newChecker) checkBound(bs []Binding, bound map[string]*Binding) {
	for i := range c.t.Endpoints {
		ep := &c.t.Endpoints[i]
		b := bound[ep.Name]
		switch {
		case b != nil:
			for _, p := range bindingProblems(ep, b) {
				c.fail("%s", p)
			}
		case ep.Adapter == "" && !checksSocket(ep) && !c.t.isListRow(ep) && !slices.ContainsFunc(bs, func(b Binding) bool { return b.name == ep.Name }):
			c.fail("row %q has no binding", ep.Name)
		}
	}
}

// adapterBindings answers app's bindings, refusing one that names a
// mounted adapter row, followed by each mounted row's first adapter
// binding.
func (c *newChecker) adapterBindings(app []Binding, rows map[string]*Endpoint) []Binding {
	var bs []Binding
	for _, b := range app {
		if ep := rows[b.name]; ep != nil && ep.Adapter != "" {
			c.fail("binding %q names row %q, which adapter %q binds", b.name, ep.Name, ep.Adapter)
			continue
		}
		bs = append(bs, b)
	}
	for _, u := range c.t.Adapters {
		if u.Adapter == nil {
			continue
		}
		taken := map[string]bool{}
		for _, b := range u.Adapter.Bindings {
			if ep := rows[b.name]; ep != nil && ep.Adapter == u.Adapter.Name && !taken[b.name] {
				taken[b.name] = true
				bs = append(bs, b)
			}
		}
	}
	return bs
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
	c.lists()
	for i := range c.t.Endpoints {
		c.rowOptions(&c.t.Endpoints[i])
	}
}

// idempotency checks WithIdempotency's bounds and, on a table with a Keyed
// row, its store, answering the filled limits.
func (c *newChecker) idempotency() idemLimits {
	l, problems := c.o.idem.limits()
	keyed := slices.ContainsFunc(c.t.Endpoints, func(ep Endpoint) bool { return ep.Keyed })
	if keyed && noStore(c.o.idem.Store) {
		problems = append(problems, "a table with a Keyed row needs IdempotencyOptions.Store")
	}
	for _, p := range problems {
		c.fail("WithIdempotency: %s", p)
	}
	return l
}

// appVersion checks WithAppVersion's text and that the row giving it out is
// mounted.
func (c *newChecker) appVersion(bound map[string]*Binding) {
	v := c.o.appVersion
	if v == "" {
		return
	}
	if len(v) > maxAppVersion || strings.ContainsFunc(v, func(r rune) bool { return r < '!' || r > '~' }) {
		c.fail("WithAppVersion's text must be 1 to %d visible ASCII characters", maxAppVersion)
	}
	if b := bound[VersionRow]; b == nil || !b.version {
		c.fail("WithAppVersion is set, but the table mounts no %s as DescriptionAdapter binds it", VersionRow)
	}
}

// principal names the first row that needs WithCursorOwner missing;
// Derive refuses the same row with no guard.
func (c *newChecker) principal() {
	ep := c.firstRow(func(ep *Endpoint) bool { return ep.Access.Class != Public && c.t.AdmittedBy(ep) == "" })
	if ep != nil && c.o.cursorOwner == nil {
		c.fail("row %q: a row whose class is not Public needs WithCursorOwner", ep.Name)
	}
}

// guardOwnCodes are httpwire's codes a guard answers: person_required to a
// key on a PersonOnly row, and accounts_unavailable through Unknown.
var guardOwnCodes = []errcode.Code{CodePersonRequired, CodeAccountsUnavailable}

// binderOnly reports whether only the binder answers code, never a guard:
// internal_error, and each of httpwire's own codes but guardOwnCodes.
func binderOnly(code errcode.Code) bool {
	_, own := libraryCodes[code]
	return code == CodeInternalError || own && !slices.Contains(guardOwnCodes, code)
}

// guardCodes names each code the guard declares for a row (rowGuardCodes)
// that only the binder answers, or that the catalog does not flag
// PreLookup: the guard answers before any slot is read.
func (c *newChecker) guardCodes() {
	if c.o.guard == nil || c.t.Catalog == nil {
		return
	}
	named := map[errcode.Code]bool{}
	for i := range c.t.Endpoints {
		if c.t.AdmittedBy(&c.t.Endpoints[i]) != "" {
			continue
		}
		for _, code := range rowGuardCodes(&c.t.Endpoints[i], c.o.guardCodes) {
			switch {
			case named[code]:
			case binderOnly(code):
				named[code] = true
				c.fail("WithGuard: the guard declares %q, which is httpwire's own code that only the binder answers", code)
			case !c.t.Catalog.PreLookup(code):
				named[code] = true
				c.fail("WithGuard: the guard declares %q, which the catalog does not flag PreLookup (Spec.PreLookup)", code)
			}
		}
	}
}

func (c *newChecker) keyRate() {
	switch o := c.o; {
	case o.keyRateSet && nilLimiter(o.keyRate):
		c.fail("WithKeyRate needs a limiter")
	case !o.keyRateSet:
		if ep := c.firstRow(func(ep *Endpoint) bool { return admitsKey(ep.Access.Class) && c.t.AdmittedBy(ep) == "" }); ep != nil {
			c.fail("row %q: a row whose class admits a key needs WithKeyRate", ep.Name)
		}
	}
}

// nilLimiter is whether l is nil or a typed nil, whose Take would panic on
// the first key request.
func nilLimiter(l KeyLimiter) bool {
	if l == nil {
		return true
	}
	switch v := reflect.ValueOf(l); v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Func, reflect.Chan, reflect.Slice, reflect.Interface:
		return v.IsNil()
	default:
		return false
	}
}

func (c *newChecker) rowOptions(ep *Endpoint) {
	o := c.o
	c.places(ep)
	if ep.SetsCredential && ep.Access.Class == Public && o.guard == nil && c.t.AdmittedBy(ep) == "" {
		c.fail("row %q: a Public SetsCredential row needs WithGuard", ep.Name)
	}
	if _, ok := o.guard.(PersonGuard); !ok && o.guard != nil && len(ep.PersonActions) > 0 {
		c.fail("row %q: a row listing PersonActions needs a Guard implementing PersonGuard", ep.Name)
	}
	if ResendOf(ep) == ResendTag && !o.sealerSet {
		c.fail("row %q: a client sends this write again by itself after a lost answer, and the repeat is known by WithSealer's key, also after a restart: pass it the Sealer of a sealed.KeyFile", ep.Name)
	}
}

// places refuses a row that is held where nobody counts how many are.
func (c *newChecker) places(ep *Endpoint) {
	if rowHolds(ep) && !checksSocket(ep) && c.o.hold == nil && !counts(c.o.guard, ep) {
		or := ", or a guard that counts what it holds (HoldGuard)"
		if ep.Access.Class == Public {
			or = ", since no guard knows its caller"
		}
		c.fail("row %q: a %s row needs WithHold%s", ep.Name, heldKind(ep), or)
	}
}

func (c *newChecker) floor() {
	f, on := c.o.floor, c.t.ClientVersion
	switch {
	case f == nil && on:
		c.fail("the table's ClientVersion needs WithClientFloor")
	case f != nil && !on:
		c.fail("WithClientFloor is set, but the table's ClientVersion is false")
	case f != nil && (f.Below == nil || f.Message == ""):
		c.fail("WithClientFloor needs both Below and Message")
	case f != nil:
		if err := checkLine("Message", f.Message); err != nil {
			c.fail("WithClientFloor: %v", err)
		}
	}
}

// sealerLabel names httpwire's key under WithSealer's sealer. Changing it
// stops every cursor and handle already sealed from opening.
const sealerLabel sealed.Label = "httpwire/v1"

// sealer answers httpwire's own sealer: sealerLabel's Derive of WithSealer's
// sealer, else of an ephemeral one. It follows that sealer's key, a key
// created after New and its close included.
func (c *newChecker) sealer() *sealed.Sealer {
	if !c.o.sealerSet {
		return sealed.NewEphemeral().Derive(sealerLabel)
	}
	return c.o.sealer.Derive(sealerLabel)
}

// document refuses a New given no WithSchema: the document the API serves
// under its table's Version.
func (c *newChecker) document() {
	if !c.o.schemaSet {
		c.fail("New needs WithSchema: the table's committed OpenAPI document")
	}
}
