package httpwire

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/cplieger/go/errcode"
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
	// person is the code RequirePerson refused with, which the row's
	// handler answers before any effect.
	person  errcode.Code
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

// strip answers a copy of r with no credential a handler could read: no
// Cookie line, no Authorization or Proxy-Authorization, no table scheme's
// header, and no form or replayable body a middleware left, so identity
// comes only from PrincipalOf. Every cookie goes, not only the schemes':
// apps on one host share cookies across ports (RFC 6265 section 8.5).
func (a *API) strip(r *http.Request) *http.Request {
	r = r.Clone(r.Context())
	for _, name := range []string{"Cookie", headerAuthorization, "Proxy-Authorization"} {
		deleteFold(r.Header, name)
	}
	for _, s := range a.table.Schemes {
		if s.Kind == SchemeAPIKeyHeader {
			deleteFold(r.Header, s.Param)
		}
	}
	r.Form, r.PostForm, r.MultipartForm, r.GetBody = nil, nil, nil, nil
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

// personRefused records the code RequirePerson refused ctx's request with.
func personRefused(ctx context.Context, code errcode.Code) {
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
