package httpwire_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/httpwire"
)

// apiDoc is the fixture table's document, as wiregen would write it.
func apiDoc(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/openapi/fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// editDoc answers the fixture document after f edits its decoded form.
func editDoc(t *testing.T, f func(paths map[string]any)) []byte {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(apiDoc(t), &doc); err != nil {
		t.Fatal(err)
	}
	f(doc["paths"].(map[string]any))
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// editSchemes answers doc after f edits its components.securitySchemes,
// dropping the member when f leaves it empty.
func editSchemes(t *testing.T, doc []byte, f func(schemes map[string]any)) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(doc, &m); err != nil {
		t.Fatal(err)
	}
	components := m["components"].(map[string]any)
	schemes := components["securitySchemes"].(map[string]any)
	f(schemes)
	if len(schemes) == 0 {
		delete(components, "securitySchemes")
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// publicDoc is the fixture document of auth.sso alone, a Public row,
// declaring no scheme.
func publicDoc(t *testing.T) []byte {
	t.Helper()
	doc := editDoc(t, func(paths map[string]any) {
		for p := range paths {
			if p != "/api/sso" {
				delete(paths, p)
			}
		}
	})
	return editSchemes(t, doc, func(s map[string]any) { clear(s) })
}

// acceptKey makes job.get admit keyScheme beside a session, in the table
// and in its document.
func acceptKey(t *testing.T, c *apiCase) {
	t.Helper()
	c.tb.Schemes = append(c.tb.Schemes, keyScheme)
	row(c.tb, "job.get").Access = httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "read"}
	doc := editDoc(t, func(paths map[string]any) {
		get := paths["/api/jobs/{id}"].(map[string]any)["get"].(map[string]any)
		get["security"] = []any{map[string]any{"session": []any{"read"}}, map[string]any{"key": []any{"read"}}}
	})
	c.opts["schema"] = httpwire.WithSchema(editSchemes(t, doc, func(s map[string]any) {
		s["key"] = map[string]any{"type": "http", "scheme": "bearer"}
	}))
}

// fixtureIfMatch is an If-Match the fixture's IfMatch row takes; its
// handler compares no tag.
const fixtureIfMatch = `"0000000000000000.0"`

// fixtureGuard admits by the request's Scheme header ("session" when
// absent) a principal of the kind its Kind header names, else the scheme's
// ("key" a key, any other a session), and Anonymous on a Public row; the
// credential is the Credential header, else credential, else "s:fixture".
// A Without-Scope header refuses a row's Scope with auth_forbidden. It
// carries the fixture guard's codes and passes every person action.
type fixtureGuard struct{ credential string }

func (g fixtureGuard) Admit(r *http.Request, _ string, a httpwire.Access, _ bool) httpwire.Admission {
	scheme := cmp.Or(r.Header.Get("Scheme"), "session")
	cred := cmp.Or(r.Header.Get("Credential"), g.credential, "s:fixture")
	switch {
	case a.Class == httpwire.Public:
		return httpwire.Admitted(r.Context(), httpwire.Anonymous(), "")
	case r.Header.Get("Refuse") != "":
		return httpwire.Refuse(httpwire.Anonymous(), &httpwire.Error{Code: "auth_required", Message: "sign in"}, `Cookie realm="fixture"`)
	case a.Scope != "" && r.Header.Get("Without-Scope") != "":
		return httpwire.Refuse(httpwire.KeyPrincipal(cred, nil), &httpwire.Error{Code: "auth_forbidden", Message: "the key lacks the scope"}, "")
	case cmp.Or(r.Header.Get("Kind"), scheme) == "key":
		return httpwire.Admitted(r.Context(), httpwire.KeyPrincipal(cred, nil), scheme)
	}
	return httpwire.Admitted(r.Context(), httpwire.SessionPrincipal(cred, hintA, nil), scheme)
}

func (fixtureGuard) Codes(a httpwire.Access) []errcode.Code { return guardCodes(a) }
func (fixtureGuard) Person(context.Context, string) error   { return nil }

func (fixtureGuard) Shape(p httpwire.Principal) httpwire.Shape {
	return httpwire.Shape{Principal: p.Kind()}
}

// MayRead lets a caller hear of every read but one whose scope is its Ext.
func (fixtureGuard) MayRead(_ context.Context, p httpwire.Principal, reads []httpwire.Access) ([]bool, error) {
	yes := make([]bool, len(reads))
	for i, r := range reads {
		yes[i] = r.Scope == "" || r.Scope != p.Ext()
	}
	return yes, nil
}

func (fixtureGuard) PersonOf(p httpwire.Principal) string { return p.Credential() }

type (
	noP = httpwire.None
	noQ = httpwire.None
	noB = httpwire.None
	noH = httpwire.None
)

// fixtureBindings binds fixtureTable; jobs.start commits its success to
// the store store answers when it runs.
func fixtureBindings(store func() committer) map[string]httpwire.Binding {
	return map[string]httpwire.Binding{
		"jobs.list": httpwire.Bind("jobs.list", func(context.Context, httpwire.Call[noP, jobsQuery, noB, noH]) (httpwire.List[job], error) {
			return httpwire.List[job]{Items: []job{{ID: "a"}}, Total: 1}, nil
		}),
		"job.get": httpwire.Bind("job.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
			return job{ID: "one"}, nil
		}),
		"jobs.start": httpwire.Bind("jobs.start", func(ctx context.Context, _ httpwire.Call[noP, noQ, startRequest, noH]) (job, error) {
			return keepJSON(ctx, store(), job{ID: "new"}, nil)
		}),
		"settings.save": httpwire.Bind("settings.save", func(context.Context, httpwire.Call[noP, noQ, otherBody, noH]) (httpwire.None, error) {
			return httpwire.None{}, nil
		}),
		"archive.export": bindHandler("archive.export", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/zip")
			_, _ = w.Write([]byte("PK"))
		})),
		"events.wait": httpwire.Bind("events.wait", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (httpwire.Status[nudge], error) {
			return httpwire.Answer(http.StatusOK, nudge{At: 7}), nil
		}),
		"live.stream": httpwire.BindStream("live.stream", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: changed\ndata: {}\n\n")
		})),
		"auth.sso": bindHandler("auth.sso", http.RedirectHandler("/signed-in", http.StatusFound)),
	}
}

