package httpserver_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cplieger/go/httpserver/v3"
)

// FuzzValidRequestID pins the request-id charset trust boundary: for ANY input,
// if ValidRequestID accepts it then its length is in 1..64 and every byte is in
// [A-Za-z0-9_-]. This is a strong security invariant, not a crash-only target —
// it guarantees no CR/LF, control byte, space, or other injection content can
// ever pass the validator and reach an echoed response header or a log line.
// The seed corpus is deliberately hardened with valid-charset-plus-one-control
// bytes (a\nb, a\rb, a\tb, "a b") so a narrow validator loosening is caught on
// every deterministic PR run, not only under coverage-guided fuzzing.
func FuzzValidRequestID(f *testing.F) {
	for _, s := range []string{
		"", "a", "abc-123_XYZ", "bad id", "a\r\nX-Evil: 1", "café",
		strings.Repeat("a", 64), strings.Repeat("a", 65),
		"a:b", "a/b", "\x00\x01", "a\nb", "a\rb", "a\tb", "a b",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if id, ok := httpserver.RequestID(s); ok != httpserver.ValidRequestID(s) || ok && id != s || !ok && id != "" {
			t.Fatalf("RequestID(%q) = %q, %v; want the same id, or none", s, id, ok)
		}
		if !httpserver.ValidRequestID(s) {
			return
		}
		if len(s) < 1 || len(s) > 64 {
			t.Fatalf("accepted id %q with out-of-range length %d", s, len(s))
		}
		for i := range len(s) {
			c := s[i]
			ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
				(c >= '0' && c <= '9') || c == '_' || c == '-'
			if !ok {
				t.Fatalf("accepted id %q contains disallowed byte %q", s, c)
			}
		}
	})
}

// FuzzLogging_echoedIDIsAlwaysValid drives the middleware end-to-end and
// asserts the security invariant that the echoed X-Request-ID is a valid id for
// ANY inbound header bytes: a header-splitting / log-forging value never
// round-trips onto the response. When the inbound id fails ValidRequestID,
// Logging must mint a fresh valid id rather than echo the untrusted input.
func FuzzLogging_echoedIDIsAlwaysValid(f *testing.F) {
	for _, s := range []string{
		"", "inbound-123", "bad id!!", "abc\r\nX-Evil: 1",
		strings.Repeat("a", 65), "\x00\x01", "café",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, inbound string) {
		next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
		h := httpserver.Logging(httpserver.WithLogger(discardLogger()))(next)
		hdr := http.Header{}
		hdr.Set(httpserver.HeaderRequestID, inbound)
		rr := serve(h, http.MethodGet, "/x", hdr)
		echoed := rr.Header().Get(httpserver.HeaderRequestID)
		if !httpserver.ValidRequestID(echoed) {
			t.Fatalf("inbound %q produced echoed id %q that is not a valid request id", inbound, echoed)
		}
		if strings.ContainsAny(echoed, "\r\n") {
			t.Fatalf("echoed id %q contains CR/LF for inbound %q", echoed, inbound)
		}
	})
}

