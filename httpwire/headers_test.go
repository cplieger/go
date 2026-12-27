package httpwire_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
)

type (
	sessionToken string
	delegateName string
	selfFlag     string
	machineSlot  int64
	// envTag is four lowercase letters, held by its own UnmarshalText,
	// which names its own field code.
	envTag       string
	agentHeaders struct {
		As      *delegateName `header:"grelot-as"`
		Session sessionToken  `header:"Grelot-Session"`
		Self    selfFlag      `header:"Grelot-Self,omitempty"`
		Env     envTag        `header:"X-Env,omitempty"`
		Slot    machineSlot   `header:"X-Slot,omitzero"`
		Fast    bool          `header:"X-Fast,omitempty"`
	}
	agentParams struct {
		Kind itemKind `json:"kind"`
	}
	agentQuery struct {
		Limit itemNum `json:"limit"`
	}
	agentBody struct {
		Name label `json:"name"`
	}
	agentAct struct {
		ID string `json:"id"`
	}
	seenEvent struct {
		At int64 `json:"at"`
	}
)

func (sessionToken) Bytes() (lo, hi int)      { return 3, 8 }
func (delegateName) Bytes() (lo, hi int)      { return 0, 4 }
func (selfFlag) Bytes() (lo, hi int)          { return 0, 1 }
func (selfFlag) Values() []string             { return []string{"1"} }
func (machineSlot) Range() (lo, hi int64)     { return 1, 9 }
func (envTag) Bytes() (lo, hi int)            { return 0, 4 }
func (envTag) Refusal() string                { return "env_tag" }
func (e envTag) MarshalText() ([]byte, error) { return []byte(e), nil }
func (e *envTag) UnmarshalText(b []byte) error {
	if len(b) != 4 || strings.Trim(string(b), "abcdefghijklmnopqrstuvwxyz") != "" {
		return errors.New("not four lowercase letters")
	}
	*e = envTag(b)
	return nil
}

// headerTable is one row of each kind taking agentHeaders: a JSON read, a
// JSON write with every other decoded part, a Raw read, a Stream and a
// Keyed write.
func headerTable(t *testing.T) *httpwire.Table {
	t.Helper()
	h := reflect.TypeFor[agentHeaders]()
	return &httpwire.Table{
		Schemes: fixtureSchemes(),
		Prefix:  "/api", Catalog: fixtureCatalog(t),
		Endpoints: []httpwire.Endpoint{
			{
				Name: "agents.get", Method: http.MethodGet, Path: "/agents", Summary: "Read the agent", Description: "Reads the calling agent.",
				Headers: h, Access: public,
			},
			{
				Name: "agents.post", Method: http.MethodPost, Path: "/agents/{kind}/post", Summary: "Post to an agent",
				Description: "Posts one message to an agent.", Params: reflect.TypeFor[agentParams](), Query: reflect.TypeFor[agentQuery](),
				Request: reflect.TypeFor[agentBody](), Headers: h, Access: public,
			},
			{
				Name: "agents.file", Method: http.MethodGet, Path: "/agents/file", Summary: "Download the agent's file",
				Description: "Downloads the calling agent's file.", Kind: httpwire.Raw, ContentTypes: []string{"text/plain"}, Headers: h, Access: public,
			},
			{
				Name: "agents.watch", Method: http.MethodGet, Path: "/agents/watch", Summary: "Watch the agent",
				Description: "Streams the calling agent's events.", Kind: httpwire.Stream, Headers: h, Access: public,
				Events: []httpwire.Event{{Name: "seen", Data: reflect.TypeFor[seenEvent]()}},
			},
			{
				Name: "agents.act", Method: http.MethodPost, Path: "/agent/act", Summary: "Act as the agent",
				Description: "Runs one action as the calling agent.", Request: reflect.TypeFor[agentBody](), Response: reflect.TypeFor[agentAct](),
				Headers: h, Access: session, Keyed: true,
			},
		},
	}
}

func headerDoc(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/openapi/headers.json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// headerAPI serves headerTable, recording what each handler was given.
type headerAPI struct {
	api      *httpwire.API
	version  string         // the document's Wire-Version
	headers  []agentHeaders // each JSON handler's Call.Headers
	sessions []string       // each Raw or Stream handler's Grelot-Session
	store    *memStore
	acts     int
	mu       sync.Mutex
}

func (h *headerAPI) record(c agentHeaders) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.headers = append(h.headers, c)
}

func (h *headerAPI) recordRaw(r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sessions = append(h.sessions, r.Header.Get("Grelot-Session"))
}

func (h *headerAPI) acted() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.acts
}

func (h *headerAPI) runs() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.headers) + len(h.sessions)
}

