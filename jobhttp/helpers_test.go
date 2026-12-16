package jobhttp_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/jobhttp"
	"github.com/cplieger/go/jobhttp/internal/wirefixture"
	"github.com/cplieger/go/scheduler/v3"
	"github.com/cplieger/go/scheduler/v3/memrecords"
)

// payload is the fixture job's: what its Run does and its item count.
type payload struct {
	Mode  string `json:"mode,omitempty"`
	Note  string `json:"note,omitempty"` // only the leak test sets it
	Items int    `json:"items"`
}

// The fixture job's modes; "" ends ok at once.
const (
	modeBlock    = "block"    // waits for release or a cancel
	modeCommit   = "commit"   // commits, then waits for release
	modeYield    = "yield"    // yields an hour ahead
	modeProgress = "progress" // reports 3 of 10, then waits for release
	modeReview   = "review"   // puts each line in review, ends with facts
	modeLine     = "line"     // runs line 0 until release, then the rest
	modeMany     = "many"     // asks for one item more than the batch kind's MaxItems
)

// The fixture's kinds: scan waits for its slot; batch is a batch kind,
// whose items take the slot instead, so its jobs never queue for it.
const (
	scanKind  scheduler.Kind = "scan"
	batchKind scheduler.Kind = "batch"
)

// rig is one app over a store: an executor running the scan kind and the
// fixture API serving it.
type rig struct {
	t       *testing.T
	store   *faultStore
	ex      *scheduler.Executor[payload]
	api     *httpwire.API
	release chan struct{}
	mu      sync.Mutex
	runs    int
	stop    func()
}

func scanSpec(r *rig) scheduler.KindSpec[payload] {
	return scheduler.KindSpec[payload]{
		Kind:   scanKind,
		Slot:   "scan",
		Kept:   24 * time.Hour,
		Phases: []scheduler.Phase{"reading", "writing"},
		Fresh: func(scope string) time.Duration {
			if strings.HasPrefix(scope, "target:fresh") {
				return time.Hour
			}
			return 0
		},
		Run: func(ctx context.Context, run *scheduler.Run[payload]) scheduler.End {
			r.mu.Lock()
			r.runs++
			r.mu.Unlock()
			return r.work(ctx, run)
		},
	}
}

func batchSpec(r *rig) scheduler.KindSpec[payload] {
	return scheduler.KindSpec[payload]{
		Kind:     batchKind,
		Slot:     "batch",
		Kept:     24 * time.Hour,
		MaxItems: 10,
		Items:    func(p payload) int { return p.Items },
		Phases:   []scheduler.Phase{"reading", "writing"},
		Run: func(ctx context.Context, run *scheduler.Run[payload]) scheduler.End {
			return r.work(ctx, run)
		},
	}
}

func (r *rig) work(ctx context.Context, run *scheduler.Run[payload]) scheduler.End {
	j := run.Job()
	run.Reached("reading")
	wait := func() scheduler.End {
		select {
		case <-r.release:
			return scheduler.End{Result: scheduler.ResultOK}
		case <-ctx.Done():
			return scheduler.End{Result: scheduler.ResultCancelled}
		}
	}
	switch j.Payload.Mode {
	case modeBlock:
		return wait()
	case modeCommit:
		if !run.Commit() {
			return scheduler.End{Result: scheduler.ResultCancelled}
		}
		<-r.release
		return scheduler.End{Result: scheduler.ResultOK}
	case modeYield:
		if err := run.Yield(ctx, time.Now().Add(time.Hour)); err != nil {
			return scheduler.End{Result: scheduler.ResultCancelled}
		}
		return scheduler.End{Result: scheduler.ResultOK}
	case modeProgress:
		run.Progress(3, 10)
		return wait()
	case modeLine:
		for i := range j.Payload.Items {
			_ = run.Item(ctx, i, func(context.Context) scheduler.Line {
				_ = wait()
				return scheduler.Line{State: scheduler.LineDone}
			})
		}
		return scheduler.End{Result: scheduler.ResultOK}
	case modeReview:
		for i := range j.Payload.Items {
			_ = run.Item(ctx, i, func(context.Context) scheduler.Line {
				return scheduler.Line{State: scheduler.LineReview, Reason: "needs_look", Facts: json.RawMessage(`{"item":1}`)}
			})
		}
		run.Reached("writing")
		return scheduler.End{Result: scheduler.ResultPartial, Reasons: []scheduler.Reason{{Code: "needs_look"}}, Facts: json.RawMessage(`{"seen":2}`)}
	}
	if j.Kind == batchKind {
		for i := range j.Payload.Items {
			_ = run.Item(ctx, i, func(context.Context) scheduler.Line { return scheduler.Line{State: scheduler.LineDone} })
		}
	}
	return scheduler.End{Result: scheduler.ResultOK}
}

