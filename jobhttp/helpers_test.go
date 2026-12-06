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

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/jobhttp"
	"github.com/cplieger/go/jobhttp/internal/wirefixture"
	"github.com/cplieger/go/scheduler/v3"
	"github.com/cplieger/go/scheduler/v3/memrecords"
)

// payload is the fixture job's: what its Run does and its item count.
type payload struct {
	Mode  string `json:"mode,omitempty"`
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
	store   *memrecords.Store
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
		Kept:   jobhttp.StartWindow,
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
		Kept:     jobhttp.StartWindow,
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
func newRig(t *testing.T, store *memrecords.Store) *rig {
	t.Helper()
	return newRigOver(t, store, store)
}

// newRigOver is newRig with the executor configured with recs, a Records
// over store.
func newRigOver(t *testing.T, store *memrecords.Store, recs scheduler.Records) *rig {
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
	table, err := wirefixture.Table()
	if err != nil {
		t.Fatal(err)
	}
	api, err := httpwire.New(table, append(bindings(t, r.ex), r.starts(t)...), fixtureOptions(t, fixtureKeys(t, r.ex))...)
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

// executorOver answers an executor running the scan kind over store, not
// run: Keys reads its Records.
func executorOver(t *testing.T, store scheduler.Records) *scheduler.Executor[payload] {
	t.Helper()
	ex, err := scheduler.NewExecutor(scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{scanSpec(&rig{release: make(chan struct{})})}, Records: store})
	if err != nil {
		t.Fatal(err)
	}
	return ex
}

// fixtureKeys is the fixture API's idempotency store over ex's Records,
// with the fixture's admin and read check.
func fixtureKeys(t *testing.T, ex *scheduler.Executor[payload]) httpwire.IdempotencyStore {
	t.Helper()
	return keysWith(t, ex, isAdmin, canRead, newKeptStore())
}

// keysWith answers Keys over ex with admin, read and others, for the
// fixture's two start rows.
func keysWith(t *testing.T, ex *scheduler.Executor[payload], admin func(context.Context) bool, read func(context.Context, string) bool, others httpwire.IdempotencyStore) httpwire.IdempotencyStore {
	t.Helper()
	k, err := jobhttp.Keys(ex, admin, read, others, wirefixture.StartRow, wirefixture.BatchRow)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func fixtureOptions(t *testing.T, keys httpwire.IdempotencyStore) []httpwire.Option {
	t.Helper()
	credential := func(req *http.Request) string { return cmp.Or(req.Header.Get("X-Credential"), "s:alice") }
	table, err := wirefixture.Table()
	if err != nil {
		t.Fatal(err)
	}
	limiter, err := httpserver.NewKeyedRateLimiter(httpserver.KeyedRate{})
	if err != nil {
		t.Fatal(err)
	}
	noKey := func(*http.Request) (string, bool) { return "", false }
	return []httpwire.Option{
		httpwire.WithSchema(fixtureDoc(t)),
		httpwire.WithGuard(fixtureGuard{catalog: table.Catalog}),
		httpwire.WithKeyRate(limiter, noKey),
		httpwire.WithCredential(credential),
		httpwire.WithCursorOwner(credential),
		httpwire.WithHold(func(next http.Handler) http.Handler { return next }),
		httpwire.WithFeed(fixedFeed{}),
		httpwire.WithIdempotency(httpwire.IdempotencyOptions{Store: keys}),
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

// fixtureGuard admits every request, except a readOnly one on a row asking
// for a scope.
type fixtureGuard struct{ catalog *httpwire.Catalog }

func (g fixtureGuard) Wrap(ep *httpwire.Endpoint, next http.Handler) http.Handler {
	if ep.Access.Scope == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("X-Credential") == readOnly {
			g.catalog.WriteError(w, req, &httpwire.Error{Code: "auth_forbidden", Message: "the role may not change jobs"})
			return
		}
		next.ServeHTTP(w, req)
	})
}

func (fixtureGuard) Codes(a httpwire.Access) []httpserver.ErrorCode { return wirefixture.GuardCodes(a) }

func (fixtureGuard) Shape(*http.Request) httpwire.Shape {
	return httpwire.Shape{Principal: httpwire.ShapeAnonymous}
}

func (fixtureGuard) Shapes() []httpwire.Shape {
	return []httpwire.Shape{{Principal: httpwire.ShapeAnonymous}}
}
func (fixtureGuard) Admits(httpwire.Shape, httpwire.Access) bool { return true }
func (fixtureGuard) Person(context.Context) error                { return nil }

type fixedFeed struct{}

func (fixedFeed) Position(*http.Request, []string) string { return `store=1;epoch="a"` }

// readOnly is a credential the fixture guard grants only the read access.
const readOnly = "r:carol"

// request builds a request as the fixture's principal cred ("" is alice).
func request(method, target, body, cred, key string) *http.Request {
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
	if key != "" {
		req.Header.Set("Idempotency-Key", `"`+key+`"`)
	}
	return req
}

func (r *rig) do(method, target, body, cred, key string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	r.api.ServeHTTP(rec, request(method, target, body, cred, key))
	return rec
}

// start sends the scan start row and answers the started job.
func (r *rig) start(t *testing.T, body, key string) jobhttp.Job {
	t.Helper()
	return r.startAt(t, "/api/scans", body, key)
}

// startBatch sends the batch start row and answers the started job.
func (r *rig) startBatch(t *testing.T, body, key string) jobhttp.Job {
	t.Helper()
	return r.startAt(t, "/api/batches", body, key)
}

func (r *rig) startAt(t *testing.T, path, body, key string) jobhttp.Job {
	t.Helper()
	rec := r.do(http.MethodPost, path, body, "", key)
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

func isAdmin(ctx context.Context) bool { return httpwire.CredentialOf(ctx) == admin }

// scanReader is a credential the fixture's read check lets read the scan
// kind's jobs only, so not every kind ("").
const scanReader = "s:dave"

func canRead(ctx context.Context, kind string) bool {
	return httpwire.CredentialOf(ctx) != scanReader || kind == string(scanKind)
}

// bindings answers the job rows' bindings over ex with the fixture's admin
// and read check.
func bindings(t *testing.T, ex *scheduler.Executor[payload]) []httpwire.Binding {
	t.Helper()
	b, err := jobhttp.Bindings(ex, isAdmin, canRead)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// apiWith builds the fixture API on r's executor with admin and read in
// place of the fixture's.
func apiWith(t *testing.T, r *rig, admin func(context.Context) bool, read func(context.Context, string) bool) *httpwire.API {
	t.Helper()
	rows, err := jobhttp.Bindings(r.ex, admin, read)
	if err != nil {
		t.Fatal(err)
	}
	table, err := wirefixture.Table()
	if err != nil {
		t.Fatal(err)
	}
	api, err := httpwire.New(table, append(rows, r.starts(t)...), fixtureOptions(t, keysWith(t, r.ex, admin, read, newKeptStore()))...)
	if err != nil {
		t.Fatal(err)
	}
	return api
}
