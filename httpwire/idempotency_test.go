package httpwire_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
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
	"time"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
)

type (
	regBody struct {
		Name string `json:"name"`
	}
	account struct {
		Name    string `json:"name"`
		Created bool   `json:"created"`
	}
	jobBody struct {
		Kind string `json:"kind"`
		Note string `json:"note,omitempty"`
		Size int    `json:"size"`
	}
	jobAnswer struct {
		ID  string `json:"id"`
		Pad string `json:"pad"`
	}
	noteText struct {
		Text string `json:"text"`
	}
	retryParams struct {
		ID jobID `json:"id"`
	}
	retryQuery struct {
		Mode jobState `json:"mode,omitempty"`
	}
)

// keyedTable holds Keyed rows of each shape: one with two success
// statuses, one with a Result read and one without, an IfMatch one, and
// rows that are not Keyed.
func keyedTable(t testing.TB) *httpwire.Table {
	t.Helper()
	c := fixtureCatalog(t)
	if err := c.Add("queue_full", httpserver.CodeSpec{Status: http.StatusServiceUnavailable, Remediation: "Retry later.", NoEffect: true}); err != nil {
		t.Fatal(err)
	}
	if err := c.SetRemediation("outcome_unknown", "Read the jobs first."); err != nil {
		t.Fatal(err)
	}
	jobCodes := []httpserver.ErrorCode{"queue_full", "outcome_unknown"}
	return &httpwire.Table{
		Schemes: fixtureSchemes(),
		Prefix:  "/api", Catalog: c,
		Endpoints: []httpwire.Endpoint{
			{
				Name: "users.read", Method: http.MethodGet, Path: "/users", Summary: "Read the users", Description: "Read the users.",
				Response: reflect.TypeFor[[]account](), Access: session,
			},
			{
				Name: "users.register", Method: http.MethodPost, Path: "/users", Summary: "Register a user", Description: "Register a user.",
				Request: reflect.TypeFor[regBody](), Response: reflect.TypeFor[account](), Status: http.StatusCreated,
				Successes: []httpwire.Success{{Status: http.StatusOK, Response: reflect.TypeFor[account]()}},
				Access:    session, Keyed: true, Result: "users.read",
			},
			{
				Name: "jobs.read", Method: http.MethodGet, Path: "/jobs", Summary: "Read the jobs", Description: "Read the jobs.",
				Response: reflect.TypeFor[[]jobAnswer](), Access: session,
			},
			{
				Name: "jobs.start", Method: http.MethodPost, Path: "/jobs", Summary: "Start a job", Description: "Start a job.",
				Request: reflect.TypeFor[jobBody](), Response: reflect.TypeFor[jobAnswer](), Status: http.StatusAccepted,
				Access: session, Keyed: true, Result: "jobs.read", Codes: jobCodes,
			},
			{
				Name: "jobs.quick", Method: http.MethodPost, Path: "/jobs/quick", Summary: "Run a quick job", Description: "Run a quick job.",
				Request: reflect.TypeFor[jobBody](), Response: reflect.TypeFor[jobAnswer](), Access: session, Keyed: true, Codes: jobCodes,
			},
			{
				Name: "jobs.retry", Method: http.MethodPost, Path: "/jobs/{id}/retry", Summary: "Retry a job", Description: "Retry a job.",
				Params: reflect.TypeFor[retryParams](), Query: reflect.TypeFor[retryQuery](), Request: reflect.TypeFor[jobBody](),
				Response: reflect.TypeFor[jobAnswer](), Access: session, Keyed: true,
			},
			{
				Name: "notes.save", Method: http.MethodPut, Path: "/notes", Summary: "Save the note", Description: "Save the note.",
				Request: reflect.TypeFor[noteText](), Access: session, Keyed: true, IfMatch: true,
			},
			{
				Name: "notes.touch", Method: http.MethodPost, Path: "/notes/touch", Summary: "Touch the note", Description: "Touch the note.",
				Access: session,
			},
			{
				Name: "files.get", Method: http.MethodGet, Path: "/files", Summary: "Read a file", Description: "Read a file.",
				Kind: httpwire.Raw, ContentTypes: []string{"text/plain"}, Access: session,
			},
		},
	}
}

// keyedFixture serves keyedTable, counting each row's runs and each
// request the hold took. quick answers jobs.quick and jobs.start.
type keyedFixture struct {
	api     *httpwire.API
	catalog *httpwire.Catalog
	log     *logSink
	store   *memStore // the store when the options named none
	commit  committer // the store a handler's transaction writes to
	version string    // the document's Wire-Version, which every keyed write names
	quick   func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error)
	retry   *httpwire.Binding // serves jobs.retry when set
	runs    map[string]int
	users   map[string]bool
	keys    []httpwire.IdempotencyKey
	events  []httpwire.IdempotencyEvent
	holds   int
	held    int  // requests inside the hold now
	holdCap int  // past it the hold answers held_limit; 0 is no cap
	refuse  bool // the hold answers held_limit
	// noCommit stops the jobs rows committing their successes, so a run
	// settles with no record of its own.
	noCommit bool
	mu       sync.Mutex
}

func (kf *keyedFixture) ran(row string) {
	kf.mu.Lock()
	defer kf.mu.Unlock()
	kf.runs[row]++
}

func (kf *keyedFixture) runsOf(row string) int {
	kf.mu.Lock()
	defer kf.mu.Unlock()
	return kf.runs[row]
}

func (kf *keyedFixture) outcomes() []httpwire.IdempotencyEvent {
	kf.mu.Lock()
	defer kf.mu.Unlock()
	return append([]httpwire.IdempotencyEvent(nil), kf.events...)
}

func (kf *keyedFixture) holdCount() int {
	kf.mu.Lock()
	defer kf.mu.Unlock()
	return kf.holds
}

