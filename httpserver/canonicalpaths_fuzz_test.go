package httpserver_test

import (
	"bufio"
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v3"
)

// FuzzCanonicalPaths_refusesExactlyTheRule parses each request line as the
// server does and holds CanonicalPaths to the rule computed independently:
// refuse every request but an authority-form CONNECT (no path) whose escaped
// path ServeMux would clean, or one of whose segments url.PathUnescape
// decodes to "." or ".." or to a string holding "/" or "\". A refusal is the
// fixed 400 and never carries the path; a pass reaches the handler.
func FuzzCanonicalPaths_refusesExactlyTheRule(f *testing.F) {
	for _, p := range canonicalProbes {
		f.Add(p.method == http.MethodConnect, p.target)
	}
	f.Add(false, "/a/%2E%2e/b")
	f.Add(false, "/%2e%2e%2e")
	f.Add(false, "/a%2e")
	f.Add(false, "/files/..%2F..%2Fx")
	f.Add(false, "/files/a%2Fb")
	f.Add(false, "/files/a%5Cb")
	f.Add(false, "/files/a%2fb")
	f.Add(false, "/files/%252F")
	f.Add(true, "/files/a%2Fb")
	f.Fuzz(func(t *testing.T, connect bool, target string) {
		method := http.MethodGet
		if connect {
			method = http.MethodConnect
		}
		if strings.ContainsAny(target, " \r\n") {
			return
		}
		r, err := http.ReadRequest(bufio.NewReader(strings.NewReader(method + " " + target + " HTTP/1.1\r\nHost: x\r\n\r\n")))
		if err != nil {
			return
		}
		escaped := r.URL.EscapedPath()
		want := (!connect || escaped != "") && refusedByTheRule(escaped)
		reached := false
		rec := httptest.NewRecorder()
		httpserver.CanonicalPaths(nil)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true })).ServeHTTP(rec, r)
		if reached == want {
			t.Fatalf("%s %q (escaped path %q): reached the handler %v, want %v", method, target, escaped, reached, !want)
		}
		if !want {
			return
		}
		if rec.Code != http.StatusBadRequest || !bytes.Contains(rec.Body.Bytes(), []byte(`"non_canonical_path"`)) {
			t.Fatalf("%q: status %d body %s, want 400 non_canonical_path", target, rec.Code, rec.Body)
		}
		if strings.Contains(escaped, "/") && bytes.Contains(rec.Body.Bytes(), []byte(escaped)) {
			t.Fatalf("%q: the answer echoes the path: %s", target, rec.Body)
		}
	})
}

func refusedByTheRule(escaped string) bool {
	if _, canonical := httpserver.CanonicalRequestPath(escaped); !canonical {
		return true
	}
	for seg := range strings.SplitSeq(escaped, "/") {
		if d, err := url.PathUnescape(seg); err == nil && strings.Contains(seg, "%") && (d == "." || d == ".." || strings.ContainsAny(d, `/\`)) {
			return true
		}
	}
	return false
}