// startScan is the fixture start rows' StartFunc.
func startScan(_ context.Context, b wirefixture.ScanBody) (scheduler.Job[payload], error) {
	items := max(int(b.Items), 1)
	if b.Mode == modeMany {
		items = 11
	}
	return scheduler.Job[payload]{Scope: "target:" + string(b.Target), Payload: payload{Mode: string(b.Mode), Items: items}}, nil
}

// newRig runs an executor over store and builds the fixture API on it.
func newRig(t *testing.T, store *faultStore) *rig {
	t.Helper()
	return newRigOver(t, store, store)
}

// newRigOver is newRig with the executor configured with recs, a Records
// over store.
func newRigOver(t *testing.T, store *faultStore, recs scheduler.Records) *rig {
	t.Helper()
	r := &rig{t: t, store: store, release: make(chan struct{})}
	ex, err := scheduler.NewExecutor(scheduler.Config[payload]{Records: recs, Kinds: []scheduler.KindSpec[payload]{scanSpec(r), batchSpec(r)}})
	if err != nil {
		t.Fatal(err)
	}
	r.ex = ex
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = ex.Run(ctx) }()
	r.stop = sync.OnceFunc(func() { cancel(); <-done })
	t.Cleanup(func() {
		r.unblock()
		r.stop()
	})
	r.api = r.build(t)
	return r
}

func (r *rig) unblock() {
	select {
	case <-r.release:
	default:
		close(r.release)
	}
}

func (r *rig) runCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runs
}

func (r *rig) build(t *testing.T) *httpwire.API {
	t.Helper()
	api, err := httpwire.New(fixtureTable(t, r.ex), r.starts(t), fixtureOptions(t)...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return api
}

// starts binds the fixture's two start rows.
func (r *rig) starts(t *testing.T) []httpwire.Binding {
	t.Helper()
	scan, err := jobhttp.BindStart(r.ex, wirefixture.StartRow, scanKind, scheduler.TriggerAPI, startScan)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := jobhttp.BindStart(r.ex, wirefixture.BatchRow, batchKind, scheduler.TriggerAPI, startScan)
	if err != nil {
		t.Fatal(err)
	}
	return []httpwire.Binding{scan, batch}
}

// executorOf answers an executor running specs over a fresh store, not run.
func executorOf(t *testing.T, specs ...scheduler.KindSpec[payload]) *scheduler.Executor[payload] {
	t.Helper()
	ex, err := scheduler.NewExecutor(scheduler.Config[payload]{Kinds: specs, Records: memrecords.New()})
	if err != nil {
		t.Fatal(err)
	}
	return ex
}

func fixtureOptions(t *testing.T) []httpwire.Option {
	t.Helper()
	limiter, err := httpserver.NewKeyedRateLimiter(httpserver.KeyedRate{})
	if err != nil {
		t.Fatal(err)
	}
	return []httpwire.Option{
		httpwire.WithSchema(fixtureDoc(t)),
		httpwire.WithGuard(fixtureGuard{}),
		httpwire.WithKeyRate(limiter),
		httpwire.WithCursorOwner(func(p httpwire.Principal) string { return p.Credential() }),
		httpwire.WithFeed(fixedFeed{}),
	}
}

// fixtureDoc is the committed document wiregen wrote for the fixture table.
func fixtureDoc(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/openapi.gen.json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fixtureGuard admits every request as the session X-Credential names,
// alice when it names none, except a readOnly one on a row asking for a
// scope.
type fixtureGuard struct{}

func (fixtureGuard) Admit(r *http.Request, _ string, a httpwire.Access, _ bool) httpwire.Admission {
	p := httpwire.SessionPrincipal(cmp.Or(r.Header.Get("X-Credential"), "s:alice"), fixtureHint, nil)
	if a.Scope != "" && p.Credential() == readOnly {
		return httpwire.Refuse(p, &httpwire.Error{Code: "auth_forbidden", Message: "the role may not change jobs"}, "")
	}
	return httpwire.Admitted(r.Context(), p, wirefixture.SessionScheme)
}

// fixtureHint is every fixture session's account hint.
const fixtureHint = "AAAAAAAAAAAAAAAAAAAAAA"

func (fixtureGuard) Codes(a httpwire.Access) []errcode.Code { return wirefixture.GuardCodes(a) }

type fixedFeed struct{}

func (fixedFeed) Position(*http.Request, []string) string { return `store=1;epoch="a"` }

// readOnly is a credential the fixture guard grants only the read access.
const readOnly = "r:carol"

// request builds a request as the fixture's principal cred ("" is alice),
// marked as passed by httpserver's gate: a write to the fixture's cookie
// table reached with no gate answers internal_not_run.
func request(method, target, body, cred string) *http.Request {
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, target, http.NoBody)
	}
	if cred != "" {
		req.Header.Set("X-Credential", cred)
	}
	req.Header.Set("Account-Expect", `"`+fixtureHint+`"`)
	return req.WithContext(httpserver.WithTestAuthorityCovering(req.Context(), "example.com", httpserver.CredentialNames{EveryWrite: true}))
}

