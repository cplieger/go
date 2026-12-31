package httpwire

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/slogx"
	"github.com/cplieger/go/httpwire/internal/field"
	"github.com/cplieger/go/httpwire/internal/wirelink"
)

// markStage is where a request stands against its row's handler, which
// runs only from stageRan on.
type markStage uint8

const (
	stageNone markStage = iota // no row is routed: the router answers
	stageWire
	stageSlot
	stageRan
)

// handlerMark is a request's stage, one cell per request that ServeHTTP
// installs before any check, so every request derived for its row shares it
// (withoutMark shadows it for a listener's refusal). It holds no writer: a
// refusal reaches the writer that answers only on the header it is written
// with (markedRefusal).
type handlerMark struct {
	// catalog is the serving API's, which judges every refusal of the request.
	catalog *Catalog
	// row and ep are the routed request and its row (route).
	row *http.Request
	ep  *Endpoint
	// admitted is the scope the request runs under once admitted, for the
	// guard's RefusalAuditor and the 401 rule (unchallenged).
	admitted *scope
	// refusals are the refusals WriteError wrote for the request, each
	// named on its answer's header by its position plus one.
	refusals []markedRefusal
	issued   []issuedRefusal
	own      []errcode.Code
	mu       sync.Mutex
	stage    markStage
	unkeyed  bool
}

type markKey struct{}

// withMark gives r's request, which c's API serves, a fresh mark and clears the row scope and the
// Keyed run r inherits, such as an outer API's whose handler dispatched
// it: RequirePerson, Idempotency and KeepAnswer each read their own
// request's.
func withMark(r *http.Request, c *Catalog) *http.Request {
	ctx := context.WithValue(r.Context(), markKey{}, &handlerMark{catalog: c})
	ctx = context.WithValue(ctx, scopeKey{}, (*scope)(nil))
	return r.WithContext(context.WithValue(ctx, idemCallKey{}, (*keyedRun)(nil)))
}

// withoutMark shadows the mark of an outer API's row that r runs under, so a
// refusal written for r is judged only by the mark of the writer it goes
// through (markFor), never by a row whose writer does not send it.
func withoutMark(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), markKey{}, (*handlerMark)(nil)))
}

func markOf(r *http.Request) *handlerMark {
	if r == nil {
		return nil
	}
	return markIn(r.Context())
}

func markIn(ctx context.Context) *handlerMark {
	m, _ := ctx.Value(markKey{}).(*handlerMark)
	return m
}

func (m *handlerMark) routed(r *http.Request, ep *Endpoint) {
	m.mu.Lock()
	m.row, m.ep = r, ep
	m.mu.Unlock()
}

// route is the routed request and its row: nil for both before routing,
// and a nil request before the row's decode.
func (m *handlerMark) route() (*http.Request, *Endpoint) {
	if m == nil {
		return nil, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.row, m.ep
}

func (m *handlerMark) set(s markStage) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.stage = s
	m.mu.Unlock()
}

// markSlot moves r's mark to stageSlot, before an unkeyed row's decode and
// a Keyed row's claim: from then on failBefore holds no refusal to PreLookup.
func markSlot(r *http.Request) { markOf(r).set(stageSlot) }

// markRan is called immediately before a row's handler, and nowhere a
// lookup may still run.
func markRan(r *http.Request) {
	markOf(r).set(stageRan)
	if n, ok := r.Context().Value(wirelink.Ran{}).(*atomic.Int32); ok {
		n.Add(1)
	}
}

