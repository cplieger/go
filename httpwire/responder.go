package httpwire

import (
	"net/http"
	"slices"
	"strings"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
)

// Responder writes the refusals of every httpserver writer in front of a
// on a listener that serves a alone: pass it as GateConfig.Errors, to
// CanonicalPaths, WithHostResponder, WithLoopbackResponder and
// WithRecoverResponder. It is ListenerResponder of a's catalog and a, so a
// refusal of a request a serves carries a's Wire-Version and a generated
// client reads its code. Never hand it to a handler mounted outside a's
// table.
func (a *API) Responder() httpserver.ErrorResponder {
	return ListenerResponder(a.table.Catalog, a)
}

// ListenerResponder adapts WriteError to httpserver's ErrorResponder for
// the writers in front of every API a listener serves, apis, each built by
// New: the catalog's status replaces the one the caller passes, and a code
// missing from the catalog answers internal_error. A refusal of a request
// one of apis serves is written through that API's catalog and carries its
// Wire-Version, X-Request-Id and Cache-Control: no-store, as its rows'
// answers do; any other is c's, with no Wire-Version, whatever the writer
// set before. An API serves the paths under its Prefix (every path, for an
// empty one) and its /.well-known/ rows' paths, and of the APIs serving one
// path the longest Prefix or row path wins. The request's decoded path is
// tried as httpserver.CanonicalRequestPath cleans it, then as sent, so a
// CanonicalPaths refusal of a path that cleans into a Prefix carries that
// API's version. A listener that serves no API passes c alone. It panics on
// a nil c or API, and on two APIs with one Prefix or one /.well-known/ path.
func ListenerResponder(c *Catalog, apis ...*API) httpserver.ErrorResponder {
	if c == nil {
		panic("httpwire: ListenerResponder of a nil catalog")
	}
	served := make([]servedAPI, 0, len(apis))
	claimed := map[string]bool{}
	for _, a := range apis {
		if a == nil {
			panic("httpwire: ListenerResponder of a nil API")
		}
		s := newServedAPI(a)
		for _, p := range append([]string{a.table.Prefix}, s.wellKnown...) {
			if claimed[p] {
				panic("httpwire: ListenerResponder of two APIs serving " + quotedPath(p))
			}
			claimed[p] = true
		}
		served = append(served, s)
	}
	return func(w http.ResponseWriter, r *http.Request, _ int, code errcode.Code, msg string) {
		cat := c
		h := w.Header()
		deleteFold(h, headerWireVersion)
		if s := servingAPI(served, r); s != nil {
			cat = s.api.table.Catalog
			h.Set(headerWireVersion, s.api.version)
		}
		cat.WriteError(w, r, &Error{Code: code, Message: msg})
	}
}

// quotedPath names p in a panic, the empty Prefix as such.
func quotedPath(p string) string {
	if p == "" {
		return "the empty Prefix"
	}
	return `"` + p + `"`
}

// servedAPI is an API with the paths it serves outside its Prefix.
type servedAPI struct {
	api       *API
	wellKnown []string
}

func newServedAPI(a *API) servedAPI {
	s := servedAPI{api: a}
	for i := range a.table.Endpoints {
		if p := a.table.Endpoints[i].Path; isWellKnown(p) && !slices.Contains(s.wellKnown, p) {
			s.wellKnown = append(s.wellKnown, p)
		}
	}
	return s
}

// match is how much of p s serves: the length of a /.well-known/ row's
// path p is, else of the Prefix p is under, else -1.
func (s *servedAPI) match(p string) int {
	if slices.Contains(s.wellKnown, p) {
		return len(p)
	}
	prefix := s.api.table.Prefix
	if p == prefix || strings.HasPrefix(p, prefix+"/") {
		return len(prefix)
	}
	return -1
}

// servingAPI is the API of served that serves r's decoded path as cleaned,
// else as sent, or nil. ListenerResponder refuses two APIs claiming one
// path, so the longest match is one API.
func servingAPI(served []servedAPI, r *http.Request) *servedAPI {
	if len(served) == 0 || r == nil || r.URL == nil {
		return nil
	}
	clean, _ := httpserver.CanonicalRequestPath(r.URL.Path)
	for _, p := range []string{clean, r.URL.Path} {
		var best *servedAPI
		longest := -1
		for i := range served {
			if n := served[i].match(p); n > longest {
				best, longest = &served[i], n
			}
		}
		if best != nil {
			return best
		}
	}
	return nil
}
