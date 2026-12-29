package callwire_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/callgate/callwire"
	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
)

// itemsDoc is the OpenAPI document of itemsAPI's one write row, a session
// row with no idempotency key.
const itemsDoc = `{
  "openapi": "3.1.0",
  "info": {"title": "items", "version": "1"},
  "components": {"securitySchemes": {"session": {"type": "apiKey", "in": "cookie", "name": "session"}}},
  "paths": {
    "/api/items/write": {
      "post": {
        "operationId": "items.write",
        "summary": "Write an item",
        "security": [{"session": []}],
        "responses": {"204": {"description": "No Content"}}
      }
    }
  }
}`

// account is the account hint of sessionGuard's one session, 128 zero bits
// in base64url.
const account = "AAAAAAAAAAAAAAAAAAAAAA"

// sessionGuard admits every request as account's session.
type sessionGuard struct{}

func (sessionGuard) Admit(r *http.Request, _ string, _ httpwire.Access, _ bool) httpwire.Admission {
	return httpwire.Admitted(r.Context(), httpwire.SessionPrincipal("s:a", account, nil), "session")
}
func (sessionGuard) Codes(httpwire.Access) []errcode.Code { return nil }

// itemsAPI serves POST /api/items/write from a table listing callwire's Adapter
// over a catalog holding own, a session write row with callwire's Owner and
// codes, whose handler answers act's error.
func itemsAPI(t *testing.T, own map[errcode.Code]httpwire.Spec, codes []errcode.Code, act func(context.Context) error) *httpwire.API {
	t.Helper()
	catalog, err := httpwire.NewCatalog(own)
	if err != nil {
		t.Fatalf("NewCatalog(%v): %v", own, err)
	}
	table := &httpwire.Table{
		Prefix: "/api", Catalog: catalog,
		Adapters: []httpwire.AdapterUse{{Adapter: callwire.Adapter()}},
		Areas:    []httpwire.Area{{Name: "items", Description: "Items."}},
		Schemes:  []httpwire.Scheme{{Name: "session", Param: "session", Kind: httpwire.SchemeAPIKeyCookie}},
		Endpoints: []httpwire.Endpoint{{
			Name: "items.write", Method: http.MethodPost, Path: "/items/write",
			Summary: "Write an item", Description: "Writes an item.",
			Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}},
			Owners: []*httpwire.Owner{callwire.Owner()}, Codes: codes,
		}},
	}
	write := func(ctx context.Context, _ httpwire.Call[httpwire.None, httpwire.None, httpwire.None, httpwire.None]) (httpwire.None, error) {
		return httpwire.None{}, act(ctx)
	}
	api, err := httpwire.New(table, []httpwire.Binding{httpwire.Bind("items.write", write)},
		httpwire.WithSchema([]byte(itemsDoc)), httpwire.WithGuard(sessionGuard{}),
		httpwire.WithCursorOwner(func(p httpwire.Principal) string { return p.Credential() }))
	if err != nil {
		t.Fatalf("httpwire.New: %v", err)
	}
	return api
}

// post sends POST /api/items/write to api, built for account as a session's
// write must be, under a test authority covering the table's credential
// names: the table's cookie scheme makes httpwire refuse a write no such
// gate marked.
func post(api *httpwire.API) *httptest.ResponseRecorder {
	ctx := httpserver.WithTestAuthorityCovering(context.Background(), "example.com", api.Table().CredentialNames())
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/items/write", http.NoBody)
	req.Header.Set("Account-Expect", `"`+account+`"`)
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, req)
	return rec
}

