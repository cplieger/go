package httpwire_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
)

const (
	hintA = driveHint
	hintB = "AAAAAAAAAAAAAAAAAAAAAA"
	// fixtureExpect is the Account-Expect a write by fixtureGuard's session
	// carries.
	fixtureExpect = `"` + hintA + `"`
)

// funcGuard is a Guard whose Admit is the test's and which passes every
// person action; its Codes are the fixture guard's plus more on every row
// but Public, and accounts on every row when accounts is set.
type funcGuard struct {
	admit    func(r *http.Request, row string, a httpwire.Access, holds bool) httpwire.Admission
	more     []errcode.Code
	accounts bool
}

func (g funcGuard) Admit(r *http.Request, row string, a httpwire.Access, holds bool) httpwire.Admission {
	return g.admit(r, row, a, holds)
}

func (g funcGuard) Codes(a httpwire.Access) []errcode.Code {
	codes := guardCodes(a)
	if a.Class != httpwire.Public {
		codes = append(codes, g.more...)
	}
	if g.accounts {
		codes = append(codes, "accounts_unavailable")
	}
	return codes
}

func (funcGuard) Person(context.Context, string) error { return nil }

func (funcGuard) MayRead(ctx context.Context, p httpwire.Principal, reads []httpwire.Access) ([]bool, error) {
	return fixtureGuard{}.MayRead(ctx, p, reads)
}

func (funcGuard) PersonOf(p httpwire.Principal) string { return p.Credential() }

// twoMethodGuard is g with only Admit and Codes, a standalone app's Guard.
type twoMethodGuard struct{ g funcGuard }

func (t twoMethodGuard) Admit(r *http.Request, row string, a httpwire.Access, holds bool) httpwire.Admission {
	return t.g.Admit(r, row, a, holds)
}

func (t twoMethodGuard) Codes(a httpwire.Access) []errcode.Code { return t.g.Codes(a) }

// personFuncGuard is funcGuard with the test's PersonGuard.
type personFuncGuard struct {
	funcGuard
	person func(ctx context.Context, action string) error
}

func (g personFuncGuard) Person(ctx context.Context, action string) error {
	return g.person(ctx, action)
}

// admitting answers a funcGuard admitting p by scheme on every row, and
// Anonymous on a Public row.
func admitting(p httpwire.Principal, scheme string) funcGuard {
	return funcGuard{admit: func(r *http.Request, _ string, a httpwire.Access, _ bool) httpwire.Admission {
		if a.Class == httpwire.Public {
			return httpwire.Admitted(r.Context(), httpwire.Anonymous(), "")
		}
		return httpwire.Admitted(r.Context(), p, scheme)
	}}
}

// principalCase builds the fixture with g as its guard, job.get admitting
// a key beside a session, and every row's handler recording the
// principal it ran as.
func principalCase(t *testing.T, g httpwire.Guard) (*apiCase, *atomic.Int64, *atomic.Pointer[httpwire.Principal]) {
	t.Helper()
	c := newCase(t)
	acceptKey(t, c)
	c.tb.Catalog = fixtureCatalog(t, map[errcode.Code]httpwire.Spec{"auth_scope_required": {Status: http.StatusForbidden, Remediation: "Use a key with the scope.", NoEffect: true, PreLookup: true}})
	c.opts["guard"] = httpwire.WithGuard(g)
	row(c.tb, "archive.export").PersonActions = nil
	if _, ok := g.(httpwire.PersonGuard); !ok {
		// A two-method guard decides no person action.
		row(c.tb, "settings.save").PersonActions = nil
	}
	runs := &atomic.Int64{}
	ran := &atomic.Pointer[httpwire.Principal]{}
	record := func(ctx context.Context) {
		runs.Add(1)
		p := httpwire.PrincipalOf(ctx)
		ran.Store(&p)
	}
	c.binds["job.get"] = httpwire.Bind("job.get", func(ctx context.Context, _ httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
		record(ctx)
		return job{ID: "one"}, nil
	})
	c.binds["jobs.list"] = httpwire.Bind("jobs.list", func(ctx context.Context, _ httpwire.Call[noP, jobsQuery, noB, noH]) (httpwire.List[job], error) {
		record(ctx)
		return httpwire.List[job]{}, nil
	})
	c.binds["auth.sso"] = bindHandler("auth.sso", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record(r.Context())
		http.Redirect(w, r, "/signed-in", http.StatusFound)
	}))
	return c, runs, ran
}

// The constructors make every principal one of its kinds: a session or a
// key without a credential, a session without a well-formed hint, and an
// accounts_unavailable refusal outside Unknown are programming faults
// that panic.
func TestPrincipalConstructorsPanic(t *testing.T) {
	accounts := &httpwire.Error{Code: "accounts_unavailable"}
	for name, build := range map[string]func(){
		"a session with no credential":            func() { httpwire.SessionPrincipal("", hintA, nil) },
		"a session with no hint":                  func() { httpwire.SessionPrincipal("s:1", "", nil) },
		"a session with a malformed hint":         func() { httpwire.SessionPrincipal("s:1", "not a hint", nil) },
		"a key with no credential":                func() { httpwire.KeyPrincipal("", nil) },
		"a refusal with no error":                 func() { httpwire.Refuse(httpwire.Anonymous(), nil, "") },
		"accounts_unavailable refusing anonymous": func() { httpwire.Refuse(httpwire.Anonymous(), accounts, "") },
		"accounts_unavailable refusing a session": func() { httpwire.Refuse(httpwire.SessionPrincipal("s:1", hintA, nil), accounts, "") },
		"accounts_unavailable refusing a key":     func() { httpwire.Refuse(httpwire.KeyPrincipal("k:1", nil), accounts, "") },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("no panic")
				}
			}()
			build()
		})
	}
}