func (h *headerAPI) bindings() map[string]httpwire.Binding {
	return map[string]httpwire.Binding{
		"agents.get": httpwire.Bind("agents.get", func(_ context.Context, c httpwire.Call[noP, noQ, noB, agentHeaders]) (httpwire.None, error) {
			h.record(c.Headers)
			return httpwire.None{}, nil
		}),
		"agents.post": httpwire.Bind("agents.post", func(_ context.Context, c httpwire.Call[agentParams, agentQuery, agentBody, agentHeaders]) (httpwire.None, error) {
			h.record(c.Headers)
			return httpwire.None{}, nil
		}),
		"agents.file": bindHandler("agents.file", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.recordRaw(r)
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, "file")
		})),
		"agents.watch": httpwire.BindStream("agents.watch", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.recordRaw(r)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: seen\ndata: {\"at\":1}\n\n")
		})),
		"agents.act": httpwire.Bind("agents.act", func(ctx context.Context, c httpwire.Call[noP, noQ, agentBody, agentHeaders]) (agentAct, error) {
			h.record(c.Headers)
			h.mu.Lock()
			defer h.mu.Unlock()
			h.acts++
			return keepJSON(ctx, h.store, agentAct{ID: string(c.Headers.Session) + "-" + strconv.Itoa(h.acts)}, nil)
		}),
	}
}

// buildHeaderAPI builds tb over doc, swap replacing the bindings it names.
func buildHeaderAPI(tb *httpwire.Table, doc []byte, swap map[string]httpwire.Binding) (*headerAPI, error) {
	h := &headerAPI{version: httpwire.WireVersion(doc), store: newMemStore()}
	binds := h.bindings()
	maps.Copy(binds, swap)
	var bs []httpwire.Binding
	for _, name := range slices.Sorted(maps.Keys(binds)) {
		bs = append(bs, binds[name])
	}
	api, err := httpwire.New(described(tb), bs,
		httpwire.WithSchema(doc),
		httpwire.WithGuard(fixtureGuard{credential: "s:a"}),
		httpwire.WithCursorOwner(func(httpwire.Principal) string { return "u:a" }),
		httpwire.WithHold(func(*http.Request) (func(), *httpwire.Error) { return nil, nil }),
		httpwire.WithIdempotency(httpwire.IdempotencyOptions{Store: h.store}),
	)
	h.api = api
	return h, err
}

func newHeaderAPI(t *testing.T) *headerAPI {
	t.Helper()
	h, err := buildHeaderAPI(headerTable(t), headerDoc(t), nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return h
}

// get serves GET target with the header pairs given, each added in turn.
func (h *headerAPI) get(target string, header ...string) *httptest.ResponseRecorder {
	return answer(h.api, request(http.MethodGet, target, "", header...))
}

func TestHeadersDecode(t *testing.T) {
	t.Run("every field type decodes", func(t *testing.T) {
		h := newHeaderAPI(t)
		rec := h.get("/api/agents", "Grelot-Session", "abc", "Grelot-As", "bot", "Grelot-Self", "1", "X-Env", "prod", "X-Slot", "9",
			"X-Fast", "true", "X-Other", "not a field")
		if rec.Code != http.StatusNoContent || len(h.headers) != 1 {
			t.Fatalf("answer %d %q after %d runs", rec.Code, rec.Body.String(), len(h.headers))
		}
		got := h.headers[0]
		if got.As == nil || *got.As != "bot" {
			t.Errorf("As = %v, want bot", got.As)
		}
		got.As = nil
		if want := (agentHeaders{Session: "abc", Self: "1", Env: "prod", Slot: 9, Fast: true}); got != want {
			t.Errorf("Headers = %+v, want %+v", got, want)
		}
	})
	t.Run("optional headers left out stay zero", func(t *testing.T) {
		h := newHeaderAPI(t)
		rec := h.get("/api/agents", "Grelot-Session", "abc")
		if rec.Code != http.StatusNoContent || len(h.headers) != 1 || h.headers[0] != (agentHeaders{Session: "abc"}) {
			t.Errorf("answer %d, Headers %+v", rec.Code, h.headers)
		}
	})
	t.Run("a header name in any case", func(t *testing.T) {
		h := newHeaderAPI(t)
		srv := httptest.NewServer(gateHandler(h.api))
		t.Cleanup(srv.Close)
		r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/api/agents", nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header["grelot-session"] = []string{"abc"}
		r.Header["GRELOT-AS"] = []string{"bot"}
		resp, err := srv.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent || len(h.headers) != 1 || h.headers[0].Session != "abc" || h.headers[0].As == nil || *h.headers[0].As != "bot" {
			t.Errorf("answer %d, Headers %+v", resp.StatusCode, h.headers)
		}
	})
	// A header name is never in errcode's path grammar, so each refusal
	// names no field.
	for name, header := range map[string][]string{
		"a required header missing":          nil,
		"a header given twice":               {"Grelot-Session", "abc", "Grelot-Session", "abd"},
		"a string over its Bytes":            {"Grelot-Session", strings.Repeat("s", 9)},
		"a string under its Bytes":           {"Grelot-Session", "ab"},
		"invalid UTF-8":                      {"Grelot-Session", "ab\xff"},
		"UTF-8 text past visible ASCII":      {"Grelot-Session", "a\u674e"},
		"a tab inside the value":             {"Grelot-Session", "a\tbc"},
		"a DEL byte":                         {"Grelot-Session", "ab\x7f"},
		"a field whose tag is not canonical": {"Grelot-Session", "abc", "Grelot-As", "robot"},
		"a value outside its Values":         {"Grelot-Session", "abc", "Grelot-Self", "2"},
		"an integer below Range":             {"Grelot-Session", "abc", "X-Slot", "0"},
		"an integer above Range":             {"Grelot-Session", "abc", "X-Slot", "10"},
		"an integer with a leading zero":     {"Grelot-Session", "abc", "X-Slot", "07"},
		"an empty integer":                   {"Grelot-Session", "abc", "X-Slot", ""},
		"a bool in another spelling":         {"Grelot-Session", "abc", "X-Fast", "True"},
		"a text its type refuses":            {"Grelot-Session", "abc", "X-Env", "PROD"},
		"a text over its Bytes":              {"Grelot-Session", "abc", "X-Env", "prods"},
		"each fault at once":                 {"X-Slot", "0", "X-Fast", "no"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHeaderAPI(t)
			rec := h.get("/api/agents", header...)
			env := envelopeOf(t, rec)
			if rec.Code != http.StatusBadRequest || env.Code != "bad_header" || len(env.Fields) != 0 {
				t.Errorf("answer %d %s %v, want 400 bad_header with no field", rec.Code, env.Code, fieldCodes(env))
			}
			if h.runs() != 0 {
				t.Error("the handler ran")
			}
		})
	}
}

