package httpwire_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
)

// A guard editing an owner of the row it wraps, or the codes slice it
// answered, changes nothing the binder serves.
func TestAGuardCannotEditTheRowsOwnersOrCodes(t *testing.T) {
	c := newCase(t)
	c.opts["guard"] = httpwire.WithGuard(wrapGuard{wrap: func(ep *httpwire.Endpoint, next http.Handler) http.Handler {
		for _, o := range ep.Owners {
			o.Codes[0].Code = "job_busy"
		}
		return next
	}})
	c.binds["jobs.get"] = httpwire.Bind("jobs.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
		return job{}, errJobMissing
	})
	api := c.mustBuild(t)
	if rec := answer(api, request(http.MethodGet, "/api/jobs/one", "")); codeOf(t, rec) != "job_missing" {
		t.Errorf("answered %d %s, want job_missing", rec.Code, rec.Body)
	}
	if code := row(api.Table(), "jobs.get").Owners[0].Codes[0].Code; code != "job_missing" {
		t.Errorf("the served owner maps to %q, want job_missing", code)
	}
}

// The binder copies the codes Guard.Codes answers, so a guard reusing the
// slice changes no row's admitted refusals.
func TestAGuardReusingItsCodesSliceChangesNothing(t *testing.T) {
	c := newCase(t)
	g := &scratchGuard{catalog: c.tb.Catalog, buf: make([]httpserver.ErrorCode, 0, 16)}
	c.opts["guard"] = httpwire.WithGuard(g)
	api := c.mustBuild(t)
	for i := range cap(g.buf) {
		g.buf[:cap(g.buf)][i] = "auth_forbidden"
	}
	if rec := answer(api, request(http.MethodGet, "/api/jobs", "", "Refuse", "auth_required")); codeOf(t, rec) != "auth_required" {
		t.Errorf("answered %d %s, want auth_required", rec.Code, rec.Body)
	}
}

// scratchGuard answers every Codes call in one reused slice and refuses
// with the Refuse header's code.
type scratchGuard struct {
	fixtureGuard
	catalog *httpwire.Catalog
	buf     []httpserver.ErrorCode
}

func (g *scratchGuard) Codes(a httpwire.Access) []httpserver.ErrorCode {
	g.buf = append(g.buf[:0], guardCodes(a)...)
	return g.buf
}

func (g *scratchGuard) Wrap(_ *httpwire.Endpoint, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if code := r.Header.Get("Refuse"); code != "" {
			g.catalog.WriteError(w, r, &httpwire.Error{Code: httpserver.ErrorCode(code), Message: "refused"})
			return
		}
		next.ServeHTTP(w, r)
	})
}
