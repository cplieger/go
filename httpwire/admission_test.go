package httpwire_test

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
)

// countedArchive binds archive.export to a handler counting its runs.
func countedArchive(c *apiCase) *atomic.Int64 {
	var ran atomic.Int64
	c.binds["archive.export"] = bindHandler("archive.export", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		ran.Add(1)
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write([]byte("PK"))
	}))
	return &ran
}

// keyGuard admits every request as an API key, which has no account hint,
// and Anonymous on a Public row.
type keyGuard struct{ fixtureGuard }

func (keyGuard) Admit(r *http.Request, _ string, a httpwire.Access, _ bool) httpwire.Admission {
	if a.Class == httpwire.Public {
		return httpwire.Admitted(r.Context(), httpwire.Anonymous(), "")
	}
	return httpwire.Admitted(r.Context(), httpwire.KeyPrincipal("k:1", nil), "key")
}

// The expected account compares the principal's kind with its hint: an
// API key, which has no hint, meets every present Account-Expect with
// account_mismatch, and a key naming none passes (a Public row's
// anonymous cases are TestTheExpectedAccountCheck's).
func TestTheExpectedAccountComparesThePrincipalKind(t *testing.T) {
	for name, tc := range map[string]struct {
		guard  httpwire.Guard
		header []string
		code   httpserver.ErrorCode
	}{
		"a key expecting signed out":       {keyGuard{}, []string{"Account-Expect", `""`}, "account_mismatch"},
		"a key expecting an account":       {keyGuard{}, []string{"Account-Expect", `"JLCKuuCV4XKvADNEiAJ3Cg"`}, "account_mismatch"},
		"a key expecting none":             {keyGuard{}, nil, ""},
		"a key's write expecting none":     {keyGuard{}, []string{"Method", http.MethodPost}, ""},
		"a key's write expecting sign out": {keyGuard{}, []string{"Method", http.MethodPost, "Account-Expect", `""`}, "account_mismatch"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			acceptKey(t, c)
			export := row(c.tb, "archive.export")
			export.Access, export.PersonActions = httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "operate"}, nil
			c.opts["guard"] = httpwire.WithGuard(tc.guard)
			ran := countedArchive(c)
			api := c.mustBuild(t)
			method, path, header := http.MethodGet, "/api/jobs/x", append([]string{hNoExp, "1"}, tc.header...)
			if len(header) >= 2 && header[0] == "Method" {
				method, path, header = header[1], "/api/archive", append([]string{hNoExp, "1"}, header[2:]...)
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
