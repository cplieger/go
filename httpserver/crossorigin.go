package httpserver

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// CrossOriginConfig names the writes CrossOrigin checks and the origins a
// write may name.
type CrossOriginConfig struct {
	// Origins answers the origins, each scheme://host[:port], that a request
	// with no Sec-Fetch-Site may name in Origin. CrossOrigin calls it, from
	// concurrent requests, on each checked request that has no Sec-Fetch-Site
	// and one parseable Origin, so a changed answer applies at once. Nil admits
	// by Sec-Fetch-Site alone.
	Origins func() []string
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

// CrossOrigin serves next, refusing a credentialed write that does not prove it
// came from the app's own origin. A request whose method is not GET, HEAD,
// OPTIONS or TRACE and that carries one of cfg.CredentialCookies, or any such
// request when cfg.EveryWrite is set, passes only with Sec-Fetch-Site:
// same-origin, or with no Sec-Fetch-Site and one Origin equal by scheme, host
// and port to an entry of cfg.Origins(); any other answers
// cross_origin_refused (403) through errs (nil: WriteError). Every other
// request passes. It panics when cfg.CredentialCookies is empty and
// cfg.EveryWrite is not set, or holds a name that is not an HTTP token.
func CrossOrigin(next http.Handler, errs ErrorResponder, cfg CrossOriginConfig) http.Handler {
	if len(cfg.CredentialCookies) == 0 && !cfg.EveryWrite {
		panic("httpserver: CrossOrigin needs a credential cookie name or EveryWrite")
	}
	for _, name := range cfg.CredentialCookies {
		if !isToken(name) {
			panic("httpserver: CrossOrigin credential cookie name " + quoteForPanic(name) + " is not an HTTP token")
		}
	}
	if errs == nil {
		errs = WriteError
	}
	names := slices.Clone(cfg.CredentialCookies)
	origins, everyWrite := cfg.Origins, cfg.EveryWrite
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if safeMethod(r.Method) || !everyWrite && !carriesCookie(r.Header.Values("Cookie"), names) || provesOrigin(r.Header, origins) {
			next.ServeHTTP(w, r)
			return
		}
		errs(w, r, http.StatusForbidden, "cross_origin_refused", "cross-origin request refused")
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
// split, like Unicode folding, only adds checks.
func carriesCookie(lines, names []string) bool {
	for _, line := range lines {
		for pair := range strings.FieldsFuncSeq(line, isCookieSeparator) {
			name, _, _ := strings.Cut(pair, "=")
			name = strings.TrimSpace(name)
			for _, want := range names {
				if strings.EqualFold(name, want) {
					return true
				}
			}
		}
	}
	return false
}

func isCookieSeparator(r rune) bool { return r == ';' || r == ',' }

func provesOrigin(h http.Header, origins func() []string) bool {
	if site := h.Values("Sec-Fetch-Site"); len(site) > 0 {
		return len(site) == 1 && site[0] == "same-origin"
	}
	sent := h.Values("Origin")
	if len(sent) != 1 || origins == nil {
		return false
	}
	got, ok := parseOrigin(sent[0])
	if !ok {
		return false
	}
	for _, s := range origins() {
		if want, ok := parseOrigin(s); ok && want == got {
			return true
		}
	}
	return false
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
