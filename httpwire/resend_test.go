package httpwire_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
)

type (
	thingParams struct {
		ID label `json:"id"`
	}
	thingQuery struct {
		Quiet bool `json:"quiet,omitempty"`
	}
	thingBody struct {
		Text label `json:"text"`
	}
)

// attemptAPI serves things.save under prefix, a PUT under If-Match for a
// session or a key, whose handler hands its Attempt to got.
func attemptAPI(t *testing.T, got *[]string, prefix string, more ...httpwire.Option) (*httpwire.API, error) {
	t.Helper()
	tb := &httpwire.Table{
		Prefix: prefix, Catalog: fixtureCatalog(t),
		Schemes: []httpwire.Scheme{{Name: "session", Kind: httpwire.SchemeAPIKeyCookie, Param: "sid"}, keyScheme},
		Endpoints: []httpwire.Endpoint{{
			Name: "things.save", Method: http.MethodPut, Path: "/things/{id}", Summary: "Save a thing", Description: "Save a thing.",
			Params: reflect.TypeFor[thingParams](), Query: reflect.TypeFor[thingQuery](), Request: reflect.TypeFor[thingBody](), IfMatch: true,
			Access: httpwire.Access{Class: httpwire.Scoped, Scope: "write", Schemes: []string{"session", "key"}},
		}},
	}
	doc, err := json.Marshal(map[string]any{
		"openapi": "3.1.0", "info": map[string]any{"title": "things", "version": "1"},
		"components": map[string]any{"securitySchemes": map[string]any{
			"session": map[string]any{"type": "apiKey", "in": "cookie", "name": "sid"}, "key": map[string]any{"type": "http", "scheme": "bearer"},
		}},
		"paths": map[string]any{prefix + "/things/{id}": map[string]any{"put": map[string]any{
			"operationId": "things.save", "summary": "Save a thing", "description": "Save a thing.",
			"security":  []any{map[string]any{"session": []any{"write"}}, map[string]any{"key": []any{"write"}}},
			"responses": map[string]any{"204": map[string]any{"description": "No Content"}},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	limiter, err := httpserver.NewKeyedRateLimiter(httpserver.KeyedRate{})
	if err != nil {
		t.Fatal(err)
	}
	opts := append([]httpwire.Option{
		httpwire.WithSchema(doc), httpwire.WithGuard(fixtureGuard{}), httpwire.WithKeyRate(limiter),
		httpwire.WithCursorOwner(func(httpwire.Principal) string { return "u:a" }),
	}, more...)
	return httpwire.New(described(tb), []httpwire.Binding{
		httpwire.Bind("things.save", func(ctx context.Context, _ httpwire.Call[thingParams, thingQuery, thingBody, noH]) (httpwire.None, error) {
			*got = append(*got, httpwire.Attempt(ctx))
			if after := httpwire.Attempt(httpwire.Detached(ctx)); after != "" {
				t.Errorf("work after the answer has the mark %q", after)
			}
			return httpwire.None{}, nil
		}),
	}, opts...)
}

// Two sendings of one save by one caller have one mark, also over a restart
// that loads the same key, and whatever else differs has another.
func TestAnAttemptIsOneCallersOneSave(t *testing.T) {
	const path, body = "/api/things/a", `{"text":"x"}`
	var got []string
	start := func(prefix string, sealer *sealed.Sealer) *httpwire.API {
		t.Helper()
		api, err := attemptAPI(t, &got, prefix, httpwire.WithSealer(sealer))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		return api
	}
	key := [32]byte{1}
	api := start("/api", sealed.New(key))
	send := func(api *httpwire.API, target, tag, body string, header ...string) string {
		t.Helper()
		n := len(got)
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, request(http.MethodPut, target, body, append([]string{"If-Match", `"` + tag + `"`}, header...)...))
		if len(got) != n+1 {
			t.Fatalf("the save answered %d %s and did not run", rec.Code, rec.Body)
		}
		return got[n]
	}
	first := send(api, path, "t1", body)
	if len(first) != 43 {
		t.Fatalf("the mark is %q, want 43 characters", first)
	}
	for name, again := range map[string]string{
		"sent again":                 send(api, path, "t1", body),
		"under another request id":   send(api, path, "t1", body, "X-Request-Id", "bfdace21a3ad37e7631f342f292d38ff"),
		"sent again after a restart": send(start("/api", sealed.New(key)), path, "t1", body),
	} {
		if again != first {
			t.Errorf("%s: %q, want the first one's %q", name, again, first)
		}
	}
	for name, other := range map[string]string{
		"another tag":                     send(api, path, "t2", body),
		"another thing":                   send(api, "/api/things/b", "t1", body),
		"another query":                   send(api, path+"?quiet=true", "t1", body),
		"another body":                    send(api, path, "t1", `{"text":"y"}`),
		"another session":                 send(api, path, "t1", body, "Credential", "s:other"),
		"an API key with the same text":   send(api, path, "t1", body, "Scheme", "key", "Credential", "s:fixture"),
		"another key of the app":          send(start("/api", sealed.New([32]byte{2})), path, "t1", body),
		"another API with a row so named": send(start("/host", sealed.New(key)), "/host/things/a", "t1", body),
	} {
		if other == first || other == "" {
			t.Errorf("%s: %q, want a mark of its own", name, other)
		}
	}
	if mark := send(start("/api", nil), path, "t1", body); mark != "" {
		t.Errorf("while the sealer holds no key: %q, want none", mark)
	}
	if got := httpwire.Attempt(t.Context()); got != "" {
		t.Errorf("outside a request: %q, want none", got)
	}
}

// A repeat after a restart is known only by a key that outlives it.
func TestNewNeedsASealerForAWriteSentAgain(t *testing.T) {
	var got []string
	_, err := attemptAPI(t, &got, "/api")
	if err == nil || !strings.Contains(err.Error(), `row "things.save"`) || !strings.Contains(err.Error(), "WithSealer") {
		t.Errorf("New with no WithSealer = %v, want it to name the row and the option", err)
	}
}

func TestResendOf(t *testing.T) {
	put := httpwire.Endpoint{Method: http.MethodPut, IfMatch: true, Access: session}
	edit := func(f func(*httpwire.Endpoint)) *httpwire.Endpoint { ep := put; f(&ep); return &ep }
	for name, tc := range map[string]struct {
		ep   *httpwire.Endpoint
		want httpwire.Resend
	}{
		"a PUT under a tag":        {&put, httpwire.ResendTag},
		"a DELETE under a tag":     {edit(func(ep *httpwire.Endpoint) { ep.Method = http.MethodDelete }), httpwire.ResendTag},
		"a POST under a tag":       {edit(func(ep *httpwire.Endpoint) { ep.Method = http.MethodPost }), httpwire.ResendNever},
		"a PUT with no tag":        {edit(func(ep *httpwire.Endpoint) { ep.IfMatch = false }), httpwire.ResendNever},
		"an upload under a tag":    {edit(func(ep *httpwire.Endpoint) { ep.RequestTypes = []string{"text/csv"} }), httpwire.ResendNever},
		"a sign-in under a tag":    {edit(func(ep *httpwire.Endpoint) { ep.SetsCredential = true }), httpwire.ResendNever},
		"a secret shown once":      {edit(func(ep *httpwire.Endpoint) { ep.ShownOnce = true }), httpwire.ResendNever},
		"nobody's PUT under a tag": {edit(func(ep *httpwire.Endpoint) { ep.Access = public }), httpwire.ResendNever},
		"a row with a key":         {&httpwire.Endpoint{Method: http.MethodPost, Keyed: true, Access: session}, httpwire.ResendKey},
	} {
		if got := httpwire.ResendOf(tc.ep); got != tc.want {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
}

func TestDeriveHoldsADeleteToItsGoneCode(t *testing.T) {
	remove := func(gone errcode.Code, f func(*httpwire.Endpoint)) func(*httpwire.Table) {
		return addRow(func() httpwire.Endpoint {
			ep := httpwire.Endpoint{
				Name: "jobs.delete", Method: http.MethodDelete, Path: "/jobs/{id}", Params: reflect.TypeFor[jobParams](), IfMatch: true, Access: session,
				Codes: []errcode.Code{"job_missing", "job_running", "not_found"}, Gone: gone,
			}
			if f != nil {
				f(&ep)
			}
			return ep
		}())
	}
	runRefusals(t, map[string]refusal{
		"no code":                 {remove("", nil), []string{`"jobs.delete"`, "names in Gone the code"}},
		"the router's own code":   {remove("not_found", nil), []string{`Gone "not_found"`, "a code of its own"}},
		"a code at 409":           {remove("job_running", nil), []string{`Gone "job_running"`, "404 or 410"}},
		"a code it never answers": {remove("setup_incomplete", nil), []string{`Gone "setup_incomplete"`}},
		"with an answer to give":  {remove("job_missing", func(ep *httpwire.Endpoint) { ep.Response = reflect.TypeFor[job]() }), []string{`"jobs.delete"`, "answers 204 alone"}},
		"on a row with no tag":    {remove("job_missing", func(ep *httpwire.Endpoint) { ep.IfMatch = false }), []string{"Gone is set only on a DELETE row under If-Match"}},
	})
	tb := fixtureTable(t)
	remove("job_missing", nil)(tb)
	if _, err := httpwire.Derive(described(tb), guardCodes); err != nil {
		t.Errorf("Derive of a DELETE with its Gone = %v", err)
	}
}
