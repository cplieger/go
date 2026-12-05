package httpwire_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
)

// wrapGuard is a guard whose Wrap is wrap, admitting as fixtureGuard does.
type wrapGuard struct {
	fixtureGuard
	wrap func(ep *httpwire.Endpoint, next http.Handler) http.Handler
}

func (g wrapGuard) Wrap(ep *httpwire.Endpoint, next http.Handler) http.Handler {
	return g.wrap(ep, next)
}

// A guard's answer ends admission however the guard writes it: a catalog
// refusal into a buffering writer, followed by next, runs nothing; a next
// on a request whose context the guard replaced runs nothing and answers
// internal_not_run; and a status, body or flush the guard writes itself is
// answered as internal_not_run, since only the catalog's refusal says
// nothing ran.
func TestAGuardsAnswerEndsAdmissionHoweverItIsWritten(t *testing.T) {
	var catalog *httpwire.Catalog
	refuse := func(w http.ResponseWriter, r *http.Request) {
		catalog.WriteError(w, r, &httpwire.Error{Code: "auth_required", Message: "sign in"})
	}
	for name, tc := range map[string]struct {
		wrap   func(next http.Handler) http.Handler
		status int
		code   string
	}{
		"a catalog refusal into a buffer, then next": {func(next http.Handler) http.Handler {
			return http.TimeoutHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				refuse(w, r)
				next.ServeHTTP(w, r)
			}), time.Minute, "")
		}, http.StatusUnauthorized, "auth_required"},
		"next on a replaced context": {func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(w, r.WithContext(context.WithoutCancel(context.Background())))
			})
		}, http.StatusInternalServerError, "internal_not_run"},
		"a direct status": {func(http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) })
		}, http.StatusInternalServerError, "internal_not_run"},
		"a direct body": {func(http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("no")) })
		}, http.StatusInternalServerError, "internal_not_run"},
		"a direct flush": {func(http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _ = http.NewResponseController(w).Flush() })
		}, http.StatusInternalServerError, "internal_not_run"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			catalog = c.tb.Catalog
			c.opts["guard"] = httpwire.WithGuard(wrapGuard{wrap: func(_ *httpwire.Endpoint, next http.Handler) http.Handler { return tc.wrap(next) }})
			ran := countedArchive(c)
			rec := httptest.NewRecorder()
			c.mustBuild(t).ServeHTTP(rec, request(http.MethodPost, "/api/archive", ""))
			if rec.Code != tc.status || ran.Load() != 0 || string(codeOf(t, rec)) != tc.code {
				t.Errorf("answered %d %s after %d runs, want %d %s and no run", rec.Code, rec.Body, ran.Load(), tc.status, tc.code)
			}
		})
	}
}

// The guard is handed a copy of each row: a Wrap that edits the row it is
// given changes neither the schemes the binder admits nor any other fact
// it serves the row by.
func TestAGuardCannotEditTheRowItWraps(t *testing.T) {
	c := newCase(t)
	c.opts["guard"] = httpwire.WithGuard(wrapGuard{wrap: func(ep *httpwire.Endpoint, next http.Handler) http.Handler {
		ep.Access.Schemes = append(ep.Access.Schemes[:0], "key")
		ep.Keyed, ep.SetsCredential = !ep.Keyed, !ep.SetsCredential
		return next
	}})
	ran := countedArchive(c)
	api := c.mustBuild(t)
	if rec := answer(api, request(http.MethodPost, "/api/archive", "")); rec.Code != http.StatusOK || ran.Load() != 1 {
		t.Errorf("a session request answered %d %s after %d runs, want the row's 200", rec.Code, rec.Body, ran.Load())
	}
	if rec := answer(api, request(http.MethodPost, "/api/archive", "", "Scheme", "key")); codeOf(t, rec) != "internal_not_run" {
		t.Errorf("a key request answered %d %s, want internal_not_run", rec.Code, rec.Body)
	}
	if s := row(api.Table(), "archive.export").Access.Schemes; !slices.Equal(s, []string{"session"}) {
		t.Errorf("the served row's schemes are %v, want [session]", s)
	}
}