// fixtureOptions are the options fixtureTable needs, by name.
func fixtureOptions(t *testing.T) map[string]httpwire.Option {
	t.Helper()
	limiter := fixtureLimiter(t)
	return map[string]httpwire.Option{
		"schema":      httpwire.WithSchema(apiDoc(t)),
		"guard":       httpwire.WithGuard(fixtureGuard{}),
		"cursorOwner": httpwire.WithCursorOwner(func(httpwire.Principal) string { return "u:fixture" }),
		"keyRate":     httpwire.WithKeyRate(limiter),
		"hold":        httpwire.WithHold(func(*http.Request) (func(), *httpwire.Error) { return nil, nil }),
		"floor": httpwire.WithClientFloor(httpwire.ClientFloor{
			Below:   func(string) bool { return false },
			Message: "install a newer client",
		}),
		"sealer": httpwire.WithSealer(sealed.New([32]byte{1})),
	}
}

// apiCase is one New call over the fixture, which a test edits first. Each
// build has a fresh store unless opts names "idempotency".
type apiCase struct {
	tb    *httpwire.Table
	binds map[string]httpwire.Binding
	opts  map[string]httpwire.Option
	extra []httpwire.Binding
	store *memStore // the last build's store
}

func newCase(t *testing.T) *apiCase {
	t.Helper()
	c := &apiCase{tb: fixtureTable(t), opts: fixtureOptions(t)}
	c.binds = fixtureBindings(func() committer { return c.store })
	return c
}

func (c *apiCase) build() (*httpwire.API, error) {
	var bs []httpwire.Binding
	for _, name := range slices.Sorted(maps.Keys(c.binds)) {
		bs = append(bs, c.binds[name])
	}
	c.store = newMemStore()
	opts := []httpwire.Option{httpwire.WithIdempotency(httpwire.IdempotencyOptions{Store: c.store})}
	for _, name := range slices.Sorted(maps.Keys(c.opts)) {
		opts = append(opts, c.opts[name])
	}
	return httpwire.New(described(c.tb), append(bs, c.extra...), opts...)
}

func (c *apiCase) mustBuild(t *testing.T) *httpwire.API {
	t.Helper()
	api, err := c.build()
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return api
}

