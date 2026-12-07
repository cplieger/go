package httpwiretest_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
)

// errLost is a queue's error after it took a write it never confirmed.
var errLost = errors.New("the queue did not answer")

// outcomeAPI has a write row of each kind beside outcome_unknown: one not
// Keyed whose owner maps errLost to it, one Keyed, one that cannot answer
// it, and a read.
func outcomeAPI(t *testing.T) *httpwire.API {
	t.Helper()
	doc := outcomeDoc(t)
	session := httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}}
	row := func(name, method, path, summary string, codes ...httpserver.ErrorCode) httpwire.Endpoint {
		return httpwire.Endpoint{Name: name, Method: method, Path: path, Summary: summary, Description: summary + ".", Access: session, Codes: codes}
	}
	keyed := row("act.keyed", http.MethodPost, "/act/keyed", "Act keyed")
	keyed.Keyed = true
	unkeyed := row("act.unkeyed", http.MethodPost, "/act", "Act unkeyed")
	unkeyed.Owners = []*httpwire.Owner{{Name: "queue", Sentinels: map[string]error{"ErrLost": errLost}, Codes: []httpwire.OwnerCode{{Err: errLost, Code: "outcome_unknown"}}}}
	c := httpwire.NewCatalog()
	if err := c.Add("auth_required", httpserver.CodeSpec{Status: http.StatusUnauthorized, Remediation: "Sign in.", NoEffect: true}); err != nil {
		t.Fatal(err)
	}
	if err := c.SetPreLookup("auth_required"); err != nil {
		t.Fatal(err)
	}
	tb := &httpwire.Table{Catalog: c, Prefix: "/api", Schemes: []httpwire.Scheme{{Name: "session", Kind: httpwire.SchemeAPIKeyCookie, Param: "sid"}}, Endpoints: []httpwire.Endpoint{
		unkeyed,
		keyed,
		row("act.plain", http.MethodPost, "/act/plain", "Act plainly"),
		row("act.read", http.MethodGet, "/act", "Read the act"),
	}}
	none := func(context.Context, httpwire.Call[httpwire.None, httpwire.None, httpwire.None, httpwire.None]) (httpwire.None, error) {
		return httpwire.None{}, nil
	}
	api, err := httpwire.New(tb, []httpwire.Binding{
		httpwire.Bind("act.unkeyed", func(context.Context, httpwire.Call[httpwire.None, httpwire.None, httpwire.None, httpwire.None]) (httpwire.None, error) {
			return httpwire.None{}, errLost
		}), httpwire.Bind("act.keyed", none),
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

// TestContractPassesUnkeyedOutcomeUnknown passes every row that can answer
// outcome_unknown, Keyed or not: an unkeyed write whose commit is unknown
// answers "may have run" and the person decides.
func TestContractPassesUnkeyedOutcomeUnknown(t *testing.T) {
	api := outcomeAPI(t)
	for _, tc := range []struct {
		name  string
		cases []httpwiretest.Case
	}{
		{"no case", nil},
		{"the unkeyed write answering outcome_unknown", []httpwiretest.Case{{Row: "act.unkeyed", Request: outcomeRequest(t)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := record(t, func(tb testing.TB) { httpwiretest.Contract(tb, api, tc.cases) })
			if len(r.failures) != 0 {
				t.Errorf("Contract failed: %q", r.failures)
			}
		})
	}
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, outcomeRequest(t))
	if env, err := httpwire.DecodeEnvelope(rec.Body.Bytes()); err != nil || rec.Code != http.StatusBadGateway || env.Code != "outcome_unknown" {
		t.Errorf("the unkeyed write answered %d %s, want 502 outcome_unknown", rec.Code, rec.Body)
	}
}

// outcomeRequest is a signed-in POST to act.unkeyed.
func outcomeRequest(t *testing.T) *http.Request {
	t.Helper()
	r := request(t, http.MethodPost, "/api/act", "session a")
	r.Header.Set("Wire-Version", httpwire.WireVersion(outcomeDoc(t)))
	return r
}

func outcomeDoc(t *testing.T) []byte {
	t.Helper()
	doc, err := os.ReadFile("testdata/outcome.json")
	if err != nil {
		t.Fatal(err)
	}
	return doc
}