// strip answers a copy of r whose header and trailers hold each field under
// its canonical key alone, with every Cookie line, Authorization,
// Proxy-Authorization and each table header scheme's header cleared, and no
// form or replayable body a middleware left, so the handler reads identity
// from PrincipalOf; the rest, Body and TLS state included, stays. Every
// cookie goes: apps on one host share cookies across ports (RFC 6265 section
// 8.5). The table's GuardHeaders go too. Any guard admits r before this, on the header map as it reached the
// API, so the merge never shows it a credential under a key it could not read.
func (a *API) strip(r *http.Request) *http.Request {
	r = r.Clone(r.Context())
	field.Canonicalize(r.Header)
	field.Canonicalize(r.Trailer)
	credentials := []string{"Cookie", headerAuthorization, "Proxy-Authorization"}
	for _, s := range a.table.Schemes {
		if s.Kind == SchemeAPIKeyHeader {
			credentials = append(credentials, s.Param)
		}
	}
	for i := range a.table.GuardHeaders {
		credentials = append(credentials, a.table.GuardHeaders[i].Name)
	}
	for _, name := range credentials {
		r.Header.Del(name)
		r.Trailer.Del(name)
	}
	r.Form, r.PostForm, r.MultipartForm, r.GetBody = nil, nil, nil, nil
	return r
}

// typedStageCodes are the binder's refusals that are not PreLookup: a row
// may declare bad_query and bad_header for a check of its own.
var typedStageCodes = []errcode.Code{CodeInvalidBody, CodeInvalidPath, CodeBadQuery, CodeBadHeader}

// mayHaveRun reports whether code, answering a refusal once an unkeyed
// row's handler ran, is one the row answers only before it: internal_not_run
// or a PreLookup code but a refusal the binder issued under it (issued,
// resolve), or a typed-stage code, the row's own codes aside.
func (m *handlerMark) mayHaveRun(c *Catalog, code errcode.Code, issued bool) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case !m.unkeyed || m.stage != stageRan:
		return false
	case code == CodeInternalNotRun || c.PreLookup(code):
		return !issued && !slices.Contains(m.own, code)
	}
	return slices.Contains(typedStageCodes, code) && !slices.Contains(m.own, code)
}

type issuedRefusal struct {
	handed, answer *Error
	decided        bool
}

// issue records e, a refusal the binder issued for the request, with the
// answer the row writes for it copied now; decided says the guard's
// PersonGuard decided it (owed).
func (m *handlerMark) issue(e *Error, decided bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.issued = append(m.issued, issuedRefusal{handed: e, answer: errorCopy(e), decided: decided})
	m.mu.Unlock()
}