// A Raw or Stream handler reads its headers itself, after the binder has
// held them to the row's Headers.
func TestHeadersCheckedBeforeARawOrStreamHandler(t *testing.T) {
	for name, target := range map[string]string{"Raw": "/api/agents/file", "Stream": "/api/agents/watch"} {
		t.Run(name+" refused", func(t *testing.T) {
			h := newHeaderAPI(t)
			rec := h.get(target, "X-Slot", "0")
			env := envelopeOf(t, rec)
			if rec.Code != http.StatusBadRequest || env.Code != "bad_header" || len(env.Fields) != 0 {
				t.Errorf("answer %d %s %v, want 400 bad_header", rec.Code, env.Code, fieldCodes(env))
			}
			if h.runs() != 0 {
				t.Error("the handler ran")
			}
		})
		t.Run(name+" served", func(t *testing.T) {
			h := newHeaderAPI(t)
			rec := h.get(target, "Grelot-Session", "abc")
			if rec.Code != http.StatusOK || !slices.Equal(h.sessions, []string{"abc"}) {
				t.Errorf("answer %d %q, the handler read %v", rec.Code, rec.Body.String(), h.sessions)
			}
		})
	}
}

// The wire stage (the path's dot segments, the media type, a body that is
// not JSON) refuses before the typed stage, which reads the path, the
// query, the headers, then the body.
func TestHeadersDecodeOrder(t *testing.T) {
	post := func(h *headerAPI, target, body string, header ...string) *httptest.ResponseRecorder {
		return answer(h.api, request(http.MethodPost, target, body, append([]string{hNoExp, "1"}, header...)...))
	}
	for name, tc := range map[string]struct {
		target, body string
		header       []string
		status       int
		code         errcode.Code
	}{
		"a path naming nothing first":             {"/api/agents/tape/post?limit=1", `{"name":"a"}`, nil, http.StatusNotFound, "invalid_path"},
		"the query before the headers":            {"/api/agents/book/post?limit=0", `{"name":"a"}`, nil, http.StatusBadRequest, "bad_query"},
		"the headers before the typed body":       {"/api/agents/book/post?limit=1", `{"name":1}`, nil, http.StatusBadRequest, "bad_header"},
		"the typed body after the headers":        {"/api/agents/book/post?limit=1", `{"name":1}`, []string{"Grelot-Session", "abc"}, http.StatusBadRequest, "invalid_body"},
		"a body that is not JSON before the path": {"/api/agents/tape/post?limit=1", `{`, nil, http.StatusBadRequest, "bad_body"},
		"the media type before the headers":       {"/api/agents/book/post?limit=1", `{"name":"a"}`, []string{"Content-Type", "text/plain"}, http.StatusUnsupportedMediaType, "unsupported_media_type"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHeaderAPI(t)
			rec := post(h, tc.target, tc.body, tc.header...)
			if rec.Code != tc.status || codeOf(t, rec) != tc.code {
				t.Errorf("answer %d %s, want %d %s", rec.Code, rec.Body, tc.status, tc.code)
			}
		})
	}
	t.Run("every part decodes", func(t *testing.T) {
		h := newHeaderAPI(t)
		rec := post(h, "/api/agents/book/post?limit=1", `{"name":"a"}`, "Grelot-Session", "abc")
		if rec.Code != http.StatusNoContent || len(h.headers) != 1 || h.headers[0] != (agentHeaders{Session: "abc"}) {
			t.Errorf("answer %d %s, Headers %+v", rec.Code, rec.Body, h.headers)
		}
	})
}

