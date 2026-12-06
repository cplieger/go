package jobhttp_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/jobhttp"
	"github.com/cplieger/go/jobhttp/internal/wirefixture"
	"github.com/cplieger/go/scheduler/v3"
	"github.com/cplieger/go/scheduler/v3/memrecords"
)

func TestStartRow(t *testing.T) {
	ep := jobhttp.Start("scans.start", "/scans", wirefixture.Write, reflect.TypeFor[wirefixture.ScanBody]())
	want := httpwire.Endpoint{
		Name: "scans.start", Method: http.MethodPost, Path: "/scans", Access: wirefixture.Write,
		Request: reflect.TypeFor[wirefixture.ScanBody](), Response: reflect.TypeFor[jobhttp.Job](),
		Status: http.StatusAccepted, Keyed: true, Window: 24 * time.Hour,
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

func TestStartRefusesKeptUnderWindow(t *testing.T) {
	r := &rig{release: make(chan struct{})}
	for _, kept := range []time.Duration{0, time.Hour, jobhttp.StartWindow - time.Second} {
		spec := scanSpec(r)
		spec.Kept = kept
		ex := executorOf(t, spec)
		if _, err := jobhttp.BindStart(ex, wirefixture.StartRow, scanKind, scheduler.TriggerAPI, startScan); err == nil {
			t.Errorf("BindStart(a kind the executor keeps %v) answered no error, want a refusal: the key must outlive its window", kept)
		}
	}
	ex := executorOf(t, scanSpec(r))
	if _, err := jobhttp.BindStart(ex, wirefixture.StartRow, scanKind, scheduler.TriggerAPI, startScan); err != nil {
		t.Errorf("BindStart(a kind kept the window) = %v", err)
	}
	if _, err := jobhttp.BindStart(ex, wirefixture.BatchRow, batchKind, scheduler.TriggerAPI, startScan); err == nil {
		t.Error("BindStart(a kind the executor was not configured with) answered no error")
	}
}

func TestKeyedStartReplaysAfterCrash(t *testing.T) {
	store := memrecords.New()
	first := newRig(t, store)
	body := `{"target":"a","mode":"block"}`
	job := first.start(t, body, "k1")
	if job.ID == "" || job.Kind != string(scanKind) || job.Scope != "target:a" || job.Trigger != jobhttp.TriggerAPI {
		t.Fatalf("start answered %+v", job)
	}
	rec := first.record(t, job.ID)
	if rec.Key == nil || rec.Key.Row != wirefixture.StartRow || rec.Key.Key != "k1" || rec.Key.Credential != "s:alice" || rec.Key.Window != jobhttp.StartWindow {
		t.Fatalf("record key = %+v, want the start's slot with the row's window", rec.Key)
	}
	if !rec.Key.Until.Equal(rec.QueuedAt.Add(jobhttp.StartWindow)) {
		t.Errorf("key until %v, want queued at %v plus the window", rec.Key.Until, rec.QueuedAt)
	}
	if again := first.start(t, body, "k1"); again.ID != job.ID {
		t.Errorf("a resend in the same process answered %s, want %s", again.ID, job.ID)
	}

	first.stop()
	reopened := store.Crash()
	reopened.Reopen()
	second := newRig(t, reopened)
	again := second.start(t, body, "k1")
	if again.ID != job.ID {
		t.Fatalf("a resend after the crash answered job %s, want %s", again.ID, job.ID)
	}
	if again.State != scheduler.StateEnded || again.Result != jobhttp.ResultInterrupted {
		t.Errorf("a resend after the crash answered %s %s, want the stored interrupted job", again.State, again.Result)
	}
	if n := len(reopened.All()); n != 1 {
		t.Errorf("the store holds %d records after the resend, want 1", n)
	}
	if rec := second.do(http.MethodPost, "/api/scans", `{"target":"b"}`, "", "k1"); code(t, rec) != "idempotency_key_reused" {
		t.Errorf("another body under the key answered %d %s, want idempotency_key_reused", rec.Code, rec.Body)
	}
	other := second.start(t, body, "k2")
	if other.ID == job.ID {
		t.Error("another key answered the first job")
	}
	eventually(t, "the other key's job runs", func() bool { return second.state(t, other.ID) == scheduler.StateRunning })
	second.stop()
	if n := second.runCount(); n != 1 {
		t.Errorf("the second process ran %d jobs, want only the other key's", n)
	}
}

// TestStartAfterWindowStartsAgain is held red until scheduler/v3's
// Records.Insert and ByKey treat a key past its Until as absent.
func TestStartAfterWindowStartsAgain(t *testing.T) {
	ctx := t.Context()
	store := memrecords.New()
	old, _, err := store.Insert(ctx, scheduler.Record{ID: "old", Kind: scanKind, Scope: "target:a", Trigger: scheduler.TriggerAPI, Owner: "s:alice", State: scheduler.StateQueued},
		&scheduler.Key{Credential: "s:alice", Row: wirefixture.StartRow, Key: "k1", Window: time.Nanosecond})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.End(ctx, old.ID, scheduler.End{Result: scheduler.ResultOK}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Millisecond)
	r := newRig(t, store)
	job := r.start(t, `{"target":"b","mode":"block"}`, "k1")
	if job.ID == string(old.ID) {
		t.Errorf("a start past the key's window answered job %s, want a new job: the old key is gone", job.ID)
	}
}

// keptStore is the app's IdempotencyStore in these tests: it keeps what
// it is handed and records each call.
type keptStore struct {
	kept         map[httpwire.IdempotencyKey]httpwire.KeptAnswer
	loads, saves []httpwire.IdempotencyKey
	mu           sync.Mutex
}

func newKeptStore() *keptStore {
	return &keptStore{kept: map[httpwire.IdempotencyKey]httpwire.KeptAnswer{}}
}

func (s *keptStore) Load(_ context.Context, k httpwire.IdempotencyKey) (httpwire.KeptAnswer, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loads = append(s.loads, k)
	a, ok := s.kept[k]
	return a, ok, nil
}

func (s *keptStore) Save(_ context.Context, k httpwire.IdempotencyKey, a httpwire.KeptAnswer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saves = append(s.saves, k)
	s.kept[k] = a
	return nil
}

// TestKeysFailsClosedOnAKeptWakeNamingNoJob gives Load kept jobs.wake
// answers whose body names no job: none replays, so the row runs live.
func TestKeysFailsClosedOnAKeptWakeNamingNoJob(t *testing.T) {
	ctx := t.Context()
	others := newKeptStore()
	keys := keysWith(t, executorOver(t, memrecords.New()), isAdmin, canRead, others)
	for i, a := range []httpwire.KeptAnswer{
		{Status: http.StatusOK, ContentType: "application/json", Body: []byte(`{"state":"ended"}`)},
		{Status: http.StatusNotFound, ContentType: "application/json", Body: []byte(`{"error":{"code":"job_unknown"}}`)},
		{Status: http.StatusOK, Oversize: true},
		{Status: http.StatusOK, Body: []byte("not json")},
	} {
		k := httpwire.IdempotencyKey{Credential: "s:alice", Row: jobhttp.RowWake, Key: "w" + strconv.Itoa(i)}
		others.kept[k] = a
		if _, ok, err := keys.Load(ctx, k); ok || err != nil {
			t.Errorf("Load(a kept wake %d %q oversize %v) = %v, %v, want no answer", a.Status, a.Body, a.Oversize, ok, err)
		}
	}
}

func TestKeysRoutesStartRowsToRecords(t *testing.T) {
	ctx := t.Context()
	store := memrecords.New()
	others := newKeptStore()
	keys, err := jobhttp.Keys(executorOver(t, store), isAdmin, canRead, others, "scans.start", "imports.start")
	if err != nil {
		t.Fatal(err)
	}
	fp := [32]byte{7}
	stored, _, err := store.Insert(ctx, scheduler.Record{ID: "j1", Kind: scanKind, Scope: "target:a", Trigger: scheduler.TriggerAPI, Owner: "s:alice", State: scheduler.StateQueued},
		&scheduler.Key{Credential: "s:alice", Row: "scans.start", Key: "k1", Fingerprint: fp, Window: jobhttp.StartWindow})
	if err != nil {
		t.Fatal(err)
	}

	kept, ok, err := keys.Load(ctx, httpwire.IdempotencyKey{Credential: "s:alice", Row: "scans.start", Key: "k1"})
	if err != nil || !ok {
		t.Fatalf("Load(a stored start key) = %v, %v", ok, err)
	}
	if kept.Status != http.StatusAccepted || kept.Fingerprint != fp || !kept.Expires.Equal(stored.Key.Until) || kept.ContentType != "application/json" || kept.Oversize {
		t.Errorf("Load answered %+v, want a 202 of the record's fingerprint until its key's Until", kept)
	}
	var job jobhttp.Job
	if err := json.Unmarshal(kept.Body, &job); err != nil || job.ID != "j1" || job.State != scheduler.StateQueued {
		t.Errorf("Load's body = %s (%v), want the stored job", kept.Body, err)
	}
	if len(others.saves) != 0 {
		t.Errorf("a key the record holds was saved to the other store: %+v", others.saves)
	}
	if err := keys.Save(ctx, httpwire.IdempotencyKey{Credential: "s:alice", Row: "scans.start", Key: "k1"}, httpwire.KeptAnswer{}); err != nil || len(others.saves) != 0 {
		t.Errorf("Save(a key the record holds) = %v with saves %+v, want nil and none: the record holds it", err, others.saves)
	}
	for _, k := range []httpwire.IdempotencyKey{
		{Credential: "s:bob", Row: "scans.start", Key: "k1"},
		{Credential: "s:alice", Row: "imports.start", Key: "k1"},
		{Credential: "s:alice", Row: "scans.start", Key: "k2"},
	} {
		if _, ok, err := keys.Load(ctx, k); ok || err != nil {
			t.Errorf("Load(%+v) = %v, %v, want no answer", k, ok, err)
		}
	}
	if !slices.Contains(others.loads, httpwire.IdempotencyKey{Credential: "s:alice", Row: "scans.start", Key: "k2"}) {
		t.Errorf("a start key no record holds was not read from the other store: %+v", others.loads)
	}

	unheld := httpwire.IdempotencyKey{Credential: "s:alice", Row: "scans.start", Key: "k3"}
	if err := keys.Save(ctx, unheld, httpwire.KeptAnswer{Status: http.StatusInternalServerError, Fingerprint: fp}); err != nil {
		t.Fatalf("Save(a start's kept refusal) = %v", err)
	}
	if kept, ok, err := keys.Load(ctx, unheld); !ok || err != nil || kept.Fingerprint != fp {
		t.Errorf("Load(a start's kept refusal) = %+v, %v, %v, want the other store's answer", kept, ok, err)
	}

	other := httpwire.IdempotencyKey{Credential: "s:alice", Row: "settings.save", Key: "k1"}
	if err := keys.Save(ctx, other, httpwire.KeptAnswer{Status: 201}); err != nil {
		t.Errorf("Save(another row) = %v", err)
	}
	if kept, ok, err := keys.Load(ctx, other); !ok || err != nil || kept.Status != 201 {
		t.Errorf("Load(another row) = %+v, %v, %v, want the other store's answer", kept, ok, err)
	}
	if !slices.Contains(others.saves, other) || !slices.Contains(others.saves, unheld) {
		t.Errorf("the other store got saves %+v, want %+v and %+v", others.saves, unheld, other)
	}

	store.Fail(memrecords.OpByKey, errDisk)
	if _, _, err := keys.Load(ctx, httpwire.IdempotencyKey{Credential: "s:alice", Row: "scans.start", Key: "k1"}); err == nil {
		t.Error("Load over a failing store answered no error")
	}
}

func TestStartOfALiveScopeAnswersJobRunning(t *testing.T) {
	r := newRig(t, memrecords.New())
	running := r.start(t, `{"target":"fresh","mode":"block"}`, "k1")
	eventually(t, "the fresh scan runs", func() bool { return r.state(t, running.ID) == scheduler.StateRunning })
	r.start(t, `{"target":"b","mode":"block"}`, "k2")
	for _, c := range []struct{ what, body, key string }{
		{"a queued scope", `{"target":"b","mode":"block"}`, "k3"},
		{"a scope running inside its Fresh window", `{"target":"fresh","mode":"block"}`, "k4"},
	} {
		// job_running is NoEffect, so the resend is refused again, not replayed.
		for _, send := range []string{"start", "resend"} {
			rec := r.do(http.MethodPost, "/api/scans", c.body, "", c.key)
			if rec.Code != http.StatusConflict || code(t, rec) != "job_running" {
				t.Errorf("a %s of %s = %d %s, want 409 job_running", send, c.what, rec.Code, rec.Body)
			}
		}
	}
	if n := len(r.store.All()); n != 2 {
		t.Errorf("the store holds %d records, want the 2 started jobs only", n)
	}
}

// Held red until scheduler/v3 stops queueing a follow-up behind a running scope.
func TestStartOfAScopeRunningOutsideItsFreshWindowAnswersJobRunning(t *testing.T) {
	r := newRig(t, memrecords.New())
	running := r.start(t, `{"target":"a","mode":"block"}`, "k1")
	eventually(t, "the scan runs", func() bool { return r.state(t, running.ID) == scheduler.StateRunning })
	if rec := r.do(http.MethodPost, "/api/scans", `{"target":"a","mode":"block"}`, "", "k2"); rec.Code != http.StatusConflict || code(t, rec) != "job_running" {
		t.Errorf("a start of a scope running outside its Fresh window = %d %s, want 409 job_running", rec.Code, rec.Body)
	}
	if n := len(r.store.All()); n != 1 {
		t.Errorf("the store holds %d records after a start of the running scope, want 1", n)
	}
}

// forgetful is an IdempotencyStore that keeps nothing, as two API
// instances that both miss Load at once see it.
type forgetful struct{}

func (forgetful) Load(context.Context, httpwire.IdempotencyKey) (httpwire.KeptAnswer, bool, error) {
	return httpwire.KeptAnswer{}, false, nil
}

func (forgetful) Save(context.Context, httpwire.IdempotencyKey, httpwire.KeptAnswer) error {
	return nil
}

// A resend that reaches the executor is answered from the record its key
// wrote: the scheduler's Joined then means a replay, which answers 202.
func TestStartResendPastTheStoreAnswersItsJob(t *testing.T) {
	r := newRig(t, memrecords.New())
	table, err := wirefixture.Table()
	if err != nil {
		t.Fatal(err)
	}
	if r.api, err = httpwire.New(table, append(bindings(t, r.ex), r.starts(t)...), fixtureOptions(t, forgetful{})...); err != nil {
		t.Fatal(err)
	}
	running := r.start(t, `{"target":"a","mode":"block"}`, "k1")
	eventually(t, "the scan runs", func() bool { return r.state(t, running.ID) == scheduler.StateRunning })
	queued := r.start(t, `{"target":"b","mode":"block"}`, "k2")
	for _, j := range []jobhttp.Job{running, queued} {
		body := `{"target":"` + strings.TrimPrefix(j.Scope, "target:") + `","mode":"block"}`
		key := map[string]string{running.ID: "k1", queued.ID: "k2"}[j.ID]
		if again := r.start(t, body, key); again.ID != j.ID {
			t.Errorf("a resend of %s's start answered job %s, want it", j.State, again.ID)
		}
	}
	if n := len(r.store.All()); n != 2 {
		t.Errorf("the store holds %d records, want 2", n)
	}
}

// getFails is a Records whose reads by id fail while its writes succeed.
type getFails struct{ *memrecords.Store }

func (getFails) Get(context.Context, scheduler.ID) (scheduler.Record, bool, error) {
	return scheduler.Record{}, false, errors.New("get down")
}

func TestStartAnswersTheAdmittedJobWithoutARead(t *testing.T) {
	store := memrecords.New()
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
	table, err := wirefixture.Table()
	if err != nil {
		t.Fatal(err)
	}
	if r.api, err = httpwire.New(table, append(bindings(t, ex), scan, batch), fixtureOptions(t, fixtureKeys(t, ex))...); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"k1", "k1"} {
		rec := r.do(http.MethodPost, "/api/scans", `{"target":"a","mode":"block"}`, "", key)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("a start (key %s) whose record read fails = %d %s, want 202 with the admitted job", key, rec.Code, rec.Body)
		}
		job := decode[jobhttp.Job](t, rec)
		all := store.All()
		if len(all) != 1 || job.ID != string(all[0].ID) || !job.QueuedAt.Equal(all[0].QueuedAt) || job.Scope != "target:a" {
			t.Errorf("start answered %+v, want the one stored record %+v", job, all)
		}
	}
}