func (kf *keyedFixture) hold(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		kf.mu.Lock()
		kf.holds++
		refuse := kf.refuse || kf.holdCap > 0 && kf.held >= kf.holdCap
		if !refuse {
			kf.held++
		}
		kf.mu.Unlock()
		if refuse {
			kf.catalog.WriteError(w, r, &httpwire.Error{Code: "held_limit", Message: "too many held requests", RetryAfter: 5 * time.Second})
			return
		}
		defer func() {
			kf.mu.Lock()
			kf.held--
			kf.mu.Unlock()
		}()
		next.ServeHTTP(w, r)
	})
}

func (kf *keyedFixture) jobs(row string) httpwire.Binding {
	return httpwire.Bind(row, func(ctx context.Context, c httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
		kf.ran(row)
		kf.mu.Lock()
		if c, ok := httpwire.Idempotency(ctx); ok {
			kf.keys = append(kf.keys, c.Key)
		}
		n, quick, store := kf.runs[row], kf.quick, kf.commit
		if kf.noCommit {
			store = nil
		}
		kf.mu.Unlock()
		if quick != nil {
			ans, err := quick(ctx, c)
			return keepJSON(ctx, store, ans, err)
		}
		return keepJSON(ctx, store, jobAnswer{ID: c.Body.Kind + "-" + strconv.Itoa(n)}, nil)
	})
}

func (kf *keyedFixture) bindings() []httpwire.Binding {
	retry := httpwire.Bind("jobs.retry", func(ctx context.Context, c httpwire.Call[retryParams, retryQuery, jobBody, noH]) (jobAnswer, error) {
		kf.ran("jobs.retry")
		return keepJSON(ctx, kf.commit, jobAnswer{ID: string(c.Params.ID) + "-" + string(c.Query.Mode)}, nil)
	})
	if kf.retry != nil {
		retry = *kf.retry
	}
	return []httpwire.Binding{
		httpwire.Bind("users.read", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) ([]account, error) { return nil, nil }),
		httpwire.Bind("users.register", func(ctx context.Context, c httpwire.Call[noP, noQ, regBody, noH]) (httpwire.Status[account], error) {
			kf.ran("users.register")
			kf.mu.Lock()
			defer kf.mu.Unlock()
			if kf.users[c.Body.Name] {
				return keepJSON(ctx, kf.commit, httpwire.Answer(http.StatusOK, account{Name: c.Body.Name}), nil)
			}
			kf.users[c.Body.Name] = true
			return keepJSON(ctx, kf.commit, httpwire.Answer(http.StatusCreated, account{Name: c.Body.Name, Created: true}), nil)
		}),
		httpwire.Bind("jobs.read", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) ([]jobAnswer, error) { return nil, nil }),
		kf.jobs("jobs.start"),
		kf.jobs("jobs.quick"),
		retry,
		httpwire.Bind("notes.save", func(ctx context.Context, _ httpwire.Call[noP, noQ, noteText, noH]) (httpwire.None, error) {
			kf.ran("notes.save")
			return keepJSON(ctx, kf.commit, httpwire.None{}, nil)
		}),
		httpwire.Bind("notes.touch", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (httpwire.None, error) {
			kf.ran("notes.touch")
			return httpwire.None{}, nil
		}),
		httpwire.BindRaw("files.get", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			kf.ran("files.get")
			_, _ = w.Write([]byte("file"))
		})),
	}
}

// newKeyed builds the fixture; edit, when given, changes the table first.
func newKeyed(t testing.TB, io httpwire.IdempotencyOptions, edit func(*httpwire.Table)) *keyedFixture {
	t.Helper()
	api, kf, err := buildKeyed(t, io, edit)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	kf.api = api
	return kf
}

func buildKeyed(t testing.TB, io httpwire.IdempotencyOptions, edit func(*httpwire.Table)) (*httpwire.API, *keyedFixture, error) {
	t.Helper()
	doc, err := os.ReadFile("testdata/openapi/keyed.json")
	if err != nil {
		t.Fatal(err)
	}
	return buildKeyedDoc(t, io, edit, doc)
}

// buildKeyedDoc builds the fixture over doc in place of the committed
// document.
func buildKeyedDoc(t testing.TB, io httpwire.IdempotencyOptions, edit func(*httpwire.Table), doc []byte) (*httpwire.API, *keyedFixture, error) {
	t.Helper()
	tb := keyedTable(t)
	if edit != nil {
		edit(tb)
		doc = publishPolicies(t, doc, tb)
	}
	kf := &keyedFixture{catalog: tb.Catalog, log: &logSink{}, version: httpwire.WireVersion(doc), runs: map[string]int{}, users: map[string]bool{}}
	if io.Store == nil {
		kf.store = newMemStore()
		io.Store = kf.store
	}
	kf.commit, _ = io.Store.(committer)
	observer := io.Observer
	io.Observer = func(e httpwire.IdempotencyEvent) {
		kf.mu.Lock()
		kf.events = append(kf.events, e)
		kf.mu.Unlock()
		if observer != nil {
			observer(e)
		}
	}
	api, err := httpwire.New(tb, kf.bindings(),
		httpwire.WithSchema(doc),
		httpwire.WithGuard(fixtureGuard{}),
		httpwire.WithCredential(func(r *http.Request) string {
			if c := r.Header.Get("Credential"); c != "" {
				return c
			}
			return "s:a"
		}),
		httpwire.WithCursorOwner(func(*http.Request) string { return "u:a" }),
		httpwire.WithHold(kf.hold),
		httpwire.WithIdempotency(io),
		httpwire.WithLogger(slog.New(kf.log)),
	)
	return api, kf, err
}

// policy is a Keyed operation's x-idempotency: the window in seconds, the
// fixed scope, join and kept members, and extra (result).
func policy(windowS int, extra map[string]any) map[string]any {
	p := map[string]any{"window_s": windowS, "scope": "credential,operation", "concurrent": "join", "kept": "success_and_effectful_refusals"}
	maps.Copy(p, extra)
	return p
}

