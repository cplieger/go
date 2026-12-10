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
		if _, authority, _ := strings.Cut(origin, "://"); strings.ContainsAny(authority, "/?#@%") {
			t.Fatalf("Origin %q admitted with more than an authority", origin)
		}
		for i := range len(u.Hostname()) {
			if u.Hostname()[i] >= 0x80 {
				t.Fatalf("Origin %q admitted with a non-ASCII host", origin)
			}
		}
	})
}
