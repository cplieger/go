package httpwiretest_test

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/internal/wirelink"
)

// recorder is a testing.TB whose failures are kept, not reported.
type recorder struct {
	testing.TB
	failures []string
	fatal    bool
	mu       sync.Mutex
}

func (*recorder) Helper() {}

func (r *recorder) add(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failures = append(r.failures, s)
}

func (r *recorder) Errorf(format string, args ...any) { r.add(fmt.Sprintf(format, args...)) }
func (r *recorder) Error(args ...any)                 { r.add(fmt.Sprint(args...)) }

func (r *recorder) Fatalf(format string, args ...any) {
	r.add(fmt.Sprintf(format, args...))
	r.fatal = true
	runtime.Goexit()
}

func (r *recorder) Fatal(args ...any) {
	r.add(fmt.Sprint(args...))
	r.fatal = true
	runtime.Goexit()
}

// record runs f against a recorder on its own goroutine, so a Fatal ends
// only f.
func record(t *testing.T, f func(testing.TB)) *recorder {
	t.Helper()
	r := &recorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		f(r)
	}()
	<-done
	return r
}

// failed reports whether one failure holds every fragment.
func (r *recorder) failed(fragments ...string) bool {
	return slices.ContainsFunc(r.failures, func(s string) bool {
		for _, f := range fragments {
			if !strings.Contains(s, f) {
				return false
			}
		}
		return true
	})
}

type job struct {
	ID    string `json:"id"`
	Owner string `json:"owner"`
}

type jobsAnswer struct {
	Jobs []job `json:"jobs"`
}

type jobID string

func (jobID) Bytes() (lo, hi int) { return 0, 16 }

type jobParams struct {
	ID jobID `json:"id"`
}

type jobQuery struct {
	httpwire.Page
}

type shape struct {
	Radius *int   `json:"radius,omitempty"`
	Side   *int   `json:"side,omitempty"`
	Kind   string `json:"kind"`
}

func (shape) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{
		"circle": reflect.TypeFor[struct {
			Radius int `json:"radius"`
		}](),
		"square": reflect.TypeFor[struct {
			Side int `json:"side"`
		}](),
	}
}

type (
	probeLabel string
	probeState string
	probeTags  []string
)

func (probeLabel) Bytes() (lo, hi int) { return 0, 8 }
func (probeState) Values() []string    { return []string{"on", "off"} }
func (probeTags) Count() (lo, hi int)  { return 1, 8 }

type probe struct {
	At    *time.Time `json:"at,omitempty"`
	Name  probeLabel `json:"name"`
	State probeState `json:"state"`
	Tags  probeTags  `json:"tags"`
	Shape shape      `json:"shape"`
}

type probeName string

func (probeName) Bytes() (lo, hi int) { return 0, 32 }

type probeParams struct {
	Name probeName `json:"name"`
}

type runBody struct {
	Kind string `json:"kind"`
}

type (
	none      = httpwire.None
	jobsCall  = httpwire.Call[none, none, none, none]
	pageCall  = httpwire.Call[none, jobQuery, none, none]
	jobCall   = httpwire.Call[jobParams, none, none, none]
	principal = string
)

// script is the answer a probe row gives one request URI.
type script struct {
	header  map[string]string // set last, over the binder's headers
	add     map[string]string // added after header, a second value
	body    string
	drop    []string     // headers removed
	refuse  errcode.Code // a code the catalog writes as the answer
	want    string       // the request body the script answers; another is a 418
	status  int          // the status written; zero keeps the refusal's
	noJSONC bool         // write no application/json Content-Type
}

// fixture is an API over a store of jobs owned by four accounts, and probe
// rows whose answers each test scripts.
type fixture struct {
	api     *httpwire.API
	catalog *httpwire.Catalog
	scripts map[string]script
	seen    map[principal]int // jobs.list calls by credential
	jobs    []job
	store   *memStore
	mu      sync.Mutex
}

const goodProbe = `{"name":"p","state":"on","tags":["x"],"shape":{"kind":"circle","radius":1}}`