// publishPolicies writes into doc each Keyed row's policy as the client
// generator publishes it: the row's window, else the table's, else 10
// minutes, with result when the row sets it.
func publishPolicies(t testing.TB, doc []byte, tb *httpwire.Table) []byte {
	t.Helper()
	var d map[string]any
	if err := json.Unmarshal(doc, &d); err != nil {
		t.Fatal(err)
	}
	for _, ep := range tb.Endpoints {
		if !ep.Keyed {
			continue
		}
		window := cmp.Or(ep.Window, tb.Window, 10*time.Minute)
		extra := map[string]any{}
		if ep.Result != "" {
			extra["result"] = ep.Result
		}
		op := d["paths"].(map[string]any)[tb.Prefix+ep.Path].(map[string]any)[strings.ToLower(ep.Method)].(map[string]any)
		op["x-idempotency"] = policy(int(window/time.Second), extra)
	}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The published policy is the one the binder enforces, so a client never
// resends past a window the server has shortened.
func TestNewHoldsThePublishedIdempotencyPolicy(t *testing.T) {
	committed := func(t *testing.T) []byte {
		b, err := os.ReadFile("testdata/openapi/keyed.json")
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	quick := func(t *testing.T, doc []byte, edit func(op map[string]any)) []byte {
		var d map[string]any
		if err := json.Unmarshal(doc, &d); err != nil {
			t.Fatal(err)
		}
		edit(d["paths"].(map[string]any)["/api/jobs/quick"].(map[string]any)["post"].(map[string]any))
		b, _ := json.Marshal(d)
		return b
	}
	member := func(key string, v any) func(op map[string]any) {
		return func(op map[string]any) { op["x-idempotency"].(map[string]any)[key] = v }
	}
	for name, tc := range map[string]struct {
		table func(*httpwire.Table)
		doc   func(op map[string]any)
		want  string
	}{
		"another window":     {nil, member("window_s", 60), `row "jobs.quick": the document's x-idempotency`},
		"the table's window": {func(tb *httpwire.Table) { tb.Window = time.Hour }, func(map[string]any) {}, `policy is {"concurrent":"join","kept":"success_and_effectful_refusals","scope":"credential,operation","window_s":3600}`},
		"a missing result":   {func(tb *httpwire.Table) { row(tb, "jobs.quick").Result = "jobs.read" }, func(map[string]any) {}, `policy is {"concurrent":"join","kept":"success_and_effectful_refusals","result":"jobs.read","scope"`},
		"another scope":      {nil, member("scope", "credential"), `row "jobs.quick"`},
		"an extra member":    {nil, member("ttl", 5), `row "jobs.quick"`},
		"no policy":          {nil, func(op map[string]any) { delete(op, "x-idempotency") }, `row "jobs.quick": the document's x-idempotency is null`},
		"a policy not Keyed": {func(tb *httpwire.Table) { row(tb, "jobs.quick").Keyed = false }, func(map[string]any) {}, `row "jobs.quick" is not Keyed`},
	} {
		t.Run(name, func(t *testing.T) {
			tb := keyedTable(t)
			if tc.table != nil {
				tc.table(tb)
			}
			kf := &keyedFixture{catalog: tb.Catalog, log: &logSink{}, runs: map[string]int{}, users: map[string]bool{}}
			_, err := httpwire.New(tb, kf.bindings(), httpwire.WithSchema(quick(t, committed(t), tc.doc)),
				httpwire.WithGuard(fixtureGuard{}), httpwire.WithCredential(func(*http.Request) string { return "s:a" }),
				httpwire.WithCursorOwner(func(*http.Request) string { return "u:a" }), httpwire.WithHold(kf.hold))
			if err == nil || !slices.ContainsFunc(strings.Split(err.Error(), "\n"), func(line string) bool {
				return strings.Contains(line, `row "jobs.quick"`) && strings.Contains(line, tc.want)
			}) {
				t.Errorf("New answered %v, want a refusal of jobs.quick holding %s", err, tc.want)
			}
		})
	}
}

// keyedRequest is one request; key is the raw Idempotency-Key value, ""
// sending none.
func keyedRequest(method, target, body, key string, header ...string) *http.Request {
	if key != "" {
		header = append([]string{"Idempotency-Key", key}, header...)
	}
	return request(method, target, body, header...)
}

// request is keyedRequest naming the fixture's Wire-Version unless header
// names one.
func (kf *keyedFixture) request(method, target, body, key string, header ...string) *http.Request {
	r := keyedRequest(method, target, body, key, header...)
	if r.Header.Values("Wire-Version") == nil {
		r.Header.Set("Wire-Version", kf.version)
	}
	return r
}

func (kf *keyedFixture) do(method, target, body, key string, header ...string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	kf.api.ServeHTTP(rec, kf.request(method, target, body, key, header...))
	return rec
}

func (kf *keyedFixture) quickJob(key string, header ...string) *httptest.ResponseRecorder {
	return kf.do(http.MethodPost, "/api/jobs/quick", `{"kind":"a","size":1}`, key, header...)
}

// testKey is the Idempotency-Key header for a valid key named name, padded
// with underscores to IdempotencyKeyMin characters.
func testKey(name string) string {
	return `"` + strings.Repeat("_", max(0, httpwire.IdempotencyKeyMin-len(name))) + name + `"`
}

func codeOf(t *testing.T, rec *httptest.ResponseRecorder) httpserver.ErrorCode {
	t.Helper()
	if rec.Code < 400 {
		return ""
	}
	return envelopeOf(t, rec).Code
}

func TestIdempotencyKeyParse(t *testing.T) {
	kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
	k21 := strings.Repeat("k", 21)
	for name, tc := range map[string]struct{ header, key string }{
		"plain":          {`"` + k21 + `1"`, k21 + "1"},
		"spaces around":  {` "` + k21 + `2" `, k21 + "2"},
		"a tab around":   {"\t\"" + k21 + "3\"", k21 + "3"},
		"a UUID":         {`"00000000-0000-4000-8000-000000000000"`, "00000000-0000-4000-8000-000000000000"},
		"base64url":      {`"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"`, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"},
		"255 characters": {`"` + strings.Repeat("x", 255) + `"`, strings.Repeat("x", 255)},
	} {
		t.Run(name, func(t *testing.T) {
			before := kf.runsOf("jobs.quick")
			rec := kf.quickJob(tc.header)
			if rec.Code != http.StatusOK || kf.runsOf("jobs.quick") != before+1 {
				t.Fatalf("answer %d %s, runs %d; want 200 and one run", rec.Code, rec.Body, kf.runsOf("jobs.quick")-before)
			}
			kf.mu.Lock()
			got := kf.keys[len(kf.keys)-1]
			kf.mu.Unlock()
			if got != (httpwire.IdempotencyKey{Credential: "s:a", Row: "jobs.quick", Key: tc.key}) {
				t.Errorf("Idempotency in the handler = %+v, want key %q", got, tc.key)
			}
		})
	}
	for name, header := range map[string]string{
		"bare token":            k21 + "4",
		"empty string":          `""`,
		"21 characters":         `"` + k21 + `"`,
		"256 characters":        `"` + strings.Repeat("x", 256) + `"`,
		"no closing quote":      `"` + k21 + `open`,
		"no opening quote":      k21 + `close"`,
		"an escaped quote":      `"` + k21 + `\""`,
		"an escaped backslash":  `"` + k21 + `\\"`,
		"escaped letter":        `"` + k21 + `\b"`,
		"escape at the end":     `"` + k21 + `\"`,
		"a space inside":        `"` + k21 + ` k"`,
		"base64 padding":        `"AAECAwQFBgcICQoLDA0ODw=="`,
		"base64, not base64url": `"47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU"`,
		"punctuation":           `"` + k21 + `.~!#$%&'()*,/:;<=>?@[]^{|}` + "`" + `"`,
		"non-ASCII":             `"` + k21 + `é"`,
		"a tab inside":          "\"" + k21 + "\tb\"",
		"a control byte":        "\"" + k21 + "\x01b\"",
		"a DEL byte":            "\"" + k21 + "\x7fb\"",
		"a parameter":           `"` + k21 + `a";p=1`,
		"a list":                `"` + k21 + `a", "` + k21 + `b"`,
		"text after the quote":  `"` + k21 + `a"b`,
		"single quotes":         `'` + k21 + `a'`,
		"a byte sequence":       `:YWJjYWJjYWJjYWJjYWJjYWJjYWJjYWJj:`,
		"an integer":            `1234567890123456789012`,
		"a boolean":             `?1`,
		"empty":                 ` `,
	} {
		t.Run(name, func(t *testing.T) {
			before := kf.runsOf("jobs.quick")
			r := kf.request(http.MethodPost, "/api/jobs/quick", `{"kind":"a","size":1}`, "")
			r.Header["Idempotency-Key"] = []string{header}
			rec := httptest.NewRecorder()
			kf.api.ServeHTTP(rec, r)
			if rec.Code != http.StatusBadRequest || codeOf(t, rec) != "idempotency_key_invalid" || kf.runsOf("jobs.quick") != before {
				t.Errorf("answer %d %s, runs %d; want 400 idempotency_key_invalid and none", rec.Code, rec.Body, kf.runsOf("jobs.quick")-before)
			}
		})
	}
	t.Run("two lines", func(t *testing.T) {
		r := kf.request(http.MethodPost, "/api/jobs/quick", `{"kind":"a","size":1}`, "")
		r.Header.Add("Idempotency-Key", testKey("x"))
		r.Header.Add("Idempotency-Key", testKey("x"))
		rec := httptest.NewRecorder()
		kf.api.ServeHTTP(rec, r)
		if codeOf(t, rec) != "idempotency_key_invalid" {
			t.Errorf("answer %d %s, want idempotency_key_invalid", rec.Code, rec.Body)
		}
	})
	t.Run("missing", func(t *testing.T) {
		before := kf.runsOf("jobs.quick")
		rec := kf.quickJob("")
		if rec.Code != http.StatusBadRequest || codeOf(t, rec) != "idempotency_key_required" || kf.runsOf("jobs.quick") != before {
			t.Errorf("answer %d %s, want 400 idempotency_key_required and no run", rec.Code, rec.Body)
		}
	})
}

func TestKeyRefusedOnRowsNotKeyed(t *testing.T) {
	kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
	for name, tc := range map[string]struct{ method, target, row string }{
		"a write": {http.MethodPost, "/api/notes/touch", "notes.touch"},
		"a read":  {http.MethodGet, "/api/users", "users.read"},
		"a Raw":   {http.MethodGet, "/api/files", "files.get"},
	} {
		for kname, key := range map[string]string{"quoted": `"k"`, "bare": "k", "empty": " "} {
			t.Run(name+" "+kname, func(t *testing.T) {
				r := keyedRequest(tc.method, tc.target, "", "")
				r.Header["Idempotency-Key"] = []string{key}
				rec := httptest.NewRecorder()
				kf.api.ServeHTTP(rec, r)
				if rec.Code != http.StatusBadRequest || codeOf(t, rec) != "idempotency_key_unsupported" || kf.runsOf(tc.row) != 0 {
					t.Errorf("answer %d %s, runs %d; want 400 idempotency_key_unsupported and none", rec.Code, rec.Body, kf.runsOf(tc.row))
				}
			})
		}
	}
	t.Run("without a key", func(t *testing.T) {
		if rec := kf.do(http.MethodPost, "/api/notes/touch", "", ""); rec.Code != http.StatusNoContent {
			t.Errorf("answer %d %s, want 204", rec.Code, rec.Body)
		}
	})
}

func TestRegisterAnswers201Or200Replayed(t *testing.T) {
	kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
	register := func(key string) *httptest.ResponseRecorder {
		return kf.do(http.MethodPost, "/api/users", `{"name":"ada"}`, key)
	}
	first := register(testKey("one"))
	if first.Code != http.StatusCreated || first.Body.String() != "{\"name\":\"ada\",\"created\":true}\n" {
		t.Fatalf("first answer %d %q, want 201 with the new user", first.Code, first.Body)
	}
	replay := register(testKey("one"))
	if replay.Code != http.StatusCreated || replay.Body.String() != first.Body.String() || kf.runsOf("users.register") != 1 {
		t.Errorf("replay %d %q after %d runs, want the first run's 201 and body, one run", replay.Code, replay.Body, kf.runsOf("users.register"))
	}
	second := register(testKey("two"))
	if second.Code != http.StatusOK || second.Body.String() != "{\"name\":\"ada\",\"created\":false}\n" || kf.runsOf("users.register") != 2 {
		t.Fatalf("another key %d %q, want a second run answering 200", second.Code, second.Body)
	}
	if again := register(testKey("two")); again.Code != http.StatusOK || again.Body.String() != second.Body.String() || kf.runsOf("users.register") != 2 {
		t.Errorf("its replay %d %q, want the 200 its run answered and no third run", again.Code, again.Body)
	}
	if again := register(testKey("one")); again.Code != http.StatusCreated {
		t.Errorf("the first key again %d, want its 201", again.Code)
	}
	want := []httpwire.IdempotencyEvent{{Row: "users.register", Outcome: httpwire.OutcomeReplayed}}
	if got := kf.outcomes(); len(got) != 3 || got[0] != want[0] || got[1] != want[0] || got[2] != want[0] {
		t.Errorf("observer saw %+v, want three replays", got)
	}
}

func TestReplayWritesKeptHeadersAndFreshWireHeaders(t *testing.T) {
	kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
	kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
		return jobAnswer{}, &httpwire.Error{Code: "queue_full", Message: "the queue is full", RetryAfter: 7 * time.Second}
	}
	id1, id2 := httpserver.NewRequestID(), httpserver.NewRequestID()
	first := kf.quickJob(testKey("r"), httpserver.HeaderRequestID, id1)
	replay := kf.quickJob(testKey("r"), httpserver.HeaderRequestID, id2)
	for name, got := range map[string][2]string{
		"status":         {strconv.Itoa(replay.Code), strconv.Itoa(http.StatusServiceUnavailable)},
		"body":           {replay.Body.String(), first.Body.String()},
		"Content-Type":   {replay.Header().Get("Content-Type"), "application/json"},
		"nosniff":        {replay.Header().Get("X-Content-Type-Options"), "nosniff"},
		"Retry-After":    {replay.Header().Get("Retry-After"), "7"},
		"Wire-Version":   {replay.Header().Get("Wire-Version"), first.Header().Get("Wire-Version")},
		"X-Request-Id":   {replay.Header().Get(httpserver.HeaderRequestID), id2},
		"first's header": {first.Header().Get(httpserver.HeaderRequestID), id1},
	} {
		if got[0] != got[1] {
			t.Errorf("%s = %q, want %q", name, got[0], got[1])
		}
	}
	if kf.runsOf("jobs.quick") != 1 {
		t.Errorf("%d runs, want the row's own refusal kept and replayed", kf.runsOf("jobs.quick"))
	}
	if first.Header().Get("Wire-Version") == "" {
		t.Error("no Wire-Version on the first answer")
	}
	kf.quick = nil
	ok := kf.quickJob(testKey("s"))
	if again := kf.quickJob(testKey("s")); again.Header().Get("Retry-After") != "" || again.Header().Get("Content-Type") != "application/json" || again.Body.String() != ok.Body.String() {
		t.Errorf("a replayed success: Retry-After %q, Content-Type %q, body %q", again.Header().Get("Retry-After"), again.Header().Get("Content-Type"), again.Body)
	}
}

// A replayed refusal keeps the request_id of the run that wrote it, under
// this request's X-Request-Id, and only for the credential, row and parsed
// key it was kept under.
func TestReplayedRefusalKeepsTheFirstRequestID(t *testing.T) {
	kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
	kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
		return jobAnswer{}, &httpwire.Error{Code: "queue_full", Message: "the queue is full"}
	}
	first := httpserver.NewRequestID()
	if got := envelopeOf(t, kf.quickJob(testKey("r"), httpserver.HeaderRequestID, first)).RequestID; got != first {
		t.Fatalf("the first run's request_id %q, want its X-Request-Id %q", got, first)
	}
	for name, tc := range map[string]struct {
		target, key string
		header      []string
		replayed    bool
	}{
		"the same key":                    {"/api/jobs/quick", testKey("r"), nil, true},
		"the same key with spaces around": {"/api/jobs/quick", " " + testKey("r") + " ", nil, true},
		"another key":                     {"/api/jobs/quick", testKey("s"), nil, false},
		"another credential":              {"/api/jobs/quick", testKey("r"), []string{"Credential", "k:2"}, false},
		"another Keyed row":               {"/api/jobs", testKey("r"), nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			id := httpserver.NewRequestID()
			rec := kf.do(http.MethodPost, tc.target, `{"kind":"a","size":1}`, tc.key, append([]string{httpserver.HeaderRequestID, id}, tc.header...)...)
			want := id
			if tc.replayed {
				want = first
			}
			if got := envelopeOf(t, rec).RequestID; got != want {
				t.Errorf("request_id %q, want %q", got, want)
			}
			if got := rec.Header().Get(httpserver.HeaderRequestID); got != id {
				t.Errorf("X-Request-Id %q, want this request's %q", got, id)
			}
		})
	}
}