// A Keyed row's fingerprint covers each declared header as the request
// sent it, so a resend that acts for another delegate is not the request
// that ran.
func TestHeadersInTheFingerprint(t *testing.T) {
	h := newHeaderAPI(t)
	act := func(header ...string) *httptest.ResponseRecorder {
		return answer(h.api, keyedRequest(http.MethodPost, "/api/agent/act", `{"name":"a"}`, testKey("k"), append(header, "Wire-Version", h.version)...))
	}
	first := act("Grelot-Session", "abc", "Grelot-As", "bot")
	if first.Code != http.StatusOK || h.acted() != 1 {
		t.Fatalf("first act %d %s", first.Code, first.Body)
	}
	for name, header := range map[string][]string{
		"another header value": {"Grelot-Session", "abc", "Grelot-As", "bat"},
		"a header left out":    {"Grelot-Session", "abc"},
		"another session":      {"Grelot-Session", "abd", "Grelot-As", "bot"},
	} {
		t.Run(name, func(t *testing.T) {
			if rec := act(header...); codeOf(t, rec) != "idempotency_key_reused" || h.acted() != 1 {
				t.Errorf("answer %d %s after %d runs, want idempotency_key_reused and one run", rec.Code, rec.Body, h.acted())
			}
		})
	}
	t.Run("the same headers and one that is no field", func(t *testing.T) {
		rec := act("Grelot-Session", "abc", "Grelot-As", "bot", "X-Other", "x")
		if rec.Code != http.StatusOK || rec.Body.String() != first.Body.String() || h.acted() != 1 {
			t.Errorf("answer %d %s after %d runs, want the replay", rec.Code, rec.Body, h.acted())
		}
	})
}

type (
	// heldAs keeps its value unexported behind pointer-receiver codecs, so
	// encoding/json writes a copy of it as {}.
	heldAs struct{ v string }
	// oneWayAs decodes into unexported state and has no marshaler.
	oneWayAs struct{ v string }
)

func (heldAs) Bytes() (lo, hi int)               { return 0, 4 }
func (a *heldAs) UnmarshalText(b []byte) error   { a.v = string(b); return nil }
func (a *heldAs) MarshalText() ([]byte, error)   { return []byte(a.v), nil }
func (oneWayAs) Bytes() (lo, hi int)             { return 0, 4 }
func (a *oneWayAs) UnmarshalText(b []byte) error { a.v = string(b); return nil }

