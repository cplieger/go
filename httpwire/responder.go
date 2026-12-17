package httpwire

import (
	"net/http"
	"net/url"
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
// answers do; any other is c's, with no Wire-Version. Either way the fields
// the binder owns, as headers or trailers, are cleared of whatever a writer
// set before, the request's id kept. An API serves the paths under its
// Prefix (every path, for an empty one) and its /.well-known/ rows' paths,
// and of the APIs serving one path the longest Prefix or row path wins.
// Paths are compared as ServeMux matches them, segment by segment on the
// escaped path with each segment unescaped (pathSegments), so two spellings
// of one Prefix are one and an escaped "/" stays inside its segment. The
// request's path is tried as httpserver.CanonicalRequestPath cleans it, then
// as sent, so a CanonicalPaths refusal of a path that cleans into a Prefix
// carries that API's version. A listener that serves no API passes c alone.
// It panics on a nil c or API, and on two APIs with one Prefix or one
// /.well-known/ path.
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
		names := append([]string{a.table.Prefix}, s.wellKnownPaths...)
		for i, segs := range append([][]string{s.prefix}, s.wellKnown...) {
			key := lengthPrefixed(segs...)
			if claimed[key] {
				panic("httpwire: ListenerResponder of two APIs serving " + quotedPath(names[i]))
			}
			claimed[key] = true
		}
		served = append(served, s)
	}
	return func(w http.ResponseWriter, r *http.Request, _ int, code errcode.Code, msg string) {
		cat := c
		h := w.Header()
		id := requestID(r, h)
		clearOwned(h)
		h.Set(httpserver.HeaderRequestID, id)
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

// servedAPI is an API with the paths it serves, as pathSegments: its
// Prefix, and its /.well-known/ rows' paths, each beside its declared
// spelling in wellKnownPaths.
type servedAPI struct {
	api            *API
	prefix         []string
	wellKnown      [][]string
	wellKnownPaths []string
}

func newServedAPI(a *API) servedAPI {
	s := servedAPI{api: a, prefix: pathSegments(a.table.Prefix)}
	for i := range a.table.Endpoints {
		p := a.table.Endpoints[i].Path
		if seg := pathSegments(p); isWellKnown(p) && !slices.ContainsFunc(s.wellKnown, func(w []string) bool { return slices.Equal(w, seg) }) {
			s.wellKnown = append(s.wellKnown, seg)
			s.wellKnownPaths = append(s.wellKnownPaths, p)
		}
	}
	return s
}

// pathSegments is p's segments as ServeMux matches a request path: split at
// each "/" of the escaped path, then each unescaped, so an escaped "/" stays
// inside its segment and two spellings of one segment are one. The empty
// path has none.
func pathSegments(p string) []string {
	if p == "" {
		return nil
	}
	segs := strings.Split(strings.TrimPrefix(p, "/"), "/")
	for i, seg := range segs {
		if u, err := url.PathUnescape(seg); err == nil {
			segs[i] = u
		}
	}
	return segs
}

// match is how much of p, a path's segments, s serves: the segment count of
// a /.well-known/ row's path p is, else of the Prefix p is under, else -1.
func (s *servedAPI) match(p []string) int {
	if slices.ContainsFunc(s.wellKnown, func(w []string) bool { return slices.Equal(w, p) }) {
		return len(p)
	}
	if len(p) >= len(s.prefix) && slices.Equal(p[:len(s.prefix)], s.prefix) {
		return len(s.prefix)
	}
	return -1
}

// servingAPI is the API of served that serves r's escaped path as cleaned,
// else as sent, or nil. ListenerResponder refuses two APIs claiming one
// path, so the longest match is one API.
func servingAPI(served []servedAPI, r *http.Request) *servedAPI {
	if len(served) == 0 || r == nil || r.URL == nil {
		return nil
	}
	escaped := r.URL.EscapedPath()
	clean, _ := httpserver.CanonicalRequestPath(escaped)
	for _, p := range []string{clean, escaped} {
		segs := pathSegments(p)
		var best *servedAPI
		longest := -1
		for i := range served {
			if n := served[i].match(segs); n > longest {
				best, longest = &served[i], n
			}
		}
		if best != nil {
			return best
		}
	}
	return nil
}