// FuzzWithTemplatePathsUnder_neverLogsAPathUnderADeclaredPrefix holds that a
// path under the declared prefix records only a registered template or the
// prefix's "(unmatched)" marker, so no client bytes, and with them a token,
// reach the log (CWE-532). A path outside the prefix records unchanged.
func FuzzWithTemplatePathsUnder_neverLogsAPathUnderADeclaredPrefix(f *testing.F) {
	const prefix = "/api/sessions/"
	for _, seed := range []string{
		"/", "/healthz", "/api/sessions", "/api/sessions/events",
		prefix, prefix + "abc", prefix + "abc/title", prefix + "abc/",
		prefix + "/title", prefix + "abc/extra/title", prefix + "abc\nx",
		prefix + "abc%2f..%2f", prefix + "abc?x=1", "/api/sessionsx/abc",
		prefix + "abc/title/extra", prefix + "..", prefix + "abc/{id}",
	} {
		f.Add(seed)
	}

	// Every pattern on the mux plus the marker: no value here holds client bytes.
	// Patterns outside the prefix are allowed because ServeMux cleans
	// "/api/sessions//title" onto the subtree and "/api/sessions/.." onto "/".
	allowed := map[string]bool{
		"/":                    true,
		prefix:                 true,
		prefix + "{id}":        true,
		prefix + "{id}/title":  true,
		prefix + "events":      true,
		prefix + "(unmatched)": true,
	}

	f.Fuzz(func(t *testing.T, path string) {
		// Built as a struct literal, not httptest.NewRequest, which panics on
		// target strings a fuzzer generates. The policy reads only URL.Path and
		// Pattern, and routing populates the latter.
		if !strings.HasPrefix(path, "/") {
			t.Skip("not a request path")
		}
		logCap := &captureHandler{}
		h := httpserver.Logging(httpserver.WithLogger(slog.New(logCap)), httpserver.WithTemplatePathsUnder(prefix))(nestedSessionMux())

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://x", nil)
		req.URL.Path = path
		h.ServeHTTP(httptest.NewRecorder(), req)

		recs := logCap.snapshot()
		if len(recs) != 1 {
			t.Fatalf("got %d log records for %q, want exactly 1", len(recs), path)
		}
		got, _ := attrsOf(recs[0])["path"].(string)

		if !strings.HasPrefix(path, prefix) {
			// The cap applies to this branch (the option returns a path outside
			// every declared prefix unchanged, so the recorded value is client
			// bytes), so "unchanged" means unchanged-up-to-the-bound.
			if len(path) <= 512 {
				if got != path {
					t.Errorf("path %q outside the declared prefix logged as %q, want it unchanged", path, got)
				}
				return
			}
			kept, ok := strings.CutSuffix(got, "...(truncated)")
			if !ok || !strings.HasPrefix(path, kept) || len(kept) > 512 {
				t.Errorf("over-cap path outside the declared prefix (%d bytes) logged as %q, want a prefix of it cut at 512 bytes plus the marker", len(path), got)
			}
			return
		}
		if !allowed[got] {
			t.Errorf("path %q under the declared prefix logged as %q, want a registered template or the unmatched marker; any other value carries client-supplied bytes into the access log", path, got)
		}
	})
}

// FuzzLogging_loggedPathIsBounded pins the access log's path bound for both
// resolutions that record client bytes, the raw default and a WithPathFunc
// return: the value never exceeds the cap plus the marker, a valid-UTF-8 input
// stays valid UTF-8 (the cut never splits a rune), no line break is left, and a
// within-cap input is recorded byte for byte but for those.
func FuzzLogging_loggedPathIsBounded(f *testing.F) {
	const (
		pathCap = 512
		marker  = "...(truncated)"
	)
	for _, seed := range []string{
		"", "/", "/api/thing", "/caf\u00e9", "/\U0001D11E",
		strings.Repeat("/a", 400),
		"/" + strings.Repeat("a", pathCap-1),   // exactly at the cap
		"/" + strings.Repeat("a", pathCap),     // one byte over
		"/" + strings.Repeat("a", pathCap*4),   // far over
		"/" + strings.Repeat("caf\u00e9", 200), // multi-byte runes across the cut
		"/" + strings.Repeat("a", pathCap-1) + "\u00e9x",
		"/" + strings.Repeat("a", pathCap-2) + "\u20acx",
		"/" + strings.Repeat("a", pathCap-2) + "\U0001D11Ex",
		"/\xff\xfe" + strings.Repeat("a", pathCap), // invalid UTF-8, over the cap
		"/a\nb", "/a\r\nb", "/" + strings.Repeat("\n", pathCap), "/a\x00b",
	} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, path string) {
		// Both resolutions, checked with the same invariants: a caller who
		// installs a path policy must not be able to opt out of the floor.
		for _, tc := range []struct {
			name string
			opts []httpserver.LogOption
		}{
			{"raw path", nil},
			{"caller transform", []httpserver.LogOption{
				httpserver.WithPathFunc(func(r *http.Request) string { return r.URL.Path }),
			}},
		} {
			logCap := &captureHandler{}
			opts := append([]httpserver.LogOption{httpserver.WithLogger(slog.New(logCap))}, tc.opts...)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://x", nil)
			req.URL.Path = path
			httpserver.Logging(opts...)(okHandler()).ServeHTTP(httptest.NewRecorder(), req)

			recs := logCap.snapshot()
			if len(recs) != 1 {
				t.Fatalf("%s: got %d log records, want exactly 1", tc.name, len(recs))
			}
			got, _ := attrsOf(recs[0])["path"].(string)

			if len(got) > pathCap+len(marker) {
				t.Errorf("%s: input of %d bytes logged as %d bytes, want at most %d",
					tc.name, len(path), len(got), pathCap+len(marker))
			}
			if utf8.ValidString(path) && !utf8.ValidString(got) {
				t.Errorf("%s: valid-UTF-8 input of %d bytes logged as invalid UTF-8 (a rune was split)",
					tc.name, len(path))
			}
			if strings.ContainsAny(got, "\r\n") {
				t.Errorf("%s: %q has a line break", tc.name, got)
			}
			if want := strings.NewReplacer("\n", `\n`, "\r", `\r`).Replace(path); len(want) <= pathCap && got != want {
				// The one documented exception: an EMPTY return from a path
				// policy is the policy's failure signal, and fail-closed
				// coercion is older and more important than this bound.
				if tc.name != "caller transform" || path != "" {
					t.Errorf("%s: within-cap input %q logged as %q, want %q", tc.name, path, got, want)
				}
			}
		}
	})
}