func fixtureScripts() map[string]script {
	return map[string]script{
		"GET /api/probe":              {body: goodProbe},
		"GET /api/probe?escaped":      {body: `{"name":"<b>&</b>","state":"off","tags":["<",">"],"shape":{"kind":"square","side":2}}`},
		"GET /api/probe?dated":        {body: strings.Replace(goodProbe, `"name"`, `"at":"2026-11-15T10:00:00.5+01:00","name"`, 1)},
		"GET /api/probes/thing/item":  {body: goodProbe},
		"GET /api/probes/a%2Fb/item":  {body: goodProbe},
		"GET /api/probe?missing":      {refuse: "probe_missing"},
		"POST /api/probe/make":        {status: http.StatusCreated, body: goodProbe, want: `{"any":"body"}`},
		"POST /api/probe/make?again":  {status: http.StatusOK, body: goodProbe},
		"DELETE /api/probe":           {status: http.StatusNoContent, noJSONC: true},
		"POST /api/probe/queue":       {status: http.StatusAccepted, noJSONC: true},
		"GET /api/probe/file":         {header: map[string]string{"Content-Type": "text/csv"}, body: "a,b\n", noJSONC: true},
		"GET /api/probe/away":         {status: http.StatusFound, header: map[string]string{"Location": "/elsewhere"}, noJSONC: true},
		"HEAD /api/probe":             {},
		"HEAD /api/probe?missing":     {status: http.StatusNotFound},
		"GET /api/probe?forbidden":    {refuse: "auth_required"},
		"GET /api/probe/list?limit=2": {body: `{"items":[{"id":"a1","owner":"alice"},{"id":"a2","owner":"alice"}],"next_cursor":"n","offset":0,"total":6}`},
	}
}

