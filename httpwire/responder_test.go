package httpwire_test

import (
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
)

// versionOf is the Wire-Version api's own answers carry.
func versionOf(t *testing.T, api *httpwire.API, prefix string) string {
	t.Helper()
	v := serve(api, http.MethodGet, prefix+"/no-such-row", "").Header().Get("Wire-Version")
	if v == "" {
		t.Fatal("the API's own not_found carries no Wire-Version")
	}
	return v
}

// checkListenerAnswer holds rec to the envelope of code at the catalog's
// status, with the request id in the body and the header, no-store, and
// Wire-Version version, or none for "", read from the fields sent with the
// status, so a field changed after it was written does not count.
func checkListenerAnswer(t *testing.T, c *httpwire.Catalog, rec *httptest.ResponseRecorder, code errcode.Code, version string) {
	t.Helper()
	spec, _ := c.Lookup(code)
	env := envelopeOf(t, rec)
	if rec.Code != spec.Status || env.Code != code {
		t.Errorf("answered %d %s, want %d %s", rec.Code, env.Code, spec.Status, code)
	}
	sent := rec.Result().Header
	if vs := sent.Values("Wire-Version"); version == "" && vs != nil || version != "" && !slices.Equal(vs, []string{version}) {
		t.Errorf("Wire-Version %q, want %q", vs, version)
	}
	if id := sent.Get(httpserver.HeaderRequestID); id == "" || id != env.RequestID {
		t.Errorf("X-Request-Id %q, the envelope's request_id %q", id, env.RequestID)
	}
	if cc := sent.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control %q, want no-store", cc)
	}
}

// Every refusal a writer in front of an API writes through api.Responder()
// carries the API's Wire-Version, as its rows' answers do, and every code
// those writers answer before routing is in every row's union, so a
// generated client's switch over a row's codes reads it as the code.
func TestTheListenerWritersAnswerWithTheAPIsWireVersion(t *testing.T) {
	api := newCase(t).mustBuild(t)
	c := api.Table().Catalog
	version := versionOf(t, api, "/api")
	respond := api.Responder()
	panics := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("a fault in front of the rows") })
	quiet := slog.New(slog.DiscardHandler)
	for name, tc := range map[string]struct {
		h      http.Handler
		target string
		code   errcode.Code
	}{
		"CanonicalPaths, an encoded slash": {httpserver.CanonicalPaths(respond)(api), "/api/jobs/a%2Fb", httpwire.CodeNonCanonicalPath},
		"CanonicalPaths, a dot segment":    {httpserver.CanonicalPaths(respond)(api), "/api/jobs/../jobs", httpwire.CodeNonCanonicalPath},
		"LoopbackOnly":                     {httpserver.LoopbackOnly(httpserver.WithLoopbackResponder(respond))(api), "/api/jobs", httpwire.CodeLoopbackOnly},
		"Recoverer":                        {httpserver.Recoverer(httpserver.WithRecoverResponder(respond), httpserver.WithRecoverLogger(quiet))(panics), "/api/jobs", httpwire.CodeInternalError},
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			tc.h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.target, nil))
			checkListenerAnswer(t, c, rec, tc.code, version)
		})
	}
	for _, code := range httpserver.PreRouteCodes() {
		t.Run(string(code), func(t *testing.T) {
			rec := httptest.NewRecorder()
			respond(rec, httptest.NewRequest(http.MethodPost, "/api/jobs", nil), http.StatusTeapot, code, "refused in front of the rows")
			checkListenerAnswer(t, c, rec, code, version)
			for _, ep := range api.Table().Endpoints {
				if !slices.Contains(ep.Errors, code) {
					t.Errorf("row %s: %s is not in its union %v", ep.Name, code, ep.Errors)
				}
			}
		})
	}
}