// An answer httpwire kept with no body, past its MaxAnswer, is replayed as
// idempotency_answer_too_large even when a record holds its key.
func TestKeysKeepsAnOversizeStart(t *testing.T) {
	ctx := t.Context()
	store := memrecords.New()
	keys, err := jobhttp.Keys(executorOver(t, store), isAdmin, canRead, newKeptStore(), "scans.start")
	if err != nil {
		t.Fatal(err)
	}
	fp := [32]byte{9}
	if _, _, err := store.Insert(ctx, scheduler.Record{ID: "j1", Kind: scanKind, Scope: "target:a", Trigger: scheduler.TriggerAPI, Owner: "s:alice", State: scheduler.StateQueued},
		&scheduler.Key{Credential: "s:alice", Row: "scans.start", Key: "k1", Fingerprint: fp, Window: jobhttp.StartWindow}); err != nil {
		t.Fatal(err)
	}
	k := httpwire.IdempotencyKey{Credential: "s:alice", Row: "scans.start", Key: "k1"}
	until := time.Now().Add(time.Hour)
	if err := keys.Save(ctx, k, httpwire.KeptAnswer{Status: http.StatusAccepted, Fingerprint: fp, Expires: until, Oversize: true}); err != nil {
		t.Fatalf("Save(an oversize start) = %v", err)
	}
	kept, ok, err := keys.Load(ctx, k)
	if err != nil || !ok || !kept.Oversize || kept.Body != nil || kept.Fingerprint != fp {
		t.Errorf("Load(an oversize start) = %+v, %v, %v, want the kept oversize answer", kept, ok, err)
	}
}

