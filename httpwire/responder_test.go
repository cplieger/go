package httpwire_test

import (
	"bytes"
	"cmp"
	"context"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/internal/field"
)

// versionOf is the Wire-Version api's own answers carry.
func versionOf(t *testing.T, api *httpwire.API, prefix string) string {
	t.Helper()
	v := serve(api, http.MethodGet, prefix+"/no-such-row", "").Result().Header.Get("Wire-Version")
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

func TestTheListenerWritersCarryTheWireVersionAndEveryUnionHoldsPreRouteCodes(t *testing.T) {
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
// /.well-known/change-password, declared as path spells it.
func changePasswordAPI(t *testing.T, prefix, path string) *httpwire.API {
	t.Helper()
	tb := documentTable(prefix)
	tb.Version = httpwire.APIVersion{Major: 2}
	tb.Endpoints = append(tb.Endpoints, wellKnownRow("meta.change_password", http.MethodGet, path))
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

const changePassword = "/.well-known/change-password"

// twoAPIs is a product API under /api and a second one under /b that also
// serves /.well-known/change-password, with their versions, which differ.
func twoAPIs(t *testing.T) (product, b *httpwire.API, pv, bv string) {
	t.Helper()
	product, b = documentAPI(t, "/api", documentDoc("/api")), changePasswordAPI(t, "/b", changePassword)
	pv, bv = versionOf(t, product, "/api"), versionOf(t, b, "/b")
	if pv == bv {
		t.Fatalf("both APIs answer Wire-Version %q; the test needs two", pv)
	}
	return product, b, pv, bv
}

// bothOrders lists apis as given and reversed, each with its subtest name.
func bothOrders(apis ...*httpwire.API) map[string][]*httpwire.API {
	reversed := slices.Clone(apis)
	slices.Reverse(reversed)
	return map[string][]*httpwire.API{"as listed": apis, "reversed": reversed}
}

// claimCase is a request and the version its refusal carries, "" for none.
type claimCase struct{ name, method, target, want string }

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
	mux.Handle("/api", mounted(product))
	mux.Handle("/api/", mounted(product))
	mux.Handle("/b", mounted(b))
	mux.Handle("/b/", mounted(b))
	mux.Handle(changePassword, mounted(b))
	mux.Handle("/healthz", mounted(http.NotFoundHandler()))
	cases := []claimCase{
		{"a dot segment into b", http.MethodGet, "/x/../b/jobs", bv},
		{"a dot segment out of api into b", http.MethodGet, "/api/../b/jobs", bv},
		{"an encoded dot segment into b", http.MethodGet, "/api/%2e%2e/b/jobs", bv},
		{"an empty segment before api", http.MethodGet, "//api/jobs", pv},
		{"a dot segment out of api, named as sent", http.MethodGet, "/api/../elsewhere", pv},
		{"a dot segment no API claims either way", http.MethodGet, "/x/../elsewhere", ""},
		{"a dot segment in the well-known row", http.MethodGet, "/.well-known/./change-password", bv},
		// A decoded "/" is a boundary and a decoded "\" a byte of its
		// segment, as r.URL.Path holds them.
		{"an encoded slash after b", http.MethodGet, "/b%2Fjobs", bv},
		{"an encoded backslash after b", http.MethodGet, "/b%5Cjobs", ""},
		{"an encoded backslash under b", http.MethodGet, "/b/jobs/a%5Cb", bv},
		// "|" may not stand in a RawPath, so EscapedPath re-escapes the
		// decoded Path ("/b/x%7Cy") while RawPath stays as sent; the gate
		// refuses the mismatch, and the decoded path names the refusal.
		{"a path EscapedPath re-escapes", http.MethodGet, "/b%2Fx|y", bv},
		{"a CONNECT into b", http.MethodConnect, "/api/../b/jobs", bv},
	}
	for order, apis := range bothOrders(product, b) {
		listener := httpserver.CanonicalPaths(httpwire.ListenerResponder(c, apis...))(mux)
		t.Run(order, func(t *testing.T) {
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					ran = false
					rec := httptest.NewRecorder()
					listener.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.target, nil))
					checkListenerAnswer(t, c, rec, httpwire.CodeNonCanonicalPath, tc.want)
					if ran {
						t.Error("a mount ran behind the refusal")
					}
				})
			}
		})
	}
}

