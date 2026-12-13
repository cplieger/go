package httpserver

import (
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/cplieger/go/errcode"
)

// ProtocolSurface is a path a protocol's clients poll over plain HTTP with a
// query-parameter credential, such as a Torznab feed. HTTPGate serves its
// bodyless GET and HEAD to a loopback or private peer that is no default
// gateway and refuses every other through Refuse. Refuse must write an error
// the protocol's clients treat as a failure, never an empty result, and must
// not set Referrer-Policy or Cache-Control, which the gates set on every
// answer under Prefix.
type ProtocolSurface struct {
	Refuse      func(w http.ResponseWriter, r *http.Request, code errcode.Code) // required by HTTPGate; writes the protocol's own error
	Prefix      string                                                          // an escaped path other than "/", clean both escaped and decoded
	Credentials []string                                                        // the surface's own query parameter names, each also in CredentialNames.QueryParams
}

// checkSurfaces refuses an empty prefix, one not starting with "/", "/", one
// that is not a clean path escaped or decoded and two that overlap, for both
// gates; forHTTP adds a nil Refuse and a credential outside queryParams, which
// only HTTPGate reads.
func checkSurfaces(gate string, ss []ProtocolSurface, queryParams []string, forHTTP bool) error {
	var errs []error
	for i := range ss {
		for _, msg := range surfaceProblems(ss, i, queryParams, forHTTP) {
			errs = append(errs, fmt.Errorf("httpserver: %s: GateConfig.Surfaces[%d] %s", gate, i, msg))
		}
	}
	return errors.Join(errs...)
}

// surfaceProblems lists what is wrong with ss[i], against the surfaces
// before it for an overlap.
func surfaceProblems(ss []ProtocolSurface, i int, queryParams []string, forHTTP bool) []string {
	s := ss[i]
	var out []string
	switch {
	case s.Prefix == "":
		out = append(out, "has an empty Prefix")
	case !strings.HasPrefix(s.Prefix, "/"):
		out = append(out, fmt.Sprintf("Prefix %q does not start with /", s.Prefix))
	case s.Prefix == "/":
		out = append(out, `Prefix "/" matches no path`)
	case path.Clean(s.Prefix) != s.Prefix || !decodesClean(s.Prefix):
		out = append(out, fmt.Sprintf("Prefix %q is not a clean path, escaped or decoded", s.Prefix))
	}
	for j, o := range ss[:i] {
		if s.Prefix != "" && o.Prefix != "" && (under(s.Prefix, o.Prefix) || under(o.Prefix, s.Prefix)) {
			out = append(out, fmt.Sprintf("Prefix %q overlaps Surfaces[%d]'s %q", s.Prefix, j, o.Prefix))
		}
	}
	if !forHTTP {
		return out
	}
	if s.Refuse == nil {
		out = append(out, "has a nil Refuse")
	}
	for _, c := range s.Credentials {
		if !slices.Contains(queryParams, c) {
			out = append(out, fmt.Sprintf("credential %q is not in CredentialNames.QueryParams", c))
		}
	}
	return out
}

// decodesClean applies surfaceMatch's decoded-path rule to a prefix, which
// otherwise matches no request.
func decodesClean(p string) bool {
	d, err := url.PathUnescape(p)
	return err == nil && path.Clean(d) == d
}

// under reports whether p equals prefix or continues it at a "/".
func under(p, prefix string) bool {
	rest, ok := strings.CutPrefix(p, prefix)
	return ok && (rest == "" || rest[0] == '/')
}

// surfaceMatch returns the surface whose prefix u falls under, for HTTPGate's
// admission. Both the escaped and the decoded path must be clean: the escaped
// form alone keeps "%2e%2e" encoded, which the decoded form reads as "..".
func surfaceMatch(ss []ProtocolSurface, u *url.URL) (int, bool) {
	escaped := u.EscapedPath()
	if path.Clean(escaped) != escaped || path.Clean(u.Path) != u.Path {
		return 0, false
	}
	for i, s := range ss {
		if under(escaped, s.Prefix) {
			return i, true
		}
	}
	return 0, false
}

// surfaceHeaderMatch reports whether any of u's escaped, decoded and cleaned
// path forms falls under a surface prefix. It is wider than surfaceMatch on
// purpose, since the headers it decides fail wide and admission fails closed.
func surfaceHeaderMatch(ss []ProtocolSurface, u *url.URL) bool {
	escaped := u.EscapedPath()
	forms := [...]string{escaped, u.Path, path.Clean(escaped), path.Clean(u.Path)}
	for _, s := range ss {
		for _, f := range forms {
			if under(f, s.Prefix) {
				return true
			}
		}
	}
	return false
}

// admittedPeer reports whether a direct peer may reach a surface: loopback or
// private, and none of t's default gateways. Nobody is admitted while the
// gateway set is unreadable or its watch is lost.
func admittedPeer(peer netip.Addr, t *TrustedProxies) bool {
	gws, readable := t.gateways()
	peer = peer.Unmap()
	return readable && (peer.IsLoopback() || peer.IsPrivate()) && !slices.Contains(gws, peer)
}

// surfaceServes reports whether r carries no credential but s's own: no
// Authorization header, none of the app's cookies and no other credential
// query parameter.
func surfaceServes(r *http.Request, s *ProtocolSurface, n CredentialNames) bool {
	if _, ok := r.Header["Authorization"]; ok {
		return false
	}
	others := slices.DeleteFunc(slices.Clone(n.QueryParams), func(p string) bool { return slices.Contains(s.Credentials, p) })
	return !cookieCarriesCredential(r.Header, n.Cookies) && !queryCarriesCredential(r.URL.RawQuery, others)
}