// A principal answers what it was built from, and nothing else.
func TestPrincipalAccessors(t *testing.T) {
	ext := &struct{ role string }{"admin"}
	for name, tc := range map[string]struct {
		p                       httpwire.Principal
		kind                    httpwire.ShapeKind
		credential, hint, owner string
		ext                     any
	}{
		"anonymous":  {p: httpwire.Anonymous(), kind: httpwire.ShapeAnonymous},
		"a session":  {p: httpwire.SessionPrincipal("s:1", hintA, ext), kind: httpwire.ShapeSession, credential: "s:1", hint: hintA, ext: ext},
		"a key":      {p: httpwire.KeyPrincipal("k:1", ext), kind: httpwire.ShapeKey, credential: "k:1", ext: ext},
		"zero value": {p: httpwire.Principal{}},
	} {
		t.Run(name, func(t *testing.T) {
			p := tc.p
			if p.Kind() != tc.kind || p.Credential() != tc.credential || p.Hint() != tc.hint || p.Owner() != tc.owner || p.Ext() != tc.ext {
				t.Errorf("got kind %d, credential %q, hint %q, owner %q, ext %v", p.Kind(), p.Credential(), p.Hint(), p.Owner(), p.Ext())
			}
		})
	}
}

func TestPublicRowsReadNoAccount(t *testing.T) {
	g := admitting(httpwire.SessionPrincipal("s:1", hintA, nil), "session")
	signOut := func(c *apiCase) {
		ep := row(c.tb, "auth.sso")
		ep.Method, ep.Kind, ep.SetsCredential = http.MethodPost, httpwire.Raw, true
		ep.ContentTypes = []string{"application/json"}
		c.binds["auth.sso"] = bindHandler("auth.sso", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpwire.SetAccountHint(r.Context(), "")
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, "{}")
		}))
	}
	for name, tc := range map[string]struct {
		edit         func(*apiCase)
		method, path string
		status       int
		code         errcode.Code
		hint         string // the Account-Hint, "-" for none
	}{
		"a Public read naming the client's account": {nil, http.MethodGet, "/api/sso", http.StatusFound, "", "-"},
		"a sign-out sending Account-Expect A":       {signOut, http.MethodPost, "/api/sso", http.StatusOK, "", `""`},
		"a Scoped row naming another account":       {nil, http.MethodGet, "/api/jobs/x", http.StatusConflict, "account_mismatch", `"` + hintA + `"`},
	} {
		t.Run(name, func(t *testing.T) {
			c, _, _ := principalCase(t, g)
			if tc.edit != nil {
				tc.edit(c)
			}
			r := gatedRequest(tc.method, tc.path, nil)
			expect := hintA
			if tc.code != "" {
				expect = hintB
			}
			r.Header.Set("Account-Expect", `"`+expect+`"`)
			rec := httptest.NewRecorder()
			c.mustBuild(t).ServeHTTP(rec, r)
			if rec.Code != tc.status {
				t.Fatalf("answered %d %s, want %d", rec.Code, rec.Body, tc.status)
			}
			if tc.code != "" && envelopeOf(t, rec).Code != tc.code {
				t.Errorf("code %q, want %q", envelopeOf(t, rec).Code, tc.code)
			}
			hint, present := rec.Header()["Account-Hint"]
			switch {
			case tc.hint == "-" && present:
				t.Errorf("Account-Hint %q, want none", hint)
			case tc.hint != "-" && (!present || hint[0] != tc.hint):
				t.Errorf("Account-Hint %q, want %s", hint, tc.hint)
			}
		})
	}
}