func newFixture(t testing.TB, personal bool) *fixture {
	t.Helper()
	f := &fixture{
		scripts: fixtureScripts(), seen: map[principal]int{},
		jobs: []job{{"a1", "alice"}, {"a2", "alice"}, {"b1", "bob"}, {"b2", "bob"}, {"c1", "carol"}, {"d1", "dave"}},
	}
	specs := map[errcode.Code]httpwire.Spec{}
	for code, status := range map[errcode.Code]int{
		"probe_missing": http.StatusNotFound, "job_missing": http.StatusNotFound,
		"auth_required": http.StatusUnauthorized, "auth_forbidden": http.StatusForbidden,
	} {
		guard := strings.HasPrefix(string(code), "auth_")
		specs[code] = httpwire.Spec{Status: status, Remediation: "Fix it.", NoEffect: guard, PreLookup: guard}
	}
	f.catalog, f.store = newCatalog(t, specs), newMemStore()
	var err error
	f.api, err = httpwire.New(described(f.table(personal)), f.bindings(),
		httpwire.WithSchema(contractDoc(t)),
		httpwire.WithGuard(fixtureGuard{f.catalog}),
		httpwire.WithCursorOwner(fixtureOwner),
		httpwire.WithHold(func(*http.Request) (func(), *httpwire.Error) { return nil, nil }),
		httpwire.WithFeed(fixtureFeed{}),
		httpwire.WithIdempotency(httpwire.IdempotencyOptions{Store: f.store}),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	wirelink.Script(f.api, f, probeRows...)
	return f
}

// tableDoc is a document naming tb's rows by path, method and operationId.
// New only serves and hashes its document, so it needs no shapes.
func tableDoc(t testing.TB, tb *httpwire.Table) []byte {
	t.Helper()
	paths := map[string]map[string]any{}
	for _, ep := range tb.Endpoints {
		p := tb.Path(&ep)
		if paths[p] == nil {
			paths[p] = map[string]any{}
		}
		paths[p][strings.ToLower(ep.Method)] = map[string]string{"operationId": ep.Name}
	}
	b, err := json.Marshal(map[string]any{"openapi": "3.1.0", "info": map[string]string{"title": "fixture", "version": "1"}, "paths": paths})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// contractDoc is the fixture table's document.
func contractDoc(t testing.TB) []byte { return tableDoc(t, (&fixture{}).table(false)) }

func (f *fixture) table(personal bool) *httpwire.Table {
	session := httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}}
	public := httpwire.Access{Class: httpwire.Public}
	row := func(name, method, path, summary string, a httpwire.Access) httpwire.Endpoint {
		return httpwire.Endpoint{Name: name, Method: method, Path: path, Summary: summary, Description: summary + ".", Access: a}
	}
	mine := row("jobs.mine", http.MethodGet, "/my/jobs/mine", "List my jobs", session)
	mine.Response, mine.Changes, mine.Personal = reflect.TypeFor[jobsAnswer](), []string{"jobs"}, personal
	own := row("jobs.own", http.MethodGet, "/own/jobs/own", "List own jobs", session)
	own.Response, own.Personal = reflect.TypeFor[jobsAnswer](), true
	all := row("jobs.list", http.MethodGet, "/jobs", "List jobs", session)
	all.Query, all.Response, all.List, all.Changes = reflect.TypeFor[jobQuery](), reflect.TypeFor[httpwire.List[job]](), true, []string{"jobs"}
	get := row("jobs.get", http.MethodGet, "/jobs/{id}", "Read a job", session)
	get.Params, get.Response, get.Codes, get.Changes = reflect.TypeFor[jobParams](), reflect.TypeFor[job](), []errcode.Code{"job_missing"}, []string{"jobs"}
	csv := row("jobs.csv", http.MethodGet, "/jobs.csv/csv", "Export jobs", session)
	csv.Kind, csv.ContentTypes, csv.Changes, csv.Personal = httpwire.Raw, []string{"text/csv"}, []string{"jobs"}, personal
	csv.Successes = []httpwire.Success{{Status: http.StatusNoContent}}
	stream := row("live.stream", http.MethodGet, "/stream", "Stream", session)
	stream.Kind, stream.Events = httpwire.Stream, []httpwire.Event{{Name: "changed", Data: reflect.TypeFor[job]()}}
	run := row("jobs.run", http.MethodPost, "/jobs/run", "Run a job", session)
	run.Request, run.Response, run.Codes, run.Keyed = reflect.TypeFor[runBody](), reflect.TypeFor[job](), []errcode.Code{"job_missing"}, true
	pget := row("probe.get", http.MethodGet, "/probe", "Read the probe", public)
	pget.Response, pget.Codes = reflect.TypeFor[probe](), []errcode.Code{"probe_missing"}
	pmake := row("probe.make", http.MethodPost, "/probe/make", "Make a probe", public)
	pmake.Status, pmake.Response = http.StatusCreated, reflect.TypeFor[probe]()
	pmake.Successes = []httpwire.Success{{Status: http.StatusOK, Response: reflect.TypeFor[probe]()}}
	pdrop := row("probe.delete", http.MethodDelete, "/probe", "Drop the probe", public)
	pqueue := row("probe.queue", http.MethodPost, "/probe/queue", "Queue the probe", public)
	pqueue.Status = http.StatusAccepted
	pfile := row("probe.file", http.MethodGet, "/probe/file", "Read the probe file", public)
	pfile.Kind, pfile.ContentTypes = httpwire.Raw, []string{"text/csv"}
	paway := row("probe.away", http.MethodGet, "/probe/away", "Leave the probe", public)
	paway.Kind = httpwire.Redirect
	pitem := row("probe.item", http.MethodGet, "/probes/{name}/item", "Read a named probe", public)
	pitem.Params, pitem.Response = reflect.TypeFor[probeParams](), reflect.TypeFor[probe]()
	plist := row("probe.list", http.MethodGet, "/probe/list", "List the probe's jobs", public)
	plist.Query, plist.Response, plist.List = reflect.TypeFor[jobQuery](), reflect.TypeFor[httpwire.List[job]](), true
	return &httpwire.Table{
		Catalog: f.catalog, Prefix: "/api", OnePerson: personal,
		Schemes:   []httpwire.Scheme{{Name: "session", Kind: httpwire.SchemeAPIKeyCookie, Param: "sid"}},
		Endpoints: []httpwire.Endpoint{mine, own, all, get, csv, stream, run, pget, pmake, pdrop, pqueue, pfile, paway, pitem, plist},
		Sources:   []httpwire.FeedSource{{Name: "store", Log: true}},
		Kinds:     []httpwire.FeedKind{{Name: "jobs", Source: "store"}},
	}
}

// probeRows are the fixture's rows each test scripts, answered by f itself.
var probeRows = []string{"probe.get", "probe.make", "probe.delete", "probe.queue", "probe.file", "probe.away", "probe.item", "probe.list"}

