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

func cacheAPI(t *testing.T, h http.HandlerFunc) *httpwire.API {
	t.Helper()
	tb := conditionalTable()
	api, err := httpwire.New(tb, []httpwire.Binding{
		httpwire.BindRaw("poster.get", h), httpwire.BindRaw("poster.plain", h),
	}, httpwire.WithSchema(conditionalDoc(t)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return api
}

// RFC 9111 section 5.2.2.5: no-store keeps every cache from storing the
// answer, whatever Cache-Control a handler sets, a 304 included.
func TestCachePolicy(t *testing.T) {
	const kept = "private, max-age=86400"
	for name, tc := range map[string]struct {
		path, set  string
		want       string
		wantStatus int
	}{
		"a conditional 200":              {"/api/poster", "public, max-age=60", "", http.StatusOK},
		"a conditional 304":              {"/api/poster", "public, max-age=60", "304", http.StatusNotModified},
		"a conditional 200 setting none": {"/api/poster", "", "", http.StatusOK},
		"a conditional 304 setting none": {"/api/poster", "", "304", http.StatusNotModified},
		"a handler's 404":                {"/api/poster", kept, "404", http.StatusNotFound},
		"a catalog refusal":              {"/api/poster", kept, "error", http.StatusNotFound},
		"a private download":             {"/api/plain", "max-age=3600", "", http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			api := cacheAPI(t, cacheHandler(tc.set))
			r := httptest.NewRequest(http.MethodGet, tc.path, nil)
			r.Header.Set("Want", tc.want)
			if tc.want == "304" {
				r.Header.Set("If-None-Match", `"v1"`)
			}
			rec := httptest.NewRecorder()
			api.ServeHTTP(rec, r)
			if got := rec.Header().Values("Cache-Control"); rec.Code != tc.wantStatus || len(got) != 1 || got[0] != "no-store" {
				t.Errorf("answer %d Cache-Control %q, want %d [no-store]", rec.Code, got, tc.wantStatus)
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

// Cacheable is not served by this dev tag: Derive refuses it on every row,
// a Public Raw GET included.
func TestDeriveRefusesCacheable(t *testing.T) {
	runRefusals(t, map[string]refusal{
		"cacheable on a JSON row":           {edit("jobs.get", func(e *httpwire.Endpoint) { e.Cacheable = true }), []string{`row "jobs.get"`, "Cacheable", "AL8"}},
		"cacheable on a Public Raw GET row": {edit("auth.sso", func(e *httpwire.Endpoint) { e.Cacheable = true }), []string{`row "auth.sso"`, "Cacheable", "AL8"}},
	})
	tb := conditionalTable()
	tb.Endpoints[0].Cacheable = true
	if _, err := httpwire.Derive(tb, nil); err == nil || !strings.Contains(err.Error(), "Cacheable") {
		t.Errorf("Derive = %v, want Cacheable refused on a Public Raw GET row", err)
	}
}
