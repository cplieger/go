package urlform_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/cplieger/go/urlform"
)

func TestCheckSegments(t *testing.T) {
	for path, want := range map[string]urlform.SegmentRefusal{
		"":                 "",
		"/":                "",
		"/a/b/":            "",
		"/a//b":            "",
		"/a/...":           "",
		"/a/..b/b..":       "",
		"/a/%20b":          "",
		"/a/%252e%252e/b":  "", // one decoding leaves %2e%2e, a literal name
		"/a/%252F":         "",
		"/.":               urlform.SegmentDot,
		"/a/..":            urlform.SegmentDot,
		"../a":             urlform.SegmentDot,
		"/a/./b":           urlform.SegmentDot,
		"/a/%2e/b":         urlform.SegmentDot,
		"/a/%2E%2e":        urlform.SegmentDot,
		"/a/.%2e/b":        urlform.SegmentDot,
		"/a/%2e./b":        urlform.SegmentDot,
		"/a/..%2Fb":        urlform.SegmentEncodedSeparator,
		"/a/..%5Cb":        urlform.SegmentEncodedSeparator,
		"/a%2fb":           urlform.SegmentEncodedSeparator,
		`/a\b`:             urlform.SegmentEncodedSeparator,
		"/a/%zz":           urlform.SegmentBadEscape,
		"/a/%2":            urlform.SegmentBadEscape,
		"/a/%zz/..":        urlform.SegmentBadEscape, // the first refused segment answers
		"/a/../%zz":        urlform.SegmentDot,
		"/a/%2e%2e%2f/%zz": urlform.SegmentEncodedSeparator,
	} {
		if got := urlform.CheckSegments(path); got != want {
			t.Errorf("CheckSegments(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestIsCanonicalPath(t *testing.T) {
	for path, want := range map[string]bool{
		"/":            true,
		"/a":           true,
		"/a/":          true,
		"/a/b%20c":     true,
		"/a/%252Fb":    true,
		"":             false,
		"a":            false,
		"//":           false,
		"//a":          false,
		"/a//b":        false,
		"/a/./b":       false,
		"/a/..":        false,
		"/x/%2e%2e":    false,
		"/x/a%2Fb":     false,
		"/x/a%5cb":     false,
		"/x/%zz":       false,
		"*":            false,
		"http://a/b/c": false,
	} {
		if got := urlform.IsCanonicalPath(path); got != want {
			t.Errorf("IsCanonicalPath(%q) = %v, want %v", path, got, want)
		}
	}
}

// FuzzIsCanonicalPath holds the verdict against ServeMux itself: a path it
// calls canonical reaches the handler as one request with no redirect, and its
// dot segments cannot be resolved away, since resolving it changes nothing.
func FuzzIsCanonicalPath(f *testing.F) {
	for _, s := range []string{"/", "/a/b/", "/a//b", "/a/../b", "/a/%2e%2e/b", "/a%2fb", "/a/%zz", "/%", "/a;b/c", "/a/.../b"} {
		f.Add(s)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	f.Fuzz(func(t *testing.T, p string) {
		if !urlform.IsCanonicalPath(p) {
			return
		}
		u, err := url.ParseRequestURI(p)
		if err != nil || u.EscapedPath() != p {
			t.Skip("no path a request can carry as written")
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, &http.Request{Method: http.MethodGet, URL: u, Host: "app.example"})
		if rec.Code != http.StatusNoContent {
			t.Errorf("ServeMux answers %q with %d to %q, want it routed as written", p, rec.Code, rec.Header().Get("Location"))
		}
		base := &url.URL{Scheme: "https", Host: "app.example", Path: "/"}
		if got := base.ResolveReference(&url.URL{Path: u.Path}).Path; got != u.Path {
			t.Errorf("resolving %q gives %q, want nothing to resolve", u.Path, got)
		}
	})
}

func TestCheckHostname(t *testing.T) {
	label63 := strings.Repeat("a", 63)
	host253 := strings.Repeat(label63+".", 3) + strings.Repeat("b", 61)
	for host, want := range map[string]urlform.HostnameRefusal{
		"localhost":        "",
		"nyaa.si":          "",
		"NYAA.si":          "",
		"my_sonarr":        "",
		"xn--bcher-kva.de": "",
		"a.1x":             "",
		"1.a":              "",
		"0x1f.a":           "",
		"a.0xg":            "",
		label63:            "",
		host253:            "",
		"":                 urlform.HostnameEmpty,
		host253 + "b":      urlform.HostnameTooLong,
		".":                urlform.HostnameEmptyLabel,
		".a":               urlform.HostnameEmptyLabel,
		"a.":               urlform.HostnameEmptyLabel,
		"a..b":             urlform.HostnameEmptyLabel,
		label63 + "a.b":    urlform.HostnameLabelTooLong,
		"a b":              urlform.HostnameCharacter,
		"a:80":             urlform.HostnameCharacter,
		"[::1]":            urlform.HostnameCharacter,
		"a%2eb":            urlform.HostnameCharacter,
		"b\u00fccher.de":   urlform.HostnameCharacter,
		"\u212a.example":   urlform.HostnameCharacter, // KELVIN SIGN folds to k
		"a\x80.example":    urlform.HostnameCharacter,
		"-a.example":       urlform.HostnameHyphenEdge,
		"a-.example":       urlform.HostnameHyphenEdge,
		"-":                urlform.HostnameHyphenEdge,
		"a.1":              urlform.HostnameNumeric,
		"a.0x1f":           urlform.HostnameNumeric,
		"a.0X1F":           urlform.HostnameNumeric,
		"a.0x":             urlform.HostnameNumeric,
		"1":                urlform.HostnameNumeric,
		"192.0.2.10":       urlform.HostnameNumeric,
		"192.0.2.010":      urlform.HostnameNumeric,
		"a..1":             urlform.HostnameEmptyLabel,
		"a b.1":            urlform.HostnameCharacter,
	} {
		if got := urlform.CheckHostname(host); got != want {
			t.Errorf("CheckHostname(%q) = %q, want %q", host, got, want)
		}
	}
}
