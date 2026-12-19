package jobhttp_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/jobhttp"
	"github.com/cplieger/go/jobhttp/internal/wirefixture"
	"github.com/cplieger/go/scheduler/v3"
)

func TestStartRow(t *testing.T) {
	ep := jobhttp.Start("scans.start", "/scans", wirefixture.Write, reflect.TypeFor[wirefixture.ScanBody]())
	want := httpwire.Endpoint{
		Name: "scans.start", Method: http.MethodPost, Path: "/scans", Access: wirefixture.Write,
		Request: reflect.TypeFor[wirefixture.ScanBody](), Response: reflect.TypeFor[jobhttp.Job](),
		Status: http.StatusAccepted,
	}
	got := ep
	got.Summary, got.Description, got.Codes, got.Owners = "", "", nil, nil
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Start = %+v, want %+v", got, want)
	}
	if ep.Summary == "" || ep.Description == "" {
		t.Errorf("Start has summary %q and description %q, want both", ep.Summary, ep.Description)
	}
}

func TestBindStartRefusesAnUnknownKind(t *testing.T) {
	r := &rig{release: make(chan struct{})}
	unkept := scanSpec(r)
	unkept.Kept = 0
	ex := executorOf(t, unkept)
	if _, err := jobhttp.BindStart(ex, wirefixture.StartRow, scanKind, scheduler.TriggerAPI, startScan); err != nil {
		t.Errorf("BindStart(a kind that keeps no record) = %v", err)
	}
	if _, err := jobhttp.BindStart(ex, wirefixture.BatchRow, batchKind, scheduler.TriggerAPI, startScan); err == nil {
		t.Error("BindStart(a kind the executor was not configured with) answered no error")
	}
}

func TestStartOfALiveScopeAnswersJobRunning(t *testing.T) {
	r := newRig(t, newFaultStore())
	running := r.start(t, `{"target":"fresh","mode":"block"}`)
	eventually(t, "the fresh scan runs", func() bool { return r.state(t, running.ID) == scheduler.StateRunning })
	r.start(t, `{"target":"b","mode":"block"}`)
	for _, c := range []struct{ what, body string }{
		{"a queued scope", `{"target":"b","mode":"block"}`},
		{"a scope running inside its Fresh window", `{"target":"fresh","mode":"block"}`},
	} {
		for _, send := range []string{"start", "resend"} {
			rec := r.do(http.MethodPost, "/api/scans", c.body, "")
			if rec.Code != http.StatusConflict || code(t, rec) != "job_running" {
				t.Errorf("a %s of %s = %d %s, want 409 job_running", send, c.what, rec.Code, rec.Body)
			}
		}
	}
	if n := len(r.store.All()); n != 2 {
		t.Errorf("the store holds %d records, want the 2 started jobs only", n)
	}
}

func TestStartOfAScopeRunningOutsideItsFreshWindowAnswersJobRunning(t *testing.T) {
	r := newRig(t, newFaultStore())
	running := r.start(t, `{"target":"a","mode":"block"}`)
	eventually(t, "the scan runs", func() bool { return r.state(t, running.ID) == scheduler.StateRunning })
	if rec := r.do(http.MethodPost, "/api/scans", `{"target":"a","mode":"block"}`, ""); rec.Code != http.StatusConflict || code(t, rec) != "job_running" {
		t.Errorf("a start of a scope running outside its Fresh window = %d %s, want 409 job_running", rec.Code, rec.Body)
	}
	if n := len(r.store.All()); n != 1 {
		t.Errorf("the store holds %d records after a start of the running scope, want 1", n)
	}
}

// getFails is a Records whose reads by id fail while its writes succeed.
type getFails struct{ *faultStore }

func (getFails) Get(context.Context, scheduler.ID) (scheduler.Record, bool, error) {
	return scheduler.Record{}, false, errors.New("get down")
}

