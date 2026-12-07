package callwire_test

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/callwire"
	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/masked"
)

// itemsDoc is the OpenAPI document of itemsTable's one Keyed write.
const itemsDoc = `{
  "openapi": "3.1.0",
  "info": {"title": "items", "version": "1"},
  "paths": {
    "/api/items": {
      "post": {
        "operationId": "items.write",
        "summary": "Write an item",
        "responses": {"204": {"description": "No Content"}},
        "x-idempotency": {"window_s": 600, "scope": "credential,operation", "concurrent": "join", "kept": "success_and_effectful_refusals"}
      }
    }
  }
}`

// sessionGuard admits every request as one session.
type sessionGuard struct{}

func (sessionGuard) Wrap(_ *httpwire.Endpoint, next http.Handler) http.Handler { return next }
func (sessionGuard) Codes(httpwire.Access) []httpserver.ErrorCode              { return nil }
func (sessionGuard) Shape(*http.Request) httpwire.Shape {
	return httpwire.Shape{Principal: httpwire.ShapeSession}
}

func (sessionGuard) Shapes() []httpwire.Shape {
	return []httpwire.Shape{{Principal: httpwire.ShapeSession}}
}
func (sessionGuard) AccountHint(*http.Request) (string, bool)    { return "a", true }
func (sessionGuard) Scheme(*http.Request) string                 { return "session" }
func (sessionGuard) Admits(httpwire.Shape, httpwire.Access) bool { return true }
func (sessionGuard) Person(context.Context) error                { return nil }

// itemsAPI serves POST /api/items from a catalog holding CodeSpecs and own,
// a Keyed row declaring codes, whose handler runs act and answers its error.
func itemsAPI(t *testing.T, own map[httpserver.ErrorCode]httpserver.CodeSpec, codes []httpserver.ErrorCode, act func(context.Context) error) *httpwire.API {
	t.Helper()
	catalog := httpwire.NewCatalog()
	if err := catalog.AddOwned(callwire.CodeSpecs()); err != nil {
		t.Fatalf("AddOwned: %v", err)
	}
	if err := catalog.AddOwned(own); err != nil {
		t.Fatalf("AddOwned(%v): %v", own, err)
	}
	table := &httpwire.Table{
		Prefix: "/api", Catalog: catalog,
		Endpoints: []httpwire.Endpoint{{
			Name: "items.write", Method: http.MethodPost, Path: "/items",
			Summary: "Write an item", Description: "Writes an item.",
			Access: httpwire.Access{Class: httpwire.Session}, Keyed: true, Codes: codes,
		}},
	}
	write := func(ctx context.Context, _ httpwire.Call[httpwire.None, httpwire.None, httpwire.None, httpwire.None]) (httpwire.None, error) {
		return httpwire.None{}, act(ctx)
	}
	principal := func(*http.Request) string { return "s:a" }
	api, err := httpwire.New(table, []httpwire.Binding{httpwire.Bind("items.write", write)},
		httpwire.WithSchema([]byte(itemsDoc)), httpwire.WithGuard(sessionGuard{}),
		httpwire.WithCredential(principal), httpwire.WithCursorOwner(principal),
		httpwire.WithHold(func(next http.Handler) http.Handler { return next }))
	if err != nil {
		t.Fatalf("httpwire.New: %v", err)
	}
	return api
}

// post sends POST /api/items to api under key.
func post(api http.Handler, key string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/items", http.NoBody)
	req.Header.Set("Idempotency-Key", `"`+key+`"`)
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, req)
	return rec
}

// TestKeyedWriteThenRefusedRead: the upstream accepts the POST, the gate
// refuses its read-back on a held pool, and a resend under the same key
// sends the POST no second time.
func TestKeyedWriteThenRefusedRead(t *testing.T) {
	g := gate(t, &callgate.Config{
		PoolOf:  func(r *http.Request) string { return r.Header.Get("X-Pool") },
		WriteOf: func(*http.Request) (write, known bool) { return true, true },
	})
	b := g.Bind(masked.Secret{})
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
	api := itemsAPI(t, nil, []httpserver.ErrorCode{"upstream_held", "outcome_unknown"}, func(ctx context.Context) error {
		res := b.Act(ctx, callgate.Person, func(ctx context.Context) error {
			if err := send(ctx, http.MethodPost, "graphql"); err != nil {
				return err
			}
			return send(ctx, http.MethodGet, "core")
		})
		if w, ok := callwire.Refusal(res, time.Now()); ok {
			return w
		}
		return res.Err
	})
	first, again := post(api, "k1"), post(api, "k1")
	if n := writes.Load(); n != 1 {
		t.Errorf("the upstream got %d writes across a resend under one key, want 1", n)
	}
	for _, rec := range []*httptest.ResponseRecorder{first, again} {
		env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
		if err != nil {
			t.Fatalf("DecodeEnvelope(%q): %v", rec.Body, err)
		}
		if rec.Code != http.StatusBadGateway || env.Code != "outcome_unknown" || rec.Header().Get("Retry-After") != "" {
			t.Errorf("answer = %d %q Retry-After %q, want 502 outcome_unknown with no Retry-After", rec.Code, env.Code, rec.Header().Get("Retry-After"))
		}
	}
}

// TestBoundRefusal: a held gate's refusal reaches the client through a bound
// endpoint set up as the README shows, as a 503 with both retry hints.
func TestBoundRefusal(t *testing.T) {
	b := bind(t)
	_ = b.Call(t.Context(), callgate.Person, returns(&upErr{callgate.Answer{Kind: callgate.Limited, RetryAfter: 90 * time.Second}}))
	codes := append(slices.Sorted(maps.Keys(callwire.CodeSpecs())), "outcome_unknown")
	api := itemsAPI(t, nil, codes, func(ctx context.Context) error {
		res := b.Act(ctx, callgate.Person, returns(nil))
		if w, ok := callwire.Refusal(res, time.Now()); ok {
			return w
		}
		return res.Err
	})
	rec := post(api, "k1")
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
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