// checkGateRefusals sends each case through a LoopbackOnly gate over
// respond, with no API mounted behind it (httptest's remote address is not
// loopback, so no case reaches the 404 handler), and holds the refusal to
// the case's version.
func checkGateRefusals(t *testing.T, c *httpwire.Catalog, respond httpserver.ErrorResponder, cases []claimCase) {
	t.Helper()
	gate := httpserver.LoopbackOnly(httpserver.WithLoopbackResponder(respond))(http.NotFoundHandler())
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			gate.ServeHTTP(rec, httptest.NewRequest(cmp.Or(tc.method, http.MethodGet), tc.target, nil))
			checkListenerAnswer(t, c, rec, httpwire.CodeLoopbackOnly, tc.want)
		})
	}
}

// A gate refuses a canonical path under the version of the API claiming
// it, whatever order the APIs are listed in, and a path no API claims,
// such as a probe's, under none; the claims decide, not a mount.
func TestAListenerResponderNamesTheAPIClaimingTheSentPath(t *testing.T) {
	product, b, pv, bv := twoAPIs(t)
	c := product.Table().Catalog
	for order, apis := range bothOrders(product, b) {
		t.Run(order, func(t *testing.T) {
			checkGateRefusals(t, c, httpwire.ListenerResponder(c, apis...), []claimCase{
				{name: "the api Prefix", target: "/api", want: pv},
				{name: "a path under api", target: "/api/jobs", want: pv},
				{name: "an escaped spelling of api", target: "/%61pi/jobs", want: pv},
				{name: "a path sharing api's leading bytes", target: "/apiary"},
				{name: "the b Prefix", target: "/b", want: bv},
				{name: "the b Prefix with a slash", target: "/b/", want: bv},
				{name: "an escaped percent under b", target: "/b/jobs/%252F", want: bv},
				{name: "the well-known row", target: changePassword, want: bv},
				{name: "the well-known row with a slash", target: changePassword + "/"},
				{name: "a well-known path no API declares", target: "/.well-known/other"},
				{name: "a probe", target: "/healthz"},
				{name: "the root", target: "/"},
			})
		})
	}
}

// An API declaring its Prefix or a /.well-known/ row escaped claims the
// decoded path, under either spelling of the request.
func TestAListenerResponderClaimsTheDecodedDeclarations(t *testing.T) {
	product, escaped := documentAPI(t, "/api", documentDoc("/api")), changePasswordAPI(t, "/%62", "/.well-known/change%2Dpassword")
	pv, ev := versionOf(t, product, "/api"), versionOf(t, escaped, "/b")
	if pv == ev {
		t.Fatalf("both APIs answer Wire-Version %q; the test needs two", pv)
	}
	c := product.Table().Catalog
	for order, apis := range bothOrders(product, escaped) {
		t.Run(order, func(t *testing.T) {
			checkGateRefusals(t, c, httpwire.ListenerResponder(c, apis...), []claimCase{
				{name: "the Prefix as decoded", target: "/b/jobs", want: ev},
				{name: "the Prefix as declared", target: "/%62/jobs", want: ev},
				{name: "the well-known row as decoded", target: changePassword, want: ev},
				{name: "the well-known row as declared", target: "/.well-known/change%2Dpassword", want: ev},
				{name: "the product", target: "/api/jobs", want: pv},
				{name: "a path no API claims", target: "/elsewhere"},
			})
		})
	}
}

// A refusal is written through the catalog of the API claiming the path,
// and one no API claims through the listener's catalog: a code only the
// claiming API's catalog and the fallback hold answers at each one's
// status, and internal_error under the product API, which lacks it.
func TestAListenerResponderWritesThroughTheClaimingAPIsCatalog(t *testing.T) {
	const bOnly errcode.Code = "b_only"
	tb := documentTable("/b")
	tb.Catalog = newCatalog(t, map[errcode.Code]httpwire.Spec{bOnly: {Status: http.StatusConflict, Remediation: "Retry once the b area is free."}})
	b, err := httpwire.New(described(tb), documentBindings(), httpwire.WithSchema(documentDoc("/b")))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	product := documentAPI(t, "/api", documentDoc("/api"))
	fallback := newCatalog(t, map[errcode.Code]httpwire.Spec{bOnly: {Status: http.StatusGone, Remediation: "Use the b area's new address."}})
	respond := httpwire.ListenerResponder(fallback, product, b)
	for _, tc := range []struct {
		name, target string
		status       int
		code         errcode.Code
	}{
		{"the b API", "/b/jobs", http.StatusConflict, bOnly},
		{"the product API", "/api/jobs", http.StatusInternalServerError, httpwire.CodeInternalError},
		{"no API", "/elsewhere", http.StatusGone, bOnly},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			respond(rec, httptest.NewRequest(http.MethodGet, tc.target, nil), http.StatusTeapot, bOnly, "the b area is busy")
			if env := envelopeOf(t, rec); rec.Code != tc.status || env.Code != tc.code {
				t.Errorf("answered %d %s, want %d %s", rec.Code, env.Code, tc.status, tc.code)
			}
		})
	}
}

