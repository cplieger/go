package httpwire_test

import (
	"io"
	"log/slog"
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
// Wire-Version version, or none for "".
func checkListenerAnswer(t *testing.T, c *httpwire.Catalog, rec *httptest.ResponseRecorder, code errcode.Code, version string) {
	t.Helper()
	spec, _ := c.Lookup(code)
	env := envelopeOf(t, rec)
	if rec.Code != spec.Status || env.Code != code {
		t.Errorf("answered %d %s, want %d %s", rec.Code, env.Code, spec.Status, code)
	}
	if vs := rec.Header().Values("Wire-Version"); version == "" && vs != nil || version != "" && !slices.Equal(vs, []string{version}) {
		t.Errorf("Wire-Version %q, want %q", vs, version)
	}
	if id := rec.Header().Get(httpserver.HeaderRequestID); id == "" || id != env.RequestID {
		t.Errorf("X-Request-Id %q, the envelope's request_id %q", id, env.RequestID)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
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

// A listener responder picks, for each refusal, the API serving the path,
// once cleaned and then as sent, by the longest Prefix or a /.well-known/
// row's path; a path no API serves is the catalog's, with no version.
func TestAListenerResponderPicksTheAPIServingThePath(t *testing.T) {
	product := documentAPI(t, "/api", documentDoc("/api"))
	admin := changePasswordAPI(t, "/api/admin")
	pv, av := versionOf(t, product, "/api"), versionOf(t, admin, "/api/admin")
	if pv == av {
		t.Fatalf("both APIs answer Wire-Version %q; the test needs two", pv)
	}
	c := product.Table().Catalog
	respond := httpwire.ListenerResponder(c, product, admin)
	for target, want := range map[string]string{
		"/api":                         pv,
		"/api/healthz":                 pv,
		"/api/admin/healthz":           av,
		"/api/administrators":          pv,
		"/.well-known/change-password": av,
		"/.well-known/other":           "",
		"/apiary":                      "",
		"/":                            "",
		"//api/admin/healthz":          av,
		"/x/../api/admin/healthz":      av,
		"/api/../elsewhere":            pv,
	} {
		t.Run(target, func(t *testing.T) {
			rec := httptest.NewRecorder()
			respond(rec, httptest.NewRequest(http.MethodGet, target, nil), http.StatusTeapot, httpwire.CodeNonCanonicalPath, "the path is not canonical")
			checkListenerAnswer(t, c, rec, httpwire.CodeNonCanonicalPath, want)
		})
	}
	// The order the APIs are listed in does not change the longest match.
	rec := httptest.NewRecorder()
	httpwire.ListenerResponder(c, admin, product)(rec, httptest.NewRequest(http.MethodGet, "/api/healthz", nil), 0, httpwire.CodeHostNotAllowed, "not served")
	checkListenerAnswer(t, c, rec, httpwire.CodeHostNotAllowed, pv)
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

// On a port with a root API beside a prefixed one, a refusal carries the
// Wire-Version of the API the decoded path belongs to once cleaned,
// whatever order the APIs are listed in.
func TestAListenerResponderPicksTheCleanedPathsAPI(t *testing.T) {
	root := documentAPI(t, "", documentDoc(""))
	b := documentAPI(t, "/b", documentDoc("/b"))
	rv, bv := versionOf(t, root, ""), versionOf(t, b, "/b")
	if rv == bv {
		t.Fatalf("both APIs answer Wire-Version %q; the test needs two", rv)
	}
	c := root.Table().Catalog
	for _, order := range [][]*httpwire.API{{root, b}, {b, root}} {
		respond := httpwire.ListenerResponder(c, order...)
		for target, want := range map[string]string{
			"/b/jobs":      bv,
			"/x/../b/jobs": bv,
			"/%62/jobs":    bv,
			"/b/../x/jobs": rv,
			"/bee":         rv,
			"/":            rv,
			// ServeMux keeps an escaped "/" inside its segment, so the
			// segment is "b/x", under no Prefix but the root's.
			"/b%2Fx/jobs": rv,
			"/b%2F/jobs":  rv,
		} {
			t.Run(target, func(t *testing.T) {
				rec := httptest.NewRecorder()
				respond(rec, httptest.NewRequest(http.MethodGet, target, nil), http.StatusTeapot, httpwire.CodeNonCanonicalPath, "the path is not canonical")
				checkListenerAnswer(t, c, rec, httpwire.CodeNonCanonicalPath, want)
			})
		}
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
			for k, vs := range rec.Header() {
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

// Two APIs claiming one Prefix or one /.well-known/ path leave no API to
// pick, so ListenerResponder panics at construction.
func TestAListenerResponderRefusesTwoAPIsServingOnePath(t *testing.T) {
	for name, apis := range map[string]func(*testing.T) []*httpwire.API{
		"one Prefix": func(t *testing.T) []*httpwire.API {
			return []*httpwire.API{documentAPI(t, "/api", documentDoc("/api")), documentAPI(t, "/api", documentDoc("/api"))}
		},
		"one empty Prefix": func(t *testing.T) []*httpwire.API {
			return []*httpwire.API{documentAPI(t, "", documentDoc("")), documentAPI(t, "", documentDoc(""))}
		},
		"one /.well-known/ path": func(t *testing.T) []*httpwire.API {
			return []*httpwire.API{changePasswordAPI(t, "/a"), changePasswordAPI(t, "/c")}
		},
		// ServeMux unescapes each segment before it matches, so "/%62"
		// and "/b" serve the same requests.
		"two spellings of one Prefix": func(t *testing.T) []*httpwire.API {
			return []*httpwire.API{documentAPI(t, "/b", documentDoc("/b")), documentAPI(t, "/%62", documentDoc("/%62"))}
		},
	} {
		t.Run(name, func(t *testing.T) {
			list := apis(t)
			defer func() {
				if recover() == nil {
					t.Error("ListenerResponder did not panic")
				}
			}()
			httpwire.ListenerResponder(list[0].Table().Catalog, list...)
		})
	}
}

// A listener refusal clears every spelling of the owned fields a writer
// set before, as headers and as trailers, and drops them from the Trailer
// declaration, as a row's answer does; the request's id is the one kept.
func TestAListenerResponderClearsTheOwnedFields(t *testing.T) {
	b := documentAPI(t, "/b", documentDoc("/b"))
	bv := versionOf(t, b, "/b")
	for _, tc := range []struct {
		target, ctxID, setID, wantID, version string
	}{
		{target: "/b/jobs", ctxID: "req-ctx", setID: "req-set", wantID: "req-ctx", version: bv},
		{target: "/elsewhere", ctxID: "req-ctx", setID: "req-set", wantID: "req-ctx"},
		{target: "/b/jobs", setID: "req-set", wantID: "req-set", version: bv},
		{target: "/elsewhere", setID: "req-set", wantID: "req-set"},
	} {
		t.Run(tc.target+" "+tc.wantID, func(t *testing.T) {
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
			h["x-request-id"] = []string{"stale"}
			h.Set(httpserver.HeaderRequestID, tc.setID)
			h.Set("Cache-Control", "public")
			b.Responder()(rec, r, http.StatusTeapot, httpwire.CodeHostNotAllowed, "not served")
			checkListenerAnswer(t, b.Table().Catalog, rec, httpwire.CodeHostNotAllowed, tc.version)
			want := map[string][]string{
				"Trailer": {"X-Other"},
				http.CanonicalHeaderKey(httpserver.HeaderRequestID): {tc.wantID},
				"Cache-Control": {"no-store"},
			}
			if tc.version != "" {
				want["Wire-Version"] = []string{tc.version}
			}
			for k, vs := range rec.Header() {
				name, _ := strings.CutPrefix(k, http.TrailerPrefix)
				owned := slices.ContainsFunc([]string{"Wire-Version", httpserver.HeaderRequestID, "Account-Hint", "Cache-Control"}, func(o string) bool { return strings.EqualFold(o, name) })
				if w, ok := want[k]; ok && !slices.Equal(vs, w) || !ok && (owned || k == "Trailer") {
					t.Errorf("%s: %q, want %q", k, vs, w)
				}
			}
			if got := rec.Header()["Trailer"]; !slices.Equal(got, want["Trailer"]) {
				t.Errorf("Trailer %q, want %q", got, want["Trailer"])
			}
		})
	}
}
