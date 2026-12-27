package httpwire_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
)

func (userName) Bytes() (lo, hi int) { return 0, 32 }

type (
	// userName is the register body's name, as keyed.json bounds it.
	userName string
	regBody  struct {
		Name userName `json:"name"`
	}
	account struct {
		Name    string `json:"name"`
		Created bool   `json:"created"`
	}
	jobBody struct {
		Tag  *string `json:"tag,omitempty"`
		Kind string  `json:"kind"`
		Note string  `json:"note,omitempty"`
		Size jobSize `json:"size"`
	}
	// jobSize's Range ends at jobSizeMax, which a test lowers to stand for a
	// later release tightening the type.
	jobSize   int64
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

// keyedSpecs is keyedTable's codes beside the fixture's.
var keyedSpecs = map[errcode.Code]httpwire.Spec{
	"queue_full":      {Status: http.StatusServiceUnavailable, Remediation: "Retry later.", NoEffect: true},
	"outcome_unknown": {Status: http.StatusBadGateway, Remediation: "Read the jobs first."},
}

// keyedTable holds Keyed rows of each shape: one with two success
// statuses, a 202 one, an IfMatch one, and rows that are not Keyed.

var jobSizeMax int64 = 1 << 53

func (jobSize) Range() (lo, hi int64) { return 0, jobSizeMax }

func keyedTable(t testing.TB) *httpwire.Table {
	t.Helper()
	c := fixtureCatalog(t, keyedSpecs)
	jobCodes := []errcode.Code{"queue_full", "outcome_unknown"}
	return &httpwire.Table{
		Schemes: fixtureSchemes(),
		Prefix:  "/api", Catalog: c,
		Endpoints: []httpwire.Endpoint{
			{
				Name: "users.all", Method: http.MethodGet, Path: "/users/all", Summary: "Read the users", Description: "Read the users.",
				Response: reflect.TypeFor[[]account](), Access: session,
			},
			{
				Name: "users.register", Method: http.MethodPost, Path: "/users/register", Summary: "Register a user", Description: "Register a user.",
				Request: reflect.TypeFor[regBody](), Response: reflect.TypeFor[account](), Status: http.StatusCreated,
				Successes: []httpwire.Success{{Status: http.StatusOK, Response: reflect.TypeFor[account]()}},
				Access:    session, Keyed: true,
			},
			{
				Name: "jobs.all", Method: http.MethodGet, Path: "/jobs/all", Summary: "Read the jobs", Description: "Read the jobs.",
				Response: reflect.TypeFor[[]jobAnswer](), Access: session,
			},
			{
				Name: "jobs.start", Method: http.MethodPost, Path: "/jobs", Summary: "Start a job", Description: "Start a job.",
				Request: reflect.TypeFor[jobBody](), Response: reflect.TypeFor[jobAnswer](), Status: http.StatusAccepted,
				Access: session, Keyed: true, Codes: append([]errcode.Code{"job_running"}, jobCodes...),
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

// keyedFixture serves keyedTable, counting each row's runs. quick answers
// jobs.quick and jobs.start.
type keyedFixture struct {
	api     *httpwire.API
	catalog *httpwire.Catalog
	log     *logSink
	store   *memStore // the store when the options named none
	commit  committer // the store a handler's transaction writes to
	version string    // the document's Wire-Version, which every keyed write names
	quick   func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error)
	retry   *httpwire.Binding // serves jobs.retry when set
	// hold is the app's hold, noHold unless a test sets it before a request.
	hold func(*http.Request) (func(), *httpwire.Error)
	// location and etag are users.register's Location and ETag on a 201.
	location, etag string
	saveErr        error // notes.save returns it in place of a save
	runs           map[string]int
	users          map[string]bool
	keys           []httpwire.IdempotencyKey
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

// noHold is the fixture's hold, which admits every request and releases
// nothing.
func noHold(*http.Request) (func(), *httpwire.Error) { return nil, nil }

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
		httpwire.Bind("users.all", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) ([]account, error) { return []account{}, nil }),
		httpwire.Bind("users.register", func(ctx context.Context, c httpwire.Call[noP, noQ, regBody, noH]) (httpwire.Status[account], error) {
			kf.ran("users.register")
			name := string(c.Body.Name)
			kf.mu.Lock()
			defer kf.mu.Unlock()
			if kf.users[name] {
				return keepJSON(ctx, kf.commit, httpwire.Answer(http.StatusOK, account{Name: name}), nil)
			}
			kf.users[name] = true
			created := httpwire.Status[account]{Code: http.StatusCreated, Body: account{Name: name, Created: true}, Location: kf.location, ETag: kf.etag}
			return keepJSON(ctx, kf.commit, created, nil)
		}),
		httpwire.Bind("jobs.all", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) ([]jobAnswer, error) {
			return []jobAnswer{}, nil
		}),
		kf.jobs("jobs.start"),
		kf.jobs("jobs.quick"),
		retry,
		httpwire.Bind("notes.save", func(ctx context.Context, _ httpwire.Call[noP, noQ, noteText, noH]) (httpwire.None, error) {
			kf.ran("notes.save")
			if kf.saveErr != nil {
				return httpwire.None{}, kf.saveErr
			}
			return keepJSON(ctx, kf.commit, httpwire.None{}, nil)
		}),
		httpwire.Bind("notes.touch", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (httpwire.None, error) {
			kf.ran("notes.touch")
			return httpwire.None{}, nil
		}),
		bindHandler("files.get", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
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

// withoutStore, as buildKeyed's Store, builds the fixture with none.
var withoutStore = &memStore{}

// buildKeyedDoc builds the fixture over doc in place of the committed
// document, binding extra beside the fixture's rows.
func buildKeyedDoc(t testing.TB, io httpwire.IdempotencyOptions, edit func(*httpwire.Table), doc []byte, extra ...httpwire.Binding) (*httpwire.API, *keyedFixture, error) {
	t.Helper()
	tb := keyedTable(t)
	if edit != nil {
		edit(tb)
		doc = publishPolicies(t, doc, tb)
	}
	var own *memStore
	switch io.Store {
	case withoutStore:
		io.Store = nil
	case nil:
		own = newMemStore()
		io.Store = own
	}
	kf := &keyedFixture{store: own, catalog: tb.Catalog, log: &logSink{}, version: "1.0", runs: map[string]int{}, users: map[string]bool{}, hold: noHold}
	kf.commit, _ = io.Store.(committer)
	limiter, err := httpserver.NewKeyedRateLimiter(httpserver.KeyedRate{})
	if err != nil {
		t.Fatal(err)
	}
	api, err := httpwire.New(described(tb), append(kf.bindings(), extra...),
		httpwire.WithSchema(doc),
		httpwire.WithGuard(fixtureGuard{credential: "s:a"}),
		httpwire.WithCursorOwner(func(httpwire.Principal) string { return "u:a" }),
		httpwire.WithHold(func(r *http.Request) (func(), *httpwire.Error) { return kf.hold(r) }),
		httpwire.WithIdempotency(io),
		httpwire.WithKeyRate(limiter),
		httpwire.WithLogger(slog.New(kf.log)),
	)
	return api, kf, err
}

// publishPolicies writes into doc each Keyed row's policy as the client
// generator publishes it: the row's window, else the table's, else 10
// minutes.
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
		op := d["paths"].(map[string]any)[tb.Path(&ep)].(map[string]any)[strings.ToLower(ep.Method)].(map[string]any)
		op["x-idempotency"] = map[string]any{"window_s": int(window / time.Second)}
	}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return b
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

func codeOf(t *testing.T, rec *httptest.ResponseRecorder) errcode.Code {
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
			if got != (httpwire.IdempotencyKey{Row: "jobs.quick", Key: tc.key}) {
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
		"a read":  {http.MethodGet, "/api/users/all", "users.all"},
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
		return kf.do(http.MethodPost, "/api/users/register", `{"name":"ada"}`, key)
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
}

// A Keyed row naming a SchemeAmbient scheme beside its cookie one runs a
// write the guard admits under the ambient scheme, where a row not naming
// it answers internal_not_run, and a resend under the key replays the run.
func TestAKeyedRowRunsUnderAnAmbientScheme(t *testing.T) {
	kf := newKeyed(t, httpwire.IdempotencyOptions{}, func(tb *httpwire.Table) {
		tb.Schemes = append(tb.Schemes, httpwire.Scheme{Name: "bypass", Kind: httpwire.SchemeAmbient})
		row(tb, "users.register").Access.Schemes = []string{"session", "bypass"}
	})
	register := func(key string) *httptest.ResponseRecorder {
		return kf.do(http.MethodPost, "/api/users/register", `{"name":"ada"}`, key, "Scheme", "bypass")
	}
	first := register(testKey("one"))
	if first.Code != http.StatusCreated {
		t.Fatalf("a write admitted under the ambient scheme answered %d %q, want 201", first.Code, first.Body)
	}
	if replay := register(testKey("one")); replay.Code != http.StatusCreated || replay.Body.String() != first.Body.String() || kf.runsOf("users.register") != 1 {
		t.Errorf("its replay %d %q after %d runs, want the first run's 201 and body, one run", replay.Code, replay.Body, kf.runsOf("users.register"))
	}
	if quick := kf.quickJob(testKey("q"), "Scheme", "bypass"); codeOf(t, quick) != "internal_not_run" {
		t.Errorf("a write admitted under the ambient scheme on a row not naming it answered %d %q, want internal_not_run", quick.Code, quick.Body)
	}
}

// A page with a session and a program with an API key start the same Keyed
// row. Each has its own runs, and neither gets the other's answer under a key
// both sent.
func TestAKeyedRowTakesASessionAndAnAPIKey(t *testing.T) {
	doc, err := os.ReadFile("testdata/openapi/keyed.json")
	if err != nil {
		t.Fatal(err)
	}
	doc = editSchemes(t, doc, func(s map[string]any) {
		s["key"] = map[string]any{"type": "http", "scheme": "bearer"}
		s["partner"] = map[string]any{"type": "apiKey", "in": "header", "name": "X-Partner-Key"}
	})
	var d map[string]any
	if err := json.Unmarshal(doc, &d); err != nil {
		t.Fatal(err)
	}
	d["paths"].(map[string]any)["/api/users/register"].(map[string]any)["post"].(map[string]any)["security"] = []any{map[string]any{"session": []any{"write"}}, map[string]any{"key": []any{"write"}}, map[string]any{"partner": []any{"write"}}}
	if doc, err = json.Marshal(d); err != nil {
		t.Fatal(err)
	}
	api, kf, err := buildKeyedDoc(t, httpwire.IdempotencyOptions{}, func(tb *httpwire.Table) {
		tb.Schemes = append(tb.Schemes, keyScheme, httpwire.Scheme{Name: "partner", Kind: httpwire.SchemeAPIKeyHeader, Param: "X-Partner-Key"})
		row(tb, "users.register").Access = httpwire.Access{Class: httpwire.Scoped, Scope: "write", Schemes: []string{"session", "key", "partner"}}
	}, doc)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	kf.api = api
	register := func(name, key string, header ...string) *httptest.ResponseRecorder {
		return kf.do(http.MethodPost, "/api/users/register", `{"name":"`+name+`"}`, key, header...)
	}
	program := []string{"Scheme", "key", "Credential", "k:1"}
	page := register("ada", testKey("one"))
	if page.Code != http.StatusCreated {
		t.Fatalf("a session's write answered %d %q, want 201", page.Code, page.Body)
	}
	if other := register("ada", testKey("one"), program...); codeOf(t, other) != "idempotency_credential_changed" || strings.Contains(other.Body.String(), "ada") {
		t.Errorf("an API key's write under the session's key answered %d %q, want idempotency_credential_changed and nothing of the answer", other.Code, other.Body)
	}
	first := register("bob", testKey("two"), program...)
	again := register("bob", testKey("two"), program...)
	if first.Code != http.StatusCreated || again.Body.String() != first.Body.String() {
		t.Errorf("an API key's write answered %d %q and its replay %q", first.Code, first.Body, again.Body)
	}
	// A partner's keys are numbered by themselves, so one has the same id.
	if partner := register("bob", testKey("two"), "Scheme", "partner", "Kind", "key", "Credential", "k:1", "No-Expect", "1"); codeOf(t, partner) != "idempotency_credential_changed" || strings.Contains(partner.Body.String(), "bob") {
		t.Errorf("another issuer's key of the same id answered %d %q, want idempotency_credential_changed and nothing of the answer", partner.Code, partner.Body)
	}
	if lost := register("bob", testKey("two"), append(program, "Without-Scope", "write")...); codeOf(t, lost) != "auth_forbidden" || strings.Contains(lost.Body.String(), "bob") {
		t.Errorf("a key that lost the right since answered %d %q, want auth_forbidden and nothing of the kept answer", lost.Code, lost.Body)
	}
	if back := register("ada", testKey("one")); back.Body.String() != page.Body.String() || kf.runsOf("users.register") != 2 {
		t.Errorf("the session's replay %q after %d runs, want its own answer and two runs", back.Body, kf.runsOf("users.register"))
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
		"status":       {strconv.Itoa(replay.Code), strconv.Itoa(http.StatusServiceUnavailable)},
		"body":         {replay.Body.String(), first.Body.String()},
		"Content-Type": {replay.Header().Get("Content-Type"), "application/json"},
		"nosniff":      {replay.Header().Get("X-Content-Type-Options"), "nosniff"},
		"Retry-After":  {replay.Header().Get("Retry-After"), "7"},
		"Wire-Version": {replay.Header().Get("Wire-Version"), first.Header().Get("Wire-Version")},
	} {
		if got[0] != got[1] {
			t.Errorf("%s = %q, want %q", name, got[0], got[1])
		}
	}
	freshRunID(t, first.Header().Get(httpserver.HeaderRequestID), id1, id2)
	freshRunID(t, replay.Header().Get(httpserver.HeaderRequestID), id1, id2, first.Header().Get(httpserver.HeaderRequestID))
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
// this run's X-Request-Id, and only for the credential, row and parsed key
// it was kept under.
func TestReplayedRefusalKeepsTheFirstRequestID(t *testing.T) {
	kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
	kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
		return jobAnswer{}, &httpwire.Error{Code: "queue_full", Message: "the queue is full"}
	}
	firstRec := kf.quickJob(testKey("r"))
	first := firstRec.Header().Get(httpserver.HeaderRequestID)
	if got := envelopeOf(t, firstRec).RequestID; got != first {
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
			rec := kf.do(http.MethodPost, tc.target, `{"kind":"a","size":1}`, tc.key, tc.header...)
			id := rec.Header().Get(httpserver.HeaderRequestID)
			freshRunID(t, id, first)
			want := id
			if tc.replayed {
				want = first
			}
			if got := envelopeOf(t, rec).RequestID; got != want {
				t.Errorf("request_id %q, want %q", got, want)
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
		code errcode.Code
		runs int
	}{
		{"full", "queue_full", 1},
		{"lost", "outcome_unknown", 2},
		{"broken", "outcome_unknown", 2},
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

// A refusal past MaxAnswer fails the binder's capture, an unknown outcome;
// a success past it is refused by KeepAnswer, so its run commits nothing
// and a resend runs once more.
func TestAnAnswerPastMaxAnswerIsNeverKept(t *testing.T) {
	kf := newKeyed(t, httpwire.IdempotencyOptions{MaxAnswer: kib}, nil)
	fields := make([]errcode.Field, 10)
	for i := range fields {
		fields[i] = errcode.Field{Path: "items[" + strconv.Itoa(i) + "]." + strings.Repeat("m", 200), Code: errcode.FieldRequired}
	}
	for name, tc := range map[string]struct {
		answer func() (jobAnswer, error)
		first  errcode.Code
	}{
		"a refusal": {func() (jobAnswer, error) {
			return jobAnswer{}, &httpwire.Error{Code: "queue_full", Message: "the queue refused the items", Fields: fields}
		}, "outcome_unknown"},
		"a success": {func() (jobAnswer, error) { return jobAnswer{Pad: strings.Repeat("p", 2*kib)}, nil }, "internal_not_run"},
	} {
		t.Run(name, func(t *testing.T) {
			kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) { return tc.answer() }
			before := kf.runsOf("jobs.quick")
			key := testKey(strings.ReplaceAll(name, " ", "_"))
			first := kf.quickJob(key)
			again := kf.quickJob(key)
			if codeOf(t, first) != tc.first || codeOf(t, again) != tc.first || kf.runsOf("jobs.quick")-before != 2 {
				t.Errorf("answered %q, then %q after %d runs, want %q twice after 2", codeOf(t, first), codeOf(t, again), kf.runsOf("jobs.quick")-before, tc.first)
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
	})
	t.Run("the same body", func(t *testing.T) {
		rec := post("/api/jobs/quick", `{"kind":"a","size":1}`, testKey("f"))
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

// A Keyed row's fingerprint hashes the body bytes the strict reader
// passed (replay-record "The fingerprint", SIMP-44), so a resend that
// spells the same value otherwise is another request.
func TestFingerprintHashesTheBodyBytes(t *testing.T) {
	for name, body := range map[string]string{
		"another member order":    `{"size":1,"kind":"a"}`,
		"another number spelling": `{"kind":"a","size":1.0e0}`,
	} {
		t.Run(name, func(t *testing.T) {
			kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
			if rec := kf.do(http.MethodPost, "/api/jobs/quick", `{"kind":"a","size":1}`, testKey("b")); rec.Code != http.StatusOK {
				t.Fatalf("first answer %d %s", rec.Code, rec.Body)
			}
			if rec := kf.do(http.MethodPost, "/api/jobs/quick", body, testKey("b")); codeOf(t, rec) != "idempotency_key_reused" || kf.runsOf("jobs.quick") != 1 {
				t.Errorf("answer %d %s after %d runs, want idempotency_key_reused and one run", rec.Code, rec.Body, kf.runsOf("jobs.quick"))
			}
		})
	}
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
	kf := &keyedFixture{catalog: tb.Catalog, log: &logSink{}, version: "1.0", runs: map[string]int{}, users: map[string]bool{}}
	kf.store = newMemStore()
	kf.commit = kf.store
	retry := httpwire.Bind("jobs.retry", func(ctx context.Context, _ httpwire.Call[retryParams, Q, jobBody, noH]) (jobAnswer, error) {
		kf.ran("jobs.retry")
		return keepJSON(ctx, kf.commit, jobAnswer{ID: strconv.Itoa(kf.runsOf("jobs.retry"))}, nil)
	})
	kf.retry = &retry
	kf.api, err = httpwire.New(described(tb), kf.bindings(), httpwire.WithSchema(doc),
		httpwire.WithGuard(fixtureGuard{credential: "s:a"}),
		httpwire.WithCursorOwner(func(httpwire.Principal) string { return "u:a" }), httpwire.WithHold(noHold),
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

// MaxAnswer is the largest JSON answer kept, so an answer of exactly that
// size replays and one a byte longer commits nothing.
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
		if codeOf(t, first) != "internal_not_run" || codeOf(t, again) != "internal_not_run" || kf.runsOf("jobs.quick") != before+1 {
			t.Errorf("answered %q, then %q after %d more runs, want internal_not_run twice, the resend run once more", codeOf(t, first), codeOf(t, again), kf.runsOf("jobs.quick")-before)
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

// A query url.ParseQuery refuses is fingerprinted by its raw bytes, so a
// resend that corrects it under the same key, or a malformed resend of a
// query that ran, is another request in either order.
func TestAMalformedQueryHasItsOwnFingerprint(t *testing.T) {
	for name, tc := range map[string]struct {
		sends [2]string
		first int
	}{
		"the malformed query first": {[2]string{"mode=a&%zz", "mode=a"}, http.StatusBadRequest},
		"the valid query first":     {[2]string{"mode=a", "mode=a&%zz"}, http.StatusOK},
		"two malformed queries":     {[2]string{"mode=a&%zz", "mode=a&%zy"}, http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			kf := retryWith[struct {
				Mode heldKind `json:"mode,omitzero"`
			}](t)
			send := func(query string) *httptest.ResponseRecorder {
				return kf.do(http.MethodPost, "/api/jobs/ab/retry?"+query, `{"kind":"a","size":1}`, testKey("q"))
			}
			first := send(tc.sends[0])
			if first.Code != tc.first {
				t.Fatalf("?%s answered %d %s, want %d", tc.sends[0], first.Code, first.Body, tc.first)
			}
			if again := send(tc.sends[1]); codeOf(t, again) != "idempotency_key_reused" {
				t.Errorf("after ?%s answered %d, ?%s answered %d %s, want idempotency_key_reused", tc.sends[0], first.Code, tc.sends[1], again.Code, again.Body)
			}
		})
	}
}