// The binder writes every admission's answer: an admitted principal of
// the row's class by one of its schemes runs the row; a refusal is written
// through the catalog with no-store, the principal's Account-Hint and the
// challenge; a refusal off the row's Codes or a 401 with no challenge whose
// code is NoEffect or no catalog code, a principal of another class, a
// scheme the row does not accept and a zero admission answer
// internal_not_run and run nothing; Unknown answers accounts_unavailable
// with its fixed Retry-After and no Account-Hint.
func TestTheBinderWritesEveryAdmission(t *testing.T) {
	session := httpwire.SessionPrincipal("s:1", hintA, nil)
	key := httpwire.KeyPrincipal("k:1", nil)
	refuse := func(p httpwire.Principal, code errcode.Code, challenge string) func(*http.Request) httpwire.Admission {
		return func(*http.Request) httpwire.Admission {
			return httpwire.Refuse(p, &httpwire.Error{Code: code, Message: "refused"}, challenge)
		}
	}
	admit := func(p httpwire.Principal, scheme string) func(*http.Request) httpwire.Admission {
		return func(r *http.Request) httpwire.Admission { return httpwire.Admitted(r.Context(), p, scheme) }
	}
	for name, tc := range map[string]struct {
		admit      func(*http.Request) httpwire.Admission
		path       string
		status     int
		code       errcode.Code
		challenge  string
		hint       string // the Account-Hint header, "-" for none
		accounts   bool
		retryAfter string
		runs       int64
	}{
		"a session on a Session row":           {admit: admit(session, "session"), path: "/api/jobs", status: 200, hint: `"` + hintA + `"`, runs: 1},
		"a session on a Scoped row":            {admit: admit(session, "session"), path: "/api/jobs/x", status: 200, hint: `"` + hintA + `"`, runs: 1},
		"a key on a Scoped row by its scheme":  {admit: admit(key, "key"), path: "/api/jobs/x", status: 200, hint: `""`, runs: 1},
		"anonymous on a Public row":            {admit: admit(httpwire.Anonymous(), ""), path: "/api/sso", status: 302, hint: "-", runs: 1},
		"a 401 with its challenge":             {admit: refuse(httpwire.Anonymous(), "auth_required", `Cookie realm="app"`), path: "/api/jobs", status: 401, code: "auth_required", challenge: `Cookie realm="app"`, hint: `""`},
		"a refused session keeps its hint":     {admit: refuse(session, "auth_required", `Cookie realm="app"`), path: "/api/jobs", status: 401, code: "auth_required", challenge: `Cookie realm="app"`, hint: `"` + hintA + `"`},
		"a 403 with insufficient_scope":        {admit: refuse(key, "auth_scope_required", `Bearer error="insufficient_scope"`), path: "/api/jobs/x", status: 403, code: "auth_scope_required", challenge: `Bearer error="insufficient_scope"`, hint: `""`},
		"a 401 with a blank challenge":         {admit: refuse(httpwire.Anonymous(), "auth_required", " \t"), path: "/api/jobs", status: 500, code: "internal_not_run", hint: `""`},
		"a 403 with a blank challenge":         {admit: refuse(key, "auth_scope_required", " "), path: "/api/jobs/x", status: 403, code: "auth_scope_required", hint: `""`},
		"a 401 with no challenge":              {admit: refuse(httpwire.Anonymous(), "auth_required", ""), path: "/api/jobs", status: 500, code: "internal_not_run", hint: `""`},
		"a code off the row's Codes":           {admit: refuse(httpwire.Anonymous(), "auth_forbidden", ""), path: "/api/jobs", status: 500, code: "internal_not_run", hint: `""`},
		"a code no catalog row holds":          {admit: refuse(httpwire.Anonymous(), "no_such_code", ""), path: "/api/jobs", status: 500, code: "internal_not_run", hint: `""`},
		"a key on a Session row":               {admit: admit(key, "session"), path: "/api/jobs", status: 500, code: "internal_not_run", hint: "-"},
		"anonymous on a Session row":           {admit: admit(httpwire.Anonymous(), "session"), path: "/api/jobs", status: 500, code: "internal_not_run", hint: "-"},
		"a session on a Public row":            {admit: admit(session, ""), path: "/api/sso", status: 500, code: "internal_not_run", hint: "-"},
		"a scheme the row does not accept":     {admit: admit(session, "key"), path: "/api/jobs", status: 500, code: "internal_not_run", hint: "-"},
		"a scheme the table does not offer":    {admit: admit(key, "other"), path: "/api/jobs/x", status: 500, code: "internal_not_run", hint: "-"},
		"a zero admission":                     {admit: func(*http.Request) httpwire.Admission { return httpwire.Admission{} }, path: "/api/jobs", status: 500, code: "internal_not_run", hint: "-"},
		"a zero principal admitted":            {admit: admit(httpwire.Principal{}, "session"), path: "/api/jobs", status: 500, code: "internal_not_run", hint: "-"},
		"Unknown on a Session row":             {admit: func(*http.Request) httpwire.Admission { return httpwire.Unknown() }, accounts: true, path: "/api/jobs", status: 503, code: "accounts_unavailable", hint: "-", retryAfter: "5"},
		"Unknown on a Public row":              {admit: func(*http.Request) httpwire.Admission { return httpwire.Unknown() }, accounts: true, path: "/api/sso", status: 503, code: "accounts_unavailable", hint: "-", retryAfter: "5"},
		"Unknown on a row whose Codes omit it": {admit: func(*http.Request) httpwire.Admission { return httpwire.Unknown() }, path: "/api/jobs", status: 500, code: "internal_not_run", hint: "-"},
	} {
		t.Run(name, func(t *testing.T) {
			g := funcGuard{admit: func(r *http.Request, _ string, _ httpwire.Access, _ bool) httpwire.Admission { return tc.admit(r) }, more: []errcode.Code{"auth_scope_required"}, accounts: tc.accounts}
			c, runs, _ := principalCase(t, g)
			c.opts["logger"] = httpwire.WithLogger(slog.New(&logSink{}))
			rec := httptest.NewRecorder()
			c.mustBuild(t).ServeHTTP(rec, gatedRequest(http.MethodGet, tc.path, nil))
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body)
			}
			if tc.code != "" {
				if env := envelopeOf(t, rec); env.Code != tc.code {
					t.Errorf("code %q, want %q", env.Code, tc.code)
				}
				if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
					t.Errorf("Cache-Control %q, want no-store", cc)
				}
			}
			if got := rec.Header().Get("WWW-Authenticate"); got != tc.challenge {
				t.Errorf("WWW-Authenticate %q, want %q", got, tc.challenge)
			}
			hint, present := rec.Header()["Account-Hint"]
			switch {
			case tc.hint == "-" && present:
				t.Errorf("Account-Hint %q, want none", hint)
			case tc.hint != "-" && (!present || hint[0] != tc.hint):
				t.Errorf("Account-Hint %q, want %s", hint, tc.hint)
			}
			if got := rec.Header().Get("Retry-After"); got != tc.retryAfter {
				t.Errorf("Retry-After %q, want %q", got, tc.retryAfter)
			}
			if got := runs.Load(); got != tc.runs {
				t.Errorf("the row ran %d times, want %d", got, tc.runs)
			}
		})
	}
}