// waitingRecords and waitingStore answer only when the call's context ends.
type waitingRecords struct{ *memrecords.Store }

func (waitingRecords) ByKey(ctx context.Context, _, _, _ string) (scheduler.Record, bool, error) {
	<-ctx.Done()
	return scheduler.Record{}, false, ctx.Err()
}

type waitingStore struct{}

func (waitingStore) Load(ctx context.Context, _ httpwire.IdempotencyKey) (httpwire.KeptAnswer, bool, error) {
	<-ctx.Done()
	return httpwire.KeptAnswer{}, false, ctx.Err()
}

func (waitingStore) Save(ctx context.Context, _ httpwire.IdempotencyKey, _ httpwire.KeptAnswer) error {
	<-ctx.Done()
	return ctx.Err()
}

// httpwire saves an answer under a context that never ends, so a store that
// waits for its context must still give the slot back.
func TestKeysSaveEndsOnAWaitingStore(t *testing.T) {
	keys, err := jobhttp.Keys(executorOver(t, waitingRecords{memrecords.New()}), isAdmin, canRead, waitingStore{}, "scans.start")
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []httpwire.IdempotencyKey{
		{Credential: "s:alice", Row: "scans.start", Key: "k1"},
		{Credential: "s:alice", Row: "settings.save", Key: "k1"},
	} {
		synctest.Test(t, func(t *testing.T) {
			err := keys.Save(t.Context(), k, httpwire.KeptAnswer{Status: http.StatusAccepted})
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("Save(%s) over a waiting store = %v, want context.DeadlineExceeded", k.Row, err)
			}
		})
	}
}

