package httpwire_test

import (
	"context"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
)

// selfTable has a guard that reads two headers: X-Acting names who acts,
// asked of every key and of a session only on the Keyed row, and X-Self is
// a key's alone.
func selfTable(t *testing.T) *httpwire.Table {
	t.Helper()
	scoped := httpwire.Access{Class: httpwire.Scoped, Scope: "agents_act", Schemes: []string{"session"}}
	return &httpwire.Table{
		Schemes: fixtureSchemes(), Prefix: "/api", Catalog: fixtureCatalog(t),
		Endpoints: []httpwire.Endpoint{
			{
				Name: "agents.get", Method: http.MethodGet, Path: "/agents", Summary: "Read the agent", Description: "Reads the calling agent.",
				Access: scoped,
			},
			{
				Name: "agents.file", Method: http.MethodGet, Path: "/agents/file", Summary: "Download the agent's file",
				Description: "Downloads the calling agent's file.", Kind: httpwire.Raw, ContentTypes: []string{"text/plain"}, Access: session,
			},
			{
				Name: "agents.act", Method: http.MethodPost, Path: "/agents/act", Summary: "Act as the agent",
				Description: "Runs one action as the calling agent.", Request: reflect.TypeFor[agentBody](), Response: reflect.TypeFor[agentAct](),
				Access: scoped, Keyed: true,
			},
		},
		GuardHeaders: []httpwire.GuardHeader{
			{
				Name: "x-acting", Description: "The agent that acts.", Pattern: `^[a-z]{2,8}$`, MaxLength: 8,
				Uses: []httpwire.GuardHeaderUse{
					{Rows: []string{"agents.get", "agents.act"}, Kind: httpwire.ShapeKey, Required: true},
					{Rows: []string{"agents.act"}, Kind: httpwire.ShapeSession},
				},
			},
			{
				Name: "X-Self", Description: "Acts as the key itself.", Values: []string{"1"}, MaxLength: 1,
				Uses: []httpwire.GuardHeaderUse{{Rows: []string{"agents.act"}, Kind: httpwire.ShapeKey}},
			},
		},
	}
}

// actingKey holds the identity sightGuard settled.
type actingKey struct{}

// sightGuard records the header each Admit reads and settles who acts by
// X-Acting, as an app's guard does.
type sightGuard struct {
	fixtureGuard
	seen *[]http.Header
}

func (g sightGuard) Admit(r *http.Request, row string, a httpwire.Access, holds bool) httpwire.Admission {
	*g.seen = append(*g.seen, r.Header.Clone())
	r = r.WithContext(context.WithValue(r.Context(), actingKey{}, r.Header.Get("X-Acting")))
	return g.fixtureGuard.Admit(r, row, a, holds)
}

// noLimit is a KeyLimiter with a token for every request.
type noLimit struct{}

func (noLimit) Take(string) (time.Duration, bool) { return 0, true }

type selfAPI struct {
	api     *httpwire.API
	guarded []http.Header
	handled []http.Header
	runs    int
	mu      sync.Mutex
}

func newSelfAPI(t *testing.T) *selfAPI {
	t.Helper()
	return newSelfAPIOver(t, newMemStore(), selfTable(t))
}

// newSelfAPIOver serves tbl, keeping its answers in store.
func newSelfAPIOver(t *testing.T, store *memStore, tbl *httpwire.Table) *selfAPI {
	t.Helper()
	s := &selfAPI{}
	doc := []byte(`{"openapi":"3.1.0"}`)
	api, err := httpwire.New(described(tbl), []httpwire.Binding{
		httpwire.Bind("agents.get", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (httpwire.None, error) {
			return httpwire.None{}, nil
		}),
		bindHandler("agents.file", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.handled = append(s.handled, r.Header.Clone(), r.Trailer.Clone())
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, "file")
		})),
		httpwire.Bind("agents.act", func(ctx context.Context, _ httpwire.Call[noP, noQ, agentBody, noH]) (agentAct, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.runs++
			who, _ := ctx.Value(actingKey{}).(string)
			return keepJSON(ctx, store, agentAct{ID: who + strconv.Itoa(s.runs)}, nil)
		}),
	}, httpwire.WithSchema(doc), httpwire.WithGuard(sightGuard{fixtureGuard{credential: "s:a"}, &s.guarded}),
		httpwire.WithCursorOwner(func(httpwire.Principal) string { return "u:a" }),
		httpwire.WithKeyRate(noLimit{}),
		httpwire.WithIdempotency(httpwire.IdempotencyOptions{Store: store}))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	s.api = api
	return s
}

