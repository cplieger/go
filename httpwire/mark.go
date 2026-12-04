package httpwire

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cplieger/go/httpserver/v2"
)

// markStage is where a request stands against its row's handler. Before
// stageRan no answer may say the request may have run.
type markStage uint8

const (
	stageNone markStage = iota // no row is routed: the router answers
	stageWire
	stageGuard
	stageSlot
	stageRan
)

// handlerMark is a request's stage, one cell per request that ServeHTTP
// installs before any check, so every derived request shares it.
type handlerMark struct {
	// person is the code RequirePerson refused with, which the row's
	// handler answers before any effect.
	person   httpserver.ErrorCode
	codes    []httpserver.ErrorCode // the guard's codes for the row, at stageGuard
	mu       sync.Mutex
	stage    markStage
	answered bool // the guard answered
	refused  bool // the guard's answer is a catalog refusal
	entered  bool // the guard called next
	write    bool // the routed row is a write the binder does not key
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

func (m *handlerMark) set(s markStage, codes []httpserver.ErrorCode) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.stage, m.codes = s, codes
	m.mu.Unlock()
}

// markSlot is called once the binder answers from a slot's state or the
// typed stage runs: an answer from then on may report what was read.
func markSlot(r *http.Request) { markOf(r).set(stageSlot, nil) }

// markRan is called immediately before a row's handler, and nowhere a
// lookup may still run.
func markRan(r *http.Request) { markOf(r).set(stageRan, nil) }

// guarded is g's Wrap of next, handed a copy of ep, with r's mark at
// stageGuard until the guard calls next. A catalog refusal latches before
// it is written, so next runs at most once and never after it; the guard's
// own status, body or flush answers internal_not_run; and a next with no
// mark, or by a scheme the row does not accept, answers internal_not_run.
func guarded(g Guard, ep *Endpoint, c *Catalog, offered []Scheme, next http.Handler) http.Handler {
	codes := slices.Clone(g.Codes(cloneAccess(ep.Access)))
	public := ep.Access.Class == Public
	schemes, name := slices.Clone(ep.Access.Schemes), ep.Name
	inner := g.Wrap(&cloneRows([]Endpoint{*ep})[0], http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := markOf(r)
		switch entered, ok := m.enter(); {
		case !ok:
			logError(r, "httpwire: the guard called next on a request that lost its mark, answered internal_not_run", "row", name)
			c.WriteError(w, r, &Error{Code: codeNotRun})
			return
		case !entered:
			logError(r, "httpwire: the guard called next after answering or a second time, ignored", "row", name)
			return
		}
		s := g.Scheme(r)
		if !public && !slices.Contains(schemes, s) {
			logError(r, "httpwire: the guard admitted a request by a scheme the row does not accept, answered internal_not_run", "row", name, "scheme", s)
			c.WriteError(w, r, &Error{Code: codeNotRun})
			return
		}
		if public {
			next.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, onlyScheme(r, offered, s))
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := markOf(r)
		m.set(stageGuard, codes)
		inner.ServeHTTP(&guardWriter{ResponseWriter: w, m: m, c: c, r: r, row: name}, r)
	})
}

// onlyScheme answers r without the credentials of every offered scheme
// but admitted, so a handler reads the principal the guard admitted and no
// other: their cookies on every Cookie line, their headers and, for a
// bearer scheme, Authorization, each in any case, and for a client
// certificate the peer certificates.
func onlyScheme(r *http.Request, offered []Scheme, admitted string) *http.Request {
	var cookies, headers []string
	var cert bool
	for _, s := range offered {
		switch {
		case s.Name == admitted:
		case s.Kind == SchemeAPIKeyCookie:
			cookies = append(cookies, s.Param)
		case s.Kind == SchemeAPIKeyHeader:
			headers = append(headers, s.Param)
		case s.Kind == SchemeBearer:
			headers = append(headers, "Authorization")
		case s.Kind == SchemeMutualTLS:
			cert = true
		}
	}
	if len(cookies) == 0 && len(headers) == 0 && !cert {
		return r
	}
	r = r.Clone(r.Context())
	for _, h := range headers {
		deleteFold(r.Header, h)
	}
	if cert && r.TLS != nil {
		state := *r.TLS
		state.PeerCertificates, state.VerifiedChains = nil, nil
		r.TLS = &state
	}
	if len(cookies) > 0 {
		dropCookies(r, cookies)
	}
	return r
}