// FuzzRouteMetricLabels_methodIsAlwaysAPermittedLabel pins the method label to
// its ten values for any request method, whatever the pattern: net/http checks
// only a method's charset, and an unbounded label domain exhausts memory in
// every scraper (CWE-770), reachable unauthenticated because the hook fires
// outside every auth gate. A "/" catch-all must be as bounded as no pattern.
func FuzzRouteMetricLabels_methodIsAlwaysAPermittedLabel(f *testing.F) {
	for _, m := range []string{
		"", "GET", "HEAD", "POST", "PUT", "DELETE", "CONNECT", "OPTIONS",
		"TRACE", "PATCH", "get", "Get", "gEt", "GETX", "GE", "PROPFIND",
		"PURGE", "M!#$%&'*+-.^_`|~", "GET ", " GET", "GET\tHEAD", "GET\r\nX",
		strings.Repeat("M", 25), strings.Repeat("M", 4096), "café", "\x00",
	} {
		f.Add(m)
	}

	permitted := map[string]bool{
		http.MethodGet: true, http.MethodHead: true, http.MethodPost: true,
		http.MethodPut: true, http.MethodDelete: true, http.MethodConnect: true,
		http.MethodOptions: true, http.MethodTrace: true, http.MethodPatch: true,
		"other": true,
	}

	f.Fuzz(func(t *testing.T, m string) {
		// Built as a struct literal rather than httptest.NewRequest, which
		// validates the method and panics on inputs a real request line carries.
		for _, pattern := range []string{
			"", "/", "/api/sessions/", "GET /beat/{id}", "GET example.com/beat/{id}",
		} {
			r := &http.Request{Method: m, Pattern: pattern, URL: &url.URL{Path: "/x"}}
			method, path := httpserver.RouteMetricLabelsForTest(r)
			if !permitted[method] {
				t.Fatalf("method %q with pattern %q produced label %q, which is outside the ten permitted values",
					m, pattern, method)
			}
			// The path label owes nothing to the method, so it must stay a
			// server-registered pattern or the fixed marker no matter what
			// arrives on the request line.
			wantPath := pattern
			if pattern == "" {
				wantPath = "unmatched"
			} else if _, template, ok := strings.Cut(pattern, " "); ok {
				wantPath = template
			}
			if path != wantPath {
				t.Fatalf("method %q with pattern %q produced path label %q, want %q",
					m, pattern, path, wantPath)
			}
		}
	})
}