func TestStartAnswersTheAdmittedJobWithoutARead(t *testing.T) {
	store := newFaultStore()
	r := &rig{t: t, store: store, release: make(chan struct{})}
	recs := getFails{store}
	ex, err := scheduler.NewExecutor(scheduler.Config[payload]{Records: recs, Kinds: []scheduler.KindSpec[payload]{scanSpec(r), batchSpec(r)}})
	if err != nil {
		t.Fatal(err)
	}
	r.ex = ex
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = ex.Run(ctx) }()
	t.Cleanup(func() { r.unblock(); cancel(); <-done })
	scan, err := jobhttp.BindStart(ex, wirefixture.StartRow, scanKind, scheduler.TriggerAPI, startScan)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := jobhttp.BindStart(ex, wirefixture.BatchRow, batchKind, scheduler.TriggerAPI, startScan)
	if err != nil {
		t.Fatal(err)
	}
	if r.api, err = httpwire.New(fixtureTable(t, ex), []httpwire.Binding{scan, batch}, fixtureOptions(t)...); err != nil {
		t.Fatal(err)
	}
	rec := r.do(http.MethodPost, "/api/scans", `{"target":"a","mode":"block"}`, "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("a start whose record read fails = %d %s, want 202 with the admitted job", rec.Code, rec.Body)
	}
	job := decode[jobhttp.Job](t, rec)
	all := store.All()
	if len(all) != 1 || job.ID != string(all[0].ID) || !job.QueuedAt.Equal(all[0].QueuedAt) || job.Scope != "target:a" {
		t.Errorf("start answered %+v, want the one stored record %+v", job, all)
	}
}

// A body the row's schema accepts can still ask for a job the kind
// refuses: a scope outside the scheduler's grammar, or more items than
// MaxItems. That is the caller's body, so it answers 400 job_invalid.
func TestStartOutsideTheKindAnswersJobInvalid(t *testing.T) {
	r := newRig(t, newFaultStore())
	for _, c := range []struct{ what, path, body string }{
		{"a scope outside the grammar", "/api/scans", `{"target":"MARKER"}`},
		{"more items than MaxItems", "/api/batches", `{"target":"a","mode":"many"}`},
	} {
		rec := r.do(http.MethodPost, c.path, c.body, "")
		if rec.Code != http.StatusBadRequest || code(t, rec) != "job_invalid" {
			t.Errorf("a start asking %s = %d %s, want 400 job_invalid", c.what, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), "MARKER") {
			t.Errorf("a start asking %s answered its body's text: %s", c.what, rec.Body)
		}
	}
	if n := len(r.store.All()); n != 0 {
		t.Errorf("the store holds %d records, want none", n)
	}
}

