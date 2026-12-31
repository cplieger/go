package httpserver

import (
	"log/slog"
	"net"
	"net/http"
	"net/textproto"
	"slices"
	"strconv"
	"strings"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/textsafe"
	"github.com/cplieger/go/core/urlform"
	"github.com/cplieger/go/httpserver/v3/internal/httpfield"
)

// CrossOriginConfig names what CrossOrigin checks and the origins a checked
// request may name.
type CrossOriginConfig struct {
	// Origins answers the origins, each scheme://host[:port], that a request
	// with no Sec-Fetch-Site may name in Origin. CrossOrigin calls it,
	// concurrently, on each such checked request with one parseable Origin. A
	// browser sends Sec-Fetch-Site only to an https or loopback URL, such as
	// localhost or 127.0.0.1 (W3C Fetch Metadata, section 3), so an app
	// reached over plain HTTP at any other address needs Origins or Hosts.
	Origins func() []string
	// Hosts, when active, also admits an Origin equal to the request's own
	// origin (https over TLS, else http, with Host's host and port) when Hosts
	// lists Host's name or, by WithDirectHosts, admits it as an IP address or
	// localhost. WithLoopbackExempt does not apply.
	Hosts *HostPolicy
	// CredentialCookies names the cookies that authenticate a request, each an
	// RFC 6265 cookie-name, matched case-insensitively on every raw Cookie
	// line split at ';' and ',', a line net/http's cookie parser drops
	// included. It must not be empty unless EveryWrite is set.
	CredentialCookies []string
	// EveryWrite checks every write and every WebSocket, whatever cookies it
	// carries, for an app whose browser sends a credential other than a cookie
	// (HTTP Basic, a TLS client certificate, network position).
	EveryWrite bool
}

const codeCrossOriginRefused errcode.Code = "cross_origin_refused"

// CrossOrigin serves next, refusing a request it checks that does not prove it
// comes from the app's own origin. It checks writes, any method but GET, HEAD,
// OPTIONS and TRACE, and requests that open a WebSocket, which a browser sends from
// any page with the cookies: those that carry one of cfg.CredentialCookies, or all
// when cfg.EveryWrite is set. A WebSocket whose page is named in Origin is checked
// without a cookie too, since that page reads all that comes over it.
//
// A checked request passes with a bearer credential and neither Sec-Fetch-Site nor
// Origin, which only a program sends: a page cannot attach one to a request to
// another site without asking first, and a browser that asks names its Origin. HTTP
// Basic is no such proof, since a browser sends it again by itself. Else it passes
// only with Sec-Fetch-Site: same-origin or, with none, one Origin that cfg.Origins
// lists by scheme, host and port, or that cfg.Hosts admits so for a write, or that has
// for a WebSocket the host and port the request was sent to. Where Host has no port and
// cfg.Origins names that host, cfg.Origins alone decides on a WebSocket. Any other
// answers cross_origin_refused (403) through errs (nil: WriteError), and for a WebSocket
// a warning says what did not fit. It panics when
// cfg.CredentialCookies is empty without cfg.EveryWrite, or holds a non-token.
func CrossOrigin(next http.Handler, errs ErrorResponder, cfg CrossOriginConfig) http.Handler {
	if len(cfg.CredentialCookies) == 0 && !cfg.EveryWrite {
		panic("httpserver: CrossOrigin needs a credential cookie name or EveryWrite")
	}
	for i, name := range cfg.CredentialCookies {
		if !textsafe.IsToken(name) {
			panic("httpserver: CrossOrigin CredentialCookies[" + strconv.Itoa(i) + "] is not an HTTP token")
		}
	}
	return checkOrigin(next, errs, cfg)
}

// checkOrigin is CrossOrigin, also for a cfg that names no credential: that one checks
// only the WebSockets a page opens.
func checkOrigin(next http.Handler, errs ErrorResponder, cfg CrossOriginConfig) http.Handler {
	if errs == nil {
		errs = WriteError
	}
	names := slices.Clone(cfg.CredentialCookies)
	origins, hosts, everyWrite := cfg.Origins, cfg.Hosts, cfg.EveryWrite
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		socket := opensWebSocket(r)
		checked := (socket || !safeMethod(r.Method)) && (everyWrite || carriesCookie(r.Header.Values("Cookie"), names)) ||
			socket && len(r.Header.Values("Origin")) > 0
		if checked && !provesOrigin(r, origins, hosts) {
			if socket {
				logSocketRefusal(r, hosts, origins != nil)
			}
			errs(w, r, http.StatusForbidden, codeCrossOriginRefused, "cross-origin request refused")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func safeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	}
	return false
}

// carriesCookie reports whether a pair on any of lines is named one of names.
// It splits the raw lines itself because net/http's parser drops a malformed
// pair, which another reader of the header may still accept. It splits at ','
// too because an intermediary may fold Cookie lines with ", ". Each extra
// split only adds checks.
func carriesCookie(lines, names []string) bool {
	for _, line := range lines {
		for pair := range strings.FieldsFuncSeq(line, isCookieSeparator) {
			name, _, _ := strings.Cut(pair, "=")
			name = textproto.TrimString(name) // as the cookie reader of net/http does
			for _, want := range names {
				if equalASCIIFold(name, want) {
					return true
				}
			}
		}
	}
	return false
}

