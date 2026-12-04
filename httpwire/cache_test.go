package httpwire_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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

// A Cacheable row's answers carry no Account-Hint, since a cache hands
// them to every account, and its 2xx and 304 keep their policy; its
// refusals and a success setting a cookie are no-store (RFC 9111 section
// 3), and every answer of another row carries the hint.
func TestACacheableSuccessCarriesNoHint(t *testing.T) {
	const kept = "private, max-age=86400"
	for name, tc := range map[string]struct {
		cacheable bool
		want, cc  string
		cookie    bool
		hint      bool
	}{
		"a cacheable 200":               {true, "", kept, false, false},
		"a cacheable 304":               {true, "304", kept, false, false},
		"a cacheable refusal":           {true, "error", "no-store", false, false},
		"a cacheable 200 with a cookie": {true, "", "no-store", true, false},
		"a 200 not cacheable":           {false, "", "no-store", false, true},
	} {
		t.Run(name, func(t *testing.T) {
			h := cacheHandler(kept)
			if tc.cookie {
				inner := h
				h = func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Set-Cookie", "seen=1")
					inner(w, r)
				}
			}
			r := httptest.NewRequest(http.MethodGet, "/api/poster", nil)
			r.Header.Set("Want", tc.want)
			if tc.want == "304" {
				r.Header.Set("If-None-Match", `"v1"`)
			}
			rec := httptest.NewRecorder()
			cacheAPI(t, tc.cacheable, h).ServeHTTP(rec, r)
			if got := rec.Header().Get("Cache-Control"); got != tc.cc {
				t.Errorf("Cache-Control = %q, want %q", got, tc.cc)
			}
			if got := rec.Header().Values("Account-Hint"); tc.hint != (len(got) == 1 && got[0] == `""`) || !tc.hint && got != nil {
				t.Errorf("Account-Hint = %q, want it %v", got, tc.hint)
			}
		})
	}
}

// countingGuard counts the requests it is asked about, admitting each as
// the session its Cookie names.
type countingGuard struct {
	fixtureGuard
	calls *atomic.Int64
}

func (g countingGuard) Wrap(_ *httpwire.Endpoint, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { g.calls.Add(1); next.ServeHTTP(w, r) })
}

func (g countingGuard) AccountHint(r *http.Request) (string, bool) {
	g.calls.Add(1)
	c, err := r.Cookie("sid")
	if err != nil {
		return "", false
	}
	return c.Value, true
}

// A Cacheable row answers every account alike, since a cache hands its
// answer to each: the guard is never asked, the handler sees no Cookie,
// Authorization or scheme header, and two accounts read the same bytes
// with no Account-Hint.
func TestACacheableRowAnswersEveryAccountAlike(t *testing.T) {
	tb := conditionalTable()
	tb.Endpoints[0].Cacheable = true
	tb.Schemes = []httpwire.Scheme{{Name: "key", Kind: httpwire.SchemeAPIKeyHeader, Param: "X-Api-Key"}}
	h := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Content-Type", "image/webp")
		_, _ = w.Write([]byte("poster " + r.Header.Get("Cookie") + r.Header.Get("Authorization") + r.Header.Get("X-Api-Key")))
	}
	var calls atomic.Int64
	api, err := httpwire.New(tb, []httpwire.Binding{httpwire.BindRaw("poster.get", http.HandlerFunc(h)), httpwire.BindRaw("poster.plain", http.HandlerFunc(h))},
		httpwire.WithSchema(withAPIKeyScheme(t, conditionalDoc(t))), httpwire.WithGuard(countingGuard{calls: &calls}))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	var bodies []string
	for _, account := range []string{"YWNjb3VudGFhY2NvdW50YWFj", "YWNjb3VudGJhY2NvdW50YmFj"} {
		r := request(http.MethodGet, "/api/poster", "", "Cookie", "sid="+account, "Authorization", "Bearer "+account, "X-Api-Key", account,
			"Account-Expect", `"`+account+`"`)
		rec := answer(api, r)
		if rec.Code != http.StatusOK || rec.Header().Values("Account-Hint") != nil {
			t.Errorf("%s's read answered %d Account-Hint %q, want 200 with none", account, rec.Code, rec.Header().Values("Account-Hint"))
		}
		bodies = append(bodies, rec.Body.String())
	}
	if bodies[0] != "poster " || bodies[1] != bodies[0] {
		t.Errorf("the two accounts read %q, want the same bytes, built from no credential", bodies)
	}
	if calls.Load() != 0 {
		t.Errorf("the guard was asked %d times, want none", calls.Load())
	}
}

// Derive refuses Cacheable on a row that is not Public, whose answer
// differs by account.
func TestDeriveRefusesACacheableRowThatIsNotPublic(t *testing.T) {
	tb := conditionalTable()
	tb.Schemes = fixtureSchemes()
	tb.Endpoints[0].Cacheable, tb.Endpoints[0].Access = true, session
	if _, err := httpwire.Derive(tb, guardCodes); err == nil || !strings.Contains(err.Error(), "Public Raw GET") {
		t.Errorf("Derive = %v, want Cacheable refused on a Session row", err)
	}
}

// withAPIKeyScheme is doc declaring the X-Api-Key scheme the table offers.
func withAPIKeyScheme(t *testing.T, doc []byte) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(doc, &m); err != nil {
		t.Fatal(err)
	}
	m["components"] = map[string]any{"securitySchemes": map[string]any{"key": map[string]any{"type": "apiKey", "in": "header", "name": "X-Api-Key"}}}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