// newPlanRig serves a proposing kind "plan" on the start row, with fresh as
// its Fresh (nil for none). A plan's ended job holds its owner's proposal of
// the scope, so the scheduler answers a new start of that scope Joined with
// the ended job. A plan started in block mode waits, once it proposed, for
// release or a cancel.
func newPlanRig(t *testing.T, fresh func(string) time.Duration) *rig {
	t.Helper()
	store := newFaultStore()
	r := &rig{t: t, store: store, release: make(chan struct{})}
	plan := scheduler.KindSpec[payload]{
		Kind: "plan", Slot: "plan", Kept: 24 * time.Hour, Proposes: true, Fresh: fresh,
		Run: func(ctx context.Context, run *scheduler.Run[payload]) scheduler.End {
			if _, err := run.Propose("the plan"); err != nil {
				return scheduler.End{Result: scheduler.ResultFailed}
			}
			if run.Job().Payload.Mode == modeBlock {
				select {
				case <-r.release:
				case <-ctx.Done():
					return scheduler.End{Result: scheduler.ResultCancelled}
				}
			}
			return scheduler.End{Result: scheduler.ResultOK}
		},
	}
	ex, err := scheduler.NewExecutor(scheduler.Config[payload]{Records: store, Kinds: []scheduler.KindSpec[payload]{plan, batchSpec(r)}})
	if err != nil {
		t.Fatal(err)
	}
	r.ex = ex
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = ex.Run(ctx) }()
	t.Cleanup(func() { r.unblock(); cancel(); <-done })
	start, err := jobhttp.BindStart(ex, wirefixture.StartRow, "plan", scheduler.TriggerAPI, startScan)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := jobhttp.BindStart(ex, wirefixture.BatchRow, batchKind, scheduler.TriggerAPI, startScan)
	if err != nil {
		t.Fatal(err)
	}
	if r.api, err = httpwire.New(fixtureTable(t, ex), []httpwire.Binding{start, batch}, fixtureOptions(t)...); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestStartJoiningAnEndedJobInsideFreshAnswersJobRecent(t *testing.T) {
	r := newPlanRig(t, func(string) time.Duration { return time.Hour })
	store := r.store
	first := r.start(t, `{"target":"a"}`)
	eventually(t, "the plan ends", func() bool { return r.state(t, first.ID) == scheduler.StateEnded })
	for _, send := range []string{"start", "resend"} {
		rec := r.do(http.MethodPost, "/api/scans", `{"target":"a"}`, "")
		if rec.Code != http.StatusTooManyRequests || code(t, rec) != "job_recent" {
			t.Fatalf("a %s joining the ended plan = %d %s, want 429 job_recent", send, rec.Code, rec.Body)
		}
		if after, err := strconv.Atoi(rec.Header().Get("Retry-After")); err != nil || after < 3500 || after > 3600 {
			t.Errorf("a %s joining the ended plan: Retry-After %q, want the window's end about an hour ahead", send, rec.Header().Get("Retry-After"))
		}
	}
	if n := len(store.All()); n != 1 {
		t.Errorf("the store holds %d records, want 1", n)
	}
}

// The plan's held proposal joins for 15 minutes, the Retry-After's end.
func TestStartJoiningAnEndedProposalWithoutFreshAnswersJobRecent(t *testing.T) {
	r := newPlanRig(t, nil)
	first := r.start(t, `{"target":"a"}`)
	eventually(t, "the plan ends", func() bool { return r.state(t, first.ID) == scheduler.StateEnded })
	rec := r.do(http.MethodPost, "/api/scans", `{"target":"a"}`, "")
	if rec.Code != http.StatusTooManyRequests || code(t, rec) != "job_recent" {
		t.Fatalf("a start joining the ended plan = %d %s, want 429 job_recent", rec.Code, rec.Body)
	}
	if after, err := strconv.Atoi(rec.Header().Get("Retry-After")); err != nil || after < 850 || after > 900 {
		t.Errorf("a start joining the ended plan: Retry-After %q, want the held proposal's end about 900 s ahead", rec.Header().Get("Retry-After"))
	}
	if n := len(r.store.All()); n != 1 {
		t.Errorf("the store holds %d records, want 1", n)
	}
}

// The start rows are unkeyed, so a Key the StartFunc sets would let the
// scheduler answer one request with another request's job.
func TestStartDropsTheStartFuncsKey(t *testing.T) {
	r := newRig(t, newFaultStore())
	keyed, err := jobhttp.BindStart(r.ex, wirefixture.StartRow, scanKind, scheduler.TriggerAPI, func(ctx context.Context, b wirefixture.ScanBody) (scheduler.Job[payload], error) {
		j, err := startScan(ctx, b)
		j.Key = &scheduler.Key{Credential: "s:alice", Row: wirefixture.StartRow, Key: "one-key-for-every-start"}
		return j, err
	})
	if err != nil {
		t.Fatal(err)
	}
	if r.api, err = httpwire.New(fixtureTable(t, r.ex), []httpwire.Binding{keyed, r.starts(t)[1]}, fixtureOptions(t)...); err != nil {
		t.Fatal(err)
	}
	a := r.start(t, `{"target":"a"}`)
	b := r.start(t, `{"target":"b"}`)
	if a.ID == b.ID || a.Scope != "target:a" || b.Scope != "target:b" {
		t.Errorf("two starts of scopes a and b answered %s %s and %s %s, want two jobs", a.ID, a.Scope, b.ID, b.Scope)
	}
	for _, rec := range r.store.All() {
		if rec.Key != nil {
			t.Errorf("record %s holds key %+v, want none", rec.ID, rec.Key)
		}
	}
}