// actWith serves headerTable with agents.act taking H, counting its runs.
func actWith[H any](t *testing.T) (*httpwire.API, func() int) {
	t.Helper()
	tb := headerTable(t)
	row(tb, "agents.act").Headers = reflect.TypeFor[H]()
	var mu sync.Mutex
	runs := 0
	var h *headerAPI
	h, err := buildHeaderAPI(tb, headerDoc(t), map[string]httpwire.Binding{
		"agents.act": httpwire.Bind("agents.act", func(ctx context.Context, _ httpwire.Call[noP, noQ, agentBody, H]) (agentAct, error) {
			mu.Lock()
			defer mu.Unlock()
			runs++
			return keepJSON(ctx, h.store, agentAct{ID: strconv.Itoa(runs)}, nil)
		}),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return h.api, func() int { mu.Lock(); defer mu.Unlock(); return runs }
}

// A Keyed row's fingerprint holds each header's value as the request sent
// it, whatever the field's type or json tag, so a resend under another
// value is not the request that ran and one under the same value replays.
func TestFingerprintHoldsEachHeaderAsSent(t *testing.T) {
	for name, build := range map[string]func(*testing.T) (*httpwire.API, func() int){
		"a type whose marshaler needs its address": actWith[struct {
			Session sessionToken `header:"Grelot-Session"`
			As      *heldAs      `header:"Grelot-As"`
		}],
		"a type that decodes itself with no marshaler": actWith[struct {
			Session sessionToken `header:"Grelot-Session"`
			As      *oneWayAs    `header:"Grelot-As"`
		}],
		"a field json leaves out": actWith[struct {
			Session sessionToken  `header:"Grelot-Session"`
			As      *delegateName `header:"Grelot-As" json:"-"`
		}],
		"a field whose json name another takes": actWith[struct {
			Session sessionToken  `header:"Grelot-Session"`
			As      *delegateName `header:"Grelot-As"`
			Env     envTag        `header:"X-Env,omitempty" json:"As"`
		}],
	} {
		t.Run(name, func(t *testing.T) {
			api, runs := build(t)
			version := httpwire.WireVersion(headerDoc(t))
			act := func(as string) *httptest.ResponseRecorder {
				return answer(api, keyedRequest(http.MethodPost, "/api/agent/act", `{"name":"a"}`, testKey("k"), "Grelot-Session", "abc", "Grelot-As", as, "X-Env", "prod", "Wire-Version", version))
			}
			first := act("bot")
			if first.Code != http.StatusOK || runs() != 1 {
				t.Fatalf("first act %d %s", first.Code, first.Body)
			}
			if rec := act("bat"); codeOf(t, rec) != "idempotency_key_reused" || runs() != 1 {
				t.Errorf("another value answered %d %s after %d runs, want idempotency_key_reused and one run", rec.Code, rec.Body, runs())
			}
			if rec := act("bot"); rec.Code != http.StatusOK || rec.Body.String() != first.Body.String() || runs() != 1 {
				t.Errorf("the same value answered %d %s after %d runs, want the replay", rec.Code, rec.Body, runs())
			}
		})
	}
}

func TestUnionOfARowWithHeaders(t *testing.T) {
	t.Run("a table row", func(t *testing.T) {
		tb := fixtureTable(t)
		row(tb, "jobs.list").Headers = reflect.TypeFor[agentHeaders]()
		got, err := httpwire.Derive(described(tb), guardCodes)
		if err != nil {
			t.Fatal(err)
		}
		want := join([]errcode.Code{"bad_query", "bad_header", "cursor_invalid", "sealing_key_unavailable", "idempotency_key_unsupported", "upgrade_required", "auth_required"}, everyRow)
		if e := row(got, "jobs.list").Errors; !slices.Equal(e, want) {
			t.Errorf("Errors = %v, want %v", e, want)
		}
	})
}

// oneHeader is a Headers struct of one field of type ft, tagged tag.
func oneHeader(ft reflect.Type, tag string) reflect.Type {
	return reflect.StructOf([]reflect.StructField{{Name: "V", Type: ft, Tag: reflect.StructTag(tag)}})
}

func headers(t reflect.Type) func(*httpwire.Table) {
	return edit("jobs.list", func(ep *httpwire.Endpoint) { ep.Headers = t })
}

func TestDeriveRefusesHeaders(t *testing.T) {
	text := reflect.TypeFor[sessionToken]()
	cases := map[string]refusal{
		"Client-Version": {
			headers(oneHeader(text, `header:"client-version"`)),
			[]string{`row "jobs.list": Headers field "Client-Version" names a header httpwire or the platform owns`},
		},
		"Client-Version on a table with no floor": {
			func(tb *httpwire.Table) {
				tb.ClientVersion = false
				headers(oneHeader(text, `header:"client-version"`))(tb)
			},
			[]string{`row "jobs.list": Headers field "Client-Version" names a header httpwire or the platform owns`},
		},
		"a field with no header tag": {
			headers(reflect.TypeFor[struct{ V sessionToken }]()),
			[]string{`row "jobs.list": Headers field V names no header`},
		},
		"a header tag with no name": {
			headers(oneHeader(text, `header:",omitempty"`)),
			[]string{`row "jobs.list": Headers field V names no header`},
		},
		"a name outside the token grammar": {
			headers(oneHeader(text, `header:"Bad Header"`)),
			[]string{`row "jobs.list": Headers field V names "Bad Header", which is not a header name`},
		},
		"one header named twice": {headers(reflect.TypeFor[struct {
			A sessionToken `header:"X-Thing"`
			B sessionToken `header:"x-thing"`
		}]()), []string{`row "jobs.list": Headers field "X-Thing" is declared twice`}},
		"a field outside the binder set": {
			headers(oneHeader(reflect.TypeFor[float64](), `header:"X-Thing"`)),
			[]string{`row "jobs.list": Headers field "X-Thing" is float64, outside the types a header value parses into`},
		},
		"a list": {
			headers(oneHeader(reflect.TypeFor[heldPaths](), `header:"X-Thing"`)),
			[]string{`row "jobs.list": Headers field "X-Thing" is a list; a header takes one value`},
		},
		"a cursor": {
			headers(oneHeader(reflect.TypeFor[httpwire.Cursor](), `header:"X-Thing"`)),
			[]string{`row "jobs.list": Headers field "X-Thing" is an httpwire.Cursor`},
		},
		"a Refusal outside the code grammar": {
			headers(oneHeader(reflect.TypeFor[badRefusal](), `header:"X-Thing"`)),
			[]string{`row "jobs.list"`, `Refusal "Not-A-Code"`},
		},
		"Headers not a struct": {headers(reflect.TypeFor[string]()), []string{`row "jobs.list": Headers string is not a struct`}},
		"Headers is None":      {headers(reflect.TypeFor[httpwire.None]()), []string{`row "jobs.list": Headers is httpwire.None`}},
	}
	// RFC 9110 sections 7.6.1 and 8, httputil's hop-by-hop list, the
	// headers the binder reads itself, and Wire-Passive, the app's.
	for tag, canonical := range map[string]string{
		"Content-Type": "Content-Type", "content-length": "Content-Length", "Idempotency-Key": "Idempotency-Key", "If-Match": "If-Match",
		"if-none-match": "If-None-Match",
		"Authorization": "Authorization", "Cookie": "Cookie", "Host": "Host", "Connection": "Connection", "Keep-Alive": "Keep-Alive",
		"Proxy-Connection": "Proxy-Connection", "Proxy-Authenticate": "Proxy-Authenticate", "Proxy-Authorization": "Proxy-Authorization",
		"TE": "Te", "Trailer": "Trailer", "Transfer-Encoding": "Transfer-Encoding", "Upgrade": "Upgrade", "Wire-Version": "Wire-Version",
		"X-Request-ID": "X-Request-Id", "wire-passive": "Wire-Passive",
	} {
		cases["the owned header "+tag] = refusal{
			headers(oneHeader(text, `header:"`+tag+`"`)),
			[]string{`row "jobs.list": Headers field "` + canonical + `" names a header httpwire or the platform owns`},
		}
	}
	runRefusals(t, cases)
}

func TestNewHoldsHeadersToTheBinding(t *testing.T) {
	agentsGet := func(h httpwire.Handler[noP, noQ, noB, noH, httpwire.None]) httpwire.Binding {
		return httpwire.Bind("agents.get", h)
	}
	for name, tc := range map[string]struct {
		table func(*httpwire.Table)
		doc   func(t *testing.T) []byte
		swap  map[string]httpwire.Binding
		want  string
	}{
		"a binding's H of None on a row with Headers": {
			swap: map[string]httpwire.Binding{"agents.get": agentsGet(func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (httpwire.None, error) {
				return httpwire.None{}, nil
			})},
			want: `row "agents.get": the binding's H is httpwire.None, but the row's Headers is httpwire_test.agentHeaders`,
		},
		"a binding's H on a row with no Headers": {
			table: func(tb *httpwire.Table) { row(tb, "agents.get").Headers = nil },
			doc: func(t *testing.T) []byte {
				var doc map[string]any
				if err := json.Unmarshal(headerDoc(t), &doc); err != nil {
					t.Fatal(err)
				}
				delete(doc["paths"].(map[string]any)["/api/agents"].(map[string]any)["get"].(map[string]any), "parameters")
				b, _ := json.Marshal(doc)
				return b
			},
			want: `row "agents.get": the binding's H is httpwire_test.agentHeaders, but the row's Headers is none (httpwire.None)`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			tb := headerTable(t)
			if tc.table != nil {
				tc.table(tb)
			}
			doc := headerDoc(t)
			if tc.doc != nil {
				doc = tc.doc(t)
			}
			_, err := buildHeaderAPI(tb, doc, tc.swap)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("New answered %v, want a refusal holding %s", err, tc.want)
			}
		})
	}
}