// resolve answers the refusal to write for e: when e is an *Error issue
// recorded, or the answer copied from it, that answer and whether the guard
// decided it, else e. It matches by pointer and reads no field of e, which
// its holder may have edited; only the pointer identifies an issued
// refusal, so an Is method cannot claim one.
func (m *handlerMark) resolve(e *Error) (answer *Error, issued, decided bool) {
	if m == nil || e == nil {
		return e, false, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, ir := range m.issued {
		if ir.handed == e || ir.answer == e {
			return ir.answer, true, ir.decided
		}
	}
	return e, false, false
}

// The log line of a 401 that unchallenged refuses.
const (
	nameUnchallenged = "httpwire.refusal.unauthorized_late"
	textUnchallenged = "A 401 was answered after the caller had been admitted, so it was not sent: only Admit of a guard answers a 401."
)

// unchallenged reports whether status is a 401 written after admission:
// only the guard's Admit answers a 401, with its challenge (RFC 9110
// section 15.5.2), and it answers before admission.
func (m *handlerMark) unchallenged(status int) bool {
	if m == nil || status != http.StatusUnauthorized {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.admitted != nil
}

func (m *handlerMark) admit(s *scope) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.admitted = s
	m.mu.Unlock()
}

// owedRefusal is a refusal the guard's RefusalAuditor is handed when the
// answer that carries it is sent, and never when that answer is replaced
// or a wrapper discards it.
type owedRefusal struct {
	auditor RefusalAuditor
	api     *API
	r       *http.Request // auditRequest's projection
	e       *Error        // the auditor's own copy
	row     string
}

// owed is the refusal the auditor is owed for e, about to answer r with
// status and code: a 403 after admission whose code is e's own, unless the
// guard's PersonGuard decided it. Else it is nil.
func (m *handlerMark) owed(r *http.Request, status int, code errcode.Code, e *Error, decided bool) *owedRefusal {
	if m == nil || e == nil || decided || code != e.Code || status != http.StatusForbidden {
		return nil
	}
	m.mu.Lock()
	s := m.admitted
	m.mu.Unlock()
	if s == nil {
		return nil
	}
	ra, ok := s.api.o.guard.(RefusalAuditor)
	if !ok {
		return nil
	}
	return &owedRefusal{auditor: ra, api: s.api, r: auditRequest(s, r), e: errorCopy(e), row: s.ep.Name}
}

// auditRequest is the request the auditor reads, built from three of r's
// parts only: its method, the client's socket address and the handler's
// context under the admitted scope. The row's name stands for the target,
// so no URL, host, header, TLS state, body, trailer or form rides along,
// and a credential r carries in any of them never reaches the auditor.
// Its context reaches neither the run's KeepAnswer nor the row's mark,
// since the auditor is no handler.
func auditRequest(s *scope, r *http.Request) *http.Request {
	ctx := context.WithValue(r.Context(), scopeKey{}, s)
	ctx = context.WithValue(ctx, idemCallKey{}, (*keyedRun)(nil))
	ctx = context.WithValue(ctx, markKey{}, (*handlerMark)(nil))
	c := &http.Request{Method: r.Method, URL: &url.URL{}, Header: http.Header{}, Body: http.NoBody, RemoteAddr: r.RemoteAddr}
	return c.WithContext(ctx)
}

// errorCopy is a copy of e its holder may edit: its Fields, their Range
// bounds and its Upstream are its own. Detail is shared with e.
func errorCopy(e *Error) *Error {
	c := *e
	c.Fields = slices.Clone(e.Fields)
	for i := range c.Fields {
		if rg := c.Fields[i].Range; rg != nil {
			cp := *rg
			cp.Min, cp.Max = clonePtr(rg.Min), clonePtr(rg.Max)
			c.Fields[i].Range = &cp
		}
	}
	if e.Upstream != nil {
		u := *e.Upstream
		c.Upstream = &u
	}
	return &c
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// refusalMark is the header field that names, on the header a refusal is
// written with, the markedRefusal it is (mark). An explicit final status,
// body write or row flush that carries that header judges it (unmark,
// late); an informational status and the Keyed buffer's flush leave it.
// These take it off under every spelling (takeMark): the API's entry and
// exit, a panic's too, a row's start, send, the handler's return (no output
// carried the refusal: a wrapper discarded it) and WriteError outside an
// API.
const refusalMark = "Httpwire-Refusal"

// markedRefusal is one refusal WriteError wrote: its status and code, the
// auditor's record (nil when none is owed; send hands it) and its token. A
// poisoned one, made where a mark meets another (mark, named), stands for
// an answer that holds two refusals and carries no record.
type markedRefusal struct {
	owed   *owedRefusal
	code   errcode.Code
	status int
	token  int
	poison bool
	// passed says that an inner API's writer sent it (send): it counts only
	// beside its own status, since the row may answer something else over
	// the header it copied.
	passed bool
}

// late reports whether f, a refusal whose mark arrived with final status
// code at a writer that holds status (0 before its first) for the refusal
// answered names (0 for none), is not that writer's answer: it arrives
// after the first final status, with another status, or poisoned. The
// answer's own refusal a wrapper forwards again is the answer.
func (f markedRefusal) late(status, answered, code int) bool {
	if !f.poison && f.token == answered {
		return false
	}
	return status != 0 || f.poison || f.status != code
}

// mark names f on h, the header of the writer WriteError writes f
// through, so the httpwire writer that takes the answer's final status
// knows the refusal by the header that arrives with it, on its own
// goroutine, past any wrapper that forwards its fields: http.TimeoutHandler
// and httpserver.RouteTimeout copy them when the handler returned in time,
// and never after giving up on it. A refusal written over a header that
// already names one of m's is the answer's second, so h then names a
// poisoned one. Outside an API, m is nil and h names none.
func (m *handlerMark) mark(h http.Header, f markedRefusal) {
	held := takeMark(h)
	if m == nil {
		return
	}
	m.mu.Lock()
	if was, ok := m.named(held); ok && !was.passed {
		f = markedRefusal{poison: true}
	}
	f.token = len(m.refusals) + 1
	m.refusals = append(m.refusals, f)
	m.mu.Unlock()
	h[refusalMark] = []string{strconv.Itoa(f.token)}
}

// unmark takes the mark off h, about to go out with the final status code,
// and answers the refusal it names.
func (m *handlerMark) unmark(h http.Header, code int) (markedRefusal, bool) {
	held := takeMark(h)
	if m == nil || len(held) == 0 {
		return markedRefusal{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.named(held)
	if f.passed && f.status != code {
		return markedRefusal{}, false
	}
	return f, ok
}

// named is the refusal held, a mark's values, names: m's refusal for one
// token of m's as mark wrote it, given once or more, a poisoned one for two
// tokens, and none for values that name none of m's. m.mu is held.
func (m *handlerMark) named(held []string) (markedRefusal, bool) {
	n := 0
	for _, v := range held {
		k, err := strconv.Atoi(v)
		switch {
		case err != nil, k < 1, k > len(m.refusals), strconv.Itoa(k) != v, k == n:
		case n != 0:
			return markedRefusal{poison: true}, true
		default:
			n = k
		}
	}
	if n == 0 {
		return markedRefusal{}, false
	}
	return m.refusals[n-1], true
}

// takeMark takes every value of the mark off h under any key naming the
// field (package field), answering them.
func takeMark(h http.Header) []string {
	held := field.Values(h, refusalMark)
	field.Delete(h, refusalMark)
	return held
}

func marked(h http.Header) bool { return len(field.Values(h, refusalMark)) > 0 }

// hand gives f to the auditor, just before its answer is sent. A panic
// in the auditor is logged by its type and the answer still goes out.
func (f *owedRefusal) hand() {
	defer func() {
		if v := recover(); v != nil {
			f.api.log().ErrorContext(f.r.Context(), "httpwire.auditor.panicked", logArgs(slogx.PanicAttrs(v), "detail", "The RefusalAuditor of the guard panicked, so this refusal may be missing from its record, while the answer is not affected.", attrRow, f.row)...)
		}
	}()
	f.auditor.Refused(f.r, f.row, f.e)
}

// failBefore is the code an answer with code takes when written for r
// through c for a refusal with code refused: its own, but in a routed stage
// before the row's handler ran an internal_error, and before stageSlot a
// code c does not flag PreLookup (logged), say nothing ran,
// internal_not_run, unless the answer path of refused may have acted
// (mayHaveActed): then internal_error. A nil refusal, and an internal_error
// of the binder's or the guard's own, say nothing ran.
func (m *handlerMark) failBefore(r *http.Request, c *Catalog, refused, code errcode.Code) errcode.Code {
	if m == nil {
		return code
	}
	m.mu.Lock()
	stage := m.stage
	m.mu.Unlock()
	switch {
	case stage == stageRan || stage == stageNone:
		return code
	case code == CodeInternalError:
	case stage != stageSlot && !c.PreLookup(code):
		logError(r, "httpwire.refusal.code_unflagged", "detail", "A refusal before the handler has a code that is not flagged PreLookup, so it was not sent: refuse with a code that is PreLookup.", "code", code)
	default:
		return code
	}
	if c.mayHaveActed(refused) {
		return CodeInternalError
	}
	return CodeInternalNotRun
}