func TestWhatIsKept(t *testing.T) {
	kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
	kf.quick = func(_ context.Context, c httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
		switch c.Body.Kind {
		case "full":
			return jobAnswer{}, &httpwire.Error{Code: "queue_full", Message: "the queue is full"}
		case "lost":
			return jobAnswer{}, &httpwire.Error{Code: "outcome_unknown", Message: "the queue did not answer"}
		case "broken":
			return jobAnswer{}, errors.New("the queue's file is locked")
		}
		return jobAnswer{ID: "done"}, nil
	}
	job := func(kind, key string) *httptest.ResponseRecorder {
		return kf.do(http.MethodPost, "/api/jobs/quick", `{"kind":"`+kind+`","size":1}`, key)
	}
	for _, tc := range []struct {
		kind string
		code httpserver.ErrorCode
		runs int
	}{
		{"full", "queue_full", 1},
		{"lost", "outcome_unknown", 1},
		{"broken", "outcome_unknown", 1},
		{"ok", "", 1},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			before := kf.runsOf("jobs.quick")
			job(tc.kind, testKey(tc.kind))
			rec := job(tc.kind, testKey(tc.kind))
			if codeOf(t, rec) != tc.code || kf.runsOf("jobs.quick")-before != tc.runs {
				t.Errorf("resend answered %d %q after %d runs, want %q after %d", rec.Code, codeOf(t, rec), kf.runsOf("jobs.quick")-before, tc.code, tc.runs)
			}
		})
	}
}