// TestCheckHeaders holds the exported check to the reasons Derive gives for
// a table row's Headers, one joined error per reason, each one Derive's.
func TestCheckHeaders(t *testing.T) {
	text := reflect.TypeFor[sessionToken]()
	for name, h := range map[string]reflect.Type{
		"a struct of every value type":        reflect.TypeFor[agentHeaders](),
		"None":                                reflect.TypeFor[httpwire.None](),
		"a value-receiver rule on the struct": reflect.TypeFor[valueRuleHeaders](),
	} {
		t.Run("accepts "+name, func(t *testing.T) {
			if err := httpwire.CheckHeaders(h); err != nil {
				t.Errorf("CheckHeaders = %v, want nil", err)
			}
		})
	}
	for name, tc := range map[string]struct {
		h    reflect.Type
		want []string
	}{
		"an owned header in any case": {oneHeader(text, `header:"cookie"`), []string{`Headers field "Cookie" names a header httpwire or the platform owns`}},
		"the generated client's":      {oneHeader(text, `header:"accept"`), []string{`Headers field "Accept" names a header the generated client sets`}},
		"Client-Version":              {oneHeader(text, `header:"client-version"`), []string{`Headers field "Client-Version" names a header httpwire or the platform owns`}},
		"a value type no header parses into": {
			oneHeader(reflect.TypeFor[float64](), `header:"X-Thing"`),
			[]string{`Headers field "X-Thing" is float64, outside the types a header value parses into`},
		},
		"If-None-Match in any case": {
			oneHeader(text, `header:"if-NONE-match"`), []string{`Headers field "If-None-Match" names a header httpwire or the platform owns`},
		},
		"a list":                             {oneHeader(reflect.TypeFor[heldPaths](), `header:"X-Thing"`), []string{`Headers field "X-Thing" is a list; a header takes one value`}},
		"a Refusal outside the code grammar": {oneHeader(reflect.TypeFor[badRefusal](), `header:"X-Thing"`), []string{`Refusal "Not-A-Code"`}},
		"not a struct":                       {reflect.TypeFor[string](), []string{`Headers string is not a struct`}},
		"a rule on the struct's pointer receiver": {reflect.TypeFor[ruleHeaders](), []string{onPart("ruleHeaders", "Values")}},
		// https://fetch.spec.whatwg.org/#forbidden-request-header
		"a name Fetch forbids, in any case": {
			oneHeader(text, `header:"accept-encoding"`),
			[]string{`Headers field "Accept-Encoding" names a header a browser's Fetch forbids a script to set`},
		},
		"a Sec- name": {
			oneHeader(text, `header:"sec-fetch-mode"`),
			[]string{`Headers field "Sec-Fetch-Mode" names a header a browser's Fetch forbids a script to set`},
		},
		"a Proxy- name": {
			oneHeader(text, `header:"Proxy-Trace"`),
			[]string{`Headers field "Proxy-Trace" names a header a browser's Fetch forbids a script to set`},
		},
		"two reasons": {reflect.TypeFor[struct {
			A sessionToken `header:"Host"`
			B float64      `header:"X-B"`
		}](), []string{`Headers field "Host" names a header httpwire or the platform owns`, `Headers field "X-B" is float64`}},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			err := httpwire.CheckHeaders(tc.h)
			var errs []error
			if j, ok := err.(interface{ Unwrap() []error }); ok {
				errs = j.Unwrap()
			}
			if len(errs) != len(tc.want) {
				t.Fatalf("CheckHeaders = %v, want %d joined errors", err, len(tc.want))
			}
			tb := fixtureTable(t)
			headers(tc.h)(tb)
			_, derr := httpwire.Derive(described(tb), guardCodes)
			for i, w := range tc.want {
				if !strings.Contains(errs[i].Error(), w) {
					t.Errorf("error %d %q does not hold %q", i, errs[i], w)
				}
				if derr == nil || !strings.Contains(derr.Error(), `row "jobs.list": `+errs[i].Error()) {
					t.Errorf("Derive = %v, which does not give %q", derr, errs[i])
				}
			}
		})
	}
	t.Run("refuses every name of Fetch's forbidden list", func(t *testing.T) {
		for _, name := range []string{
			"Accept-Charset", "Accept-Encoding", "Access-Control-Request-Headers", "Access-Control-Request-Method",
			"Connection", "Content-Length", "Cookie", "Cookie2", "Date", "DNT", "Expect", "Host", "Keep-Alive",
			"Origin", "Referer", "Set-Cookie", "TE", "Trailer", "Transfer-Encoding", "Upgrade", "Via",
		} {
			if err := httpwire.CheckHeaders(oneHeader(text, `header:"`+name+`"`)); err == nil {
				t.Errorf("CheckHeaders accepts %s", name)
			}
		}
	})
	t.Run("refuses a nil type", func(t *testing.T) {
		if err := httpwire.CheckHeaders(nil); err == nil {
			t.Error("CheckHeaders(nil) = nil, want an error")
		}
	})
}

