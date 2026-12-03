package httpwire

import (
	"context"
	"net/http"
	"slices"
	"sync"

	"github.com/cplieger/go/httpserver/v2"
)

// markStage is where a request stands against its row's handler. Before
// stageRan no answer may say the request may have run.
type markStage uint8

const (
	stageWire markStage = iota
	stageGuard
	stageSlot
	stageRan
)

// handlerMark is a request's stage, one cell per request that ServeHTTP
// installs before any check, so every derived request shares it.
type handlerMark struct {
	codes []httpserver.ErrorCode // the guard's codes for the row, at stageGuard
	mu    sync.Mutex
	stage markStage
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
// runs and back at stageWire once it calls next.
func guarded(g Guard, ep *Endpoint, next http.Handler) http.Handler {
	codes := g.Codes(ep.Access)
	inner := g.Wrap(ep, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		markOf(r).set(stageWire, nil)
		next.ServeHTTP(w, r)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		markOf(r).set(stageGuard, codes)
		inner.ServeHTTP(w, r)
	})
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
	case stage == stageRan:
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