// act sends the Keyed write under one key, with the header pairs given; a
// name after "raw " is that key of the header map as it stands.
func (s *selfAPI) act(header ...string) *httptest.ResponseRecorder {
	raw := map[string][]string{}
	var sent []string
	for i := 0; i < len(header); i += 2 {
		if key, ok := strings.CutPrefix(header[i], "raw "); ok {
			raw[key] = append(raw[key], header[i+1])
			continue
		}
		sent = append(sent, header[i], header[i+1])
	}
	if slices.Contains(sent, "key") {
		sent = append(sent, hNoExp, "1")
	}
	sent = append(sent, "Wire-Version", httpwire.WireVersion([]byte(`{"openapi":"3.1.0"}`)))
	r := keyedRequest(http.MethodPost, "/api/agents/act", `{"name":"a"}`, testKey("k"), sent...)
	maps.Copy(r.Header, raw)
	return answer(s.api, r)
}

// A guard reads its headers as they arrived, and no handler sees one, on a
// row that names no use of it either.
func TestOnlyTheGuardReadsAGuardHeader(t *testing.T) {
	s := newSelfAPI(t)
	r := request(http.MethodGet, "/api/agents/file", "", "X-Self", "1", "X-Other", "kept")
	const lower = "x-acting"
	r.Header[lower] = []string{"bot"}
	r.Trailer = http.Header{"X-Acting": {"bot"}, "X-Other": {"kept"}}
	if rec := answer(s.api, r); rec.Code != http.StatusOK {
		t.Fatalf("answer %d %s", rec.Code, rec.Body)
	}
	if g := s.guarded[0]; !slices.Equal(map[string][]string(g)[lower], []string{"bot"}) || g.Get("X-Self") != "1" {
		t.Errorf("the guard read %v, want both headers as sent", g)
	}
	for i, part := range []string{"header", "trailer"} {
		h := s.handled[i]
		if h.Get("X-Other") != "kept" {
			t.Errorf("the handler's %s lost X-Other: %v", part, h)
		}
		for name := range h {
			if c := http.CanonicalHeaderKey(name); c == "X-Acting" || c == "X-Self" {
				t.Errorf("the handler's %s holds %q", part, name)
			}
		}
	}
}

// A Keyed resend is the same request only under the same guard headers, so
// no caller gets the answer another identity's run kept.
func TestAKeyedResendHoldsItsGuardHeaders(t *testing.T) {
	first := []string{"Kind", "key", "X-Acting", "bot"}
	for name, tc := range map[string]struct {
		first, resend []string
		same          bool
	}{
		"the same value":                  {first, first, true},
		"the same value, another case":    {first, []string{"Kind", "key", "x-ACTING", "bot"}, true},
		"another value":                   {first, []string{"Kind", "key", "X-Acting", "bat"}, false},
		"a key a middleware spelled so":   {first, []string{"Kind", "key", "raw x-acting", "bot"}, false},
		"the header left out":             {first, []string{"Kind", "key"}, false},
		"the header added":                {[]string{"Kind", "key"}, first, false},
		"a second header added":           {first, append([]string{"X-Self", "1"}, first...), false},
		"two values in another order":     {append([]string{"X-Acting", "bat"}, first...), append(slices.Clone(first), "X-Acting", "bat"), false},
		"an empty value where none was":   {[]string{"Kind", "key"}, []string{"Kind", "key", "X-Acting", ""}, false},
		"one the guard does not read":     {[]string{"X-Acting", "bot"}, []string{"X-Acting", "bot", "X-Self", "1"}, true},
		"a session's own, another value":  {[]string{"X-Acting", "bot"}, []string{"X-Acting", "bat"}, false},
		"a header the table never listed": {first, append([]string{"X-Other", "1"}, first...), true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSelfAPI(t)
			ran := s.act(tc.first...)
			if ran.Code != http.StatusOK || s.runs != 1 {
				t.Fatalf("the first request answered %d %s", ran.Code, ran.Body)
			}
			rec := s.act(tc.resend...)
			if s.runs != 1 {
				t.Errorf("%d runs, want 1", s.runs)
			}
			if tc.same && (rec.Code != http.StatusOK || rec.Body.String() != ran.Body.String()) {
				t.Errorf("answer %d %s, want the replay", rec.Code, rec.Body)
			}
			if !tc.same && codeOf(t, rec) != "idempotency_key_reused" {
				t.Errorf("answer %d %s, want idempotency_key_reused", rec.Code, rec.Body)
			}
		})
	}
}