// A JSON row's answer is captured whole within MaxAnswer, so one past it,
// a refusal of the row's own included, fails the capture: the run answers
// outcome_unknown and holds the slot.
func TestAJSONAnswerPastMaxAnswerFailsTheCapture(t *testing.T) {
	kf := newKeyed(t, httpwire.IdempotencyOptions{MaxAnswer: kib}, nil)
	fields := make([]httpwire.FieldError, 10)
	for i := range fields {
		fields[i] = httpwire.FieldError{Path: "items[" + strconv.Itoa(i) + "]", Code: "invalid", Message: strings.Repeat("m", 200)}
	}
	for name, answer := range map[string]func() (jobAnswer, error){
		"a refusal": func() (jobAnswer, error) {
			return jobAnswer{}, &httpwire.Error{Code: "queue_full", Message: "the queue refused the items", Fields: fields}
		},
		"a success": func() (jobAnswer, error) { return jobAnswer{Pad: strings.Repeat("p", 2*kib)}, nil },
	} {
		t.Run(name, func(t *testing.T) {
			kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) { return answer() }
			before := kf.runsOf("jobs.quick")
			key := testKey(strings.ReplaceAll(name, " ", "_"))
			first := kf.quickJob(key)
			again := kf.quickJob(key)
			if codeOf(t, first) != "outcome_unknown" || codeOf(t, again) != "outcome_unknown" || kf.runsOf("jobs.quick")-before != 1 {
				t.Errorf("answered %q, then %q after %d runs, want outcome_unknown twice after 1", codeOf(t, first), codeOf(t, again), kf.runsOf("jobs.quick")-before)
			}
		})
	}
}