// TestADuplicateStartIsRefusedAndTheKindsReadsHoldTheJob checks a resend of
// a scan start whose scope runs it, beside a batch of that scope, is refused
// job_running, and that the scan kind's jobs.list, then its jobs.history
// once it ends, holds the scan the first start answered.
func TestADuplicateStartIsRefusedAndTheKindsReadsHoldTheJob(t *testing.T) {
	r := newRig(t, newFaultStore())
	batch := r.startBatch(t, `{"target":"a","mode":"block"}`)
	started := r.start(t, `{"target":"a","mode":"block"}`)
	if rec := r.do(http.MethodPost, "/api/scans", `{"target":"a","mode":"block"}`, ""); code(t, rec) != "job_running" {
		t.Fatalf("a resend of the start = %d %s, want job_running", rec.Code, rec.Body)
	}
	live := decode[httpwire.List[jobhttp.Job]](t, r.do(http.MethodGet, "/api/jobs?kind=scan", "", ""))
	if len(live.Items) != 1 || live.Items[0].ID != started.ID {
		t.Errorf("jobs.list?kind=scan = %v, want the started job %s", ids(live.Items), started.ID)
	}
	r.unblock()
	eventually(t, "both jobs end", func() bool {
		return r.state(t, started.ID) == scheduler.StateEnded && r.state(t, batch.ID) == scheduler.StateEnded
	})
	ended := decode[httpwire.List[jobhttp.Ended]](t, r.do(http.MethodGet, "/api/jobs/ended/history?kind=scan", "", ""))
	if len(ended.Items) != 1 || ended.Items[0].ID != started.ID {
		t.Errorf("jobs.history?kind=scan = %+v, want the started job %s", ended.Items, started.ID)
	}
}

// TestStartFuncErrors checks a StartFunc's error answers the code of the
// scheduler sentinel or error type it carries, with jobhttp's text, and any
// other error, an *httpwire.Error of the row's union included,
// internal_error.
func TestStartFuncErrors(t *testing.T) {
	cases := []struct {
		name    string
		err     error
		status  int
		code    errcode.Code
		message string
	}{
		{"a wrapped sentinel", fmt.Errorf("no room: %w", scheduler.ErrQueueFull), http.StatusServiceUnavailable, "queue_full", "the job queue is full"},
		{"a wrapped RecentError", fmt.Errorf("fresh: %w", &scheduler.RecentError{Until: time.Now().Add(time.Hour)}), http.StatusTooManyRequests, "job_recent", "the job ran recently"},
		{"an *httpwire.Error of the row's union", &httpwire.Error{Code: "job_running", Message: "running"}, http.StatusInternalServerError, "internal_error", ""},
		{"an error carrying no sentinel", errors.New("no scan"), http.StatusInternalServerError, "internal_error", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, newFaultStore())
			leakRig(t, r, func(context.Context, wirefixture.ScanBody) (scheduler.Job[payload], error) {
				return scheduler.Job[payload]{}, tc.err
			})
			rec := r.do(http.MethodPost, "/api/scans", `{"target":"a"}`, "")
			env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
			if err != nil || rec.Code != tc.status || env.Code != tc.code || tc.message != "" && env.Message != tc.message {
				t.Errorf("a start whose StartFunc failed with %v = %d %s, want %d %s %q", tc.err, rec.Code, rec.Body, tc.status, tc.code, tc.message)
			}
		})
	}
}