// A guard's refusal the binder cannot write as given answers
// internal_not_run only for a NoEffect code; one without NoEffect may have
// acted, such as a throttle that counts the request, so it answers
// internal_error, logged.
func TestAGuardsUnwritableRefusalKeepsItsEffect(t *testing.T) {
	type undeclared struct{ N int }
	// bulky's members, each at the 512-byte bound, escape six-fold in JSON:
	// with the longest message and remediation the envelope cannot fit.
	type bulky struct {
		A string `json:"a"`
		B string `json:"b"`
		C string `json:"c"`
		D string `json:"d"`
		E string `json:"e"`
		F string `json:"f"`
		G string `json:"g"`
	}
	wide := strings.Repeat("<", 512)
	big := bulky{wide, wide, wide, wide, wide, wide, wide}
	long := strings.Repeat("<", 4096)
	specs := map[errcode.Code]httpwire.Spec{
		"app_bulky":           {Status: http.StatusForbidden, Remediation: long, NoEffect: true, PreLookup: true, Detail: reflect.TypeFor[bulky]()},
		"app_bulky_counting":  {Status: http.StatusForbidden, Remediation: long, PreLookup: true, Detail: reflect.TypeFor[bulky]()},
		"auth_scope_required": {Status: http.StatusForbidden, Remediation: "Use a key with the scope.", NoEffect: true, PreLookup: true},
		"app_counting":        {Status: http.StatusTooManyRequests, Remediation: "Wait.", PreLookup: true, RetryAfter: time.Second},
		"app_quiet":           {Status: http.StatusTooManyRequests, Remediation: "Wait.", NoEffect: true, PreLookup: true, RetryAfter: time.Second},
		"auth_counted":        {Status: http.StatusUnauthorized, Remediation: "Sign in.", PreLookup: true},
		"app_unlisted":        {Status: http.StatusForbidden, Remediation: "Ask the owner.", PreLookup: true},
	}
	for name, tc := range map[string]struct {
		e    *httpwire.Error
		code errcode.Code
		log  string
	}{
		"an effectful code with a detail it does not declare": {&httpwire.Error{Code: "app_counting", Detail: undeclared{1}}, "internal_error", "httpwire.refusal.detail_invalid"},
		"a NoEffect code with a detail it does not declare":   {&httpwire.Error{Code: "app_quiet", Detail: undeclared{1}}, "internal_not_run", "httpwire.refusal.detail_invalid"},
		"an effectful code with a field it cannot carry":      {&httpwire.Error{Code: "app_counting", Fields: []errcode.Field{{Path: "n", Code: "app_unlisted"}}}, "internal_error", "httpwire.refusal.field_code_undeclared"},
		"a NoEffect code with a field it cannot carry":        {&httpwire.Error{Code: "app_quiet", Fields: []errcode.Field{{Path: "n", Code: "app_unlisted"}}}, "internal_not_run", "httpwire.refusal.field_code_undeclared"},
		"an effectful code over the envelope's size":          {&httpwire.Error{Code: "app_bulky_counting", Message: long, Detail: big}, "internal_error", "httpwire.envelope.too_large"},
		"a NoEffect code over the envelope's size":            {&httpwire.Error{Code: "app_bulky", Message: long, Detail: big}, "internal_not_run", "httpwire.envelope.too_large"},
		"an effectful code off the row's Codes":               {&httpwire.Error{Code: "app_unlisted"}, "internal_error", "httpwire.guard.code_undeclared"},
		"a NoEffect code off the row's Codes":                 {&httpwire.Error{Code: "auth_forbidden"}, "internal_not_run", "httpwire.guard.code_undeclared"},
		"an effectful 401 with no challenge":                  {&httpwire.Error{Code: "auth_counted"}, "internal_error", "httpwire.guard.challenge_missing"},
		"a NoEffect 401 with no challenge":                    {&httpwire.Error{Code: "auth_required"}, "internal_not_run", "httpwire.guard.challenge_missing"},
		"a NoEffect 401 with a blank challenge":               {&httpwire.Error{Code: "auth_required"}, "internal_not_run", "httpwire.guard.challenge_missing"},
	} {
		t.Run(name, func(t *testing.T) {
			var admits atomic.Int64
			g := funcGuard{admit: func(*http.Request, string, httpwire.Access, bool) httpwire.Admission {
				admits.Add(1)
				challenge := ""
				if strings.Contains(name, "blank") {
					challenge = " \t"
				}
				return httpwire.Refuse(httpwire.Anonymous(), tc.e, challenge)
			}, more: []errcode.Code{"auth_scope_required", "app_counting", "app_quiet", "auth_counted", "app_bulky", "app_bulky_counting"}}
			c, runs, _ := principalCase(t, g)
			c.tb.Catalog = fixtureCatalog(t, specs)
			sink := &logSink{}
			c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
			rec := httptest.NewRecorder()
			c.mustBuild(t).ServeHTTP(rec, gatedRequest(http.MethodGet, "/api/jobs", nil))
			if env := envelopeOf(t, rec); rec.Code != http.StatusInternalServerError || env.Code != tc.code {
				t.Errorf("answered %d %s, want 500 %s", rec.Code, env.Code, tc.code)
			}
			if admits.Load() != 1 || runs.Load() != 0 || rec.Header().Get("WWW-Authenticate") != "" {
				t.Errorf("Admit ran %d times, the row %d, challenge %q; want one Admit, no run and no challenge", admits.Load(), runs.Load(), rec.Header().Get("WWW-Authenticate"))
			}
			if !sink.has("ERROR", tc.log) {
				t.Errorf("logged %q, want a line holding %q", sink.all(), tc.log)
			}
		})
	}
}

