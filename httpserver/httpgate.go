package httpserver

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// HTTPGate is the HTTP port's gate, mounted and answering as HTTPSGate does,
// with a direct peer's plain request answered from its headers and parsed
// length alone: 403 auth_https_required for a write, a body or a credential;
// on a protocol surface's clean path, the chain for a loopback or private peer
// that is no default gateway and sends no credential but the surface's own,
// else the surface's Refuse; and otherwise a 308 to the matched
// authority-list entry at httpsPort. An error is a wiring error in c or a
// port outside 1 to 65535.
func HTTPGate(c GateConfig, httpsPort int) (Middleware, error) { //nolint:gocritic // hugeParam: read once at construction, and a value keeps the caller's config unshared
	if httpsPort < 1 || httpsPort > 65535 {
		return nil, fmt.Errorf("httpserver: HTTPGate: httpsPort %d is outside 1 to 65535", httpsPort)
	}
	port := strconv.Itoa(httpsPort)
	return newGate(&c, gateSpec{name: "HTTPGate", forHTTP: true, direct: func(g *gate, w http.ResponseWriter, r *http.Request, a admitted) {
		g.plainDirect(w, r, a, port)
	}})
}

// plainDirect answers a direct peer's plain request. A write and a body are
// refused from r.Method and r.ContentLength before any cookie or query is
// read; ContentLength is -1 for a chunked body, whose framing headers the
// server has already removed.
func (g *gate) plainDirect(w http.ResponseWriter, r *http.Request, a admitted, httpsPort string) {
	if !getOrHead(r.Method) || r.ContentLength != 0 {
		g.refusePlain(w, r, a)
		return
	}
	names := g.names()
	if i, ok := surfaceMatch(g.surfaces, r.URL); ok {
		s := &g.surfaces[i]
		if admittedPeer(a.peer, g.trusted) && surfaceServes(r, s, names) {
			g.pass(w, r, a, false)
			return
		}
		setRefusal(r.Context(), codeAuthHTTPSRequired)
		s.Refuse(w, r, codeAuthHTTPSRequired)
		return
	}
	if carriesCredential(r, names) {
		g.refusePlain(w, r, a)
		return
	}
	target, ok := redirectTarget(r.URL)
	if !ok {
		g.refusePlain(w, r, a)
		return
	}
	w.Header().Set("Location", "https://"+redirectAuthority(a.entry, httpsPort)+target)
	w.WriteHeader(http.StatusPermanentRedirect)
}

// redirectTarget is u's path and query, or false for an opaque or asterisk
// target, whose text appended to the authority could name another host. An
// absolute target's empty path is "/" (RFC 9112 section 3.2.1).
func redirectTarget(u *url.URL) (string, bool) {
	if u.Opaque != "" {
		return "", false
	}
	p := u.EscapedPath()
	if p == "" {
		p = "/"
	}
	if !strings.HasPrefix(p, "/") {
		return "", false
	}
	if u.RawQuery != "" || u.ForceQuery {
		p += "?" + u.RawQuery
	}
	return p, true
}

// redirectAuthority is entry's host at port, the port left out for 443 as an
// origin leaves it out.
func redirectAuthority(entry, port string) string {
	host := entry
	if i := strings.LastIndexByte(entry, ':'); i >= 0 && !strings.HasSuffix(entry, "]") {
		host = entry[:i]
	}
	if port == "443" {
		return host
	}
	return host + ":" + port
}