// TestHeaderFields: one description per Headers field, its schema read
// from the value type's own bound methods, a text value held to
// PatternHeader (RFC 9110 section 5.5), and CheckHeaders's refusals.
func TestHeaderFields(t *testing.T) {
	got, err := httpwire.HeaderFields(reflect.TypeFor[agentHeaders]())
	if err != nil {
		t.Fatalf("HeaderFields: %v", err)
	}
	quoted, err := json.Marshal(httpwire.PatternHeader)
	if err != nil {
		t.Fatal(err)
	}
	pattern := string(quoted)
	want := []struct {
		name     string
		required bool
		schema   string
		typ      reflect.Type
	}{
		{"Grelot-As", false, `{"pattern":` + pattern + `,"type":"string","x-max-bytes":4}`, reflect.TypeFor[delegateName]()},
		{"Grelot-Session", true, `{"pattern":` + pattern + `,"type":"string","x-max-bytes":8,"x-min-bytes":3}`, reflect.TypeFor[sessionToken]()},
		{"Grelot-Self", false, `{"enum":["1"],"pattern":` + pattern + `,"type":"string","x-max-bytes":1}`, reflect.TypeFor[selfFlag]()},
		{"X-Env", false, `{"pattern":` + pattern + `,"type":"string","x-max-bytes":4}`, reflect.TypeFor[envTag]()},
		{"X-Slot", false, `{"maximum":9,"minimum":1,"type":"integer"}`, reflect.TypeFor[machineSlot]()},
		{"X-Fast", false, `{"type":"boolean"}`, reflect.TypeFor[bool]()},
	}
	if len(got) != len(want) {
		t.Fatalf("HeaderFields = %+v, want %d fields", got, len(want))
	}
	for i, w := range want {
		schema, err := json.Marshal(got[i].Schema)
		if err != nil {
			t.Fatal(err)
		}
		if got[i].Name != w.name || got[i].Required != w.required || string(schema) != w.schema || got[i].Type != w.typ {
			t.Errorf("field %d = %s %v required %v %s, want %s %v required %v %s", i, got[i].Name, got[i].Type, got[i].Required, schema, w.name, w.typ, w.required, w.schema)
		}
	}

	type refused struct {
		Key     sessionToken `header:"Idempotency-Key"`
		Floor   sessionToken `header:"client-version"`
		Session sessionToken `header:"Grelot-Session"`
	}
	typ := reflect.TypeFor[refused]()
	fields, err := httpwire.HeaderFields(typ)
	check := httpwire.CheckHeaders(typ)
	switch {
	case err == nil || check == nil || err.Error() != check.Error():
		t.Fatalf("HeaderFields error = %v, want CheckHeaders's %v", err, check)
	case fields != nil:
		t.Errorf("HeaderFields answered %+v beside its error", fields)
	case !strings.Contains(err.Error(), `"Idempotency-Key"`) || !strings.Contains(err.Error(), `"Client-Version"`):
		t.Errorf("HeaderFields error %q does not name both refused headers", err)
	}
	if _, err := httpwire.HeaderFields(nil); err == nil {
		t.Error("HeaderFields of a nil type answered no error")
	}
	vf, err := httpwire.HeaderFields(reflect.TypeFor[valueRuleHeaders]())
	twin, terr := httpwire.HeaderFields(reflect.TypeFor[struct {
		Mode jobState `header:"X-Mode"`
	}]())
	if err != nil || terr != nil || len(vf) != 1 || !reflect.DeepEqual(vf, twin) {
		t.Fatalf("HeaderFields(valueRuleHeaders) = %+v, %v, want its rule-free twin's %+v, %v", vf, err, twin, terr)
	}
	if s := vf[0].Schema; vf[0].Name != "X-Mode" || !vf[0].Required || s["type"] != "string" || s["x-max-bytes"] != 16 {
		t.Errorf("HeaderFields(valueRuleHeaders) = %+v, want X-Mode required, a string of at most 16 bytes", vf[0])
	}
	rh := reflect.TypeFor[ruleHeaders]()
	rcheck := httpwire.CheckHeaders(rh)
	if _, err := httpwire.HeaderFields(rh); err == nil || rcheck == nil || err.Error() != rcheck.Error() || !strings.Contains(err.Error(), onPart("ruleHeaders", "Values")) {
		t.Errorf("HeaderFields(ruleHeaders) error = %v, want CheckHeaders's %v naming the part rule", err, rcheck)
	}
}

