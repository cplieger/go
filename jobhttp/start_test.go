package jobhttp_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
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
		Status: http.StatusAccepted, Keyed: true, Window: 24 * time.Hour, MaxKept: 1000, Result: "jobs.list",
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

func TestStartRefusesKeptZero(t *testing.T) {
	r := &rig{release: make(chan struct{})}
	spec := scanSpec(r)
	spec.Kept = 0
	ex, err := scheduler.NewExecutor(scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{spec}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := jobhttp.BindStart(ex, memrecords.New(), wirefixture.StartRow, spec, scheduler.TriggerAPI, startScan); err == nil {
		t.Error("BindStart(a kind with Kept 0) answered no error")
	}
	spec.Kept = time.Hour
	if _, err := jobhttp.BindStart(ex, memrecords.New(), wirefixture.StartRow, spec, scheduler.TriggerAPI, startScan); err != nil {
		t.Errorf("BindStart(a kind kept an hour) = %v", err)
	}
	if _, err := jobhttp.BindStart(ex, nil, wirefixture.StartRow, spec, scheduler.TriggerAPI, startScan); err == nil {
		t.Error("BindStart(no records) answered no error")
	}
}

func TestKeyedStartReplaysAfterCrash(t *testing.T) {
	store := memrecords.New()
	first := newRig(t, store)
	body := `{"target":"a","mode":"block"}`
	job := first.start(t, body, "k1")
	if job.ID == "" || job.Kind != string(scanKind) || job.Scope != "target:a" || job.Trigger != string(scheduler.TriggerAPI) {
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
	if again.State != scheduler.StateEnded || again.Result != string(scheduler.ResultInterrupted) {
		t.Errorf("a resend after the crash answered %s %s, want the stored interrupted job", again.State, again.Result)
	}
	if n := len(reopened.All()); n != 1 {
		t.Errorf("the store holds %d records after the resend, want 1", n)
	}
	time.Sleep(20 * time.Millisecond)
	if n := second.runCount(); n != 0 {
		t.Errorf("the resend ran the job %d times, want 0", n)
	}
	if rec := second.do(http.MethodPost, "/api/scans", `{"target":"b"}`, "", "k1"); code(t, rec) != "idempotency_key_reused" {
		t.Errorf("another body under the key answered %d %s, want idempotency_key_reused", rec.Code, rec.Body)
	}
	other := second.start(t, body, "k2")
	if other.ID == job.ID {
		t.Error("another key answered the first job")
	}
}

// keptStore records what Keys hands it.
type keptStore struct {
	loads, saves []httpwire.IdempotencyKey
}

func (s *keptStore) Load(_ context.Context, k httpwire.IdempotencyKey) (httpwire.KeptAnswer, bool, error) {
	s.loads = append(s.loads, k)
	return httpwire.KeptAnswer{Status: 201}, true, nil
}

func (s *keptStore) Save(_ context.Context, k httpwire.IdempotencyKey, _ httpwire.KeptAnswer) error {
	s.saves = append(s.saves, k)
	return nil
}

func TestKeysRoutesStartRowsToRecords(t *testing.T) {
	ctx := context.Background()
	store := memrecords.New()
	others := &keptStore{}
	keys := jobhttp.Keys(store, others, "scans.start", "imports.start")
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
	for _, k := range []httpwire.IdempotencyKey{
		{Credential: "s:bob", Row: "scans.start", Key: "k1"},
		{Credential: "s:alice", Row: "imports.start", Key: "k1"},
		{Credential: "s:alice", Row: "scans.start", Key: "k2"},
	} {
		if _, ok, err := keys.Load(ctx, k); ok || err != nil {
			t.Errorf("Load(%+v) = %v, %v, want no answer", k, ok, err)
		}
	}
	if err := keys.Save(ctx, httpwire.IdempotencyKey{Credential: "s:alice", Row: "scans.start", Key: "k3"}, httpwire.KeptAnswer{}); err != nil {
		t.Errorf("Save(a start key) = %v, want nil: the record holds it", err)
	}
	if len(others.loads)+len(others.saves) != 0 {
		t.Errorf("start rows reached the other store: %+v %+v", others.loads, others.saves)
	}

	other := httpwire.IdempotencyKey{Credential: "s:alice", Row: "settings.save", Key: "k1"}
	if kept, ok, err := keys.Load(ctx, other); !ok || err != nil || kept.Status != 201 {
		t.Errorf("Load(another row) = %+v, %v, %v, want the other store's answer", kept, ok, err)
	}
	if err := keys.Save(ctx, other, httpwire.KeptAnswer{}); err != nil {
		t.Errorf("Save(another row) = %v", err)
	}
	if len(others.loads) != 1 || len(others.saves) != 1 || others.loads[0] != other || others.saves[0] != other {
		t.Errorf("the other store got loads %+v and saves %+v, want one of each for %+v", others.loads, others.saves, other)
	}

	store.Fail(memrecords.OpByKey, errDisk)
	if _, _, err := keys.Load(ctx, httpwire.IdempotencyKey{Credential: "s:alice", Row: "scans.start", Key: "k1"}); err == nil {
		t.Error("Load over a failing store answered no error")
	}

	bare := jobhttp.Keys(store, nil, "scans.start")
	if _, ok, err := bare.Load(ctx, other); ok || err != nil {
		t.Errorf("Load(another row, no other store) = %v, %v, want no answer", ok, err)
	}
	if err := bare.Save(ctx, other, httpwire.KeptAnswer{}); err == nil {
		t.Error("Save(another row, no other store) answered no error")
	}
}