func TestAListenerResponderLogsToTheClaimingAPIsLogger(t *testing.T) {
	for name, tc := range map[string]struct {
		target            string
		withLogger, inner bool
	}{
		"a claimed path, the API with WithLogger":    {"/b/jobs", true, true},
		"a claimed path, the API without WithLogger": {"/b/jobs", false, false},
		"a path no API claims":                       {"/elsewhere", true, false},
	} {
		t.Run(name, func(t *testing.T) {
			outerSink, innerSink, defaultSink := &logSink{}, &logSink{}, &logSink{}
			old := slog.Default()
			slog.SetDefault(slog.New(defaultSink))
			t.Cleanup(func() { slog.SetDefault(old) })
			opts := []httpwire.Option{httpwire.WithSchema(documentDoc("/b"))}
			if tc.withLogger {
				opts = append(opts, httpwire.WithLogger(slog.New(innerSink)))
			}
			b, err := httpwire.New(described(documentTable("/b")), documentBindings(), opts...)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			respond := httpwire.ListenerResponder(newCatalog(t), b)
			outer := newPersonCase(t, httpwire.WithLogger(slog.New(outerSink)))
			outer.with = func(ctx context.Context) error {
				respond(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, tc.target, nil), http.StatusTeapot, "b_only", "busy")
				return nil
			}
			answer(outer.api, request(http.MethodPost, "/api/settings/change", "", "Principal", "fresh session"))
			line := "error code with no catalog row"
			if outerSink.has("ERROR", line) || innerSink.has("ERROR", line) != tc.inner || defaultSink.has("ERROR", line) == tc.inner {
				t.Errorf("outer %q, claiming API %q, default %q: want the line only in the claiming API's logger, else slog.Default()", outerSink.all(), innerSink.all(), defaultSink.all())
			}
		})
	}
}

type admitHook struct {
	auditingGuard
	hook func(*http.Request)
}

func (g admitHook) Admit(r *http.Request, row string, a httpwire.Access, holds bool) httpwire.Admission {
	g.hook(r)
	return g.auditingGuard.Admit(r, row, a, holds)
}

