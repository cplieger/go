package httpwiretest_test

import (
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
)

// matrixAPI is the matrix's table as an app builds it, its document changed by
// edit.
func matrixAPI(t *testing.T, g httpwire.Guard, edit func(row string, op map[string]any)) *httpwire.API {
	t.Helper()
	tb := described(matrixTable(t))
	var rows []string
	for i := range tb.Endpoints {
		rows = append(rows, tb.Endpoints[i].Name)
	}
	api, err := httpwire.New(tb, scripted(tb, rows...), append(matrixOptions(t), httpwire.WithGuard(g), httpwire.WithSchema(statedDoc(t, tb, edit)))...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return api
}

// documentCredentials are the matrix's credentials and two sessions that ended.
func documentCredentials() []httpwiretest.Credential {
	ended := func(name string) httpwiretest.Credential {
		return httpwiretest.Credential{Name: name, Kind: httpwiretest.SessionInvalid, Apply: func(r *http.Request) *http.Request {
			c := r.Clone(r.Context())
			c.Header.Set("Principal", "invalid")
			return c
		}}
	}
	return append(matrixCredentials(), ended("an expired session"), ended("a revoked session"))
}

func TestAccessDocumentPassesADocumentTheGuardFollows(t *testing.T) {
	r := record(t, func(tb testing.TB) {
		httpwiretest.AccessDocument(tb, matrixAPI(t, newMatrixGuard(), nil), documentCredentials())
	})
	for _, s := range r.failures {
		t.Errorf("AccessDocument failed a document that the guard follows: %s", s)
	}
}

func TestAccessDocumentFindsWhereDocumentAndGuardDiffer(t *testing.T) {
	access := func(row, member string, v any) func(string, map[string]any) {
		return func(name string, op map[string]any) {
			if name == row {
				op["x-access"] = maps.Clone(op["x-access"].(map[string]any))
				op["x-access"].(map[string]any)[member] = v
			}
		}
	}
	with := func(row, credential string, code errcode.Code) func(*testing.T) httpwire.Guard {
		return func(t *testing.T) httpwire.Guard {
			g := newMatrixGuard()
			g.want[row][cellOf(t, credential)] = code
			return g
		}
	}
	for name, tc := range map[string]struct {
		guard func(*testing.T) httpwire.Guard // nil for one that follows its table
		edit  func(row string, op map[string]any)
		want  []string
		only  bool // whether it is the only failure
	}{
		"a guard that admits a key for a person": {guard: with("security.get", "an admin key", ""), want: []string{`"security.get": an admin key`, "the guard admits it", "takes no key"}, only: true},
		"a guard that admits a revoked key":      {guard: with("items.get", "a revoked key", ""), want: []string{`"items.get": an expired session`, "the guard admits it", "asks for a sign-in"}},
		"a guard that refuses a right key":       {guard: with("items.get", "a read key", codeScopeRequired), want: []string{`"items.get": a read key`, "the guard refuses it", "lets it in"}, only: true},
		"a document with a smaller scope":        {edit: access("items.delete", "scope", "read"), want: []string{`"items.delete": a read key`, "the guard refuses it", "lets it in"}},
		"a guard that knows one scope alone":     {guard: with("audit.get", "an operate key", codeScopeRequired), want: []string{`"audit.get": an operate key`, "the guard refuses it", "lets it in"}, only: true},
		"a document that names one scope alone":  {edit: access("audit.get", "or", []string{"export"}), want: []string{`"audit.get": an operate key`, "the guard admits it", "it asks for the scope admin or export"}, only: true},
		"a document of another class":            {edit: access("feed.get", "class", "scoped"), want: []string{`"feed.get": the session`, "the guard refuses it"}},
		"a document with no recent sign-in":      {edit: access("me.edit", "recent_auth", ""), want: []string{`"me.edit": the session`, "the guard refuses it"}},
		"a document of another recency":          {edit: access("security.edit", "recent_auth", "step_up"), want: []string{`"security.edit": a code-confirmed session`, "the guard refuses it"}, only: true},
		"a document with another scheme": {
			edit: func(row string, op map[string]any) {
				if row == "feed.get" {
					op["security"] = []any{map[string]any{"session": []string{}}}
				}
			},
			want: []string{`"feed.get": a read key`, `by the scheme "key"`},
		},
		"a document that asks for a session and a key together": {
			edit: func(row string, op map[string]any) {
				if row == "items.get" {
					op["security"] = []any{map[string]any{"session": []string{}, "key": []string{}}}
				}
			},
			want: []string{`"items.get": a read key`, `by the scheme "key"`},
		},
		"a document that leaves one scope out of security": {
			edit: func(row string, op map[string]any) {
				if row == "audit.get" {
					op["security"] = []any{map[string]any{"session": []string{"admin"}}, map[string]any{"key": []string{"admin"}}, map[string]any{"key": []string{"export"}}}
				}
			},
			want: []string{`"audit.get": an operate key`, `by the scheme "key"`}, only: true,
		},
		"a document that states nothing": {
			edit: func(row string, op map[string]any) {
				if row == "me.get" {
					delete(op, "x-access")
				}
			},
			want: []string{`"me.get"`, "states no x-access for GET /api/me"}, only: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			var g httpwire.Guard = newMatrixGuard()
			if tc.guard != nil {
				g = tc.guard(t)
			}
			api := matrixAPI(t, g, tc.edit)
			r := record(t, func(tb testing.TB) { httpwiretest.AccessDocument(tb, api, documentCredentials()) })
			if !r.failed(tc.want...) || tc.only && len(r.failures) != 1 {
				t.Errorf("failures %q; want one with %q", r.failures, tc.want)
			}
		})
	}
}

// An ended session is held to the guard's policy as a revoked key is.
func TestAccessMatrixTakesAnEndedSession(t *testing.T) {
	expect := func(row *httpwire.Endpoint, c httpwiretest.Credential) errcode.Code {
		if c.Kind == httpwiretest.SessionInvalid {
			c.Kind = httpwiretest.KeyInvalid
		}
		return matrixExpect(row, c)
	}
	for name, tc := range map[string]struct {
		expect  httpwiretest.Expect
		admits  bool
		failure []string
	}{
		"refused":                       {expect: expect},
		"admitted by the guard":         {expect: expect, admits: true, failure: []string{`"items.get": an expired session`, "the guard admitted it"}},
		"unknown to the guard's policy": {expect: matrixExpect, failure: []string{`"items.get": an expired session`, "Expect admits it on a row that is not Public"}},
	} {
		t.Run(name, func(t *testing.T) {
			g := newMatrixGuard()
			if tc.admits {
				g.want["items.get"][slices.Index(principalNames, "invalid")] = ""
			}
			r := record(t, func(rt testing.TB) {
				httpwiretest.AccessMatrix(rt, described(matrixTable(t)), g, documentCredentials(), tc.expect, matrixOptions(t)...)
			})
			if len(tc.failure) == 0 && len(r.failures) != 0 || len(tc.failure) != 0 && !r.failed(tc.failure...) {
				t.Errorf("failures %q; want one with %q", r.failures, tc.failure)
			}
		})
	}
}
