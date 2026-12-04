package httpwire

import (
	"context"
	"net/http"
	"slices"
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
	codes    []httpserver.ErrorCode // the guard's codes for the row, at stageGuard
	mu       sync.Mutex
	stage    markStage
	answered bool // the guard wrote an answer
	entered  bool // the guard called next
}

type markKey struct{}

func withMark(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), markKey{}, &handlerMark{}))
}

func markOf(r *http.Request) *handlerMark {
	if r == nil {
		return nil
	}
	m, _ := r.Context().Value(markKey{}).(*handlerMark)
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

// guarded is g's Wrap of next with r's mark at stageGuard while the guard
// runs and back at stageWire once it calls next. A guard's answer ends
// admission: next runs at most once, and never once the guard wrote, so a
// refused write is never run. A request admitted by a scheme the row does
// not accept answers internal_not_run.
func guarded(g Guard, ep *Endpoint, c *Catalog, next http.Handler) http.Handler {
	codes := g.Codes(ep.Access)
	public := ep.Access.Class == Public
	inner := g.Wrap(ep, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := markOf(r)
		if !m.enter() {
			logError(r, "httpwire: the guard called next after answering or a second time, ignored", "row", ep.Name)
			return
		}
		if s := g.Scheme(r); !public && !slices.Contains(ep.Access.Schemes, s) {
			logError(r, "httpwire: the guard admitted a request by a scheme the row does not accept, answered internal_not_run", "row", ep.Name, "scheme", s)
			c.WriteError(w, r, &Error{Code: codeNotRun})
			return
		}
		next.ServeHTTP(w, r)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := markOf(r)
		m.set(stageGuard, codes)
		inner.ServeHTTP(&guardWriter{ResponseWriter: w, m: m}, r)
	})
}

// enter moves the mark from stageGuard to stageWire as the guard calls
// next, reporting false when the guard already answered or called it.
func (m *handlerMark) enter() bool {
	if m == nil {
		return true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.answered || m.entered {
		return false
	}
	m.entered, m.stage, m.codes = true, stageWire, nil
	return true
}

// guardWriter notes the guard's own answer, any status, byte or flush
// written while the mark is at stageGuard.
type guardWriter struct {
	http.ResponseWriter
	m *handlerMark
}

func (w *guardWriter) note() {
	if w.m == nil {
		return
	}
	w.m.mu.Lock()
	if w.m.stage == stageGuard {
		w.m.answered = true
	}
	w.m.mu.Unlock()
}

func (w *guardWriter) WriteHeader(code int) { w.note(); w.ResponseWriter.WriteHeader(code) }

func (w *guardWriter) Write(p []byte) (int, error) { w.note(); return w.ResponseWriter.Write(p) }

func (w *guardWriter) FlushError() error {
	w.note()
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
