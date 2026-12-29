package urlform_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/cplieger/go/core/urlform"
)

func TestCheckSegments(t *testing.T) {
	for path, want := range map[string]urlform.SegmentReason{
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
		"/a/.\t./b":        urlform.SegmentBadEscape,
		"/a/.. ":           urlform.SegmentBadEscape,
		"/a\x7f":           urlform.SegmentBadEscape,
		"/a/..?x":          urlform.SegmentBadEscape,
		"/a/..#x":          urlform.SegmentBadEscape,
		"/\u00e9":          urlform.SegmentBadEscape,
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
		"/":             true,
		"/a":            true,
		"/a/":           true,
		"/a/b%20c":      true,
		"/a/%252Fb":     true,
		"/%61dmin/x":    true, // the mux reads it as /admin/x, and so does u.Path
		"/a/b{":         false,
		"/a%2Fb{":       false, // EscapedPath gives /a/b%7B
		"//a":           false,
		"/a//b":         false,
		"/a/./b":        false,
		"/a/..":         false,
		"/x/%2e%2e":     false,
		"/x/a%2Fb":      false,
		"/x/a%5cb":      false,
		"/\u00e9":       false,
		"*":             false,
		"https://a.b":   false,
		"https://a.b/c": true,
	} {
		u, err := url.ParseRequestURI(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := urlform.IsCanonicalPath(u); got != want {
			t.Errorf("IsCanonicalPath(%q) = %v, want %v", path, got, want)
		}
	}
}

// FuzzIsCanonicalPath holds the verdict against ServeMux itself: it has nothing
// to clean in a path called canonical, hands the handler the segments that the
// path shows, and resolving the path changes nothing.
func FuzzIsCanonicalPath(f *testing.F) {
	for _, s := range []string{"/", "/a/b/", "/a//b", "/a/../b", "/a/%2e%2e/b", "/a%2fb", "/a%2Fb{", "/%", "/a;b/c", "/a/.../b", "/%61/b"} {
		f.Add(s)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/{first}/{rest...}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("First", url.PathEscape(r.PathValue("first")))
		w.WriteHeader(http.StatusNoContent)
	})
	f.Fuzz(func(t *testing.T, p string) {
		u, err := url.ParseRequestURI("/x" + p)
		if err != nil || !urlform.IsCanonicalPath(u) {
			return
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, &http.Request{Method: http.MethodGet, URL: u, Host: "app.example"})
		if rec.Code != http.StatusNoContent && rec.Header().Get("Location") != u.Path+"/" && strings.Count(u.Path, "/") > 1 {
			t.Errorf("ServeMux answers %q with %d to %q, want it routed as written", u, rec.Code, rec.Header().Get("Location"))
		}
		if first, _, _ := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/"); rec.Code == http.StatusNoContent && rec.Header().Get("First") != url.PathEscape(first) {
			t.Errorf("ServeMux reads the first segment of %q as %q, u.Path shows %q", u, rec.Header().Get("First"), first)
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
	for host, want := range map[string]urlform.HostnameReason{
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
