package httpserver_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v3"
)

// FuzzCrossOriginChecksEveryParsedCookie asserts that a write with neither
// fetch header is refused whenever net/http's own parser finds the credential
// cookie on its Cookie lines, or on any comma-separated piece of one (an
// intermediary may fold lines with ", "), so no line a cookie reader accepts
// skips the check.
func FuzzCrossOriginChecksEveryParsedCookie(f *testing.F) {
	for _, seed := range [][2]string{
		{"session=abc", ""},
		{"theme=dark", "SESSION=abc"},
		{"a=1; session=2", ""},
		{"  session  =x", ""},
		{"session", ""},
		{`session="quoted"`, ""},
		{"other=1, session=2", ""},
		{"session_old=x", "xsession=y"},
	} {
		f.Add(seed[0], seed[1])
	}
	h := httpserver.CrossOrigin(http.NotFoundHandler(), nil, httpserver.CrossOriginConfig{
		Origins:           func() []string { return []string{"https://example.com"} },
		CredentialCookies: []string{"session"},
	})
	f.Fuzz(func(t *testing.T, line1, line2 string) {
		r := httptest.NewRequest(http.MethodPost, "https://example.com/api/thing", http.NoBody)
		r.Header.Add("Cookie", line1)
		r.Header.Add("Cookie", line2)
		parsed := netHTTPFindsSession(line1, line2)
		for piece := range strings.SplitSeq(line1+","+line2, ",") {
			parsed = parsed || netHTTPFindsSession(piece)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if parsed && rec.Code != http.StatusForbidden {
			t.Fatalf("Cookie %q, %q: net/http finds the credential cookie, status = %d, want 403", line1, line2, rec.Code)
		}
	})
}

func netHTTPFindsSession(lines ...string) bool {
	r := httptest.NewRequest(http.MethodPost, "https://example.com/", http.NoBody)
	for _, l := range lines {
		r.Header.Add("Cookie", l)
	}
	for _, c := range r.Cookies() {
		if strings.EqualFold(c.Name, "session") {
			return true
		}
	}
	return false
}

// FuzzCrossOriginAdmitsOnlyConfiguredOrigin asserts that a cookie write with
// no Sec-Fetch-Site is admitted only when its Origin is the configured
// https://bank.example origin, read by net/url: the https scheme, the host in
// ASCII case only, port 443 or none, and nothing after the authority. An
// EveryWrite check must give a cookieless write the same answer.
func FuzzCrossOriginAdmitsOnlyConfiguredOrigin(f *testing.F) {
	for _, seed := range []string{
		"https://bank.example",
		"https://BANK.example:443",
		"http://bank.example",
		"https://bank.example:8443",
		"https://bank.example/",
		"https://bank.example?",
		"https://bank.example#",
		"https://user@bank.example",
		"https://ba%6ek.example",
		"https://ban\u212A.example",
		"https://bank.example.",
		"null",
		"",
	} {
		f.Add(seed)
	}
	h := httpserver.CrossOrigin(http.NotFoundHandler(), nil, httpserver.CrossOriginConfig{
		Origins:           func() []string { return []string{"https://bank.example"} },
		CredentialCookies: []string{"session"},
	})
	every := httpserver.CrossOrigin(http.NotFoundHandler(), nil, httpserver.CrossOriginConfig{
		Origins:    func() []string { return []string{"https://bank.example"} },
		EveryWrite: true,
	})
	f.Fuzz(func(t *testing.T, origin string) {
		r := httptest.NewRequest(http.MethodPost, "https://bank.example/api/thing", http.NoBody)
		r.Header.Set("Cookie", "session=abc")
		r.Header.Set("Origin", origin)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		r.Header.Del("Cookie")
		everyRec := httptest.NewRecorder()
		every.ServeHTTP(everyRec, r)
		if everyRec.Code != rec.Code {
			t.Fatalf("Origin %q: EveryWrite with no cookie answered %d, the cookie check %d", origin, everyRec.Code, rec.Code)
		}
		if rec.Code == http.StatusForbidden {
			return
		}
		u, err := url.Parse(origin)
		if err != nil {
			t.Fatalf("Origin %q admitted, but net/url refuses it: %v", origin, err)
		}
		if u.Scheme != "https" || !strings.EqualFold(u.Hostname(), "bank.example") || (u.Port() != "" && u.Port() != "443") {
			t.Fatalf("Origin %q admitted, want only https://bank.example with port 443 or none", origin)
		}
		if _, authority, _ := strings.Cut(strings.TrimSuffix(origin, "/"), "://"); strings.ContainsAny(authority, "/?#@%") {
			t.Fatalf("Origin %q admitted with more than an authority", origin)
		}
		for i := range len(u.Hostname()) {
			if u.Hostname()[i] >= 0x80 {
				t.Fatalf("Origin %q admitted with a non-ASCII host", origin)
			}
		}
	})
}

// FuzzCrossOriginAdmitsSelfOriginOnlyOnListedHost asserts that a plain-HTTP
// write with no Sec-Fetch-Site and no configured origins is admitted only when
// Host is app.example, the one listed host, and Origin, read by net/url, is
// http with Host's host in ASCII case only, Host's port (80 when none) and
// nothing after the authority.
func FuzzCrossOriginAdmitsSelfOriginOnlyOnListedHost(f *testing.F) {
	for _, seed := range [][2]string{
		{"app.example:8080", "http://app.example:8080"},
		{"APP.example", "http://app.example:80"},
		{"app.example.", "http://app.example."},
		{"evil.example:8080", "http://evil.example:8080"},
		{"app.example:8080", "https://app.example:8080"},
		{"app.example:8080", "http://app.example:9090"},
		{"app.example", "http://app.example/"},
		{"app.example", "http://user@app.example"},
		{"user@app.example", "http://user@app.example"},
		{"", "http://"},
		{"[::1]:8080", "http://[::1]:8080"},
	} {
		f.Add(seed[0], seed[1])
	}
	policy, _ := httpserver.ParseHostEntries([]string{"app.example"})
	h := httpserver.CrossOrigin(http.NotFoundHandler(), nil, httpserver.CrossOriginConfig{Hosts: policy, EveryWrite: true})
	f.Fuzz(func(t *testing.T, host, origin string) {
		r := httptest.NewRequest(http.MethodPost, "http://app.example/api/thing", http.NoBody)
		r.Host = host
		r.Header.Set("Origin", origin)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code == http.StatusForbidden {
			return
		}
		if httpserver.CanonicalHost(host) != "app.example" {
			t.Fatalf("Host %q, Origin %q admitted, but Host is not the listed app.example", host, origin)
		}
		sent, err := url.Parse(origin)
		own, ownErr := url.Parse("http://" + host)
		if err != nil || ownErr != nil {
			t.Fatalf("Host %q, Origin %q admitted, but net/url refuses one: %v, %v", host, origin, err, ownErr)
		}
		if sent.Scheme != "http" || !strings.EqualFold(sent.Hostname(), own.Hostname()) || defaultPort(sent.Port()) != defaultPort(own.Port()) {
			t.Fatalf("Origin %q admitted for Host %q, want http on Host's host and port", origin, host)
		}
		if _, authority, _ := strings.Cut(strings.TrimSuffix(origin, "/"), "://"); strings.ContainsAny(authority, "/?#@%") {
			t.Fatalf("Origin %q admitted with more than an authority", origin)
		}
		for i := range len(sent.Hostname()) {
			if sent.Hostname()[i] >= 0x80 {
				t.Fatalf("Origin %q admitted with a non-ASCII host", origin)
			}
		}
	})
}

func defaultPort(port string) string {
	if port == "" {
		return "80"
	}
	return port
}
