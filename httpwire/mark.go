package httpwire

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"sync"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire/internal/field"
	"github.com/cplieger/go/slogx"
)

// markStage is where a request stands against its row's handler. Before
// stageRan no answer may say the request may have run.
type markStage uint8

const (
	stageNone markStage = iota // no row is routed: the router answers
	stageWire
	stageSlot
	stageRan
)

// handlerMark is a request's stage, one cell per request that ServeHTTP
// installs before any check, so every derived request shares it.
type handlerMark struct {
	writer *wireWriter // the request's one writer
	// admitted is the scope the request runs under once admitted, for the
	// guard's RefusalAuditor.
	admitted *scope
	// person is the code RequirePerson refused with, which the row's
	// handler answers before any effect.
	person errcode.Code
	// decided are the refusals the guard's PersonGuard returned, each the
	// *Error RequirePerson answered, so the auditor is handed none of them.
	decided []*Error
	own     []errcode.Code // the routed row's handler and owner codes
	mu      sync.Mutex
	stage   markStage
	unkeyed bool // the routed row is one the binder does not key
}

type markKey struct{}

func withMark(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), markKey{}, &handlerMark{}))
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

func (m *handlerMark) set(s markStage) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.stage = s
	m.mu.Unlock()
}

// markSlot is called once the binder answers from a slot's state or the
// typed stage runs: an answer from then on may report what was read.
func markSlot(r *http.Request) { markOf(r).set(stageSlot) }

// markRan is called immediately before a row's handler, and nowhere a
// lookup may still run.
func markRan(r *http.Request) { markOf(r).set(stageRan) }

// strip answers a copy of r whose header and trailers hold every field
// under its canonical key alone (package field), so the binder and the
// handler read one field the same way, with these fields cleared from both:
// every Cookie line, Authorization, Proxy-Authorization and each table
// header scheme's header. The copy also drops a form or a replayable body
// a middleware left, so the handler reads identity from PrincipalOf. Every
// cookie goes, not only the schemes': apps on one host share cookies across
// ports (RFC 6265 section 8.5). The rest stays, the connection's TLS state
// included. The guard admitted r as it reached the API, after any
// middleware in front, in the spelling the gate in front checked.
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

// mayHaveRun reports whether code, answered for an unkeyed row whose
// handler ran, is one only the binder answers: internal_not_run or a code
// c flags PreLookup, but the one RequirePerson refused with or one the row
// lists (Derive allows that only on a GET row), and a typed-stage code the
// row does not declare.
func (m *handlerMark) mayHaveRun(c *Catalog, code errcode.Code) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case !m.unkeyed || m.stage != stageRan:
		return false
	case code == CodeInternalNotRun || c.PreLookup(code):
		return code != m.person && !slices.Contains(m.own, code)
	}
	return slices.Contains(typedStageCodes, code) && !slices.Contains(m.own, code)
}

// personRefused records e, the refusal RequirePerson answers ctx's request
// with, byGuard when the guard's PersonGuard decided it.
func personRefused(ctx context.Context, e *Error, byGuard bool) {
	if m := markIn(ctx); m != nil {
		m.mu.Lock()
		m.person = e.Code
		if byGuard {
			m.decided = append(m.decided, e)
		}
		m.mu.Unlock()
	}
}

// admit records the scope r's request runs under from admission on.
func (m *handlerMark) admit(s *scope) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.admitted = s
	m.mu.Unlock()
}

// owedRefusal is a refusal the guard's RefusalAuditor is handed when the
// answer that carries it is sent, and never when that answer is replaced.
type owedRefusal struct {
	auditor RefusalAuditor
	api     *API
	r       *http.Request // auditRequest's projection
	e       *Error        // the auditor's own copy
	row     string
	status  int
}

// owed is the refusal the auditor is owed for e, about to answer r with
// status and code: a 401 or 403 after admission whose code is e's own,
// that the guard's PersonGuard did not return. Else it is nil.
func (m *handlerMark) owed(r *http.Request, status int, code errcode.Code, e *Error) *owedRefusal {
	if m == nil || e == nil || code != e.Code || status != http.StatusUnauthorized && status != http.StatusForbidden {
		return nil
	}
	m.mu.Lock()
	s, decided := m.admitted, slices.Contains(m.decided, e)
	m.mu.Unlock()
	if s == nil || decided {
		return nil
	}
	ra, ok := s.api.o.guard.(RefusalAuditor)
	if !ok {
		return nil
	}
	return &owedRefusal{auditor: ra, api: s.api, r: auditRequest(s, r), e: auditCopy(e), row: s.ep.Name, status: status}
}

// auditRequest is the request the auditor reads, built from three of r's
// parts only: its method, the client's socket address and the handler's
// context under the admitted scope. The row's name stands for the target,
// so no URL, host, header, TLS state, body, trailer or form rides along,
// and a credential r carries in any of them never reaches the auditor.
// Its context reaches neither the run's KeepAnswer nor the row's writer,
// since the auditor is no handler.
func auditRequest(s *scope, r *http.Request) *http.Request {
	ctx := context.WithValue(r.Context(), scopeKey{}, s)
	ctx = context.WithValue(ctx, idemCallKey{}, (*keyedRun)(nil))
	ctx = context.WithValue(ctx, markKey{}, (*handlerMark)(nil))
	c := &http.Request{Method: r.Method, URL: &url.URL{}, Header: http.Header{}, Body: http.NoBody, RemoteAddr: r.RemoteAddr}
	return c.WithContext(ctx)
}

// auditCopy is a copy of e the auditor may edit: its Fields, their Range
// bounds and its Upstream are its own. Detail is shared and read only.
func auditCopy(e *Error) *Error {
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

// owe leaves f, the refusal of the answer WriteError is about to write
// through w, for the send that answers it: on the answerBuffer under w,
// whose settlement picks the answer sent, else on the row's writer aw,
// whose send hands it only to an answer of f's status. A nil f clears what
// an answer this one replaces left.
func owe(w http.ResponseWriter, aw *wireWriter, f *owedRefusal) {
	if b, ok := bufferOf(w); ok {
		if b.status == 0 {
			b.refusal = f
		}
		return
	}
	if aw != nil {
		aw.refusal.Store(f)
	}
}

// hand gives f to the auditor, just before its answer is sent. A panic
// in the auditor is logged by its type and the answer still goes out.
func (f *owedRefusal) hand() {
	defer func() {
		if v := recover(); v != nil {
			f.api.log().ErrorContext(f.r.Context(), "httpwire: the guard's RefusalAuditor panicked; the refusal is sent", logArgs(slogx.PanicAttrs(v), attrRow, f.row)...)
		}
	}()
	f.auditor.Refused(f.r, f.row, f.e)
}

// notRun reports whether code, about to be written for r through c, must
// be written as internal_not_run: an internal_error before the handler
// ran, or a code c does not flag PreLookup before any slot was read,
// logged.
func (m *handlerMark) notRun(r *http.Request, c *Catalog, code errcode.Code) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	stage := m.stage
	m.mu.Unlock()
	switch {
	case stage == stageRan || stage == stageNone:
		return false
	case code == CodeInternalError:
		return true
	case stage != stageSlot && !c.PreLookup(code):
		logError(r, "httpwire: a code the catalog does not flag PreLookup was answered before any slot was read, answered internal_not_run", "code", code)
		return true
	}
	return false
}