func TestFingerprint(t *testing.T) {
	kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
	post := func(target, body, key string, header ...string) *httptest.ResponseRecorder {
		return kf.do(http.MethodPost, target, body, key, header...)
	}
	first := post("/api/jobs/quick", `{"kind":"a","size":1}`, testKey("f"))
	t.Run("another body", func(t *testing.T) {
		rec := post("/api/jobs/quick", `{"kind":"a","size":2}`, testKey("f"))
		if rec.Code != http.StatusUnprocessableEntity || codeOf(t, rec) != "idempotency_key_reused" || kf.runsOf("jobs.quick") != 1 {
			t.Errorf("answer %d %s after %d runs, want 422 idempotency_key_reused and one run", rec.Code, rec.Body, kf.runsOf("jobs.quick"))
		}
		if got := kf.outcomes(); len(got) != 1 || got[0] != (httpwire.IdempotencyEvent{Row: "jobs.quick", Outcome: httpwire.OutcomeReused}) {
			t.Errorf("observer saw %+v, want one reuse", got)
		}
	})
	t.Run("the same body spelled otherwise", func(t *testing.T) {
		rec := post("/api/jobs/quick", "{ \"size\" : 1,\n\"kind\":\"\\u0061\" }", testKey("f"))
		if rec.Code != http.StatusOK || rec.Body.String() != first.Body.String() || kf.runsOf("jobs.quick") != 1 {
			t.Errorf("answer %d %s after %d runs, want the replay", rec.Code, rec.Body, kf.runsOf("jobs.quick"))
		}
	})
	t.Run("an optional member sent as the value its absence decodes to", func(t *testing.T) {
		rec := post("/api/jobs/quick", `{"kind":"a","size":1,"note":""}`, testKey("f"))
		if codeOf(t, rec) != "idempotency_key_reused" || kf.runsOf("jobs.quick") != 1 {
			t.Errorf("answer %d %s after %d runs, want idempotency_key_reused and one run", rec.Code, rec.Body, kf.runsOf("jobs.quick"))
		}
	})
	t.Run("another Keyed row", func(t *testing.T) {
		rec := post("/api/jobs", `{"kind":"a","size":1}`, testKey("f"))
		if rec.Code != http.StatusAccepted || kf.runsOf("jobs.start") != 1 {
			t.Errorf("answer %d %s, want a run of its own", rec.Code, rec.Body)
		}
	})
	t.Run("another credential", func(t *testing.T) {
		rec := post("/api/jobs/quick", `{"kind":"a","size":2}`, testKey("f"), "Credential", "k:2")
		if rec.Code != http.StatusConflict || codeOf(t, rec) != "idempotency_credential_changed" || kf.runsOf("jobs.quick") != 1 {
			t.Errorf("answer %d %s after %d runs, want 409 idempotency_credential_changed and one run", rec.Code, rec.Body, kf.runsOf("jobs.quick"))
		}
	})
	t.Run("the request's path and query", func(t *testing.T) {
		retry := func(target string) *httptest.ResponseRecorder {
			return post(target, `{"kind":"a","size":1}`, testKey("r"))
		}
		ran := retry("/api/jobs/ab/retry?mode=fast")
		if ran.Code != http.StatusOK || kf.runsOf("jobs.retry") != 1 {
			t.Fatalf("first retry %d %s", ran.Code, ran.Body)
		}
		for _, target := range []string{"/api/jobs/cd/retry?mode=fast", "/api/jobs/ab/retry?mode=slow", "/api/jobs/ab/retry"} {
			if rec := retry(target); codeOf(t, rec) != "idempotency_key_reused" || kf.runsOf("jobs.retry") != 1 {
				t.Errorf("%s answered %d %s after %d runs, want idempotency_key_reused and one run", target, rec.Code, rec.Body, kf.runsOf("jobs.retry"))
			}
		}
		for _, target := range []string{"/api/jobs/%61b/retry?mode=%66ast", "/api/jobs/ab/retry?mode=fast&"} {
			if rec := retry(target); rec.Code != http.StatusOK || rec.Body.String() != ran.Body.String() || kf.runsOf("jobs.retry") != 1 {
				t.Errorf("%s answered %d %s after %d runs, want the replay", target, rec.Code, rec.Body, kf.runsOf("jobs.retry"))
			}
		}
	})
	t.Run("another If-Match tag", func(t *testing.T) {
		save := func(tag string) *httptest.ResponseRecorder {
			return kf.do(http.MethodPut, "/api/notes", `{"text":"x"}`, testKey("n"), "If-Match", tag)
		}
		tagA, tagB := `"00000000000000aa.1"`, `"00000000000000aa.2"`
		if rec := save(tagA); rec.Code != http.StatusNoContent {
			t.Fatalf("first save %d %s", rec.Code, rec.Body)
		}
		if rec := save(tagB); codeOf(t, rec) != "idempotency_key_reused" || kf.runsOf("notes.save") != 1 {
			t.Errorf("another tag answered %d %s after %d runs, want idempotency_key_reused and one run", rec.Code, rec.Body, kf.runsOf("notes.save"))
		}
		if rec := save(tagA); rec.Code != http.StatusNoContent || rec.Body.Len() != 0 || kf.runsOf("notes.save") != 1 {
			t.Errorf("the first tag again answered %d %q, want the replayed 204", rec.Code, rec.Body)
		}
	})
}