// changePasswordAPI is a document API under prefix that also serves
// /.well-known/change-password.
func changePasswordAPI(t *testing.T, prefix string) *httpwire.API {
	t.Helper()
	tb := documentTable(prefix)
	tb.Endpoints = append(tb.Endpoints, wellKnownRow("meta.change_password", http.MethodGet, "/.well-known/change-password"))
	bs := append(documentBindings(), bindHandler("meta.change_password", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "{}")
	})))
	api, err := httpwire.New(described(tb), bs, httpwire.WithSchema(documentDoc(prefix)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return api
}

// twoAPIs is a product API under /api and a second one under /b that also
// serves /.well-known/change-password, with their versions, which differ.
func twoAPIs(t *testing.T) (product, b *httpwire.API, pv, bv string) {
	t.Helper()
	product, b = documentAPI(t, "/api", documentDoc("/api")), changePasswordAPI(t, "/b")
	pv, bv = versionOf(t, product, "/api"), versionOf(t, b, "/b")
	if pv == bv {
		t.Fatalf("both APIs answer Wire-Version %q; the test needs two", pv)
	}
	return product, b, pv, bv
}

// On a listener whose mux mounts two APIs at what they claim and a probe
// beside them, CanonicalPaths' refusal carries the version of the API
// claiming the decoded path once cleaned, else as sent, and no mount runs.
func TestAListenerResponderNamesTheAPIClaimingTheCleanedPath(t *testing.T) {
	product, b, pv, bv := twoAPIs(t)
	c := product.Table().Catalog
	ran := false
	mounted := func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { ran = true; h.ServeHTTP(w, r) })
	}
	mux := http.NewServeMux()
	mux.Handle("/api/", mounted(product))
	mux.Handle("/b/", mounted(b))
	mux.Handle("/.well-known/change-password", mounted(b))
	mux.Handle("/healthz", mounted(http.NotFoundHandler()))
	for _, order := range [][]*httpwire.API{{product, b}, {b, product}} {
		listener := httpserver.CanonicalPaths(httpwire.ListenerResponder(c, order...))(mux)
		for _, tc := range []struct{ method, target, want string }{
			{http.MethodGet, "/x/../b/jobs", bv},
			{http.MethodGet, "/api/../b/jobs", bv},
			{http.MethodGet, "/api/%2e%2e/b/jobs", bv},
			{http.MethodGet, "//api/jobs", pv},
			{http.MethodGet, "/api/../elsewhere", pv},
			{http.MethodGet, "/x/../elsewhere", ""},
			{http.MethodGet, "/.well-known/./change-password", bv},
			// A decoded "/" is a boundary and a decoded "\" a byte of its
			// segment, as r.URL.Path holds them.
			{http.MethodGet, "/b%2Fjobs", bv},
			{http.MethodGet, "/b%5Cjobs", ""},
			{http.MethodGet, "/b/jobs/a%5Cb", bv},
			// A RawPath Go rebuilds ("|" may not stand in one) is judged and
			// named by its decoded path.
			{http.MethodGet, "/b%2Fx|y", bv},
			{http.MethodConnect, "/api/../b/jobs", bv},
		} {
			t.Run(tc.method+" "+tc.target, func(t *testing.T) {
				ran = false
				rec := httptest.NewRecorder()
				listener.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.target, nil))
				checkListenerAnswer(t, c, rec, httpwire.CodeNonCanonicalPath, tc.want)
				if ran {
					t.Error("a mount ran behind the refusal")
				}
			})
		}
	}
}

// A gate in front of the same mux refuses a canonical path under the
// version of the API claiming it, whatever order the APIs are listed in,
// and a path no API claims under none, the probe beside them included.
func TestAListenerResponderNamesTheAPIClaimingTheSentPath(t *testing.T) {
	product, b, pv, bv := twoAPIs(t)
	c := product.Table().Catalog
	for _, order := range [][]*httpwire.API{{product, b}, {b, product}} {
		respond := httpwire.ListenerResponder(c, order...)
		for target, want := range map[string]string{
			"/api":                          pv,
			"/api/jobs":                     pv,
			"/%61pi/jobs":                   pv,
			"/apiary":                       "",
			"/b":                            bv,
			"/b/":                           bv,
			"/b/jobs/%252F":                 bv,
			"/.well-known/change-password":  bv,
			"/.well-known/change-password/": "",
			"/.well-known/other":            "",
			"/healthz":                      "",
			"/":                             "",
		} {
			t.Run(target, func(t *testing.T) {
				rec := httptest.NewRecorder()
				h := httpserver.LoopbackOnly(httpserver.WithLoopbackResponder(respond))(http.NotFoundHandler())
				h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
				checkListenerAnswer(t, c, rec, httpwire.CodeLoopbackOnly, want)
			})
		}
	}
}

// A refusal is written through the catalog of the API claiming the path,
// so a code only that API's catalog holds answers there and is
// internal_error elsewhere.
func TestAListenerResponderWritesThroughTheClaimingAPIsCatalog(t *testing.T) {
	const bOnly errcode.Code = "b_only"
	tb := documentTable("/b")
	tb.Catalog = newCatalog(t, map[errcode.Code]httpwire.Spec{bOnly: {Status: http.StatusConflict, Remediation: "Retry once the b area is free."}})
	b, err := httpwire.New(described(tb), documentBindings(), httpwire.WithSchema(documentDoc("/b")))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	product := documentAPI(t, "/api", documentDoc("/api"))
	respond := httpwire.ListenerResponder(product.Table().Catalog, product, b)
	for target, want := range map[string]int{"/b/jobs": http.StatusConflict, "/api/jobs": http.StatusInternalServerError, "/elsewhere": http.StatusInternalServerError} {
		t.Run(target, func(t *testing.T) {
			rec := httptest.NewRecorder()
			respond(rec, httptest.NewRequest(http.MethodGet, target, nil), http.StatusTeapot, bOnly, "the b area is busy")
			if rec.Code != want {
				t.Errorf("answered %d, want %d", rec.Code, want)
			}
		})
	}
}