// A listener refusal that a row's handler or its guard's Admit writes to a
// writer of the listener's own is the listener's answer, which no row
// judges: it keeps its status, code, wait, framing and request id, carries
// no refusal name and names its code on its own access line; the row's
// answer, access line and guard records are unchanged.
func TestAListenerRefusalInsideARowIsTheListenersOwn(t *testing.T) {
	tb := documentTable("/b")
	tb.Catalog = newCatalog(t, map[errcode.Code]httpwire.Spec{httpwire.CodeHostNotAllowed: builtinSpec(httpwire.CodeHostNotAllowed, "Use a host the b area serves.", nil)})
	inner, err := httpwire.New(described(tb), documentBindings(), httpwire.WithSchema(documentDoc("/b")))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for name, tc := range map[string]struct {
		code          errcode.Code
		target, field string // the listener's request; a field a writer in front set, "Name: value"
		proto         int
		admit         bool // written from the guard's Admit, before the row's decode
	}{
		"a 429 with its wait":       {code: httpwire.CodeRateLimited, target: "/elsewhere", field: "Retry-After: 7", proto: 1},
		"a 403 a nested API claims": {code: httpwire.CodeHostNotAllowed, target: "/b/healthz", proto: 1},
		"a 403 the row owns":        {code: codeNotOwned, target: "/elsewhere", proto: 1},
		"a typed-stage 400":         {code: httpwire.CodeBadQuery, target: "/elsewhere", proto: 1},
		"a challenged 401":          {code: codeSignedOut, target: "/elsewhere", field: `Www-Authenticate: Cookie realm="fixture"`, proto: 1},
		"a 413 over HTTP 1.1":       {code: httpwire.CodeBodyTooLarge, target: "/elsewhere", proto: 1},
		"a 413 over HTTP 2":         {code: httpwire.CodeBodyTooLarge, target: "/elsewhere", proto: 2},
		"a 404 from Admit":          {code: httpwire.CodeNotFound, target: "/elsewhere", proto: 1, admit: true},
	} {
		t.Run(name, func(t *testing.T) {
			var cat *httpwire.Catalog
			var nested *httptest.ResponseRecorder
			var innerLog bytes.Buffer
			dispatch := func(ctx context.Context) {
				r := httptest.NewRequestWithContext(ctx, http.MethodPost, tc.target, nil)
				r.ProtoMajor, r.ProtoMinor = tc.proto, 2-tc.proto
				r.Proto = "HTTP/" + strconv.Itoa(r.ProtoMajor) + "." + strconv.Itoa(r.ProtoMinor)
				r.Header.Set(httpserver.HeaderRequestID, "inner-1")
				nested = httptest.NewRecorder()
				if k, v, ok := strings.Cut(tc.field, ": "); ok {
					nested.Header().Set(k, v)
				}
				respond := httpwire.ListenerResponder(cat, inner)
				logged := httpserver.Logging(httpserver.WithLogger(slog.New(slog.NewJSONHandler(&innerLog, nil))))
				logged(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					respond(w, r, http.StatusTeapot, tc.code, "refused")
				})).ServeHTTP(nested, r)
			}
			c, calls, rec := auditCase(t, session, func(ctx context.Context) error {
				if !tc.admit {
					dispatch(ctx)
				}
				return nil
			})
			cat = c.tb.Catalog
			if tc.admit {
				c.opts["guard"] = httpwire.WithGuard(admitHook{auditingGuard{calls: calls, rec: rec}, func(r *http.Request) { dispatch(r.Context()) }})
			}
			status, line := accessLine(t, c.mustBuild(t), request(http.MethodPost, "/api/archive/export", "", "Cookie", "sid=s1", httpserver.HeaderRequestID, "outer-1"))
			if status != http.StatusOK || len(*calls) != 0 || line["code"] != nil {
				t.Errorf("the row answered %d, its guard recorded %+v, its access line %v: want 200, nothing, no code", status, *calls, line)
			}
			if nested == nil {
				t.Fatal("the listener wrote nothing")
			}
			checkCat, version := cat, ""
			if strings.HasPrefix(tc.target, "/b/") {
				checkCat, version = inner.Table().Catalog, versionOf(t, inner, "/b")
			}
			checkListenerAnswer(t, checkCat, nested, tc.code, version)
			env, sent := envelopeOf(t, nested), nested.Result().Header
			var connection []string
			if tc.code == httpwire.CodeBodyTooLarge && tc.proto == 1 {
				connection = []string{"close"}
			}
			if env.RequestID != "inner-1" || field.Values(sent, "Httpwire-Refusal") != nil || !slices.Equal(field.Values(sent, "Connection"), connection) {
				t.Errorf("request_id %q, header %q: want inner-1, no refusal name, Connection %q", env.RequestID, sent, connection)
			}
			if spec, _ := checkCat.Lookup(tc.code); env.Remediation != spec.Remediation {
				t.Errorf("remediation %q, want the answering catalog's %q", env.Remediation, spec.Remediation)
			}
			if k, v, ok := strings.Cut(tc.field, ": "); ok && !slices.Equal(field.Values(sent, k), []string{v}) {
				t.Errorf("%s %q, want only %q as the writer in front set it", k, field.Values(sent, k), v)
			}
			if wait := env.RetryAfterMS; tc.code == httpwire.CodeRateLimited && wait != 7000 {
				t.Errorf("retry_after_ms %d, want 7000", wait)
			}
			if got := oneAccessLine(t, &innerLog)["code"]; got != string(tc.code) {
				t.Errorf("the listener's access line names code %v, want %s", got, tc.code)
			}
		})
	}
}

// A Raw row that hands its request to a second API sends that API's refusal
// as it is, also through a buffering wrapper: the inner guard's 401 with its
// challenge, and a 403 that one auditor hears once, the outer guard's only
// where the inner API has none.
func TestAnInnerAPIsRefusalPassesTheRowThatDispatchedIt(t *testing.T) {
	for name, tc := range map[string]struct {
		header       []string
		status       int
		audits       bool // the inner guard records refusals
		inner, outer int  // calls of each auditor
	}{
		"the inner guard's 401":                          {header: []string{"Refuse", "1"}, status: http.StatusUnauthorized, audits: true},
		"an inner row's 403":                             {status: http.StatusForbidden, audits: true, inner: 1},
		"an inner row's 403 that no inner auditor hears": {status: http.StatusForbidden, outer: 1},
	} {
		for wrapper, wrap := range map[string]func(http.Handler) http.Handler{
			"straight": func(h http.Handler) http.Handler { return h },
			"buffered": func(h http.Handler) http.Handler { return http.TimeoutHandler(h, time.Minute, "timed out") },
		} {
			t.Run(name+", "+wrapper, func(t *testing.T) {
				ic, innerCalls, _ := auditCase(t, session, notOwned)
				if !tc.audits {
					ic.opts["guard"] = httpwire.WithGuard(fixtureGuard{})
				}
				inner := wrap(ic.mustBuild(t))
				oc, outerCalls, rec := auditCase(t, session, notOwned)
				oc.binds["archive.export"] = bindHandler("archive.export", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					in := request(http.MethodPost, "/api/archive/export", "", append([]string{"Cookie", "sid=s1"}, tc.header...)...)
					inner.ServeHTTP(w, in.WithContext(r.Context()))
				}))
				oc.mustBuild(t).ServeHTTP(rec, request(http.MethodPost, "/api/archive/export", "", "Cookie", "sid=s1"))
				if rec.Code != tc.status || (rec.Header().Get("WWW-Authenticate") != "") != (tc.status == http.StatusUnauthorized) {
					t.Errorf("answered %d %s with %q, want the inner API's %d, a 401 with its challenge", rec.Code, rec.Body, rec.Header(), tc.status)
				}
				if len(*innerCalls) != tc.inner || len(*outerCalls) != tc.outer {
					t.Errorf("the inner auditor heard %+v and the outer %+v, want %d and %d calls", *innerCalls, *outerCalls, tc.inner, tc.outer)
				}
				if got := rec.Result().Header["Httpwire-Refusal"]; got != nil {
					t.Errorf("the answer carries the refusal's mark %q", got)
				}
			})
		}
	}
}