// A body the row's schema accepts can still ask for a job the kind
// refuses: a scope outside the scheduler's grammar, or more items than
// MaxItems. That is the caller's body, so it answers 400 bad_body.
func TestStartOutsideTheKindAnswersBadBody(t *testing.T) {
	r := newRig(t, memrecords.New())
	for _, c := range []struct{ what, path, body string }{
		{"a scope outside the grammar", "/api/scans", `{"target":"MARKER"}`},
		{"more items than MaxItems", "/api/batches", `{"target":"a","mode":"many"}`},
	} {
		rec := r.do(http.MethodPost, c.path, c.body, "", "k-"+c.path)
		if rec.Code != http.StatusBadRequest || code(t, rec) != "bad_body" {
			t.Errorf("a start asking %s = %d %s, want 400 bad_body", c.what, rec.Code, rec.Body)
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
	store := memrecords.New()
	r := &rig{t: t, store: store, release: make(chan struct{})}
	plan := scheduler.KindSpec[payload]{
		Kind: "plan", Slot: "plan", Kept: jobhttp.StartWindow, Proposes: true, Fresh: fresh,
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
	table, err := wirefixture.Table()
	if err != nil {
		t.Fatal(err)
	}
	if r.api, err = httpwire.New(table, append(bindings(t, ex), start, batch), fixtureOptions(t, fixtureKeys(t, ex))...); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestStartJoiningAnEndedJobInsideFreshAnswersJobRecent(t *testing.T) {
	r := newPlanRig(t, func(string) time.Duration { return time.Hour })
	store := r.store
	first := r.start(t, `{"target":"a"}`, "k1")
	eventually(t, "the plan ends", func() bool { return r.state(t, first.ID) == scheduler.StateEnded })
	// job_recent is NoEffect, so the resend is refused again, not replayed.
	for _, send := range []string{"start", "resend"} {
		rec := r.do(http.MethodPost, "/api/scans", `{"target":"a"}`, "", "k2")
		if rec.Code != http.StatusTooManyRequests || code(t, rec) != "job_recent" {
			t.Fatalf("a %s joining the ended plan = %d %s, want 429 job_recent", send, rec.Code, rec.Body)
		}
		if after, err := strconv.Atoi(rec.Header().Get("Retry-After")); err != nil || after < 3500 || after > 3600 {
			t.Errorf("a %s joining the ended plan: Retry-After %q, want the window's end about an hour ahead", send, rec.Header().Get("Retry-After"))
		}
	}
	if again := r.start(t, `{"target":"a"}`, "k1"); again.ID != first.ID {
		t.Errorf("a replay of the first key answered job %s, want %s", again.ID, first.ID)
	}
	if n := len(store.All()); n != 1 {
		t.Errorf("the store holds %d records, want 1", n)
	}
}

// Held red until scheduler/v3's Joined answer says when the join of an
// ended job stops (v3 ask 6): the plan's held proposal joins for 15 minutes.
func TestStartJoiningAnEndedProposalWithoutFreshAnswersJobRecent(t *testing.T) {
	r := newPlanRig(t, nil)
	first := r.start(t, `{"target":"a"}`, "k1")
	eventually(t, "the plan ends", func() bool { return r.state(t, first.ID) == scheduler.StateEnded })
	rec := r.do(http.MethodPost, "/api/scans", `{"target":"a"}`, "", "k2")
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
