package httpwire_test

import (
	"log/slog"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
)

// fallThroughGuard refuses every request, then calls next as many times as
// calls says, a guard bug the binder must contain.
type fallThroughGuard struct {
	fixtureGuard
	catalog *httpwire.Catalog
	refuse  bool
	calls   int
}

func (g fallThroughGuard) Wrap(_ *httpwire.Endpoint, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g.refuse {
			g.catalog.WriteError(w, r, &httpwire.Error{Code: "auth_required", Message: "sign in"})
		}
		for range g.calls {
			next.ServeHTTP(w, r)
		}
	})
}

// countedArchive binds archive.export to a handler counting its runs.
func countedArchive(c *apiCase) *atomic.Int64 {
	var ran atomic.Int64
	c.binds["archive.export"] = httpwire.BindRaw("archive.export", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		ran.Add(1)
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write([]byte("PK"))
	}))
	return &ran
}

// A guard's refusal ends admission: a guard that refuses and then calls
// next never runs the handler, and a guard calling next twice runs it once.
func TestAGuardRefusalEndsAdmission(t *testing.T) {
	for name, tc := range map[string]struct {
		guard  fallThroughGuard
		status int
		runs   int64
	}{
		"a refusal then next": {fallThroughGuard{refuse: true, calls: 1}, http.StatusUnauthorized, 0},
		"next twice":          {fallThroughGuard{calls: 2}, http.StatusOK, 1},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			tc.guard.catalog = c.tb.Catalog
			c.opts["guard"] = httpwire.WithGuard(tc.guard)
			sink := &logSink{}
			c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
			ran := countedArchive(c)
			rec := answer(c.mustBuild(t), request(http.MethodPost, "/api/archive", ""))
			if rec.Code != tc.status || ran.Load() != tc.runs {
				t.Errorf("answered %d %s after %d runs, want %d after %d", rec.Code, rec.Body, ran.Load(), tc.status, tc.runs)
			}
			if !sink.has("ERROR", "guard", "next") {
				t.Errorf("logged %q, want an ERROR naming the guard's next call", sink.all())
			}
		})
	}
}

// schemeGuard admits every request as having authenticated by scheme.
type schemeGuard struct {
	fixtureGuard
	scheme string
}

func (g schemeGuard) Scheme(*http.Request) string { return g.scheme }

// A row runs only on a scheme its Access names: a guard admitting a
// request by another scheme is a wiring bug, answered internal_not_run
// before the handler, and logged.
func TestARowRunsOnlyOnItsSchemes(t *testing.T) {
	for scheme, want := range map[string]int{"session": http.StatusOK, "key": http.StatusInternalServerError, "": http.StatusInternalServerError} {
		t.Run(scheme, func(t *testing.T) {
			c := newCase(t)
			c.opts["guard"] = httpwire.WithGuard(schemeGuard{scheme: scheme})
			sink := &logSink{}
			c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
			ran := countedArchive(c)
			rec := answer(c.mustBuild(t), request(http.MethodPost, "/api/archive", ""))
			if rec.Code != want {
				t.Fatalf("answered %d %s, want %d", rec.Code, rec.Body, want)
			}
			if want == http.StatusOK {
				return
			}
			if codeOf(t, rec) != "internal_not_run" || ran.Load() != 0 || !sink.has("ERROR", "scheme") {
				t.Errorf("answered %s after %d runs, logged %q; want internal_not_run, no run, an ERROR naming the scheme", codeOf(t, rec), ran.Load(), sink.all())
			}
		})
	}
}

// keyGuard admits every request as an API key, which has no account hint.
type keyGuard struct{ fixtureGuard }

func (keyGuard) Shape(*http.Request) httpwire.Shape {
	return httpwire.Shape{Principal: httpwire.ShapeKey, Scopes: []string{"operate"}}
}

// The expected account compares the principal's kind with its hint: ""
// names no principal, so an API key, which has no hint, meets every
// present Account-Expect with account_mismatch, while an anonymous request
// matches "" and a key naming none passes.
func TestTheExpectedAccountComparesThePrincipalKind(t *testing.T) {
	for name, tc := range map[string]struct {
		guard  httpwire.Guard
		header []string
		code   httpserver.ErrorCode
	}{
		"a key expecting signed out":       {keyGuard{}, []string{"Account-Expect", `""`}, "account_mismatch"},
		"a key expecting an account":       {keyGuard{}, []string{"Account-Expect", `"YWNjb3VudGFhY2NvdW50YWFj"`}, "account_mismatch"},
		"a key expecting none":             {keyGuard{}, nil, ""},
		"anonymous expecting signed out":   {fixtureGuard{}, []string{"Account-Expect", `""`}, ""},
		"anonymous expecting an account":   {fixtureGuard{}, []string{"Account-Expect", `"YWNjb3VudGFhY2NvdW50YWFj"`}, "account_mismatch"},
		"a key's write expecting none":     {keyGuard{}, []string{"Method", http.MethodPost}, ""},
		"a key's write expecting sign out": {keyGuard{}, []string{"Method", http.MethodPost, "Account-Expect", `""`}, "account_mismatch"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			c.opts["guard"] = httpwire.WithGuard(tc.guard)
			ran := countedArchive(c)
			api := c.mustBuild(t)
			method, path, header := http.MethodGet, "/api/jobs", tc.header
			if len(header) >= 2 && header[0] == "Method" {
				method, path, header = header[1], "/api/archive", header[2:]
			}
			rec := answer(api, request(method, path, "", header...))
			if got := codeOf(t, rec); got != tc.code {
				t.Errorf("answered %d %s, want code %q", rec.Code, rec.Body, tc.code)
			}
			if tc.code != "" && ran.Load() != 0 {
				t.Errorf("the handler ran %d times beside a refusal", ran.Load())
			}
		})
	}
}

// A mount's request meets the same expected-account check before the
// mount runs: one built for another account, or a session's write naming
// none, answers account_mismatch and the mount never answers.
func TestAMountMeetsTheExpectedAccount(t *testing.T) {
	const other = `"b3RoZXJvdGhlcm90aGVyb3Ro"`
	tg := driveTargets["auth.keyCreate"]
	for name, tc := range map[string]struct {
		header []string
		status int
	}{
		"naming its own account": {nil, http.StatusNoContent},
		"naming another":         {[]string{"Account-Expect", other}, http.StatusConflict},
		"a write naming none":    {[]string{hNoExp, "1"}, http.StatusConflict},
	} {
		t.Run(name, func(t *testing.T) {
			rec := answer(newDrive(t), request(tg.method, tg.path, tg.body, tc.header...))
			if rec.Code != tc.status {
				t.Errorf("answered %d %s, want %d", rec.Code, rec.Body, tc.status)
			}
		})
	}
}