// A row that keeps an inner API's 401 to itself, copies its header and
// answers something else is judged by what it answers: the inner refusal's
// mark on that header is spent.
func TestARowTranslatesAnInnerAPIsRefusal(t *testing.T) {
	bare := func(code int) func(*httpwire.Catalog, http.ResponseWriter, *http.Request) {
		return func(_ *httpwire.Catalog, w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			_, _ = io.WriteString(w, "translated")
		}
	}
	for name, tc := range map[string]struct {
		translate func(*httpwire.Catalog, http.ResponseWriter, *http.Request)
		status    int
		body      string
		want      []refusalCall
	}{
		"a bare 502": {bare(http.StatusBadGateway), http.StatusBadGateway, "translated", nil},
		"a body and a 200": {func(_ *httpwire.Catalog, w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "translated")
		}, http.StatusOK, "translated", nil},
		"a bare 403": {bare(http.StatusForbidden), http.StatusForbidden, "translated", []refusalCall{{row: "archive.export", kind: httpwire.ShapeSession}}},
		"a catalog refusal": {func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request) {
			c.WriteError(w, r, &httpwire.Error{Code: codeNotOwned, Message: "translated"})
		}, http.StatusForbidden, `"code":"fixture_not_owned"`, []refusalCall{{row: "archive.export", code: codeNotOwned, message: "translated", kind: httpwire.ShapeSession}}},
	} {
		t.Run(name, func(t *testing.T) {
			ic, _, _ := auditCase(t, session, notOwned)
			inner := ic.mustBuild(t)
			oc, calls, rec := auditCase(t, session, notOwned)
			catalog := oc.tb.Catalog
			oc.binds["archive.export"] = bindHandler("archive.export", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				kept := httptest.NewRecorder()
				inner.ServeHTTP(kept, request(http.MethodPost, "/api/archive/export", "", "Refuse", "1").WithContext(r.Context()))
				if kept.Code != http.StatusUnauthorized {
					t.Errorf("the inner API answered %d, want 401", kept.Code)
				}
				maps.Copy(w.Header(), kept.Header())
				w.Header().Del("WWW-Authenticate")
				tc.translate(catalog, w, r)
			}))
			oc.mustBuild(t).ServeHTTP(rec, request(http.MethodPost, "/api/archive/export", "", "Cookie", "sid=s1"))
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.body) || !slices.EqualFunc(*calls, tc.want, equalCall) {
				t.Errorf("answered %d %s; Refused saw %+v, want %d holding %q and %+v", rec.Code, rec.Body, *calls, tc.status, tc.body, tc.want)
			}
			if got := rec.Result().Header["Httpwire-Refusal"]; got != nil {
				t.Errorf("the answer carries the refusal's mark %q", got)
			}
		})
	}
}

