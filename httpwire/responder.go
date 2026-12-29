package httpwire

import (
	"cmp"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/go/core/errcode"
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

// ListenerResponder adapts Catalog.WriteError to httpserver's ErrorResponder
// for the writers in front of the APIs a listener serves, apis, each built by
// New and mounted at what it claims (docs/app-api-layer.md "A second API").
// Its own answer has the catalog's status and wait (inheritedWait's when set),
// no Account-Hint, and for a path one of apis claims (owner) that API's
// catalog, Wire-Version and logger, else c, slog.Default() and no Wire-Version.
// A row's writer judges what reaches it (docs/binder.md "Answers and errors").
// It panics on a nil c or API, or on two claims that meet.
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
		cat, version, l := c, "", (*slog.Logger)(nil)
		h := w.Header()
		takeOver(h)
		if s := owner(served, r); s != nil {
			cat, version, l = s.api.table.Catalog, s.api.version.String(), s.api.logger
		}
		if r != nil {
			r = withLogger(withoutMark(r), l)
		}
		put(h, fieldValue{httpserver.HeaderRequestID, requestID(r, h)}, fieldValue{headerWireVersion, version}, fieldValue{headerAccountHint, ""})
		cat.WriteError(w, r, &Error{Code: code, Message: msg, RetryAfter: inheritedWait(h)})
	}
}

// inheritedWait is the one Retry-After a writer in front set, seconds or a
// date, such as a rate limiter's time to its next token, so the refusal carries
// it and not the code's default; 0 for none, several, a time that is over, or
// one past time.Duration (RFC 9110 sections 5.5 and 10.2.3).
func inheritedWait(h http.Header) time.Duration {
	vs := h.Values(headerRetryAfter)
	if len(vs) != 1 {
		return 0
	}
	return waitIn(strings.Trim(vs[0], " \t"))
}

func waitIn(s string) time.Duration {
	if at, err := http.ParseTime(s); err == nil {
		return max(time.Until(at), 0)
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil || n > math.MaxInt64/uint64(time.Second) {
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