// A verified key refused on a PersonOnly row keeps the Guard's declared
// person_required, and the row does not run.
func TestAKeyRefusedOnAPersonOnlyRow(t *testing.T) {
	g := funcGuard{admit: func(r *http.Request, _ string, a httpwire.Access, _ bool) httpwire.Admission {
		if a.PersonOnly {
			return httpwire.Refuse(httpwire.KeyPrincipal("k:1", nil), &httpwire.Error{Code: "person_required", Message: "use a session"}, "")
		}
		return httpwire.Admitted(r.Context(), httpwire.SessionPrincipal("s:1", hintA, nil), "session")
	}}
	c, _, _ := principalCase(t, personFuncGuard{funcGuard: g, person: func(context.Context, string) error { return nil }})
	var ran atomic.Int64
	c.binds["settings.save"] = httpwire.Bind("settings.save", func(context.Context, httpwire.Call[noP, noQ, otherBody, noH]) (httpwire.None, error) {
		ran.Add(1)
		return httpwire.None{}, nil
	})
	r := gatedRequest(http.MethodPut, "/api/settings", strings.NewReader(`{}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("If-Match", fixtureIfMatch)
	rec := httptest.NewRecorder()
	c.mustBuild(t).ServeHTTP(rec, r)
	if rec.Code != http.StatusForbidden || envelopeOf(t, rec).Code != "person_required" || ran.Load() != 0 {
		t.Errorf("answered %d %s with %d runs, want 403 person_required and none", rec.Code, rec.Body, ran.Load())
	}
}

// Admit is called once per request reaching it and never for a request
// refused before it.
func TestAdmitIsCalledOncePerRequestReachingIt(t *testing.T) {
	for name, tc := range map[string]struct {
		build func() *http.Request
		calls int64
	}{
		"a read":       {func() *http.Request { return gatedRequest(http.MethodGet, "/api/jobs", nil) }, 1},
		"a Public row": {func() *http.Request { return gatedRequest(http.MethodGet, "/api/sso", nil) }, 1},
		"a refused request": {func() *http.Request {
			r := gatedRequest(http.MethodGet, "/api/jobs", nil)
			r.Header.Set("Refuse", "1")
			return r
		}, 1},
		"below the client floor": {func() *http.Request {
			r := gatedRequest(http.MethodGet, "/api/jobs", nil)
			r.Header.Set("Client-Version", "0")
			return r
		}, 0},
		"an ungated write": {func() *http.Request {
			r := httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(`{}`))
			r.Header.Set("Content-Type", "application/json")
			return r
		}, 0},
		"no route":       {func() *http.Request { return gatedRequest(http.MethodGet, "/api/nothing", nil) }, 0},
		"another method": {func() *http.Request { return gatedRequest(http.MethodPut, "/api/jobs", nil) }, 0},
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int64
			g := funcGuard{admit: func(r *http.Request, _ string, a httpwire.Access, _ bool) httpwire.Admission {
				calls.Add(1)
				if r.Header.Get("Refuse") != "" {
					return httpwire.Refuse(httpwire.Anonymous(), &httpwire.Error{Code: "auth_required"}, `Cookie realm="app"`)
				}
				if a.Class == httpwire.Public {
					return httpwire.Admitted(r.Context(), httpwire.Anonymous(), "")
				}
				return httpwire.Admitted(r.Context(), httpwire.SessionPrincipal("s:1", hintA, nil), "session")
			}}
			c, _, _ := principalCase(t, g)
			c.opts["floor"] = httpwire.WithClientFloor(httpwire.ClientFloor{
				Below:   func(v string) bool { return v == "0" },
				Message: "install a newer client",
			})
			c.mustBuild(t).ServeHTTP(httptest.NewRecorder(), tc.build())
			if got := calls.Load(); got != tc.calls {
				t.Errorf("Admit called %d times, want %d", got, tc.calls)
			}
		})
	}
}

// Admit is told whether the row holds a connection: true on a Held and a
// Stream row, false on any other.
func TestAdmitIsToldWhetherTheRowHolds(t *testing.T) {
	var mu sync.Mutex
	holds := map[string]bool{}
	g := funcGuard{admit: func(r *http.Request, row string, a httpwire.Access, h bool) httpwire.Admission {
		mu.Lock()
		holds[row] = h
		mu.Unlock()
		if a.Class == httpwire.Public {
			return httpwire.Admitted(r.Context(), httpwire.Anonymous(), "")
		}
		return httpwire.Admitted(r.Context(), httpwire.SessionPrincipal("s:1", hintA, nil), "session")
	}}
	c, _, _ := principalCase(t, g)
	api := c.mustBuild(t)
	for _, path := range []string{"/api/jobs", "/api/jobs/x", "/api/sso", "/api/events/wait", "/api/stream"} {
		r := gatedRequest(http.MethodGet, path, nil)
		api.ServeHTTP(httptest.NewRecorder(), r)
	}
	want := map[string]bool{"jobs.list": false, "job.get": false, "auth.sso": false, "events.wait": true, "live.stream": true}
	for row, w := range want {
		if got, ok := holds[row]; !ok || got != w {
			t.Errorf("row %s: holds %v (called %v), want %v", row, got, ok, w)
		}
	}
}

// Admit sees a bodiless copy of the request and a copy of the row's
// Access: its edits reach neither the handler nor a later request's
// check.
func TestAdmitSeesACopy(t *testing.T) {
	var bodies []bool
	g := funcGuard{admit: func(r *http.Request, _ string, a httpwire.Access, _ bool) httpwire.Admission {
		bodies = append(bodies, r.Body == http.NoBody)
		r.Method = http.MethodDelete
		r.Header.Set("X-Edited", "1")
		r.URL.Path = "/elsewhere"
		a.Schemes[0] = "key"
		a.Class = httpwire.Public
		return httpwire.Admitted(r.Context(), httpwire.SessionPrincipal("s:1", hintA, nil), "session")
	}}
	c, _, _ := principalCase(t, personFuncGuard{funcGuard: g, person: func(context.Context, string) error { return nil }})
	var got []string
	c.binds["archive.export"] = bindHandler("archive.export", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.Path+" "+r.Header.Get("X-Edited"))
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write([]byte("PK"))
	}))
	api := c.mustBuild(t)
	for range 2 {
		r := gatedRequest(http.MethodPost, "/api/archive/export", strings.NewReader("x"))
		r.Header.Set("Account-Expect", `"`+hintA+`"`)
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK {
			t.Fatalf("answered %d %s, want 200", rec.Code, rec.Body)
		}
	}
	if want := []bool{true, true}; !slices.Equal(bodies, want) {
		t.Errorf("Admit saw a bodiless request %v, want %v", bodies, want)
	}
	if want := []string{"POST /api/archive/export ", "POST /api/archive/export "}; !slices.Equal(got, want) {
		t.Errorf("the handler saw %q, want %q", got, want)
	}
}

type ctxKey struct{}

// The row runs under the admission's context: its values reach the
// handler, and a cancel ends a held and a streaming row.
func TestTheRowRunsUnderTheAdmissionsContext(t *testing.T) {
	t.Run("its values", func(t *testing.T) {
		g := funcGuard{admit: func(r *http.Request, _ string, _ httpwire.Access, _ bool) httpwire.Admission {
			return httpwire.Admitted(context.WithValue(r.Context(), ctxKey{}, "guard"), httpwire.SessionPrincipal("s:1", hintA, nil), "session")
		}}
		c, _, _ := principalCase(t, g)
		var got any
		c.binds["jobs.list"] = httpwire.Bind("jobs.list", func(ctx context.Context, _ httpwire.Call[noP, jobsQuery, noB, noH]) (httpwire.List[job], error) {
			got = ctx.Value(ctxKey{})
			return httpwire.List[job]{}, nil
		})
		c.mustBuild(t).ServeHTTP(httptest.NewRecorder(), gatedRequest(http.MethodGet, "/api/jobs", nil))
		if got != "guard" {
			t.Errorf("the handler's context holds %v, want the admission's value", got)
		}
	})
	for name, path := range map[string]string{"a held row": "/api/events/wait", "a streaming row": "/api/stream"} {
		t.Run("a cancel ends "+name, func(t *testing.T) {
			revoke := make(chan struct{})
			g := funcGuard{admit: func(r *http.Request, _ string, _ httpwire.Access, _ bool) httpwire.Admission {
				ctx, cancel := context.WithCancel(r.Context())
				go func() { <-revoke; cancel() }()
				return httpwire.Admitted(ctx, httpwire.SessionPrincipal("s:1", hintA, nil), "session")
			}}
			c, _, _ := principalCase(t, g)
			ended := make(chan struct{})
			wait := func(ctx context.Context) {
				<-ctx.Done()
				close(ended)
			}
			c.binds["events.wait"] = httpwire.Bind("events.wait", func(ctx context.Context, _ httpwire.Call[noP, noQ, noB, noH]) (httpwire.Status[nudge], error) {
				wait(ctx)
				return httpwire.Answer(http.StatusNoContent, nudge{}), nil
			})
			c.binds["live.stream"] = httpwire.BindStream("live.stream", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				wait(r.Context())
			}))
			api := c.mustBuild(t)
			done := make(chan struct{})
			go func() {
				api.ServeHTTP(httptest.NewRecorder(), gatedRequest(http.MethodGet, path, nil))
				close(done)
			}()
			close(revoke)
			select {
			case <-ended:
				<-done
			case <-time.After(10 * time.Second):
				t.Fatal("the row did not end when its admission's context was cancelled")
			}
		})
	}
}

// A nil admission context keeps the request's only on a row that does not
// hold: a Held or Stream row runs under the hold's context, which the guard
// ends with the credential, so with none it answers internal_not_run,
// logged naming the row, and runs nothing (owner 8 Dec).
func TestAHoldingRowRunsOnlyUnderItsHoldsContext(t *testing.T) {
	for name, tc := range map[string]struct {
		path, row string
		status    int
		runs      bool
	}{
		"a streaming row refuses":       {"/api/stream", "live.stream", http.StatusInternalServerError, false},
		"a held row refuses":            {"/api/events/wait", "events.wait", http.StatusInternalServerError, false},
		"a row that does not hold runs": {"/api/jobs", "jobs.list", http.StatusOK, true},
	} {
		t.Run(name, func(t *testing.T) {
			g := funcGuard{admit: func(*http.Request, string, httpwire.Access, bool) httpwire.Admission {
				return httpwire.Admitted(nil, httpwire.SessionPrincipal("s:1", hintA, nil), "session") //nolint:staticcheck // the nil context is the case under test
			}}
			c, _, _ := principalCase(t, g)
			sink := &logSink{}
			c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
			var got []any
			c.binds["jobs.list"] = httpwire.Bind("jobs.list", func(ctx context.Context, _ httpwire.Call[noP, jobsQuery, noB, noH]) (httpwire.List[job], error) {
				got = append(got, ctx.Value(ctxKey{}))
				return httpwire.List[job]{}, nil
			})
			c.binds["events.wait"] = httpwire.Bind("events.wait", func(ctx context.Context, _ httpwire.Call[noP, noQ, noB, noH]) (httpwire.Status[nudge], error) {
				got = append(got, ctx.Value(ctxKey{}))
				return httpwire.Answer(http.StatusNoContent, nudge{}), nil
			})
			c.binds["live.stream"] = httpwire.BindStream("live.stream", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = append(got, r.Context().Value(ctxKey{}))
				w.Header().Set("Content-Type", "text/event-stream")
			}))
			r := gatedRequest(http.MethodGet, tc.path, nil)
			r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, "request"))
			rec := httptest.NewRecorder()
			c.mustBuild(t).ServeHTTP(rec, r)
			if rec.Code != tc.status {
				t.Errorf("answered %d %s, want %d", rec.Code, rec.Body, tc.status)
			}
			if want := []any{"request"}; tc.runs != slices.Equal(got, want) {
				t.Errorf("the row ran with %v, want running %v under the request's context", got, tc.runs)
			}
			if !tc.runs {
				if env := envelopeOf(t, rec); env.Code != "internal_not_run" {
					t.Errorf("answered %q, want internal_not_run", env.Code)
				}
				if !sink.has("ERROR", "row="+tc.row) {
					t.Errorf("logged %v, want an ERROR naming the row", sink.all())
				}
			}
		})
	}
}

// A handler reads its principal through PrincipalOf, the owner
// WithCursorOwner named from it included; a Public row reads Anonymous
// whatever the request carries, and so does a guardless table's.
func TestPrincipalOf(t *testing.T) {
	session := httpwire.SessionPrincipal("s:1", hintA, "ext")
	g := admitting(session, "session")
	t.Run("a session row", func(t *testing.T) {
		c, _, ran := principalCase(t, g)
		c.opts["cursorOwner"] = httpwire.WithCursorOwner(func(p httpwire.Principal) string { return "u:" + p.Credential() })
		c.mustBuild(t).ServeHTTP(httptest.NewRecorder(), gatedRequest(http.MethodGet, "/api/jobs", nil))
		p := ran.Load()
		if p == nil || p.Kind() != httpwire.ShapeSession || p.Credential() != "s:1" || p.Hint() != hintA || p.Owner() != "u:s:1" || p.Ext() != "ext" {
			t.Errorf("PrincipalOf = %+v, want the admitted session with owner u:s:1", p)
		}
	})
	t.Run("a Public row", func(t *testing.T) {
		c, _, ran := principalCase(t, g)
		r := gatedRequest(http.MethodGet, "/api/sso", nil)
		r.AddCookie(&http.Cookie{Name: "sid", Value: "stale"})
		r.Header.Set("Authorization", "Bearer k")
		c.mustBuild(t).ServeHTTP(httptest.NewRecorder(), r)
		if p := ran.Load(); p == nil || p.Kind() != httpwire.ShapeAnonymous || p.Credential() != "" || p.Owner() != "" {
			t.Errorf("PrincipalOf = %+v, want Anonymous", p)
		}
	})
	t.Run("a guardless Public table", func(t *testing.T) {
		tb := fixtureTable(t)
		tb.Endpoints = []httpwire.Endpoint{*row(tb, "auth.sso")}
		tb.Schemes, tb.Lists = nil, httpwire.Access{}
		var got *httpwire.Principal
		b := bindHandler("auth.sso", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := httpwire.PrincipalOf(r.Context())
			got = &p
			http.Redirect(w, r, "/signed-in", http.StatusFound)
		}))
		api, err := httpwire.New(described(tb), []httpwire.Binding{b}, httpwire.WithSchema([]byte(`{}`)), httpwire.WithClientFloor(httpwire.ClientFloor{
			Below: func(string) bool { return false }, Message: "install a newer client",
		}))
		if err != nil {
			t.Fatal(err)
		}
		api.ServeHTTP(httptest.NewRecorder(), gatedRequest(http.MethodGet, "/api/sso", nil))
		if got == nil || got.Kind() != httpwire.ShapeAnonymous {
			t.Errorf("PrincipalOf = %+v, want Anonymous", got)
		}
	})
	t.Run("outside a request", func(t *testing.T) {
		if p := httpwire.PrincipalOf(context.Background()); p != (httpwire.Principal{}) {
			t.Errorf("PrincipalOf = %+v, want the zero Principal", p)
		}
	})
}

// New refuses a table whose rows need a principal option it lacks.
func TestNewRefusesAMissingPrincipalOption(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(*apiCase)
		want string
	}{
		"a protected row with no guard": {func(c *apiCase) { delete(c.opts, "guard") }, "needs a guard: pass WithGuard"},
		"a protected row with no owner": {func(c *apiCase) { delete(c.opts, "cursorOwner") }, "needs WithCursorOwner"},
		"a key row with no key rate":    {func(c *apiCase) { acceptKeyRow(c); delete(c.opts, "keyRate") }, "needs WithKeyRate"},
		"an in-row action with no PersonGuard": {func(c *apiCase) {
			c.opts["guard"] = httpwire.WithGuard(twoMethodGuard{admitting(httpwire.Anonymous(), "")})
			row(c.tb, "settings.save").PersonActions = nil
		}, `row "archive.export": a row listing PersonActions needs a Guard implementing PersonGuard`},
		"a whole-row action with no PersonGuard": {func(c *apiCase) {
			c.opts["guard"] = httpwire.WithGuard(twoMethodGuard{admitting(httpwire.Anonymous(), "")})
			row(c.tb, "archive.export").PersonActions = nil
		}, `row "settings.save": a row listing PersonActions needs a Guard implementing PersonGuard`},
		"a guardless Public SetsCredential row": {func(c *apiCase) {
			c.tb.Endpoints = []httpwire.Endpoint{*row(c.tb, "auth.sso")}
			row(c.tb, "auth.sso").SetsCredential = true
			delete(c.opts, "guard")
		}, "a Public SetsCredential row needs WithGuard"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			tc.edit(c)
			_, err := c.build()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("New = %v, want a refusal naming %q", err, tc.want)
			}
		})
	}
}

// acceptKeyRow makes job.get a Scoped row accepting a key, for New's
// checks alone.
func acceptKeyRow(c *apiCase) {
	c.tb.Schemes = append(c.tb.Schemes, keyScheme)
	row(c.tb, "job.get").Access = httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "read"}
}

// A standalone app's two-method Guard serves its table, and no row
// publishes accounts_unavailable when the Guard lists none.
func TestATwoMethodGuardStandsAlone(t *testing.T) {
	c, _, _ := principalCase(t, twoMethodGuard{admitting(httpwire.SessionPrincipal("s:1", hintA, nil), "session")})
	c.tb.Lists = httpwire.Access{} // live lists need a ListGuard
	row(c.tb, "jobs.list").Changes, row(c.tb, "job.get").Changes = nil, nil
	api := c.mustBuild(t)
	for _, ep := range api.Table().Endpoints {
		if slices.Contains(ep.Errors, "accounts_unavailable") {
			t.Errorf("row %s publishes accounts_unavailable, which its Guard does not list", ep.Name)
		}
	}
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, gatedRequest(http.MethodGet, "/api/jobs", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("answered %d %s, want 200", rec.Code, rec.Body)
	}
}

// A key admitted on a row is charged one token of its own credential's
// bucket; a session is never charged.
func TestTheKeyRateChargesTheKeysCredential(t *testing.T) {
	key := map[string]httpwire.Principal{"a": httpwire.KeyPrincipal("k:a", nil), "b": httpwire.KeyPrincipal("k:b", nil)}
	g := funcGuard{admit: func(r *http.Request, _ string, a httpwire.Access, _ bool) httpwire.Admission {
		if p, ok := key[r.Header.Get("Key")]; ok {
			return httpwire.Admitted(r.Context(), p, "key")
		}
		return httpwire.Admitted(r.Context(), httpwire.SessionPrincipal("s:1", hintA, nil), "session")
	}}
	c, _, _ := principalCase(t, g)
	limiter, err := httpserver.NewKeyedRateLimiter(httpserver.KeyedRate{Burst: 1, Interval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	c.opts["keyRate"] = httpwire.WithKeyRate(limiter)
	api := c.mustBuild(t)
	for _, tc := range []struct {
		key    string
		status int
	}{{"a", 200}, {"a", 429}, {"b", 200}, {"", 200}, {"", 200}} {
		r := gatedRequest(http.MethodGet, "/api/jobs/x", nil)
		r.Header.Set("Key", tc.key)
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, r)
		if rec.Code != tc.status {
			t.Errorf("key %q answered %d, want %d", tc.key, rec.Code, tc.status)
		}
	}
}

// A sealed handle is bound to the principal's credential, so it opens for
// the same session after its hint changes (a renewal or step-up keeps the
// credential) and for no other.
func TestASealedHandleFollowsTheCredential(t *testing.T) {
	var handle string
	var opened []bool
	g := funcGuard{admit: func(r *http.Request, _ string, a httpwire.Access, _ bool) httpwire.Admission {
		if a.Class == httpwire.Public {
			return httpwire.Admitted(r.Context(), httpwire.Anonymous(), "")
		}
		cred, hint, _ := strings.Cut(r.Header.Get("As"), " ")
		return httpwire.Admitted(r.Context(), httpwire.SessionPrincipal(cred, hint, nil), "session")
	}}
	c, _, _ := principalCase(t, g)
	c.binds["jobs.list"] = httpwire.Bind("jobs.list", func(ctx context.Context, _ httpwire.Call[noP, jobsQuery, noB, noH]) (httpwire.List[job], error) {
		if handle == "" {
			h, err := httpwire.Seal(ctx, "test", []byte("v"), time.Minute)
			if err != nil {
				return httpwire.List[job]{}, err
			}
			handle = h
			return httpwire.List[job]{}, nil
		}
		_, err := httpwire.Open(ctx, "test", handle)
		opened = append(opened, err == nil)
		return httpwire.List[job]{}, nil
	})
	api := c.mustBuild(t)
	for _, as := range []string{"s:1 " + hintA, "s:1 " + hintB, "s:2 " + hintA} {
		r := gatedRequest(http.MethodGet, "/api/jobs", nil)
		r.Header.Set("As", as)
		api.ServeHTTP(httptest.NewRecorder(), r)
	}
	if want := []bool{true, false}; !slices.Equal(opened, want) {
		t.Errorf("opened %v, want %v (the same credential under a new hint, then another credential)", opened, want)
	}
}

// Wire-Passive is the wire's own header: the binder neither reads nor strips
// it, so the Guard reads it as sent, and the request is answered as one
// without it. A header scheme naming it is refused.
func TestWirePassiveReachesTheGuardAsSent(t *testing.T) {
	var seen atomic.Pointer[[]string]
	g := funcGuard{admit: func(r *http.Request, _ string, _ httpwire.Access, _ bool) httpwire.Admission {
		v := r.Header.Values(httpwire.HeaderPassive)
		seen.Store(&v)
		return httpwire.Admitted(r.Context(), httpwire.SessionPrincipal("s:1", hintA, nil), "session")
	}}
	c, runs, _ := principalCase(t, g)
	api := c.mustBuild(t)
	answer := func(passive string) (int, string) {
		r := gatedRequest(http.MethodGet, "/api/jobs/one", nil)
		if passive != "" {
			r.Header.Set(httpwire.HeaderPassive, passive)
		}
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, r)
		return rec.Code, rec.Body.String()
	}
	plainCode, plainBody := answer("")
	code, body := answer("?1")
	if got := seen.Load(); got == nil || !slices.Equal(*got, []string{"?1"}) {
		t.Errorf("the Guard read Wire-Passive as %v, want [?1]", got)
	}
	if code != plainCode || body != plainBody || runs.Load() != 2 {
		t.Errorf("a passive read answered %d %s with %d runs, want %d %s as without the header, twice", code, body, runs.Load(), plainCode, plainBody)
	}
	runRefusals(t, map[string]refusal{
		"a header scheme": {func(tb *httpwire.Table) {
			tb.Schemes = append(tb.Schemes, httpwire.Scheme{Name: "agent", Kind: httpwire.SchemeAPIKeyHeader, Param: "wire-passive"})
			row(tb, "job.get").Access.Schemes = append(row(tb, "job.get").Access.Schemes, "agent")
		}, []string{`scheme "agent"`, `Param "Wire-Passive" is a header httpwire or the platform owns`}},
	})
}
