package httpserver_test

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v3"
)

// FuzzCanonicalPaths_refusesExactlyTheRule parses each request line as the
// server does and holds CanonicalPaths to the rule computed independently,
// on the path as the request line spells it: refuse every request but an
// authority-form CONNECT (no path) whose spelled path is not the escaped path
// ServeMux routes, or which ServeMux would clean, or one of whose segments
// url.PathUnescape decodes to "." or ".." or to a string holding "/" or "\".
// A refusal is the fixed 400 and never carries the path; a pass reaches the
// handler.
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
	f.Add(false, "/files/a%2Fb{")
	f.Add(false, "/files/a%5Cb|")
	f.Add(false, "http://x/files/a%2Fb^")
	f.Add(false, "http:/files/a%2Fb")
	f.Add(true, "probe.test:443/docs")
	f.Add(true, "0/")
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
		spelled := spelledPath(connect, r.RequestURI)
		want := (!connect || escaped != "") && (spelled != escaped || refusedByTheRule(spelled))
		reached := false
		rec := httptest.NewRecorder()
		httpserver.CanonicalPaths(nil)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true })).ServeHTTP(rec, r)
		if reached == want {
			t.Fatalf("%s %q (escaped path %q): reached the handler %v, want %v", method, target, escaped, reached, !want)
		}
		if !want {
			return
		}
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%q: status %d body %s, want 400 non_canonical_path", target, rec.Code, rec.Body)
		}
		wantFixedRefusal(t, rec.Body.Bytes())
	})
}

// spelledPath is the path of a request target as the request line spells it:
// an origin-form target up to its query, and an absolute-form one past its
// scheme and any authority. A CONNECT target with no leading slash is an
// authority, which net/http reads as one after "http://".
func spelledPath(connect bool, target string) string {
	target, _, _ = strings.Cut(target, "?")
	if strings.HasPrefix(target, "/") {
		return target
	}
	if connect {
		target = "http://" + target
	}
	_, rest, ok := strings.Cut(target, ":")
	if !ok {
		return ""
	}
	if after, ok := strings.CutPrefix(rest, "//"); ok {
		if i := strings.IndexByte(after, '/'); i >= 0 {
			return after[i:]
		}
		return ""
	}
	return rest
}

// refusedByTheRule is the rule on a spelled path, its cleaning verdict taken
// from net/http's cleanPath (path.Clean with a non-root trailing slash put
// back) rather than from CanonicalRequestPath.
func refusedByTheRule(escaped string) bool {
	clean := path.Clean(escaped)
	if strings.HasSuffix(escaped, "/") && clean != "/" {
		clean += "/"
	}
	if !strings.HasPrefix(escaped, "/") || clean != escaped {
		return true
	}
	for seg := range strings.SplitSeq(escaped, "/") {
		if d, err := url.PathUnescape(seg); err == nil && strings.Contains(seg, "%") && (d == "." || d == ".." || strings.ContainsAny(d, `/\`)) {
			return true
		}
	}
	return false
}