// An app that declares a header its guard has read all along holds answers
// no fingerprint tells apart by it, whether it declared none or another one
// before, so none of them answers a request once it is declared.
func TestADeclarationEndsTheAnswersKeptBeforeIt(t *testing.T) {
	for name, declared := range map[string]int{"the first declaration": 0, "a second one": 1} {
		t.Run(name, func(t *testing.T) {
			store := newMemStore()
			before := selfTable(t)
			before.GuardHeaders = before.GuardHeaders[1 : 1+declared]
			if rec := newSelfAPIOver(t, store, before).act("Kind", "key", "X-Acting", "bot"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "bot1") {
				t.Fatalf("the first run answered %d %s", rec.Code, rec.Body)
			}
			after := newSelfAPIOver(t, store, selfTable(t))
			for who, header := range map[string][]string{"the key itself": {"Kind", "key"}, "the same agent": {"Kind", "key", "X-Acting", "bot"}} {
				if rec := after.act(header...); codeOf(t, rec) != "idempotency_key_reused" || after.runs != 0 {
					t.Errorf("%s got %d %s after %d runs, want idempotency_key_reused", who, rec.Code, rec.Body, after.runs)
				}
			}
		})
	}
}

func TestDeriveChecksGuardHeaders(t *testing.T) {
	acting := func(tb *httpwire.Table) *httpwire.GuardHeader { return &tb.GuardHeaders[0] }
	for name, tc := range map[string]struct {
		edit func(tb *httpwire.Table)
		want string
	}{
		"no header name":        {func(tb *httpwire.Table) { acting(tb).Name = "X Acting" }, `GuardHeaders "X Acting" is not a header name`},
		"an owned header":       {func(tb *httpwire.Table) { acting(tb).Name = "wire-version" }, `GuardHeaders "wire-version" names a header httpwire or the platform owns`},
		"a credential":          {func(tb *httpwire.Table) { acting(tb).Name = "authorization" }, `names a header httpwire or the platform owns`},
		"the client's":          {func(tb *httpwire.Table) { acting(tb).Name = "Accept" }, `names a header the generated client sets`},
		"a forbidden name":      {func(tb *httpwire.Table) { acting(tb).Name = "Sec-Acting" }, `names a header a browser's Fetch forbids a script to set`},
		"twice in another case": {func(tb *httpwire.Table) { acting(tb).Name = "x-self" }, `GuardHeaders "X-Self" is declared twice`},
		"a scheme's field": {func(tb *httpwire.Table) {
			tb.Schemes = append(tb.Schemes, httpwire.Scheme{Name: "token", Kind: httpwire.SchemeAPIKeyHeader, Param: "x-acting"})
			row(tb, "agents.get").Access.Schemes = []string{"session", "token"}
		}, `GuardHeaders "x-acting" is scheme "token"'s credential field`},
		"a row's Headers": {func(tb *httpwire.Table) {
			row(tb, "agents.file").Headers = reflect.TypeFor[struct {
				Acting sessionToken `header:"X-Acting"`
			}]()
		}, `GuardHeaders "x-acting" is a Headers field of row "agents.file", whose handler would never see it`},
		"no use":                   {func(tb *httpwire.Table) { acting(tb).Uses = nil }, `GuardHeaders "x-acting" has no Uses`},
		"a use of no row":          {func(tb *httpwire.Table) { acting(tb).Uses[0].Rows = nil }, `Uses[0] names no row`},
		"an unknown row":           {func(tb *httpwire.Table) { acting(tb).Uses[0].Rows[0] = "agents.gone" }, `Uses[0] names "agents.gone", which is no row of the table`},
		"an anonymous use":         {func(tb *httpwire.Table) { acting(tb).Uses[0].Kind = httpwire.ShapeAnonymous }, `Uses[0] names a kind other than ShapeSession and ShapeKey`},
		"a key on a session's row": {func(tb *httpwire.Table) { acting(tb).Uses[0].Rows[0] = "agents.file" }, `Uses[0] names "agents.file", which admits no key`},
		"a public row": {func(tb *httpwire.Table) {
			row(tb, "agents.get").Access = public
		}, `Uses[0] names "agents.get", which admits no key`},
		"one use twice": {func(tb *httpwire.Table) {
			acting(tb).Uses = append(acting(tb).Uses, httpwire.GuardHeaderUse{Rows: []string{"agents.get"}, Kind: httpwire.ShapeKey})
		}, `"agents.get" is used twice for a key`},
		"no description":             {func(tb *httpwire.Table) { acting(tb).Description = " " }, `it has no Description`},
		"a description of two lines": {func(tb *httpwire.Table) { acting(tb).Description = "One.\nTwo." }, `the Description is not one line of at most 1000 bytes`},
		"a value with an edge space": {func(tb *httpwire.Table) { acting(tb).Pattern, acting(tb).Values = "", []string{" bot"} }, `Values holds " bot", which no header carries as it is`},
		"a method override":          {func(tb *httpwire.Table) { acting(tb).Name = "X-HTTP-Method-Override" }, `names a header a browser's Fetch forbids a script to set`},
		"no longest value":           {func(tb *httpwire.Table) { acting(tb).MaxLength = 0 }, `MaxLength 0 is outside 1 to 8192`},
		"a value it refuses":         {func(tb *httpwire.Table) { acting(tb).Values = []string{"bot", "BOT"} }, `Values holds "BOT", which its own Pattern or MaxLength refuses`},
		"a value too long":           {func(tb *httpwire.Table) { tb.GuardHeaders[1].Values = []string{"12"} }, `Values holds "12", which its own Pattern or MaxLength refuses`},
		"a value twice":              {func(tb *httpwire.Table) { tb.GuardHeaders[1].Values = []string{"1", "1"} }, `Values holds "1" twice`},
		"half a pattern":             {func(tb *httpwire.Table) { acting(tb).Pattern = "[a-z]+" }, `is not one expression from ^ to $`},
	} {
		t.Run(name, func(t *testing.T) {
			tb := selfTable(t)
			tc.edit(tb)
			_, err := httpwire.Derive(described(tb), guardCodes)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Derive: %v, want %q", err, tc.want)
			}
		})
	}
	t.Run("without a guard", func(t *testing.T) {
		if _, err := httpwire.Derive(described(selfTable(t)), nil); err == nil || !strings.Contains(err.Error(), "needs a guard") {
			t.Errorf("Derive: %v, want the missing guard", err)
		}
	})
	t.Run("the derived copy is its own", func(t *testing.T) {
		tb := described(selfTable(t))
		got, err := httpwire.Derive(tb, guardCodes)
		if err != nil {
			t.Fatal(err)
		}
		if n := got.GuardHeaders[0].Name; n != "X-Acting" {
			t.Errorf("the derived name is %q, want X-Acting", n)
		}
		got.GuardHeaders[0].Uses[0].Rows[0], got.GuardHeaders[1].Values[0] = "changed", "changed"
		if tb.GuardHeaders[0].Name != "x-acting" || tb.GuardHeaders[0].Uses[0].Rows[0] != "agents.get" || tb.GuardHeaders[1].Values[0] != "1" {
			t.Error("Derive, or an edit of its table, reached the table it was given")
		}
	})
}

