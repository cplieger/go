package httpwire

import (
	"cmp"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
)

// Responder writes the refusals of every httpserver writer in front of a
// on a listener that serves a alone: pass it as GateConfig.Errors, to
// CanonicalPaths, WithHostResponder, WithLoopbackResponder and
// WithRecoverResponder. It is ListenerResponder of a's catalog and a, so a
// refusal of a path a claims carries a's Wire-Version, and a generated
// client reads its code when every row's union holds it, as it holds
// httpserver.PreRouteCodes. Never hand it to a handler mounted outside a's
// table.
func (a *API) Responder() httpserver.ErrorResponder {
	return ListenerResponder(a.table.Catalog, a)
}

// ListenerResponder adapts WriteError to httpserver's ErrorResponder for
// the writers in front of every API a listener serves, apis, each built by
// New: the catalog's status replaces the one the caller passes, a code
// missing from the catalog answers internal_error, and a Retry-After in
// delay-seconds the writer set before is the refusal's own wait. A refusal of a path one
// of apis claims is written through that API's catalog and carries its
// Wire-Version, X-Request-Id and Cache-Control: no-store, as its rows'
// answers do; any other is c's, with no Wire-Version. Either way it merges
// every spelling of each field a writer set before, drops a Content-Length
// or Transfer-Encoding set before, sets Wire-Version, X-Request-Id
// (keeping the request's id) and no Account-Hint, and then WriteError's
// fields, and sends no trailer, as WriteError sends none; a field set
// after the refusal returns is beyond it.
//
// An API claims its Prefix and every path under it at a "/" (every path,
// for an empty Prefix), and its /.well-known/ rows' exact paths, each
// decoded once. A refusal belongs to the API claiming the request's decoded
// path (r.URL.Path) as httpserver.CanonicalRequestPath cleans it, else as
// sent, so a CanonicalPaths refusal of a path that cleans into a Prefix
// carries that API's version. A request whose path is not rooted, such as
// an authority-form CONNECT, belongs to no API. The claims say which API a
// refusal names, not where the router sends a request: mount each API at
// what it claims. A listener that serves no API passes c alone. It panics
// on a nil c or API, and on two APIs whose claims meet, naming a path both
// claim and the fix: a Prefix at or under the other's, an empty Prefix
// beside another API (an empty Prefix serves its listener alone), or one
// /.well-known/ path.
func ListenerResponder(c *Catalog, apis ...*API) httpserver.ErrorResponder {
	if c == nil {
		panic("httpwire: ListenerResponder of a nil catalog")
	}
	served := make([]servedAPI, 0, len(apis))
	for _, a := range apis {
		if a == nil {
			panic("httpwire: ListenerResponder of a nil API")
		}
		s := newServedAPI(a)
		for i := range served {
			if p, fix, ok := s.meets(&served[i]); ok {
				panic("httpwire: ListenerResponder of two APIs claiming " + p + ": " + fix)
			}
		}
		served = append(served, s)
	}
	return func(w http.ResponseWriter, r *http.Request, _ int, code errcode.Code, msg string) {
		cat, version := c, ""
		h := w.Header()
		takeOver(h)
		if s := owner(served, r); s != nil {
			cat, version = s.api.table.Catalog, s.api.version
		}
		put(h, fieldValue{httpserver.HeaderRequestID, requestID(r, h)}, fieldValue{headerWireVersion, version}, fieldValue{headerAccountHint, ""})
		cat.WriteError(w, r, &Error{Code: code, Message: msg, RetryAfter: inheritedWait(h)})
	}
}

// inheritedWait is the one delay-seconds Retry-After a writer in front set,
// a rate limiter's time to its next token, so the refusal carries it and
// not the code's default; 0 for none, several, zero, an HTTP-date or one
// past time.Duration (RFC 9110 sections 5.5 and 10.2.3).
func inheritedWait(h http.Header) time.Duration {
	vs := h.Values(headerRetryAfter)
	if len(vs) != 1 {
		return 0
	}
	n, err := strconv.ParseUint(strings.Trim(vs[0], " \t"), 10, 64)
	if err != nil || n == 0 || n > math.MaxInt64/uint64(time.Second) {
		return 0
	}
	return time.Duration(n) * time.Second
}

// servedAPI is an API with the paths it claims, each unescaped once, as
// r.URL.Path is: its Prefix and its /.well-known/ rows' paths. Derive holds
// both to complete escapes with no encoded "/" or "\", so the decoding
// moves no segment boundary and two spellings of one path are one claim,
// and it keys each /.well-known/ suffix once.
type servedAPI struct {
	api       *API
	prefix    string
	wellKnown []string
}

func newServedAPI(a *API) servedAPI {
	prefix, _ := url.PathUnescape(a.table.Prefix)
	s := servedAPI{api: a, prefix: prefix}
	for i := range a.table.Endpoints {
		if p := a.table.Endpoints[i].Path; isWellKnown(p) {
			suffix, _ := wellKnownSuffix(p)
			s.wellKnown = append(s.wellKnown, wellKnownRoot+suffix)
		}
	}
	return s
}

// claims reports whether s claims p, a decoded path.
func (s *servedAPI) claims(p string) bool {
	switch {
	case !strings.HasPrefix(p, "/"):
		return false
	case s.prefix == "", p == s.prefix, strings.HasPrefix(p, s.prefix+"/"):
		return true
	}
	return slices.Contains(s.wellKnown, p)
}

// meets names, for a panic, a path both s and o claim and the fix: the
// other's Prefix when one Prefix is empty ("/" when both are), the inner of
// two Prefixes one at or under the other, or a /.well-known/ path both
// declare. Derive keeps a non-empty Prefix out of /.well-known/, so no
// Prefix claims the other's /.well-known/ rows.
func (s *servedAPI) meets(o *servedAPI) (claim, fix string, ok bool) {
	switch {
	case s.prefix == "" || o.prefix == "":
		return strconv.Quote(cmp.Or(s.prefix, o.prefix, "/")), "give each API its own listener or a Prefix (an empty Prefix serves its listener alone)", true
	case o.claims(s.prefix):
		return strconv.Quote(s.prefix), "give each API its own listener or a Prefix neither at nor under the other's", true
	case s.claims(o.prefix):
		return strconv.Quote(o.prefix), "give each API its own listener or a Prefix neither at nor under the other's", true
	}
	for _, p := range s.wellKnown {
		if slices.Contains(o.wellKnown, p) {
			return strconv.Quote(p), "give each API its own listener or declare the path in one table", true
		}
	}
	return "", "", false
}

// owner is the API of served claiming r's decoded path as cleaned, else as
// sent, or nil. ListenerResponder refuses two APIs whose claims meet, so
// at most one claims a path.
func owner(served []servedAPI, r *http.Request) *servedAPI {
	if len(served) == 0 || r == nil || r.URL == nil || !strings.HasPrefix(r.URL.Path, "/") {
		return nil
	}
	clean, _ := httpserver.CanonicalRequestPath(r.URL.Path)
	for _, p := range [...]string{clean, r.URL.Path} {
		for i := range served {
			if served[i].claims(p) {
				return &served[i]
			}
		}
	}
	return nil
}