// scripted binds each of rows of tb to a stub and makes h answer them.
func scripted(tb *httpwire.Table, rows ...string) []httpwire.Binding {
	var bs []httpwire.Binding
	for i := range tb.Endpoints {
		if slices.Contains(rows, tb.Endpoints[i].Name) {
			b, _ := wirelink.Stub(&tb.Endpoints[i]).(httpwire.Binding)
			bs = append(bs, b)
		}
	}
	return bs
}

func (f *fixture) bindings() []httpwire.Binding {
	return append(scripted(f.table(false), probeRows...),
		httpwire.Bind("jobs.mine", f.mine),
		httpwire.Bind("jobs.own", f.mine),
		httpwire.Bind("jobs.list", f.all),
		httpwire.Bind("jobs.get", f.get),
		bindHandler("jobs.csv", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if account(r.Context()) == "erin" {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.Header().Set("Content-Type", "text/csv")
			for _, j := range f.jobs {
				if j.Owner == account(r.Context()) {
					_, _ = w.Write([]byte(j.ID + "\n"))
				}
			}
		})),
		httpwire.Bind("jobs.run", func(ctx context.Context, _ httpwire.Call[none, none, runBody, none]) (job, error) {
			return job{}, f.store.keepRefusal(ctx, &httpwire.Error{Code: "job_missing", Message: "no such job"})
		}),
		httpwire.BindStream("live.stream", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: changed\ndata: {}\n\n"))
		})),
	)
}

// account is the account behind a request's credential.
func account(ctx context.Context) string {
	_, a, _ := strings.Cut(httpwire.PrincipalOf(ctx).Credential(), ":")
	return a
}

func (f *fixture) mine(ctx context.Context, _ jobsCall) (jobsAnswer, error) {
	var out jobsAnswer
	for _, j := range f.jobs {
		if j.Owner == account(ctx) {
			out.Jobs = append(out.Jobs, j)
		}
	}
	return out, nil
}

// all pages every job both ways, the same for every caller: forward after
// the cursor's job, backward the Limit jobs before it, or the first page
// when fewer precede it.
func (f *fixture) all(ctx context.Context, c pageCall) (httpwire.List[job], error) {
	f.mu.Lock()
	f.seen[httpwire.PrincipalOf(ctx).Credential()]++
	f.mu.Unlock()
	pos, back, err := c.OpenCursor(nil)
	if err != nil {
		return httpwire.List[job]{}, err
	}
	start := 0
	if pos != nil {
		at := slices.IndexFunc(f.jobs, func(j job) bool { return j.ID == string(pos) })
		start = at + 1
		if back {
			start = max(at-c.Limit, 0)
		}
	}
	end := min(start+c.Limit, len(f.jobs))
	l := httpwire.List[job]{Items: f.jobs[start:end], Offset: int64(start), Total: int64(len(f.jobs))}
	if end < len(f.jobs) {
		l.NextCursor, err = c.SealNext([]byte(f.jobs[end-1].ID))
	}
	if err == nil && start > 0 {
		l.PrevCursor, err = c.SealPrev([]byte(f.jobs[start].ID))
	}
	return l, err
}

func (f *fixture) get(_ context.Context, c jobCall) (job, error) {
	for _, j := range f.jobs {
		if j.ID == string(c.Params.ID) {
			return j, nil
		}
	}
	return job{}, &httpwire.Error{Code: "job_missing", Message: "no such job"}
}