// An empty Prefix serves its listener alone and claims every rooted path;
// a request with no rooted path, an authority-form CONNECT, is no API's.
func TestAnEmptyPrefixClaimsEveryRootedPath(t *testing.T) {
	root := documentAPI(t, "", documentDoc(""))
	rv := versionOf(t, root, "")
	c := root.Table().Catalog
	for _, tc := range []struct{ method, target, want string }{
		{http.MethodGet, "/", rv},
		{http.MethodGet, "/anything/at/all", rv},
		{http.MethodGet, "/x/../y", rv},
		{http.MethodConnect, "example.com:443", ""},
	} {
		t.Run(tc.method+" "+tc.target, func(t *testing.T) {
			rec := httptest.NewRecorder()
			root.Responder()(rec, httptest.NewRequest(tc.method, tc.target, nil), http.StatusTeapot, httpwire.CodeHostNotAllowed, "not served")
			checkListenerAnswer(t, c, rec, httpwire.CodeHostNotAllowed, tc.want)
		})
	}
}

// A listener that serves no API answers the catalog's envelope with no
// Wire-Version, and a nil catalog or API panics at construction.
func TestAListenerResponderForNoAPI(t *testing.T) {
	c := newCatalog(t)
	rec := httptest.NewRecorder()
	httpwire.ListenerResponder(c)(rec, requestWithID(t, "req-1"), http.StatusTeapot, httpwire.CodeLoopbackOnly, "loopback only")
	checkListenerAnswer(t, c, rec, httpwire.CodeLoopbackOnly, "")
	for name, build := range map[string]func(){
		"nil catalog": func() { httpwire.ListenerResponder(nil) },
		"nil API":     func() { httpwire.ListenerResponder(c, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("ListenerResponder did not panic")
				}
			}()
			build()
		})
	}
}

// A refusal of a path no API serves carries no Wire-Version, whatever
// spelling of it a writer set before.
func TestAListenerResponderClearsAVersionNoAPIServes(t *testing.T) {
	b := documentAPI(t, "/b", documentDoc("/b"))
	for _, target := range []string{"/elsewhere", "/b/jobs"} {
		t.Run(target, func(t *testing.T) {
			rec := httptest.NewRecorder()
			rec.Header()["wire-version"] = []string{"stale"}
			rec.Header().Set("Wire-Version", "stale")
			b.Responder()(rec, httptest.NewRequest(http.MethodGet, target, nil), http.StatusTeapot, httpwire.CodeHostNotAllowed, "not served")
			var got []string
			for k, vs := range rec.Result().Header {
				if strings.EqualFold(k, "Wire-Version") {
					got = append(got, vs...)
				}
			}
			want := []string{versionOf(t, b, "/b")}
			if target == "/elsewhere" {
				want = nil
			}
			if !slices.Equal(got, want) {
				t.Errorf("Wire-Version %q, want %q", got, want)
			}
		})
	}
}

// Two APIs whose claims meet leave a path to two APIs, so ListenerResponder
// panics at construction, in either order; claims that only share leading
// bytes do not meet.
func TestAListenerResponderRefusesAPIsWhoseClaimsMeet(t *testing.T) {
	for name, apis := range map[string]func(*testing.T) []*httpwire.API{
		"one Prefix": func(t *testing.T) []*httpwire.API {
			return []*httpwire.API{documentAPI(t, "/api", documentDoc("/api")), documentAPI(t, "/api", documentDoc("/api"))}
		},
		"a Prefix under the other": func(t *testing.T) []*httpwire.API {
			return []*httpwire.API{documentAPI(t, "/api", documentDoc("/api")), documentAPI(t, "/api/admin", documentDoc("/api/admin"))}
		},
		"an empty Prefix beside another": func(t *testing.T) []*httpwire.API {
			return []*httpwire.API{documentAPI(t, "", documentDoc("")), documentAPI(t, "/b", documentDoc("/b"))}
		},
		"two empty Prefixes": func(t *testing.T) []*httpwire.API {
			return []*httpwire.API{documentAPI(t, "", documentDoc("")), documentAPI(t, "", documentDoc(""))}
		},
		"one /.well-known/ path": func(t *testing.T) []*httpwire.API {
			return []*httpwire.API{changePasswordAPI(t, "/a"), changePasswordAPI(t, "/c")}
		},
		"two spellings of one Prefix": func(t *testing.T) []*httpwire.API {
			return []*httpwire.API{documentAPI(t, "/b", documentDoc("/b")), documentAPI(t, "/%62", documentDoc("/%62"))}
		},
	} {
		list := apis(t)
		for _, order := range [][]*httpwire.API{list, {list[1], list[0]}} {
			t.Run(name, func(t *testing.T) {
				defer func() {
					if recover() == nil {
						t.Error("ListenerResponder did not panic")
					}
				}()
				httpwire.ListenerResponder(order[0].Table().Catalog, order...)
			})
		}
	}
	api, apiary := documentAPI(t, "/api", documentDoc("/api")), documentAPI(t, "/apiary", documentDoc("/apiary"))
	httpwire.ListenerResponder(api.Table().Catalog, api, apiary)
}