// serve answers one request through api.
func serve(api http.Handler, method, target, body string) *httptest.ResponseRecorder {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r := gatedRequest(method, target, rd)
	if method != http.MethodGet && method != http.MethodHead {
		r.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, gated(r))
	return rec
}

// serveSession is serve for a write by the fixture session, which names
// its account in Account-Expect.
func serveSession(api http.Handler, method, target, body string) *httptest.ResponseRecorder {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r := gatedRequest(method, target, rd)
	if method != http.MethodGet && method != http.MethodHead {
		r.Header.Set("Content-Type", "application/json")
	}
	expectSession(r)
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, gated(r))
	return rec
}

// outerHeaders is the app's middleware before the API, setting headers
// every answer must carry, a refusal that replaces a handler's included.
func outerHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'")
		h.ServeHTTP(w, r)
	})
}

func checkOuterHeaders(t *testing.T, h http.Header) {
	t.Helper()
	if h.Get("Cache-Control") != "no-store" || h.Get("Content-Security-Policy") != "default-src 'none'" {
		t.Errorf("headers %v, want the outer Cache-Control and Content-Security-Policy", h)
	}
}

// envelopeOf decodes an error answer, failing when it is not the envelope.
func envelopeOf(t *testing.T, rec *httptest.ResponseRecorder) httpwire.Envelope {
	t.Helper()
	env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
	if err != nil {
		t.Fatalf("answer %d is not the envelope (%v): %q", rec.Code, err, rec.Body.String())
	}
	return env
}

// logSink keeps every record a logger writes, as one line and as its fields.
type logSink struct {
	lines   []string
	records []logRecord
	mu      sync.Mutex
}

type logRecord struct {
	level  slog.Level
	name   string
	fields map[string]any
}

func (*logSink) Enabled(context.Context, slog.Level) bool { return true }

func (s *logSink) Handle(_ context.Context, r slog.Record) error {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s %s", r.Level, r.Message)
	kept := logRecord{r.Level, r.Message, map[string]any{}}
	r.Attrs(func(a slog.Attr) bool {
		fmt.Fprintf(&b, " %s=%v", a.Key, a.Value)
		kept.fields[a.Key] = a.Value.Any()
		return true
	})
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lines, s.records = append(s.lines, b.String()), append(s.records, kept)
	return nil
}

func (s *logSink) WithAttrs([]slog.Attr) slog.Handler { return s }
func (s *logSink) WithGroup(string) slog.Handler      { return s }

func (s *logSink) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.lines)
}

// named is the records whose message is exactly name, of any level.
func (s *logSink) named(name string) []logRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(s.records), func(r logRecord) bool { return r.name != name })
}

// has reports whether a line starts with level and holds every part.
func (s *logSink) has(level string, parts ...string) bool {
	return slices.ContainsFunc(s.all(), func(l string) bool {
		if !strings.HasPrefix(l, level+" ") {
			return false
		}
		for _, p := range parts {
			if !strings.Contains(l, p) {
				return false
			}
		}
		return true
	})
}

// bindHandler binds a Raw or Redirect row that declares no parts to h, a
// producer that never reports a failure.
func bindHandler(name string, h http.Handler) httpwire.Binding {
	return bindPartsHandler[noP, noQ, noB, noH](name, h)
}

// bindPartsHandler is bindHandler for a row with these parts, which h does
// not read.
func bindPartsHandler[P, Q, B, H any](name string, h http.Handler) httpwire.Binding {
	if h == nil {
		return httpwire.BindProducer[P, Q, B, H](name, nil)
	}
	return httpwire.BindProducer(name, func(w http.ResponseWriter, r *http.Request, _ httpwire.Call[P, Q, B, H]) error {
		h.ServeHTTP(w, r)
		return nil
	})
}

// expectSession sets the Account-Expect a client sends with a write built
// for the fixture session, unless r names its own, asks for none
// (No-Expect) or runs as a key or anonymously; a test serving a session
// row's write calls it.
func expectSession(r *http.Request) {
	h := r.Header
	switch {
	case r.Method == http.MethodGet || r.Method == http.MethodHead,
		h.Values("Account-Expect") != nil, h.Get("No-Expect") != "",
		h.Get("Scheme") == "key", h.Get("Principal") == "key", h.Get("Key-Id") != "", h.Get("X-Key") != "",
		h.Get("Hint-Answer") == "anon":
		return
	}
	h.Set("Account-Expect", fixtureExpect)
}