func TestGuardHeaderFields(t *testing.T) {
	tb, err := httpwire.Derive(described(selfTable(t)), guardCodes)
	if err != nil {
		t.Fatal(err)
	}
	acting := map[string]any{"type": "string", "pattern": `^[a-z]{2,8}$`, "maxLength": 8}
	for name, want := range map[string][]httpwire.GuardHeaderField{
		"agents.get": {{Name: "X-Acting", Description: "The agent that acts.", Schema: acting, Kinds: map[string]bool{"key": true}}},
		"agents.act": {
			{Name: "X-Acting", Description: "The agent that acts.", Schema: acting, Kinds: map[string]bool{"key": true, "session": false}},
			{
				Name: "X-Self", Description: "Acts as the key itself.", Kinds: map[string]bool{"key": false},
				Schema: map[string]any{"type": "string", "pattern": httpwire.PatternHeader, "maxLength": 1, "enum": []string{"1"}},
			},
		},
		"agents.file": nil,
	} {
		if got := httpwire.GuardHeaderFields(tb, row(tb, name)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s takes %+v, want %+v", name, got, want)
		}
	}
	t.Run("required of every kind the row admits", func(t *testing.T) {
		in := selfTable(t)
		row(in, "agents.get").Access = httpwire.Access{Class: httpwire.Key, Schemes: []string{"session"}}
		tb, err := httpwire.Derive(described(in), guardCodes)
		if err != nil {
			t.Fatal(err)
		}
		if got := httpwire.GuardHeaderFields(tb, row(tb, "agents.get")); len(got) != 1 || !got[0].Required {
			t.Errorf("a Key row whose keys all send it states %+v, want it required", got)
		}
	})
}