// retryWith serves keyedTable with jobs.retry taking Q.
func retryWith[Q any](t *testing.T) *keyedFixture {
	t.Helper()
	doc, err := os.ReadFile("testdata/openapi/keyed.json")
	if err != nil {
		t.Fatal(err)
	}
	tb := keyedTable(t)
	row(tb, "jobs.retry").Query = reflect.TypeFor[Q]()
	kf := &keyedFixture{catalog: tb.Catalog, log: &logSink{}, version: httpwire.WireVersion(doc), runs: map[string]int{}, users: map[string]bool{}}
	kf.store = newMemStore()
	kf.commit = kf.store
	retry := httpwire.Bind("jobs.retry", func(ctx context.Context, _ httpwire.Call[retryParams, Q, jobBody, noH]) (jobAnswer, error) {
		kf.ran("jobs.retry")
		return keepJSON(ctx, kf.commit, jobAnswer{ID: strconv.Itoa(kf.runsOf("jobs.retry"))}, nil)
	})
	kf.retry = &retry
	kf.api, err = httpwire.New(tb, kf.bindings(), httpwire.WithSchema(doc),
		httpwire.WithGuard(fixtureGuard{}), httpwire.WithCredential(func(*http.Request) string { return "s:a" }),
		httpwire.WithCursorOwner(func(*http.Request) string { return "u:a" }), httpwire.WithHold(kf.hold),
		httpwire.WithIdempotency(httpwire.IdempotencyOptions{Store: kf.store}))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return kf
}

// A Keyed row's fingerprint holds each query value as the request sent it,
// whatever the field's type, so a resend under another value is not the
// request that ran and one under the same value replays.
func TestFingerprintHoldsEachQueryValueAsSent(t *testing.T) {
	for name, build := range map[string]func(*testing.T) *keyedFixture{
		"a type whose marshaler needs its address": retryWith[struct {
			Mode heldKind `json:"mode,omitzero"`
		}],
		"a type that decodes itself with no marshaler": retryWith[struct {
			Mode oneWayKind `json:"mode,omitzero"`
		}],
	} {
		t.Run(name, func(t *testing.T) {
			kf := build(t)
			retry := func(mode string) *httptest.ResponseRecorder {
				return kf.do(http.MethodPost, "/api/jobs/ab/retry?mode="+mode, `{"kind":"a","size":1}`, testKey("r"))
			}
			first := retry("a")
			if first.Code != http.StatusOK || kf.runsOf("jobs.retry") != 1 {
				t.Fatalf("first retry %d %s", first.Code, first.Body)
			}
			if rec := retry("a"); rec.Code != http.StatusOK || rec.Body.String() != first.Body.String() || kf.runsOf("jobs.retry") != 1 {
				t.Errorf("the same value answered %d %s after %d runs, want the replay", rec.Code, rec.Body, kf.runsOf("jobs.retry"))
			}
			if rec := retry("b"); codeOf(t, rec) != "idempotency_key_reused" || kf.runsOf("jobs.retry") != 1 {
				t.Errorf("another value answered %d %s after %d runs, want idempotency_key_reused and one run", rec.Code, rec.Body, kf.runsOf("jobs.retry"))
			}
		})
	}
}

