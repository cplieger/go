package httpwire_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// cacheHandler sets cc, when given, then answers what the request's Want
// header names: a 304, a 404 it writes itself, a catalog refusal, else a
// 200 with an ETag.
func cacheHandler(cc string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if cc != "" {
			w.Header().Set("Cache-Control", cc)
		}
		switch r.Header.Get("Want") {
		case "304":
			w.Header().Set("ETag", `"v1"`)
			w.WriteHeader(http.StatusNotModified)
		case "404":
			w.WriteHeader(http.StatusNotFound)
		case "error":
			httpwire.NewCatalog().WriteError(w, r, &httpwire.Error{Code: "not_found", Message: "gone"})
		default:
			w.Header().Set("ETag", `"v1"`)
			w.Header().Set("Content-Type", "image/webp")
			_, _ = w.Write([]byte("RIFF"))
		}
	}
}

func cacheAPI(t *testing.T, cacheable bool, h http.HandlerFunc) *httpwire.API {
	t.Helper()
	tb := conditionalTable()
	tb.Endpoints[0].Cacheable, tb.Endpoints[1].Cacheable = cacheable, cacheable
	api, err := httpwire.New(tb, []httpwire.Binding{
		httpwire.BindRaw("poster.get", h), httpwire.BindRaw("poster.plain", h),
	}, httpwire.WithSchema(conditionalDoc(t)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return api
}

// RFC 9111 section 5.2.2.5: no-store keeps every cache from storing the
// answer; only a Cacheable row's own successes may say otherwise.
func TestCachePolicy(t *testing.T) {
	const kept = "private, max-age=86400"
	for name, tc := range map[string]struct {
		cacheable  bool
		path, set  string
		want, cc   string
		wantStatus int
	}{
		"a cacheable 200 keeps the handler's":          {true, "/api/poster", kept, "", kept, http.StatusOK},
		"a cacheable 304 keeps the handler's":          {true, "/api/poster", kept, "304", kept, http.StatusNotModified},
		"a cacheable 200 setting none":                 {true, "/api/poster", "", "", "private, no-cache", http.StatusOK},
		"a cacheable 304 setting none":                 {true, "/api/poster", "", "304", "private, no-cache", http.StatusNotModified},
		"a handler's 404 on a cacheable row":           {true, "/api/poster", kept, "404", "no-store", http.StatusNotFound},
		"a catalog refusal on a cacheable row":         {true, "/api/poster", kept, "error", "no-store", http.StatusNotFound},
		"a conditional 200 not cacheable":              {false, "/api/poster", "public, max-age=60", "", "no-store", http.StatusOK},
		"a conditional 304 not cacheable":              {false, "/api/poster", "public, max-age=60", "304", "no-store", http.StatusNotModified},
		"a conditional 200 not cacheable setting none": {false, "/api/poster", "", "", "no-store", http.StatusOK},
		"a conditional 304 not cacheable setting none": {false, "/api/poster", "", "304", "no-store", http.StatusNotModified},
		"a private download":                           {false, "/api/plain", "max-age=3600", "", "no-store", http.StatusOK},
		"a cacheable download setting none":            {true, "/api/plain", "", "", "private, no-cache", http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			api := cacheAPI(t, tc.cacheable, cacheHandler(tc.set))
			r := httptest.NewRequest(http.MethodGet, tc.path, nil)
			r.Header.Set("Want", tc.want)
			if tc.want == "304" {
				r.Header.Set("If-None-Match", `"v1"`)
			}
			rec := httptest.NewRecorder()
			api.ServeHTTP(rec, r)
			if rec.Code != tc.wantStatus || rec.Header().Get("Cache-Control") != tc.cc {
				t.Errorf("answer %d Cache-Control %q, want %d %q", rec.Code, rec.Header().Get("Cache-Control"), tc.wantStatus, tc.cc)
			}
		})
	}
}

// cachingMiddleware is an app's middleware setting a cacheable policy the
// binder must override.
func cachingMiddleware(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=60")
		h.ServeHTTP(w, r)
	})
}

func TestJSONAndRefusalsAreNoStore(t *testing.T) {
	api := cachingMiddleware(newCase(t).mustBuild(t))
	version := httpwire.WireVersion(apiDoc(t))
	start := func(key string) *http.Request {
		return request(http.MethodPost, "/api/jobs", `{"kind":"x"}`, "Idempotency-Key", key, "Wire-Version", version)
	}
	answer(api, start(testKey("cache")))
	for name, tc := range map[string]struct {
		r      *http.Request
		status int
	}{
		"a JSON 200":       {request(http.MethodGet, "/api/jobs/abc", ""), http.StatusOK},
		"a JSON 204":       {request(http.MethodPatch, "/api/settings", `{"name":"x"}`, "If-Match", fixtureIfMatch), http.StatusNoContent},
		"a replay":         {start(testKey("cache")), http.StatusAccepted},
		"a 404":            {request(http.MethodGet, "/api/nope", ""), http.StatusNotFound},
		"a 405":            {request(http.MethodDelete, "/api/jobs", ""), http.StatusMethodNotAllowed},
		"a wire_mismatch":  {request(http.MethodPost, "/api/jobs", `{"kind":"x"}`, "Idempotency-Key", testKey("w"), "Wire-Version", "0123456789abcdef"), http.StatusConflict},
		"an over-cap body": {request(http.MethodPost, "/api/jobs", `{"kind":"`+strings.Repeat("x", 70<<10)+`"}`, "Idempotency-Key", testKey("big"), "Wire-Version", version), http.StatusRequestEntityTooLarge},
	} {
		t.Run(name, func(t *testing.T) {
			rec := answer(api, tc.r)
			if rec.Code != tc.status || rec.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("answer %d Cache-Control %q, want %d no-store", rec.Code, rec.Header().Get("Cache-Control"), tc.status)
			}
		})
	}
}

func TestWriteErrorIsNoStore(t *testing.T) {
	rec := httptest.NewRecorder()
	rec.Header().Set("Cache-Control", "public, max-age=60")
	httpwire.NewCatalog().WriteError(rec, nil, &httpwire.Error{Code: "not_found", Message: "gone"})
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}

func TestDeriveRefusesCacheable(t *testing.T) {
	runRefusals(t, map[string]refusal{
		"cacheable on a JSON row":  {edit("jobs.get", func(e *httpwire.Endpoint) { e.Cacheable = true }), []string{`row "jobs.get"`, "Cacheable"}},
		"cacheable on a Raw write": {edit("archive.export", func(e *httpwire.Endpoint) { e.Cacheable = true }), []string{`row "archive.export"`, "Cacheable"}},
		"cacheable on a mount row": {edit("auth.keys", func(e *httpwire.Endpoint) { e.Cacheable = true }), []string{`row "auth.keys"`, "Cacheable"}},
	})
}