// dropCookies removes the named cookies from every Cookie line of r,
// leaving the others on one line.
func dropCookies(r *http.Request, names []string) {
	var kept []string
	for _, ck := range r.Cookies() {
		if !slices.Contains(names, ck.Name) {
			kept = append(kept, ck.Name+"="+ck.Value)
		}
	}
	deleteFold(r.Header, "Cookie")
	if len(kept) > 0 {
		r.Header.Set("Cookie", strings.Join(kept, "; "))
	}
}

// deleteFold deletes name from h under every spelling, since a middleware
// can set a map key net/http would not canonicalise.
func deleteFold(h http.Header, name string) {
	for k := range h {
		if strings.EqualFold(k, name) {
			delete(h, k)
		}
	}
}

// enter moves the mark from stageGuard to stageWire as the guard calls
// next, reporting entered false when the guard already answered or called
// it, and ok false for a request with no mark.
func (m *handlerMark) enter() (entered, ok bool) {
	if m == nil {
		return false, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.answered || m.entered {
		return false, true
	}
	m.entered, m.stage, m.codes = true, stageWire, nil
	return true, true
}

// latch records, as the catalog is about to write a refusal, that the
// guard answered, so a next after it runs nothing.
func (m *handlerMark) latch() {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.stage == stageGuard {
		m.answered, m.refused = true, true
	}
	m.mu.Unlock()
}

// guardWriter is the writer the guard holds. While the mark is at
// stageGuard it passes only what follows a latched catalog refusal; any
// other status, byte or flush is the guard's own, answered once as
// internal_not_run, its writes after that dropped.
type guardWriter struct {
	http.ResponseWriter
	m       *handlerMark
	c       *Catalog
	r       *http.Request
	row     string
	dropped bool
}

// own reports whether a write now is the guard's own, answering
// internal_not_run in its place the first time.
func (w *guardWriter) own() bool {
	if w.dropped {
		return true
	}
	if w.m == nil {
		return false
	}
	w.m.mu.Lock()
	own := w.m.stage == stageGuard && !w.m.refused
	if own {
		w.m.answered, w.m.stage = true, stageWire
	}
	w.m.mu.Unlock()
	if own {
		w.dropped = true
		logError(w.r, "httpwire: the guard wrote its own answer, not through the catalog, answered internal_not_run", "row", w.row)
		clear(w.Header())
		w.c.WriteError(w.ResponseWriter, w.r, &Error{Code: codeNotRun})
	}
	return own
}

func (w *guardWriter) WriteHeader(code int) {
	if !w.own() {
		w.ResponseWriter.WriteHeader(code)
	}
}

func (w *guardWriter) Write(p []byte) (int, error) {
	if w.own() {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

func (w *guardWriter) FlushError() error {
	if w.own() {
		return nil
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *guardWriter) Flush() { _ = w.FlushError() }

func (w *guardWriter) SetReadDeadline(t time.Time) error {
	return http.NewResponseController(w.ResponseWriter).SetReadDeadline(t)
}

func (w *guardWriter) SetWriteDeadline(t time.Time) error {
	return http.NewResponseController(w.ResponseWriter).SetWriteDeadline(t)
}

func (w *guardWriter) EnableFullDuplex() error {
	return http.NewResponseController(w.ResponseWriter).EnableFullDuplex()
}

// mayHaveRun reports whether code, answered for an unkeyed write whose
// handler ran, could say nothing ran when its effect may have committed:
// any code but the one RequirePerson refused with.
func (m *handlerMark) mayHaveRun(code httpserver.ErrorCode) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.write && m.stage == stageRan && code != m.person
}

// personRefused records the code RequirePerson refused ctx's request with.
func personRefused(ctx context.Context, code httpserver.ErrorCode) {
	if m := markIn(ctx); m != nil {
		m.mu.Lock()
		m.person = code
		m.mu.Unlock()
	}
}

// notRun reports whether code, about to be written for r through c, must
// be written as internal_not_run: an internal_error before the handler
// ran, a code the guard does not declare for the row, or one c does not
// flag PreLookup before any slot was read, each but the first logged.
func (m *handlerMark) notRun(r *http.Request, c *Catalog, code httpserver.ErrorCode) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	stage, codes := m.stage, m.codes
	m.mu.Unlock()
	switch {
	case stage == stageRan || stage == stageNone:
		return false
	case code == codeInternal:
		return true
	case stage == stageGuard && !slices.Contains(codes, code):
		logError(r, "httpwire: the guard answered a code outside Guard.Codes for the row's Access, answered internal_not_run", "code", code)
		return true
	case stage != stageSlot && !c.PreLookup(code):
		logError(r, "httpwire: a code the catalog does not flag PreLookup was answered before any slot was read, answered internal_not_run", "code", code)
		return true
	}
	return false
}