// A listener refusal a row's handler writes to a writer of the listener's
// own, with no httpserver.Logging of its own, names its code on the
// dispatching request's access line. Its id is its context's (outer-1, or
// the dispatch's WithRequestID), never the nested X-Request-Id (inner-1).
func TestAListenerRefusalInsideARowWithoutInnerLogging(t *testing.T) {
	for name, tc := range map[string]struct {
		ownID, want string // the id the dispatch sets in its context, if any; the id the answer carries
	}{
		"the dispatching request's id": {want: "outer-1"},
		"an id the dispatch sets":      {ownID: "inner-2", want: "inner-2"},
	} {
		t.Run(name, func(t *testing.T) {
			var cat *httpwire.Catalog
			var nested *httptest.ResponseRecorder
			c, calls, _ := auditCase(t, session, func(ctx context.Context) error {
				if tc.ownID != "" {
					ctx = httpserver.WithRequestID(ctx, tc.ownID)
				}
				r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/elsewhere", nil)
				r.Header.Set(httpserver.HeaderRequestID, "inner-1")
				nested = httptest.NewRecorder()
				httpwire.ListenerResponder(cat)(nested, r, http.StatusTeapot, httpwire.CodeRateLimited, "refused")
				return nil
			})
			cat = c.tb.Catalog
			status, line := accessLine(t, c.mustBuild(t), request(http.MethodPost, "/api/archive/export", "", "Cookie", "sid=s1", httpserver.HeaderRequestID, "outer-1"))
			if status != http.StatusOK || len(*calls) != 0 {
				t.Errorf("the row answered %d, its guard recorded %+v: want 200, nothing", status, *calls)
			}
			if line["status"] != float64(http.StatusOK) || line["code"] != string(httpwire.CodeRateLimited) {
				t.Errorf("the dispatching request's access line %v: want its own status 200 and the nested code %s", line, httpwire.CodeRateLimited)
			}
			if nested == nil {
				t.Fatal("the listener wrote nothing")
			}
			checkListenerAnswer(t, cat, nested, httpwire.CodeRateLimited, "")
			if env, sent := envelopeOf(t, nested), nested.Result().Header; env.RequestID != tc.want || !slices.Equal(field.Values(sent, httpserver.HeaderRequestID), []string{tc.want}) {
				t.Errorf("request_id %q, X-Request-Id %q: want %s in both", env.RequestID, field.Values(sent, httpserver.HeaderRequestID), tc.want)
			}
		})
	}
}

// A listener refusal that a row's handler writes to the row's writer,
// through a writer that unwraps to it, is the row's to judge: a code of the
// row's own is its answer, which its guard records, and a code the row
// answers only before its handler is internal_error.
func TestAListenerRefusalOnTheRowsWriterIsTheRowsToJudge(t *testing.T) {
	for name, tc := range map[string]struct {
		code, want errcode.Code
		status     int
		calls      int
	}{
		"the row's own 403":       {codeNotOwned, codeNotOwned, http.StatusForbidden, 1},
		"a 429 after the handler": {httpwire.CodeRateLimited, httpwire.CodeInternalError, http.StatusInternalServerError, 0},
	} {
		t.Run(name, func(t *testing.T) {
			c, calls, _ := auditCase(t, session, notOwned)
			catalog := c.tb.Catalog
			c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request, _ httpwire.NoParts) error {
				httpwire.ListenerResponder(catalog)(unwrappingWriter{w}, r, http.StatusTeapot, tc.code, "refused")
				return nil
			})
			var buf bytes.Buffer
			rec := answer(httpserver.Logging(httpserver.WithLogger(slog.New(slog.NewJSONHandler(&buf, nil))))(c.mustBuild(t)), request(http.MethodPost, "/api/archive/export", "", "Cookie", "sid=s1"))
			env, line := envelopeOf(t, rec), oneAccessLine(t, &buf)
			if rec.Code != tc.status || env.Code != tc.want || line["code"] != string(tc.want) || len(*calls) != tc.calls {
				t.Errorf("answered %d %s, access line %v, the guard recorded %+v; want %d %s on both and %d records", rec.Code, env.Code, line, *calls, tc.status, tc.want, tc.calls)
			}
		})
	}
}

