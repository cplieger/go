package httpwire

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/cplieger/go/httpserver/v2"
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
	// person is the code RequirePerson refused with, which the row's
	// handler answers before any effect.
	person  httpserver.ErrorCode
	own     []httpserver.ErrorCode // the routed row's handler and owner codes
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

// strip answers a copy of r with no credential a handler could read:
// no Authorization, no table scheme's header and no table scheme's cookie
// on any Cookie line, the admitting one's included, so identity comes only
// from PrincipalOf. A cookie no scheme names is kept.
func (a *API) strip(r *http.Request) *http.Request {
	r = r.Clone(r.Context())
	deleteFold(r.Header, "Authorization")
	var schemeCookies []string
	for _, s := range a.table.Schemes {
		switch s.Kind {
		case SchemeAPIKeyHeader:
			deleteFold(r.Header, s.Param)
		case SchemeAPIKeyCookie:
			schemeCookies = append(schemeCookies, s.Param)
		}
	}
	var kept []string
	for _, ck := range r.Cookies() {
		if slices.Contains(schemeCookies, ck.Name) {
			continue
		}
		v := ck.Value
		if ck.Quoted {
			v = `"` + v + `"`
		}
		kept = append(kept, ck.Name+"="+v)
	}
	deleteFold(r.Header, "Cookie")
	if len(kept) > 0 {
		r.Header.Set("Cookie", strings.Join(kept, "; "))
	}
	return r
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

// typedStageCodes are the binder's refusals that are not PreLookup: a row
// may declare bad_query and bad_header for a check of its own.
var typedStageCodes = []httpserver.ErrorCode{codeInvalidBody, codeInvalidPath, codeBadQuery, codeBadHeader}

// mayHaveRun reports whether code, answered for an unkeyed row whose
// handler ran, is one only the binder answers: internal_not_run or a code
// c flags PreLookup, but the one RequirePerson refused with, and a
// typed-stage code the row does not declare.
func (m *handlerMark) mayHaveRun(c *Catalog, code httpserver.ErrorCode) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case !m.unkeyed || m.stage != stageRan:
		return false
	case code == codeNotRun || c.PreLookup(code):
		return code != m.person
	}
	return slices.Contains(typedStageCodes, code) && !slices.Contains(m.own, code)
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
// ran, or a code c does not flag PreLookup before any slot was read,
// logged.
func (m *handlerMark) notRun(r *http.Request, c *Catalog, code httpserver.ErrorCode) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	stage := m.stage
	m.mu.Unlock()
	switch {
	case stage == stageRan || stage == stageNone:
		return false
	case code == codeInternal:
		return true
	case stage != stageSlot && !c.PreLookup(code):
		logError(r, "httpwire: a code the catalog does not flag PreLookup was answered before any slot was read, answered internal_not_run", "code", code)
		return true
	}
	return false
}