// ServeHTTP answers the probe rows: the script for the request URI.
func (f *fixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key := r.Method + " " + r.URL.RequestURI()
	s, ok := f.scripts[key+" as "+r.Header.Get("Principal")]
	if !ok {
		s, ok = f.scripts[key]
	}
	if !ok {
		http.Error(w, "no script", http.StatusTeapot)
		return
	}
	if got, _ := io.ReadAll(r.Body); string(got) != s.want {
		http.Error(w, "unexpected body", http.StatusTeapot)
		return
	}
	status := http.StatusOK
	body := []byte(s.body)
	w.Header().Set("Cache-Control", "no-store")
	if s.refuse != "" {
		rec := httptest.NewRecorder()
		f.catalog.WriteError(rec, r, &httpwire.Error{Code: s.refuse, Message: "refused"})
		rec.Header().Del(httpserver.HeaderRequestID)
		maps.Copy(w.Header(), rec.Header())
		status, body = rec.Code, rec.Body.Bytes()
	} else if !s.noJSONC {
		w.Header().Set("Content-Type", "application/json")
	}
	if s.status != 0 {
		status = s.status
	}
	for _, name := range s.drop {
		w.Header().Del(name)
	}
	for k, v := range s.header {
		w.Header().Set(k, v)
	}
	for k, v := range s.add {
		w.Header().Add(k, v)
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// principalOf reads the fixture's Principal header, "session <account>" or
// "key <account> <scope>", into its credential.
func principalOf(r *http.Request) string {
	p := strings.Fields(r.Header.Get("Principal"))
	switch {
	case len(p) == 2 && p[0] == "session":
		return "s:" + p[1]
	case len(p) == 3 && p[0] == "key":
		return "k:" + p[1] + "-" + p[2]
	}
	return ""
}

// fixtureGuard admits the Principal header's session or key on a row that
// is not Public, refusing anyone else with auth_required, and Anonymous on
// a Public row.
type fixtureGuard struct{ catalog *httpwire.Catalog }

func (fixtureGuard) Admit(r *http.Request, _ string, a httpwire.Access, _ bool) httpwire.Admission {
	if a.Class == httpwire.Public {
		return httpwire.Admitted(r.Context(), httpwire.Anonymous(), "")
	}
	p := strings.Fields(r.Header.Get("Principal"))
	cred := principalOf(r)
	switch {
	case len(p) == 2 && p[0] == "session":
		return httpwire.Admitted(r.Context(), httpwire.SessionPrincipal(cred, hintOf(p[1]), "u:"+p[1]), "session")
	case len(p) == 3 && p[0] == "key":
		return httpwire.Admitted(r.Context(), httpwire.KeyPrincipal(cred, p[2]), "key")
	}
	return httpwire.Refuse(httpwire.Anonymous(), &httpwire.Error{Code: "auth_required", Message: "sign in"}, `Cookie realm="fixture"`)
}

func (fixtureGuard) Codes(a httpwire.Access) []errcode.Code {
	switch a.Class {
	case httpwire.Public:
		return nil
	case httpwire.Key, httpwire.Scoped:
		return []errcode.Code{"auth_required", "auth_forbidden"}
	case httpwire.Session:
		return []errcode.Code{"auth_required"}
	}
	return []errcode.Code{"auth_required"}
}

func (fixtureGuard) Shape(p httpwire.Principal) httpwire.Shape {
	if scope, ok := p.Ext().(string); ok && p.Kind() == httpwire.ShapeKey {
		return httpwire.Shape{Principal: httpwire.ShapeKey, Scopes: []string{scope}}
	}
	return httpwire.Shape{Principal: p.Kind()}
}

func (fixtureGuard) Shapes() []httpwire.Shape {
	return []httpwire.Shape{{Principal: httpwire.ShapeAnonymous}, {Principal: httpwire.ShapeSession}}
}
func (fixtureGuard) Admits(httpwire.Shape, httpwire.Access) bool { return true }

// fixtureOwner is the cursor owner the fixture's principal names: a
// session's account, a key's credential.
func fixtureOwner(p httpwire.Principal) string {
	if owner, ok := p.Ext().(string); ok && p.Kind() == httpwire.ShapeSession {
		return owner
	}
	return p.Credential()
}

// hintOf is account's session hint: 128 bits of base64url, as access mints
// one, derived from the name so a test can expect it.
func hintOf(account string) string {
	sum := sha256.Sum256([]byte(account))
	return base64.RawURLEncoding.EncodeToString(sum[:16])
}

type fixtureFeed struct{}

func (fixtureFeed) Position(*http.Request, []string) string { return `store=1;epoch="a"` }

// request builds a request, with a Principal header unless p is "".
func request(t testing.TB, method, target, p string) *http.Request {
	t.Helper()
	r := httptest.NewRequestWithContext(httpserver.WithTestAuthorityCovering(t.Context(), "example.com", httpserver.CredentialNames{EveryWrite: true}), method, target, nil)
	if p != "" {
		setPrincipal(r, p)
	}
	return r
}

// as answers a copy of a request carrying principal p.
func as(p string) func(*http.Request) *http.Request {
	return func(r *http.Request) *http.Request {
		c := r.Clone(r.Context())
		setPrincipal(c, p)
		return c
	}
}

// setPrincipal sets r's Principal header to p and its Account-Expect to
// p's session account, as a client built for that account sends it.
func setPrincipal(r *http.Request, p string) {
	r.Header.Set("Principal", p)
	r.Header.Del("Account-Expect")
	if f := strings.Fields(p); len(f) == 2 && f[0] == "session" {
		r.Header.Set("Account-Expect", `"`+hintOf(f[1])+`"`)
	}
}

// bindHandler binds a Raw or Redirect row to h, a producer that never
// reports a failure.
func bindHandler(name string, h http.Handler) httpwire.Binding {
	return httpwire.BindProducer(name, func(w http.ResponseWriter, r *http.Request) error {
		h.ServeHTTP(w, r)
		return nil
	})
}

// newCatalog is httpwire.NewCatalog(sets...), failing t on a refusal.
func newCatalog(t testing.TB, sets ...map[errcode.Code]httpwire.Spec) *httpwire.Catalog {
	t.Helper()
	c, err := httpwire.NewCatalog(sets...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// described sets tb.Areas to one entry per area its own and its mounted
// adapter rows are in that no adapter describes, keeping each description
// tb gives, for a test whose subject is not the area rules (TestAreas).
func described(tb *httpwire.Table) *httpwire.Table {
	if tb == nil {
		return nil
	}
	rows := slices.Clone(tb.Endpoints)
	byAdapter := map[string]bool{}
	for _, u := range tb.Adapters {
		if u.Adapter == nil {
			continue
		}
		for _, ep := range u.Adapter.Endpoints {
			if slices.Contains(u.Mount, ep.Name) {
				rows = append(rows, ep)
			}
		}
		for _, a := range u.Adapter.Areas {
			byAdapter[a.Name] = true
		}
	}
	given := map[string]string{}
	for _, a := range tb.Areas {
		given[a.Name] = a.Description
	}
	var areas []httpwire.Area
	for _, ep := range rows {
		name, _, _ := strings.Cut(ep.Name, ".")
		if !areaName.MatchString(name) || byAdapter[name] || slices.ContainsFunc(areas, func(a httpwire.Area) bool { return a.Name == name }) {
			continue
		}
		areas = append(areas, httpwire.Area{Name: name, Description: cmp.Or(given[name], "The "+name+" rows.")})
	}
	tb.Areas = areas
	return tb
}

var areaName = regexp.MustCompile(`^[a-z](?:[a-z0-9]|_[a-z0-9])*$`)

// TestFixturePagesBothWays follows the fixture's jobs.list forward to its
// second page and back by that page's prev_cursor to the first.
func TestFixturePagesBothWays(t *testing.T) {
	f := newFixture(t, true)
	type page struct {
		Items  []job  `json:"items"`
		Next   string `json:"next_cursor"`
		Prev   string `json:"prev_cursor"`
		Offset int64  `json:"offset"`
	}
	get := func(query string) page {
		t.Helper()
		rec := httptest.NewRecorder()
		f.api.ServeHTTP(rec, request(t, http.MethodGet, "/api/jobs?"+query, "session alice"))
		var p page
		if err := json.Unmarshal(rec.Body.Bytes(), &p); rec.Code != http.StatusOK || err != nil {
			t.Fatalf("jobs.list?%s answered %d %q (%v)", query, rec.Code, rec.Body, err)
		}
		return p
	}
	first := get("limit=2")
	second := get("limit=2&cursor=" + url.QueryEscape(first.Next))
	if second.Prev == "" || second.Offset != 2 {
		t.Fatalf("the second page is %+v, want offset 2 with a prev_cursor", second)
	}
	back := get("limit=2&cursor=" + url.QueryEscape(second.Prev))
	if back.Offset != 0 || !slices.Equal(back.Items, first.Items) {
		t.Errorf("the prev_cursor answered %+v, want the first page %+v", back, first)
	}
}