type (
	// installationProof is toasthttp's bearer proof: a string of at most
	// 76 bytes.
	installationProof string
	proofHeaders      struct {
		Proof installationProof `header:"Installation-Proof"`
	}
)

func (installationProof) Bytes() (lo, hi int) { return 1, 76 }

// A declared header the binder refuses answers 400 bad_header with no
// field, never a field whose path is the header name, and so never 500.
func TestDeclaredHeaderRefusalNamesNoField(t *testing.T) {
	tb := headerTable(t)
	tb.Endpoints[0].Headers = reflect.TypeFor[proofHeaders]()
	runs := 0
	h, err := buildHeaderAPI(tb, headerDoc(t), map[string]httpwire.Binding{
		"agents.get": httpwire.Bind("agents.get", func(context.Context, httpwire.Call[noP, noQ, noB, proofHeaders]) (httpwire.None, error) {
			runs++
			return httpwire.None{}, nil
		}),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if rec := h.get("/api/agents", "Installation-Proof", strings.Repeat("p", 76)); rec.Code != http.StatusNoContent || runs != 1 {
		t.Fatalf("a proof at its bound: answer %d %q after %d runs, want 204", rec.Code, rec.Body.String(), runs)
	}
	for name, header := range map[string][]string{
		"over its bound":     {"Installation-Proof", strings.Repeat("p", 77)},
		"given twice":        {"Installation-Proof", "p", "Installation-Proof", "q"},
		"past visible ASCII": {"Installation-Proof", "pr\u00e9"},
	} {
		t.Run(name, func(t *testing.T) {
			runs = 0
			rec := h.get("/api/agents", header...)
			env := envelopeOf(t, rec)
			if rec.Code != http.StatusBadRequest || env.Code != "bad_header" || strings.Contains(rec.Body.String(), `"fields"`) {
				t.Errorf("answer %d %q, want 400 bad_header with no fields", rec.Code, rec.Body.String())
			}
			if runs != 0 {
				t.Error("the handler ran")
			}
		})
	}
}
