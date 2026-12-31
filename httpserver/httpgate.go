package httpserver

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// HTTPGate is the HTTP port's gate, mounted and answering as HTTPSGate does,
// with a direct peer's plain request answered from its headers and parsed
// length alone: 403 auth_https_required for a write, a body or a credential;
// 400 non_canonical_path as CanonicalPaths answers it; on a protocol surface's
// path, the chain for a loopback or private peer that is none of the host's
// relay addresses and sends no credential but the surface's own, else the
// surface's Refuse; with GateConfig.HomeKeys, on any other path, the chain for
// such a peer that names no other client and whose one credential is a bearer key,
// whatever its method;
// and otherwise a 308 to the matched authority-list entry at httpsPort. An
// error is a wiring error in c or a port outside 1 to 65535.
func HTTPGate(c GateConfig, httpsPort int) (Middleware, error) {
	if httpsPort < 1 || httpsPort > 65535 {
		return nil, errors.New("httpserver: HTTPGate: httpsPort is outside 1 to 65535")
	}
	port := strconv.Itoa(httpsPort)
	return newGate(&c, gateSpec{name: "HTTPGate", forHTTP: true, direct: func(g *gate, w http.ResponseWriter, r *http.Request, a admitted) {
		g.plainDirect(w, r, a, port)
	}})
}

// plainDirect answers a direct peer's plain request. A write and a body are
// refused from r.Method and r.ContentLength before any cookie or query is
// read; ContentLength is -1 for a chunked body, whose framing headers the
// server has already removed. A key from home is the exception, on no surface's path in
// any spelling, which ServeMux would route there.
func (g *gate) plainDirect(w http.ResponseWriter, r *http.Request, a admitted, httpsPort string) {
	home := g.homeKeys && !a.proxied && !surfaceHeaderMatch(g.surfaces, r.URL) &&
		keyAlone(r, g.names()) && admittedPeer(a.peer, g.trusted)
	if !home && (!getOrHead(r.Method) || r.ContentLength != 0) {
		g.refusePlain(w, r, a)
		return
	}
	if refusedNonCanonical(w, r, g.errs) {
		return
	}
	if home {
		g.pass(w, r, a, false)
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
	w.Header().Set("Location", "https://"+redirectAuthority(a.entry, httpsPort)+redirectTarget(r.URL))
	w.WriteHeader(http.StatusPermanentRedirect)
}

// redirectTarget is u's path and query. plainDirect calls it only on a path
// refusedNonCanonical passed, which starts with exactly one "/" and so cannot
// name another host after the authority.
func redirectTarget(u *url.URL) string {
	p := u.EscapedPath()
	if u.RawQuery != "" || u.ForceQuery {
		p += "?" + u.RawQuery
	}
	return p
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