func (r *rig) do(method, target, body, cred string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	r.api.ServeHTTP(rec, request(method, target, body, cred))
	return rec
}

// start sends the scan start row and answers the started job.
func (r *rig) start(t *testing.T, body string) jobhttp.Job {
	t.Helper()
	return r.startAt(t, "/api/scans", body)
}

// startBatch sends the batch start row and answers the started job.
func (r *rig) startBatch(t *testing.T, body string) jobhttp.Job {
	t.Helper()
	return r.startAt(t, "/api/batches", body)
}

func (r *rig) startAt(t *testing.T, path, body string) jobhttp.Job {
	t.Helper()
	rec := r.do(http.MethodPost, path, body, "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST %s %s = %d %s, want 202", path, body, rec.Code, rec.Body)
	}
	return decode[jobhttp.Job](t, rec)
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %T from %d %q: %v", v, rec.Code, rec.Body, err)
	}
	return v
}

// code answers the envelope's code of a refusal.
func code(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
	if err != nil {
		t.Fatalf("decode envelope from %d %q: %v", rec.Code, rec.Body, err)
	}
	return string(env.Code)
}

// eventually polls cond for up to five seconds.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("%s: not reached in 5s", what)
}

// record answers the stored record of id.
func (r *rig) record(t *testing.T, id string) scheduler.Record {
	t.Helper()
	rec, ok, err := r.store.Get(t.Context(), scheduler.ID(id))
	if err != nil || !ok {
		t.Fatalf("Get(%s) = %v, %v", id, ok, err)
	}
	return rec
}

func (r *rig) state(t *testing.T, id string) string { return r.record(t, id).State }

var errDisk = errors.New("disk on fire")

// sliceError is a value error of a non-comparable type: comparing it with
// == panics.
type sliceError []string

func (e sliceError) Error() string { return strings.Join(e, " ") }

// admin is the fixture's admin credential: it may act on any job.
const admin = "s:root"

func isAdmin(ctx context.Context) bool { return httpwire.PrincipalOf(ctx).Credential() == admin }

// scanReader is a credential the fixture's read check lets read the scan
// kind's jobs only, so not every kind ("").
const scanReader = "s:dave"

// noReader is a credential TestHistoryOfNoReadableKind's read check lets
// read no kind.
const noReader = "s:erin"

func canRead(ctx context.Context, kind string) bool {
	return httpwire.PrincipalOf(ctx).Credential() != scanReader || kind == string(scanKind)
}

// fixtureTable answers the fixture table over ex with the fixture's admin
// and read check.
func fixtureTable(t *testing.T, ex *scheduler.Executor[payload]) *httpwire.Table {
	t.Helper()
	return tableWith(t, ex, isAdmin, canRead)
}

// tableWith answers the fixture table over ex with admin and read.
func tableWith(t *testing.T, ex *scheduler.Executor[payload], admin func(context.Context) bool, read func(context.Context, string) bool) *httpwire.Table {
	t.Helper()
	a, err := jobhttp.Adapter(ex, jobhttp.Access{Read: wirefixture.Read, Write: wirefixture.Write}, admin, read)
	if err != nil {
		t.Fatal(err)
	}
	table, err := wirefixture.Table(a)
	if err != nil {
		t.Fatal(err)
	}
	return table
}

// apiWith builds the fixture API on r's executor with admin and read in
// place of the fixture's.
func apiWith(t *testing.T, r *rig, admin func(context.Context) bool, read func(context.Context, string) bool) *httpwire.API {
	t.Helper()
	api, err := httpwire.New(tableWith(t, r.ex, admin, read), r.starts(t), fixtureOptions(t)...)
	if err != nil {
		t.Fatal(err)
	}
	return api
}

// ids answers the jobs' ids in their order.
func ids(jobs []jobhttp.Job) []string {
	var out []string
	for i := range jobs {
		out = append(out, jobs[i].ID)
	}
	return out
}