func isCookieSeparator(r rune) bool { return r == ';' || r == ',' }

func provesOrigin(r *http.Request, origins func() []string, hosts *HostPolicy) bool {
	if site := r.Header.Values("Sec-Fetch-Site"); len(site) > 0 {
		return len(site) == 1 && site[0] == "same-origin"
	}
	sent := r.Header.Values("Origin")
	if len(sent) == 0 {
		_, bearer := textsafe.BearerCredential(r.Header)
		return bearer
	}
	if len(sent) != 1 {
		return false
	}
	got, err := urlform.ParseOrigin(sent[0])
	if err != nil {
		return false
	}
	listed, itsHost := inOrigins(got, origins)
	if listed {
		return true
	}
	if opensWebSocket(r) {
		// A proxy may have left the port out of Host. Then a list that names the page's
		// host decides alone.
		_, _, noPort := net.SplitHostPort(r.Host)
		return (noPort == nil || !itsHost) && sameHost(r, got)
	}
	own, err := requestOrigin(r)
	return err == nil && own == got && hosts.Active() && hosts.listsHost(r.Host, CanonicalHost(r.Host))
}

// logSocketRefusal says why a WebSocket was refused, since a page learns nothing of the
// answer. It shows of the headers only a Host that can be read, and what did not fit. The logger is that of the
// host policy, whose list a WebSocket does not ask, so the advice names a list only where
// there is one of origins.
func logSocketRefusal(r *http.Request, hosts *HostPolicy, hasOrigins bool) {
	reason, setting := socketRefusal(r)
	attrs := []slog.Attr{
		slog.String("reason", reason),
		slog.String("host", loggedHost(r)),
		slog.String("remote", r.RemoteAddr),
	}
	if setting {
		fix := "when the page is this app's own, let the proxy pass Host on with its port"
		if hasOrigins {
			fix += ", or list the page's address"
		}
		attrs = append(attrs, slog.String("fix", fix))
	}
	if id := RequestIDFromContext(r.Context()); id != "" {
		attrs = append(attrs, slog.String("request_id", id))
	}
	orDefault(hosts.log()).LogAttrs(r.Context(), slog.LevelWarn, "httpserver: WebSocket not allowed", attrs...)
}

// socketRefusal names what provesOrigin missed, and whether a setting can help.
func socketRefusal(r *http.Request) (reason string, setting bool) {
	sent := r.Header.Values("Origin")
	switch {
	case len(r.Header.Values("Sec-Fetch-Site")) > 0:
		return "the browser says that the page is not the app's", false
	case len(sent) == 0:
		return "no Origin and no key", false
	}
	page, err := urlform.ParseOrigin(sent[0])
	if err != nil || len(sent) > 1 {
		return "the Origin cannot be read", false
	}
	if wireAuthority(r.Host) == "" {
		return "the Host cannot be read", true
	}
	own, err := urlform.ParseOrigin(page.Scheme() + "://" + r.Host)
	switch {
	case err != nil || own.Host() != page.Host():
		return "the page has another host name", true
	case own.Port() != page.Port():
		return "the page has another port", true
	}
	return "the page's scheme or port is not the one expected", true
}

// inOrigins reports whether origins lists page, and whether an entry has page's host.
func inOrigins(page urlform.Origin, origins func() []string) (listed, itsHost bool) {
	if origins == nil {
		return false, false
	}
	for _, s := range origins() {
		if want, err := urlform.ParseOrigin(s); err == nil && want.Host() == page.Host() {
			itsHost = true
			listed = listed || want == page
		}
	}
	return listed, itsHost
}

// opensWebSocket reports a request to go on as a WebSocket (RFC 6455, section 4.1), the
// one protocol a page can ask for. A program that offers HTTP/2 this way (h2c) is none.
func opensWebSocket(r *http.Request) bool {
	for protocol := range httpfield.List(r.Header, "Upgrade", httpfield.Tokens) {
		if equalASCIIFold(protocol, "websocket") {
			return true
		}
	}
	return false
}

// sameHost reports whether page, the Origin of a WebSocket, is at the address r was sent
// to. Chromium names a WebSocket's page in Origin alone, and behind a proxy that ends TLS
// nobody may have told the app that the address is https. So the host and the port count,
// and the scheme only where it is known. A name that somebody else points at this server
// passes here, as in every such comparison: the Host allowlist refuses it.
func sameHost(r *http.Request, page urlform.Origin) bool {
	own, err := urlform.ParseOrigin(page.Scheme() + "://" + r.Host)
	return err == nil && own == page && (page.Scheme() == schemeHTTPS || r.TLS == nil && !CountsAsHTTPS(r.Context()))
}

// requestOrigin is the origin r was sent to, its scheme read from r.TLS. A
// TLS-terminating proxy makes it http, which needs no match: a browser with
// Fetch Metadata sends Sec-Fetch-Site to an https URL.
func requestOrigin(r *http.Request) (urlform.Origin, error) {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return urlform.ParseOrigin(scheme + "://" + r.Host)
}
