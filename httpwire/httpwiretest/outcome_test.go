package httpwiretest_test

import (
	"context"
	"net/http"
	"os"
	"testing"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
)

// outcomeAPI has a write row of each kind beside outcome_unknown: one not
// Keyed, one Keyed, one that cannot answer it, and a read.
func outcomeAPI(t *testing.T) *httpwire.API {
	t.Helper()
	doc, err := os.ReadFile("testdata/outcome.json")
	if err != nil {
		t.Fatal(err)
	}
	session := httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}}
	row := func(name, method, path, summary string, codes ...httpserver.ErrorCode) httpwire.Endpoint {
		return httpwire.Endpoint{Name: name, Method: method, Path: path, Summary: summary, Description: summary + ".", Access: session, Codes: codes}
	}
	keyed := row("act.keyed", http.MethodPost, "/act/keyed", "Act keyed", "outcome_unknown")
	keyed.Keyed = true
	c := httpwire.NewCatalog()
	if err := c.Add("auth_required", httpserver.CodeSpec{Status: http.StatusUnauthorized, Remediation: "Sign in.", NoEffect: true}); err != nil {
		t.Fatal(err)
	}
	if err := c.SetPreLookup("auth_required"); err != nil {
		t.Fatal(err)
	}
	tb := &httpwire.Table{Catalog: c, Prefix: "/api", Schemes: []httpwire.Scheme{{Name: "session", Kind: httpwire.SchemeAPIKeyCookie, Param: "sid"}, {Name: "key", Kind: httpwire.SchemeBearer}}, Endpoints: []httpwire.Endpoint{
		row("act.unkeyed", http.MethodPost, "/act", "Act unkeyed", "outcome_unknown"),
		keyed,
		row("act.plain", http.MethodPost, "/act/plain", "Act plainly"),
		row("act.read", http.MethodGet, "/act", "Read the act", "outcome_unknown"),
	}}
	none := func(context.Context, httpwire.Call[httpwire.None, httpwire.None, httpwire.None, httpwire.None]) (httpwire.None, error) {
		return httpwire.None{}, nil
	}
	api, err := httpwire.New(tb, []httpwire.Binding{
		httpwire.Bind("act.unkeyed", none), httpwire.Bind("act.keyed", none),
		httpwire.Bind("act.plain", none), httpwire.Bind("act.read", none),
	}, httpwire.WithSchema(doc), httpwire.WithGuard(fixtureGuard{c}),
		httpwire.WithCredential(func(*http.Request) string { return "s:a" }),
		httpwire.WithCursorOwner(func(*http.Request) string { return "u:a" }),
		httpwire.WithHold(func(next http.Handler) http.Handler { return next }),
		httpwire.WithIdempotency(httpwire.IdempotencyOptions{Store: newMemStore()}), allowKeyed())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return api
}

// TestContractFailsUnkeyedOutcomeUnknown fails each write row that can
// answer outcome_unknown and is not Keyed, since a resend there may send
// the write twice; a Keyed one, a read and a write without it pass.
func TestContractFailsUnkeyedOutcomeUnknown(t *testing.T) {
	api := outcomeAPI(t)
	r := record(t, func(tb testing.TB) { httpwiretest.Contract(tb, api, nil) })
	if !r.failed(`"act.unkeyed"`, "outcome_unknown", "Keyed") {
		t.Errorf("Contract did not fail row act.unkeyed: %q", r.failures)
	}
	if len(r.failures) != 1 {
		t.Errorf("%d failures, want the one unkeyed write row: %q", len(r.failures), r.failures)
	}
}