// A listener refusal clears every spelling of the owned fields a writer
// set before, as headers and as trailers, and drops them from the Trailer
// declaration, as a row's answer does, before it sends the status; the
// request's id is the context's, else a valid one the response holds under
// any spelling of the field, else a fresh one.
func TestAListenerResponderClearsTheOwnedFields(t *testing.T) {
	b := documentAPI(t, "/b", documentDoc("/b"))
	bv := versionOf(t, b, "/b")
	for _, tc := range []struct {
		name, target, ctxID, version string
		ids                          map[string]string // the response's id fields before the refusal
		wantID                       string            // "" for a fresh id
	}{
		{name: "context id, claimed", target: "/b/jobs", ctxID: "req-ctx", ids: map[string]string{"X-Request-Id": "req-set"}, wantID: "req-ctx", version: bv},
		{name: "context id, unclaimed", target: "/elsewhere", ctxID: "req-ctx", ids: map[string]string{"X-Request-Id": "req-set"}, wantID: "req-ctx"},
		{name: "set id, claimed", target: "/b/jobs", ids: map[string]string{"X-Request-Id": "req-set", "x-request-id": "stale!"}, wantID: "req-set", version: bv},
		{name: "set id, unclaimed", target: "/elsewhere", ids: map[string]string{"X-Request-Id": "req-set"}, wantID: "req-set"},
		{name: "lowercase id", target: "/b/jobs", ids: map[string]string{"x-request-id": "req-low"}, wantID: "req-low", version: bv},
		{name: "two ids", target: "/b/jobs", ids: map[string]string{"x-request-id": "req-one", "X-REQUEST-ID": "req-two"}, version: bv},
		{name: "no id", target: "/elsewhere"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.target, nil)
			if tc.ctxID != "" {
				r = r.WithContext(httpserver.WithRequestID(r.Context(), tc.ctxID))
			}
			rec := httptest.NewRecorder()
			h := rec.Header()
			h["wire-version"] = []string{"stale"}
			h["Trailer"] = []string{"Wire-Version, X-Other", "account-hint"}
			h[http.TrailerPrefix+"Wire-Version"] = []string{"stale"}
			h[http.TrailerPrefix+"x-request-id"] = []string{"stale"}
			h["Account-Hint"] = []string{"stale"}
			h["account-hint"] = []string{"stale"}
			h.Set("Cache-Control", "public")
			h.Set("X-App", "kept")
			for k, v := range tc.ids {
				h[k] = []string{v}
			}
			b.Responder()(rec, r, http.StatusTeapot, httpwire.CodeHostNotAllowed, "not served")
			checkListenerAnswer(t, b.Table().Catalog, rec, httpwire.CodeHostNotAllowed, tc.version)
			sent := rec.Result().Header
			id := sent.Get(httpserver.HeaderRequestID)
			if tc.wantID != "" && id != tc.wantID || tc.wantID == "" && slices.Contains(slices.Collect(maps.Values(tc.ids)), id) {
				t.Errorf("X-Request-Id %q, want %q (or a fresh one for \"\")", id, tc.wantID)
			}
			want := map[string][]string{
				"Trailer": {"X-Other"},
				http.CanonicalHeaderKey(httpserver.HeaderRequestID): {id},
				"Cache-Control": {"no-store"},
				"X-App":         {"kept"},
			}
			if tc.version != "" {
				want["Wire-Version"] = []string{tc.version}
			}
			for k, vs := range sent {
				name, _ := strings.CutPrefix(k, http.TrailerPrefix)
				owned := slices.ContainsFunc([]string{"Wire-Version", httpserver.HeaderRequestID, "Account-Hint", "Cache-Control"}, func(o string) bool { return strings.EqualFold(o, name) })
				if w, ok := want[k]; ok && !slices.Equal(vs, w) || !ok && (owned || k == "Trailer") {
					t.Errorf("%s: %q, want %q", k, vs, w)
				}
			}
			for k := range want {
				if _, ok := sent[k]; !ok {
					t.Errorf("%s was not sent", k)
				}
			}
		})
	}
}
