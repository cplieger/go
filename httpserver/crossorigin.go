package httpserver

import (
	"net/http"
	"net/textproto"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/cplieger/go/errcode"
)

// CrossOriginConfig names the writes CrossOrigin checks and the origins a
// write may name.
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
	// EveryWrite checks every write, whatever cookies it carries, for an app
	// whose browser sends a credential other than a cookie (HTTP Basic, a TLS
	// client certificate, network position).
	EveryWrite bool
}

const codeCrossOriginRefused errcode.Code = "cross_origin_refused"

// CrossOrigin serves next, refusing a write it checks that does not prove it
// came from the app's own origin. It checks only a request whose method is not
// GET, HEAD, OPTIONS or TRACE and that carries one of cfg.CredentialCookies,
// or any such request when cfg.EveryWrite is set. That passes only with
// Sec-Fetch-Site: same-origin or, with none, one Origin that cfg.Origins or
// cfg.Hosts admits by scheme, host and port; any other answers
// cross_origin_refused (403) through errs (nil: WriteError). It panics when
// cfg.CredentialCookies is empty without cfg.EveryWrite, or holds a non-token.
func CrossOrigin(next http.Handler, errs ErrorResponder, cfg CrossOriginConfig) http.Handler {
	if len(cfg.CredentialCookies) == 0 && !cfg.EveryWrite {
		panic("httpserver: CrossOrigin needs a credential cookie name or EveryWrite")
	}
	for i, name := range cfg.CredentialCookies {
		if !isToken(name) {
			panic("httpserver: CrossOrigin CredentialCookies[" + strconv.Itoa(i) + "] is not an HTTP token")
		}
	}
	if errs == nil {
		errs = WriteError
	}
	names := slices.Clone(cfg.CredentialCookies)
	origins, hosts, everyWrite := cfg.Origins, cfg.Hosts, cfg.EveryWrite
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if safeMethod(r.Method) || !everyWrite && !carriesCookie(r.Header.Values("Cookie"), names) || provesOrigin(r, origins, hosts) {
			next.ServeHTTP(w, r)
			return
		}
		errs(w, r, http.StatusForbidden, codeCrossOriginRefused, "cross-origin request refused")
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
	if len(sent) != 1 {
		return false
	}
	got, ok := parseOrigin(sent[0])
	if !ok {
		return false
	}
	if origins != nil {
		for _, s := range origins() {
			if want, ok := parseOrigin(s); ok && want == got {
				return true
			}
		}
	}
	own, ownOK := requestOrigin(r)
	return ownOK && own == got && hosts.Active() && hosts.listsHost(r.Host, CanonicalHost(r.Host))
}

// requestOrigin is the origin r was sent to, its scheme read from r.TLS. A
// TLS-terminating proxy makes it http, which needs no match: a browser with
// Fetch Metadata sends Sec-Fetch-Site to an https URL.
func requestOrigin(r *http.Request) (origin, bool) {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return parseOrigin(scheme + "://" + r.Host)
}

// origin is a serialized origin, its scheme and host in lower case (ASCII only
// on the host) and a missing http or https port filled in as 80 or 443.
type origin struct{ scheme, host, port string }

// parseOrigin reads s as scheme://host[:port] and nothing more: a userinfo,
// path, query, fragment or percent-escape, none of which a browser's Origin
// carries, makes it no origin.
func parseOrigin(s string) (origin, bool) {
	_, authority, ok := strings.Cut(s, "://")
	if !ok || strings.ContainsAny(authority, "/?#@%") {
		return origin{}, false
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return origin{}, false
	}
	o := origin{scheme: u.Scheme, host: lowerASCIIString(u.Hostname()), port: u.Port()}
	if o.port == "" {
		switch o.scheme {
		case "http":
			o.port = "80"
		case "https":
			o.port = "443"
		}
	}
	return o, true
}