func TestOversizeAnswerIsACompletion(t *testing.T) {
	kf := newKeyed(t, httpwire.IdempotencyOptions{MaxAnswer: 1024}, nil)
	kf.noCommit = true
	kf.quick = func(ctx context.Context, c httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
		call, _ := httpwire.Idempotency(ctx)
		ans, _ := httpwire.KeepAnswer(ctx, jobAnswer{ID: c.Body.Kind}, nil)
		ans.Oversize, ans.Body = true, nil
		kf.store.commit(call, ans)
		return jobAnswer{ID: c.Body.Kind}, nil
	}
	for _, tc := range []struct{ target, row, remediation string }{
		{"/api/jobs", "jobs.start", "The request completed; read its result with jobs.read."},
		{"/api/jobs/quick", "jobs.quick", "The request completed; its result is no longer replayable."},
	} {
		t.Run(tc.row, func(t *testing.T) {
			kf.do(http.MethodPost, tc.target, `{"kind":"a","size":1}`, testKey("big"))
			rec := kf.do(http.MethodPost, tc.target, `{"kind":"a","size":1}`, testKey("big"))
			if rec.Code != http.StatusConflict || codeOf(t, rec) != "idempotency_answer_too_large" || kf.runsOf(tc.row) != 1 {
				t.Fatalf("resend %d %s after %d runs, want 409 idempotency_answer_too_large and no second run", rec.Code, rec.Body, kf.runsOf(tc.row))
			}
			if got := envelopeOf(t, rec).Remediation; got != tc.remediation {
				t.Errorf("remediation %q, want %q", got, tc.remediation)
			}
		})
	}
	kf.do(http.MethodPost, "/api/jobs/quick", `{"kind":"b","size":1}`, testKey("big2"))
	lines := 0
	for _, l := range kf.log.all() {
		if strings.HasPrefix(l, "ERROR ") && strings.Contains(l, "row=jobs.quick") {
			lines++
		}
	}
	if lines != 1 || kf.log.has("ERROR", "row=jobs.start") {
		t.Errorf("log %q, want one ERROR line for the row with no Result and none for the other", kf.log.all())
	}
	want := httpwire.IdempotencyEvent{Row: "jobs.start", Outcome: httpwire.OutcomeOversize}
	if got := kf.outcomes(); len(got) != 2 || got[0] != want {
		t.Errorf("observer saw %+v, want an oversize outcome per resend", got)
	}
}

// MaxAnswer is the largest JSON answer kept, so an answer of exactly that
// size replays and one a byte longer fails the capture.
func TestMaxAnswerIsTheLargestBodyKept(t *testing.T) {
	kf := newKeyed(t, httpwire.IdempotencyOptions{MaxAnswer: kib}, nil)
	padded(kf, 0)
	frame := kf.quickJob(testKey("frame")).Body.Len()
	send := func(t *testing.T, key string, size int) (first, again *httptest.ResponseRecorder, runs int) {
		t.Helper()
		padded(kf, size-frame)
		first = kf.quickJob(key)
		if first.Code != http.StatusOK || first.Body.Len() != size {
			t.Fatalf("first answer %d of %d bytes, want 200 of %d", first.Code, first.Body.Len(), size)
		}
		before := kf.runsOf("jobs.quick")
		again = kf.quickJob(key)
		return first, again, kf.runsOf("jobs.quick") - before
	}
	t.Run("exactly MaxAnswer bytes", func(t *testing.T) {
		first, again, runs := send(t, testKey("at"), kib)
		if again.Code != http.StatusOK || again.Body.String() != first.Body.String() || runs != 0 {
			t.Errorf("resend answered %d with %d bytes after %d runs, want the kept answer whole and no run", again.Code, again.Body.Len(), runs)
		}
	})
	t.Run("a byte over MaxAnswer", func(t *testing.T) {
		padded(kf, kib+1-frame)
		first := kf.quickJob(testKey("over"))
		before := kf.runsOf("jobs.quick")
		again := kf.quickJob(testKey("over"))
		if codeOf(t, first) != "outcome_unknown" || codeOf(t, again) != "outcome_unknown" || kf.runsOf("jobs.quick") != before {
			t.Errorf("answered %q, then %q after %d more runs, want outcome_unknown twice and no second run", codeOf(t, first), codeOf(t, again), kf.runsOf("jobs.quick")-before)
		}
	})
}

// TestIdempotencyKeyBounds holds the exported key bounds to the 22 to 255
// base64url characters draft-ietf-httpapi-idempotency-key-header-09 section 5
// asks of a key, and to what the binder takes.
func TestIdempotencyKeyBounds(t *testing.T) {
	if httpwire.IdempotencyKeyMin != 22 || httpwire.IdempotencyKeyMax != 255 {
		t.Fatalf("key bounds = %d to %d, want 22 to 255", httpwire.IdempotencyKeyMin, httpwire.IdempotencyKeyMax)
	}
	kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
	for _, c := range []struct{ n, want int }{
		{0, http.StatusBadRequest},
		{21, http.StatusBadRequest},
		{22, http.StatusOK},
		{255, http.StatusOK},
		{256, http.StatusBadRequest},
	} {
		rec := kf.quickJob(`"` + strings.Repeat("k", c.n) + `"`)
		if rec.Code != c.want {
			t.Errorf("a %d-character key answered %d, want %d", c.n, rec.Code, c.want)
		}
	}
	for _, c := range "+/=.~ !*" {
		key := strings.Repeat("k", httpwire.IdempotencyKeyMin) + string(c)
		if rec := kf.quickJob(`"` + key + `"`); codeOf(t, rec) != "idempotency_key_invalid" {
			t.Errorf("key %q answered %d %s, want idempotency_key_invalid", key, rec.Code, rec.Body)
		}
	}
}