// TestWriteThenRefusedRead: the upstream accepts the POST and the gate
// refuses its read-back on a held pool. The upstream gets one write, and the
// answer is 502 outcome_unknown with no wait and not NoEffect, so a client
// reads the result before it sends the write again and never resends it on
// its own.
func TestWriteThenRefusedRead(t *testing.T) {
	g := gate(t, &callgate.Config{
		PoolOf:  func(r *http.Request) string { return r.Header.Get("X-Pool") },
		WriteOf: func(*http.Request) (write, known bool) { return true, true },
	})
	b := g.Bind(t.Context(), masked.Secret{})
	var writes atomic.Int32
	rt := g.Wrap(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost {
			writes.Add(1)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, nil
	}))
	_ = b.Call(t.Context(), callgate.Background, returns(&upErr{callgate.Answer{Kind: callgate.Limited, Pool: "core", Reset: time.Now().Add(20 * time.Minute)}}))
	send := func(ctx context.Context, method, pool string) error {
		req, err := http.NewRequestWithContext(ctx, method, "http://upstream.test/", http.NoBody)
		if err != nil {
			return err
		}
		req.Header.Set("X-Pool", pool)
		resp, err := rt.RoundTrip(req)
		if err != nil {
			return err
		}
		return resp.Body.Close()
	}
	api := itemsAPI(t, nil, nil, func(ctx context.Context) error {
		res := b.Act(ctx, callgate.Person, func(ctx context.Context) error {
			if err := send(ctx, http.MethodPost, "graphql"); err != nil {
				return err
			}
			return send(ctx, http.MethodGet, "core")
		})
		return res.Error()
	})
	rec := post(api)
	if n := writes.Load(); n != 1 {
		t.Errorf("the upstream got %d writes, want 1", n)
	}
	env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
	if err != nil {
		t.Fatalf("DecodeEnvelope(%q): %v", rec.Body, err)
	}
	if rec.Code != http.StatusBadGateway || env.Code != "outcome_unknown" {
		t.Errorf("answer = %d %q, want 502 outcome_unknown", rec.Code, env.Code)
	}
	if got := rec.Header().Get("Retry-After"); got != "" || env.RetryAfterMS != 0 {
		t.Errorf("answer carries Retry-After %q, retry_after_ms %d, want no wait", got, env.RetryAfterMS)
	}
	if spec, ok := api.Table().Catalog.Lookup(env.Code); !ok || spec.NoEffect {
		t.Errorf("catalog spec of %s = %+v, %v, want one that is not NoEffect", env.Code, spec, ok)
	}
}

// TestBoundRefusal: a held gate's refusal reaches the client through a bound
// endpoint set up as docs/codes.md "Answering a refusal" shows, as a 503
// with both retry hints, whether a write returns its Result's error or a
// read Call's error.
func TestBoundRefusal(t *testing.T) {
	cases := []struct {
		name string
		run  func(context.Context, *callgate.Binding) error
	}{
		{name: "act", run: func(ctx context.Context, b *callgate.Binding) error {
			return callgate.Settle(ctx, b.Act(ctx, callgate.Person, returns(nil)), nil).Error()
		}},
		{name: "call", run: func(ctx context.Context, b *callgate.Binding) error {
			return b.Call(ctx, callgate.Person, returns(nil))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := bind(t)
			_ = b.Call(t.Context(), callgate.Person, returns(&upErr{callgate.Answer{Kind: callgate.Limited, RetryAfter: 90 * time.Second}}))
			rec := post(itemsAPI(t, nil, nil, func(ctx context.Context) error { return tc.run(ctx, b) }))
			env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
			if err != nil {
				t.Fatalf("DecodeEnvelope(%q): %v", rec.Body, err)
			}
			if rec.Code != http.StatusServiceUnavailable || env.Code != "upstream_held" {
				t.Errorf("answer = %d %q, want 503 upstream_held", rec.Code, env.Code)
			}
			if got := rec.Header().Get("Retry-After"); got != "90" {
				t.Errorf("Retry-After = %q, want 90", got)
			}
			if env.RetryAfterMS <= 89000 || env.RetryAfterMS > 90000 {
				t.Errorf("retry_after_ms = %d, want the hold's remaining 90 s", env.RetryAfterMS)
			}
			if env.Upstream == nil || env.Upstream.Service != service {
				t.Errorf("upstream = %+v, want service %q", env.Upstream, service)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