// An empty Prefix serves its listener alone and claims every rooted path;
// a request with no rooted path, an authority-form CONNECT or an
// asterisk-form OPTIONS, is no API's.
func TestAnEmptyPrefixClaimsEveryRootedPath(t *testing.T) {
	root := documentAPI(t, "", documentDoc(""))
	rv := versionOf(t, root, "")
	c := root.Table().Catalog
	for _, tc := range []claimCase{
		{"the root", http.MethodGet, "/", rv},
		{"a deep path", http.MethodGet, "/anything/at/all", rv},
		{"a dot segment", http.MethodGet, "/x/../y", rv},
		{"an authority-form CONNECT", http.MethodConnect, "example.com:443", ""},
		{"an asterisk-form OPTIONS", http.MethodOptions, "*", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
	rec = httptest.NewRecorder()
	httpwire.ListenerResponder(c, documentAPI(t, "/b", documentDoc("/b")))(rec, nil, http.StatusTeapot, httpwire.CodeLoopbackOnly, "loopback only")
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

// A refusal of a path no API claims carries no Wire-Version, whatever
// spelling of it a writer set before, and one of a path the API claims,
// though no row serves it, carries the API's alone.
func TestAListenerResponderClearsAVersionNoAPIClaims(t *testing.T) {
	b := documentAPI(t, "/b", documentDoc("/b"))
	for _, tc := range []struct {
		name, target string
		want         []string
	}{
		{"a path no API claims", "/elsewhere", nil},
		{"a path b claims", "/b/jobs", []string{versionOf(t, b, "/b")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			rec.Header()["wire-version"] = []string{"stale"}
			rec.Header().Set("Wire-Version", "stale")
			b.Responder()(rec, httptest.NewRequest(http.MethodGet, tc.target, nil), http.StatusTeapot, httpwire.CodeHostNotAllowed, "not served")
			var got []string
			for k, vs := range rec.Result().Header {
				if http.CanonicalHeaderKey(k) == "Wire-Version" {
					got = append(got, vs...)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("Wire-Version %q, want %q", got, tc.want)
			}
		})
	}
}

// Two APIs whose claims meet leave a path to two APIs, so ListenerResponder
// panics at construction, in either order, naming a path both claim and
// the fix; claims that only share leading bytes do not meet.
func TestAListenerResponderRefusesAPIsWhoseClaimsMeet(t *testing.T) {
	const (
		prefixFix    = "give each API its own listener or a Prefix neither at nor under the other's"
		emptyFix     = "give each API its own listener or a Prefix (an empty Prefix serves its listener alone)"
		wellKnownFix = "give each API its own listener or declare the path in one table"
	)
	for name, tc := range map[string]struct {
		apis      func(*testing.T) []*httpwire.API
		path, fix string
	}{
		"one Prefix": {func(t *testing.T) []*httpwire.API {
			return []*httpwire.API{documentAPI(t, "/api", documentDoc("/api")), documentAPI(t, "/api", documentDoc("/api"))}
		}, "/api", prefixFix},
		"a Prefix under the other": {func(t *testing.T) []*httpwire.API {
			return []*httpwire.API{documentAPI(t, "/api", documentDoc("/api")), documentAPI(t, "/api/admin", documentDoc("/api/admin"))}
		}, "/api/admin", prefixFix},
		"an empty Prefix beside another": {func(t *testing.T) []*httpwire.API {
			return []*httpwire.API{documentAPI(t, "", documentDoc("")), documentAPI(t, "/b", documentDoc("/b"))}
		}, "/b", emptyFix},
		"two empty Prefixes": {func(t *testing.T) []*httpwire.API {
			return []*httpwire.API{documentAPI(t, "", documentDoc("")), documentAPI(t, "", documentDoc(""))}
		}, "/", emptyFix},
		"one well-known path": {func(t *testing.T) []*httpwire.API {
			return []*httpwire.API{changePasswordAPI(t, "/a", changePassword), changePasswordAPI(t, "/c", changePassword)}
		}, changePassword, wellKnownFix},
		"two spellings of one well-known path": {func(t *testing.T) []*httpwire.API {
			return []*httpwire.API{changePasswordAPI(t, "/a", changePassword), changePasswordAPI(t, "/c", "/.well-known/change%2Dpassword")}
		}, changePassword, wellKnownFix},
		"two spellings of one Prefix": {func(t *testing.T) []*httpwire.API {
			return []*httpwire.API{documentAPI(t, "/b", documentDoc("/b")), documentAPI(t, "/%62", documentDoc("/%62"))}
		}, "/b", prefixFix},
	} {
		t.Run(name, func(t *testing.T) {
			want := "httpwire: ListenerResponder of two APIs claiming " + strconv.Quote(tc.path) + ": " + tc.fix
			for order, list := range bothOrders(tc.apis(t)...) {
				t.Run(order, func(t *testing.T) {
					defer func() {
						if msg, _ := recover().(string); msg != want {
							t.Errorf("ListenerResponder panicked with %q, want %q", msg, want)
						}
					}()
					httpwire.ListenerResponder(list[0].Table().Catalog, list...)
				})
			}
		})
	}
	api, apiary := documentAPI(t, "/api", documentDoc("/api")), documentAPI(t, "/apiary", documentDoc("/apiary"))
	httpwire.ListenerResponder(api.Table().Catalog, api, apiary)
}

// A listener refusal merges every spelling of each field a writer set
// before into its canonical key, clears the owned fields, and sends no
// trailer, as a row's answer does, before it sends the status: the Trailer
// declaration under every spelling and every key under http.TrailerPrefix
// go. A key no field name can be, such as one folding to a field only
// outside ASCII or one under a lowercase "trailer:", stays as set. The
// request's id is the context's, else the one valid id under any spelling,
// else a fresh one, as it is for two valid ids that differ.
func TestAListenerResponderClearsTheOwnedFields(t *testing.T) {
	b := documentAPI(t, "/b", documentDoc("/b"))
	bv := versionOf(t, b, "/b")
	const canon = "X-Request-Id"
	for _, tc := range []struct {
		name, target, ctxID, version string
		ids                          map[string][]string // the response's id fields before the refusal
		wantID                       string              // "" for a fresh id
	}{
		{name: "context id, claimed", target: "/b/jobs", ctxID: "req-ctx", ids: map[string][]string{canon: {"req-set"}}, wantID: "req-ctx", version: bv},
		{name: "context id, unclaimed", target: "/elsewhere", ctxID: "req-ctx", ids: map[string][]string{canon: {"req-set"}}, wantID: "req-ctx"},
		{name: "set id, claimed", target: "/b/jobs", ids: map[string][]string{canon: {"req-set"}, "x-request-id": {"stale!"}}, wantID: "req-set", version: bv},
		{name: "set id, unclaimed", target: "/elsewhere", ids: map[string][]string{canon: {"req-set"}}, wantID: "req-set"},
		{name: "two valid ids under two spellings", target: "/b/jobs", ids: map[string][]string{canon: {"req-set"}, "x-request-id": {"req-low"}}, version: bv},
		{name: "a valid id after an invalid one", target: "/b/jobs", ids: map[string][]string{canon: {"bad id!", "req-set"}, "x-request-id": {"req-set"}}, wantID: "req-set", version: bv},
		{name: "two canonical ids", target: "/b/jobs", ids: map[string][]string{canon: {"req-one", "req-two"}}, version: bv},
		{name: "lowercase id", target: "/b/jobs", ids: map[string][]string{"x-request-id": {"req-low"}}, wantID: "req-low", version: bv},
		{name: "two ids", target: "/b/jobs", ids: map[string][]string{"x-request-id": {"req-one"}, "X-REQUEST-ID": {"req-two"}}, version: bv},
		{name: "a key folding to the field only outside ASCII", target: "/b/jobs", ids: map[string][]string{"X-Requeſt-Id": {"req-long-s"}}, version: bv},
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
			h["trailer"] = []string{"x-request-id, X-Late, X-Requeſt-Id"}
			h["Wire-Verſion"] = []string{"lookalike"}
			h["trailer:X-Request-Id"] = []string{"no trailer"}
			h[http.TrailerPrefix+"Wire-Version"] = []string{"stale"}
			h[http.TrailerPrefix+"x-request-id"] = []string{"stale"}
			h[http.TrailerPrefix+"X-Other"] = []string{"other"}
			h["Account-Hint"] = []string{"stale"}
			h["account-hint"] = []string{"stale"}
			h.Set("Cache-Control", "public")
			h["cache-control"] = []string{"public"}
			h.Set("X-App", "kept")
			maps.Copy(h, tc.ids)
			b.Responder()(rec, r, http.StatusTeapot, httpwire.CodeHostNotAllowed, "not served")
			checkListenerAnswer(t, b.Table().Catalog, rec, httpwire.CodeHostNotAllowed, tc.version)
			res := rec.Result()
			id := res.Header.Get(httpserver.HeaderRequestID)
			if tc.wantID != "" && id != tc.wantID || tc.wantID == "" && slices.Contains(slices.Concat(slices.Collect(maps.Values(tc.ids))...), id) {
				t.Errorf("X-Request-Id %q, want %q (or a fresh one for \"\")", id, tc.wantID)
			}
			want := map[string][]string{
				canon:                  {id},
				"Cache-Control":        {"no-store"},
				"X-App":                {"kept"},
				"Wire-Verſion":         {"lookalike"},
				"trailer:X-Request-Id": {"no trailer"},
			}
			if tc.version != "" {
				want["Wire-Version"] = []string{tc.version}
			}
			for k, vs := range tc.ids {
				if http.CanonicalHeaderKey(k) != canon {
					want[k] = vs
				}
			}
			for k, vs := range res.Header {
				name, _ := strings.CutPrefix(k, http.TrailerPrefix)
				owned := slices.Contains([]string{"Wire-Version", canon, "Account-Hint", "Cache-Control"}, http.CanonicalHeaderKey(name))
				if w, ok := want[k]; ok && !slices.Equal(vs, w) || !ok && (owned || name != k || http.CanonicalHeaderKey(k) == "Trailer") {
					t.Errorf("%s: %q, want %q", k, vs, w)
				}
			}
			for k := range want {
				if _, ok := res.Header[k]; !ok {
					t.Errorf("%s was not sent", k)
				}
			}
			if len(res.Trailer) != 0 {
				t.Errorf("trailers %q, want none", res.Trailer)
			}
		})
	}
}
