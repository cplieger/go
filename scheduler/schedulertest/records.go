// Package schedulertest holds the contracts a scheduler.Records keeps, as
// tests an implementation's own tests call: Records, and EndIn for its
// own-commit end.
package schedulertest

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/scheduler/v3"
)

// Records runs the Records contract against the stores open answers, one
// new empty store per case. Cases that read the store's clock run inside a
// synctest bubble, so open is called there and the store's own clock is the
// bubble's. prune deletes, through the store's own pruning, every ended
// record of a store open answered, as once each kind's Kept and each key's
// Until have passed; nil is a store that deletes no record.
func Records(t *testing.T, open func() scheduler.Records, prune func(scheduler.Records)) {
	t.Helper()
	t.Run("insert then get", func(t *testing.T) { insertThenGet(t, open()) })
	t.Run("a keyed resend answers the stored record", func(t *testing.T) { keyedResend(t, open()) })
	t.Run("a keyed resend under another fingerprint answers the held record", func(t *testing.T) {
		keyedResendOtherFingerprint(t, open())
	})
	t.Run("a key past its Until is absent", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) { keyExpires(t, open()) })
	})
	t.Run("put writes at the stored rev plus one", func(t *testing.T) { putNextRev(t, open()) })
	t.Run("put keeps a dismissed line skipped", func(t *testing.T) { putKeepsDismissed(t, open()) })
	t.Run("the store stamps the record's times", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) { storeStamps(t, open()) })
	})
	t.Run("end writes once", func(t *testing.T) { endOnce(t, open()) })
	t.Run("an ended record takes no put", func(t *testing.T) { putAfterEnd(t, open()) })
	t.Run("dismiss", func(t *testing.T) { dismiss(t, open) })
	t.Run("live", func(t *testing.T) { synctest.Test(t, func(t *testing.T) { live(t, open()) }) })
	t.Run("history pages newest first", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) { history(t, open) })
	})
	t.Run("last ends answer every scope", func(t *testing.T) { synctest.Test(t, func(t *testing.T) { lastEnds(t, open()) }) })
	t.Run("last ends keep to their bound", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) { lastEndsBound(t, open()) })
	})
	t.Run("the bound drops the lesser scope of ends at one instant", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) { lastEndsBoundTie(t, open()) })
	})
	t.Run("each scope answers the end Supersedes puts last", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) { lastEndsSupersedes(t, open()) })
	})
	t.Run("a scope whose only record Prune removed still answers its end", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) { prunedLastEnd(t, open(), prune) })
	})
}

// The values the cases share.
const (
	credential = "cred"
	row        = "scan.start"
	phaseFetch = scheduler.Phase("fetch")
	rejected   = "arr_rejected"
	unknownID  = scheduler.ID("000000000000000000000000000003e7")

	// The two kinds the cases use.
	kindScan    = scheduler.Kind("scan")
	kindRefresh = scheduler.Kind("refresh")
	// kindNeverRan names no record in any case.
	kindNeverRan = scheduler.Kind("never_ran")
)

// onlyScan and onlyRefresh are the one-kind History queries.
var (
	onlyScan    = []scheduler.Kind{kindScan}
	onlyRefresh = []scheduler.Kind{kindRefresh}
)

// fixture builds records with distinct IDs.
type fixture struct {
	t *testing.T
	r scheduler.Records
	n int
}

func (f *fixture) record(kind scheduler.Kind, scope string) *scheduler.Record {
	f.n++
	return &scheduler.Record{
		ID:      scheduler.ID(fmt.Sprintf("%032x", f.n)),
		Kind:    kind,
		Scope:   scope,
		Trigger: scheduler.TriggerAPI,
		Owner:   "owner",
		State:   scheduler.StateQueued,
		Phase:   scheduler.PhaseQueued,
		Payload: json.RawMessage(fmt.Sprintf(`{"n":%d}`, f.n)),
		Rev:     1,
	}
}

// insert writes a new record and fails the test unless it is new.
func (f *fixture) insert(r *scheduler.Record, key *scheduler.Key) *scheduler.Record {
	f.t.Helper()
	got, replayed, err := f.r.Insert(f.t.Context(), *r, key)
	if err != nil || replayed {
		f.t.Fatalf("Insert(%s) = replayed %v, %v; want a new record", r.ID, replayed, err)
	}
	return &got
}

// start writes a copy of r moved to running.
func (f *fixture) start(r *scheduler.Record) *scheduler.Record {
	f.t.Helper()
	n := *r
	n.State, n.Phase, n.StartedAt = scheduler.StateRunning, scheduler.PhaseStarted, time.Now()
	f.put(&n)
	return f.get(n.ID)
}

func (f *fixture) put(r *scheduler.Record) {
	f.t.Helper()
	if err := f.r.Put(f.t.Context(), *r); err != nil {
		f.t.Fatalf("Put(%s rev %d) = %v", r.ID, r.Rev, err)
	}
}

func (f *fixture) end(id scheduler.ID, e scheduler.End) *scheduler.Record {
	f.t.Helper()
	got, err := f.r.End(f.t.Context(), id, e)
	if err != nil {
		f.t.Fatalf("End(%s) = %v", id, err)
	}
	return &got
}

func (f *fixture) get(id scheduler.ID) *scheduler.Record {
	f.t.Helper()
	got, ok, err := f.r.Get(f.t.Context(), id)
	if err != nil || !ok {
		f.t.Fatalf("Get(%s) = found %v, %v; want the record", id, ok, err)
	}
	return &got
}

// ran inserts, starts and ends one job of kind and scope.
func (f *fixture) ran(kind scheduler.Kind, scope string, res scheduler.Result) *scheduler.Record {
	f.t.Helper()
	r := f.start(f.insert(f.record(kind, scope), nil))
	return f.end(r.ID, scheduler.End{Result: res})
}

func insertThenGet(t *testing.T, r scheduler.Records) {
	f := &fixture{t: t, r: r}
	want := f.record(kindScan, "source:a")
	got := f.insert(want, nil)
	if got.ID != want.ID || got.State != scheduler.StateQueued || got.QueuedAt.IsZero() {
		t.Errorf("Insert answered id %s state %q queued at %v; want id %s, queued, a queued time",
			got.ID, got.State, got.QueuedAt, want.ID)
	}
	stored := f.get(want.ID)
	if stored.Kind != want.Kind || stored.Scope != want.Scope || stored.Owner != want.Owner ||
		stored.Trigger != want.Trigger || string(stored.Payload) != string(want.Payload) || stored.Key != nil {
		t.Errorf("Get = %+v; want the inserted kind, scope, owner, trigger and payload, no key", stored)
	}
	if _, ok, err := r.Get(t.Context(), unknownID); ok || err != nil {
		t.Errorf("Get(an unknown id) = found %v, %v; want not found, nil", ok, err)
	}
}

func keyedResend(t *testing.T, r scheduler.Records) {
	f := &fixture{t: t, r: r}
	key := &scheduler.Key{
		Credential: credential, Row: row, Key: "k1", Fingerprint: [32]byte{1}, Window: 24 * time.Hour,
		Until: time.Now().Add(-time.Hour),
	}
	sent := f.record(kindScan, "")
	sent.QueuedAt = key.Until
	first := f.insert(sent, key)
	stored := f.get(first.ID)
	if stored.Key == nil || first.Key == nil {
		t.Fatalf("Insert answered key %+v and stored key %+v, want the insert's in both", first.Key, stored.Key)
	}
	until := stored.QueuedAt.Add(key.Window)
	if !first.Key.Until.Equal(until) || !stored.Key.Until.Equal(until) {
		t.Errorf("the key's Until = %v answered, %v stored, want %v: the stored QueuedAt plus the window, not the sent %v",
			first.Key.Until, stored.Key.Until, until, key.Until)
	}
	held, want := *stored.Key, *key
	held.Until, want.Until = time.Time{}, time.Time{}
	if held != want {
		t.Errorf("the stored key = %+v, want %+v", held, want)
	}

	resend := f.record(kindScan, "")
	got, replayed, err := r.Insert(t.Context(), *resend, key)
	if err != nil || !replayed || got.ID != first.ID {
		t.Errorf("a resend with the same key = id %s replayed %v, %v; want id %s, true, nil", got.ID, replayed, err, first.ID)
	}
	if _, ok, _ := r.Get(t.Context(), resend.ID); ok {
		t.Error("a resend wrote its own record, want none")
	}

	byKey(t, r, first.ID)
}

// keyedResendOtherFingerprint resends a held key for another request: the
// store answers the held record and writes nothing, since the executor, not
// the store, compares the fingerprint.
func keyedResendOtherFingerprint(t *testing.T, r scheduler.Records) {
	f := &fixture{t: t, r: r}
	key := &scheduler.Key{Credential: credential, Row: row, Key: "k1", Fingerprint: [32]byte{1}, Window: 24 * time.Hour}
	first := f.insert(f.record(kindScan, ""), key)

	other := *key
	other.Fingerprint = [32]byte{2}
	resend := f.record(kindScan, "")
	got, replayed, err := r.Insert(t.Context(), *resend, &other)
	if err != nil || !replayed || got.ID != first.ID {
		t.Errorf("a resend under another fingerprint = id %s replayed %v, %v; want id %s, true, nil", got.ID, replayed, err, first.ID)
	}
	if got.Key == nil || got.Key.Fingerprint != key.Fingerprint {
		t.Errorf("the answered key = %+v, want the held one's fingerprint %x", got.Key, key.Fingerprint)
	}
	if _, ok, _ := r.Get(t.Context(), resend.ID); ok {
		t.Error("a resend under another fingerprint wrote its own record, want none")
	}
	held, ok, err := r.ByKey(t.Context(), credential, row, "k1")
	if err != nil || !ok || held.ID != first.ID || held.Key == nil || held.Key.Fingerprint != key.Fingerprint {
		t.Errorf("ByKey = id %s key %+v found %v, %v; want id %s under the held fingerprint", held.ID, held.Key, ok, err, first.ID)
	}
}

// keyExpires inserts under a one-minute window, waits past its Until, and
// wants ByKey to answer false and Insert to write a new record.
func keyExpires(t *testing.T, r scheduler.Records) {
	f := &fixture{t: t, r: r}
	key := &scheduler.Key{Credential: credential, Row: row, Key: "k1", Window: time.Minute}
	first := f.insert(f.record(kindScan, ""), key)
	time.Sleep(2 * time.Minute)
	if got, ok, err := r.ByKey(t.Context(), credential, row, "k1"); ok || err != nil {
		t.Errorf("ByKey past the key's Until = id %s found %v, %v; want not found, nil", got.ID, ok, err)
	}
	again := f.insert(f.record(kindScan, ""), key)
	if again.ID == first.ID {
		t.Errorf("Insert past the key's Until answered the old record %s, want a new one", first.ID)
	}
}

func byKey(t *testing.T, r scheduler.Records, id scheduler.ID) {
	t.Helper()
	if got, ok, err := r.ByKey(t.Context(), credential, row, "k1"); err != nil || !ok || got.ID != id {
		t.Errorf("ByKey = id %s found %v, %v; want id %s", got.ID, ok, err, id)
	}
	for name, k := range map[string][3]string{
		"another credential": {"other", row, "k1"},
		"another row":        {credential, "refresh.start", "k1"},
		"another key":        {credential, row, "k2"},
	} {
		if _, ok, err := r.ByKey(t.Context(), k[0], k[1], k[2]); ok || err != nil {
			t.Errorf("ByKey with %s = found %v, %v; want not found, nil", name, ok, err)
		}
	}
}

// putNextRev sends the same, an older and a far newer Rev: each Put lands
// and the stored Rev moves by one.
func putNextRev(t *testing.T, r scheduler.Records) {
	f := &fixture{t: t, r: r}
	queued := f.insert(f.record(kindScan, ""), nil)
	rec := f.start(queued)
	if rec.State != scheduler.StateRunning || rec.Phase != scheduler.PhaseStarted || rec.StartedAt.IsZero() {
		t.Errorf("after a Put: state %q phase %q started %v; want running, started, a start time",
			rec.State, rec.Phase, rec.StartedAt)
	}
	if rec.Rev != queued.Rev+1 {
		t.Errorf("Rev after the first Put = %d, want %d", rec.Rev, queued.Rev+1)
	}

	for _, c := range []struct {
		name  string
		phase scheduler.Phase
		rev   uint64
	}{
		{name: "the same", phase: "same", rev: rec.Rev},
		{name: "an older", phase: "older", rev: rec.Rev - 1},
		{name: "a far newer", phase: "newer", rev: rec.Rev + 100},
	} {
		before := f.get(rec.ID)
		sent := *before
		sent.Phase, sent.Rev = c.phase, c.rev
		f.put(&sent)
		if got := f.get(rec.ID); got.Phase != c.phase || got.Rev != before.Rev+1 {
			t.Errorf("after a Put of %s Rev: phase %q rev %d; want %q at rev %d", c.name, got.Phase, got.Rev, c.phase, before.Rev+1)
		}
	}

	next := *f.get(rec.ID)
	next.Phase = phaseFetch
	next.Phases = []scheduler.PhaseAt{{Phase: scheduler.PhaseStarted, At: rec.StartedAt}, {Phase: phaseFetch, At: time.Now()}}
	next.Step = struct{ N, Of int }{1, 3}
	next.Proposal = "proposal"
	f.put(&next)
	got := f.get(rec.ID)
	if got.Phase != phaseFetch || got.Step.N != 1 || got.Step.Of != 3 || len(got.Phases) != 2 || got.Phases[1].Phase != phaseFetch {
		t.Errorf("after a phase Put: phase %q step %+v phases %+v; want fetch, 1 of 3, two phases", got.Phase, got.Step, got.Phases)
	}
	if got.Proposal != next.Proposal {
		t.Errorf("after a Put naming a proposal: Proposal %q, want %q", got.Proposal, next.Proposal)
	}
}

// storeStamps sends every queued, started and phase time an hour off: each
// reads back as the store's own stamp, the first one kept on a later Put.
func storeStamps(t *testing.T, r scheduler.Records) {
	f := &fixture{t: t, r: r}
	off := time.Now().Add(-time.Hour)
	near := func(at time.Time) bool { d := time.Since(at); return d > -time.Minute && d < time.Minute }

	rec := f.record(kindScan, "")
	rec.QueuedAt = off
	queued := f.insert(rec, nil)
	if !near(queued.QueuedAt) {
		t.Errorf("Insert of a record queued at %v answered QueuedAt %v; want the store's stamp, near %v", off, queued.QueuedAt, time.Now())
	}
	if stored := f.get(rec.ID); !stored.QueuedAt.Equal(queued.QueuedAt) {
		t.Errorf("the stored QueuedAt = %v, want the %v Insert answered", stored.QueuedAt, queued.QueuedAt)
	}

	time.Sleep(10 * time.Minute)
	run := *queued
	run.State, run.Phase, run.QueuedAt, run.StartedAt = scheduler.StateRunning, scheduler.PhaseStarted, off, off
	f.put(&run)
	started := f.get(rec.ID)
	if !near(started.StartedAt) || !started.QueuedAt.Equal(queued.QueuedAt) {
		t.Errorf("after a Put sending both times as %v: queued %v started %v; want queued %v, started near %v",
			off, started.QueuedAt, started.StartedAt, queued.QueuedAt, time.Now())
	}

	time.Sleep(10 * time.Minute)
	fetch := *started
	fetch.Phase, fetch.StartedAt = phaseFetch, off
	fetch.Phases = []scheduler.PhaseAt{{Phase: phaseFetch, At: off}}
	f.put(&fetch)
	fetched := f.get(rec.ID)
	if !fetched.StartedAt.Equal(started.StartedAt) {
		t.Errorf("a later Put sending StartedAt %v left %v, want the first stamp %v", off, fetched.StartedAt, started.StartedAt)
	}
	if len(fetched.Phases) != 1 || !near(fetched.Phases[0].At) {
		t.Fatalf("after reaching fetch sent at %v: Phases %+v; want fetch near %v", off, fetched.Phases, time.Now())
	}

	time.Sleep(10 * time.Minute)
	write := *fetched
	write.Phase = "write"
	write.Phases = []scheduler.PhaseAt{{Phase: phaseFetch, At: off}, {Phase: "write", At: off}}
	f.put(&write)
	got := f.get(rec.ID)
	if len(got.Phases) != 2 || !got.Phases[0].At.Equal(fetched.Phases[0].At) || !near(got.Phases[1].At) {
		t.Errorf("after reaching write sent at %v: Phases %+v; want fetch at %v, write near %v",
			off, got.Phases, fetched.Phases[0].At, time.Now())
	}
}

func endOnce(t *testing.T, r scheduler.Records) {
	f := &fixture{t: t, r: r}
	rec := f.start(f.insert(f.record(kindScan, ""), nil))
	first := scheduler.End{Result: scheduler.ResultOK, Facts: json.RawMessage(`{"found":2}`)}
	got := f.end(rec.ID, first)
	if got.State != scheduler.StateEnded || got.End == nil || got.End.Result != scheduler.ResultOK || got.EndedAt.IsZero() {
		t.Fatalf("End answered state %q end %+v ended %v; want ended ok at a time", got.State, got.End, got.EndedAt)
	}

	again := f.end(rec.ID, scheduler.End{Result: scheduler.ResultFailed})
	if again.End == nil || again.End.Result != scheduler.ResultOK || string(again.End.Facts) != `{"found":2}` ||
		!again.EndedAt.Equal(got.EndedAt) {
		t.Errorf("a second End answered %+v at %v; want the first end, ok with its facts, at %v", again.End, again.EndedAt, got.EndedAt)
	}
	if stored := f.get(rec.ID); stored.End == nil || stored.End.Result != scheduler.ResultOK {
		t.Errorf("after a second End the stored end is %+v, want the first", stored.End)
	}

	if _, err := r.End(t.Context(), unknownID, first); !errors.Is(err, scheduler.ErrUnknownJob) {
		t.Errorf("End(an unknown id) = %v, want ErrUnknownJob", err)
	}
}

func putAfterEnd(t *testing.T, r scheduler.Records) {
	f := &fixture{t: t, r: r}
	rec := f.start(f.insert(f.record(kindScan, ""), nil))
	ended := f.end(rec.ID, scheduler.End{Result: scheduler.ResultOK})

	late := *rec
	late.State, late.Phase = scheduler.StateRunning, phaseFetch
	f.put(&late)
	if got := f.get(rec.ID); got.State != scheduler.StateEnded || got.End == nil || got.Phase == phaseFetch || got.Rev != ended.Rev {
		t.Errorf("a Put after the end left state %q phase %q end %+v rev %d; want the ended record unchanged at rev %d",
			got.State, got.Phase, got.End, got.Rev, ended.Rev)
	}
}

// putKeepsDismissed dismisses a running batch's review line, then sends two
// Puts still holding it in review, as a writer that read the record before
// the dismiss does: the line stays skipped and the rest of each Put lands.
func putKeepsDismissed(t *testing.T, r scheduler.Records) {
	f := &fixture{t: t, r: r}
	rec := f.start(f.insert(f.record("grab", ""), nil))
	review := scheduler.Line{State: scheduler.LineReview, Reason: rejected, Facts: json.RawMessage(`{"code":400}`)}
	queued := scheduler.Line{State: scheduler.LineQueued}
	rec.Lines = []scheduler.Line{review, queued, queued}
	f.put(rec)
	if err := r.Dismiss(t.Context(), rec.ID, 0); err != nil {
		t.Fatalf("Dismiss(line 0) = %v, want nil", err)
	}
	skipped := review
	skipped.State = scheduler.LineSkipped
	lineDone := scheduler.Line{State: scheduler.LineDone}

	for i, lines := range [][]scheduler.Line{{review, lineDone, queued}, {review, lineDone, {State: scheduler.LineReview, Reason: "not_run"}}} {
		before := f.get(rec.ID)
		sent := *rec
		sent.Lines = lines
		f.put(&sent)
		got := f.get(rec.ID)
		want := slices.Clone(lines)
		want[0] = skipped
		if !slices.EqualFunc(got.Lines, want, sameLine) || got.Rev != before.Rev+1 {
			t.Errorf("after Put %d holding line 0 in review: lines %+v rev %d; want %+v at rev %d", i+1, got.Lines, got.Rev, want, before.Rev+1)
		}
	}
}

func dismiss(t *testing.T, open func() scheduler.Records) {
	t.Run("a review line becomes skipped and keeps its reason", func(t *testing.T) { dismissReview(t, open()) })
	t.Run("a repeat writes nothing", func(t *testing.T) { dismissRepeat(t, open()) })
	t.Run("out of range and unknown", func(t *testing.T) { dismissUnknown(t, open()) })
}

// batch writes an ended partial batch whose line 1 is in review.
func (f *fixture) batch() *scheduler.Record {
	f.t.Helper()
	rec := f.start(f.insert(f.record("grab", ""), nil))
	rec.Lines = []scheduler.Line{
		{State: scheduler.LineDone},
		{State: scheduler.LineReview, Reason: rejected, Facts: json.RawMessage(`{"code":400}`)},
		{State: scheduler.LineSkipped, Reason: "nothing_found"},
	}
	f.put(rec)
	return f.end(rec.ID, scheduler.End{Result: scheduler.ResultPartial})
}

func dismissReview(t *testing.T, r scheduler.Records) {
	f := &fixture{t: t, r: r}
	before := f.batch()
	if err := r.Dismiss(t.Context(), before.ID, 1); err != nil {
		t.Fatalf("Dismiss(line 1) = %v, want nil", err)
	}
	got := f.get(before.ID)
	if len(got.Lines) != 3 {
		t.Fatalf("after Dismiss: %d lines, want the 3 still there", len(got.Lines))
	}
	if l := got.Lines[1]; l.State != scheduler.LineSkipped || l.Reason != rejected || string(l.Facts) != `{"code":400}` {
		t.Errorf("the dismissed line = %+v; want skipped, reason arr_rejected, its facts", l)
	}
	if got.Lines[0].State != scheduler.LineDone || got.Lines[2].State != scheduler.LineSkipped {
		t.Errorf("the other lines = %+v, %+v; want them unchanged", got.Lines[0], got.Lines[2])
	}
	if got.Rev <= before.Rev {
		t.Errorf("Rev after Dismiss = %d, want above %d", got.Rev, before.Rev)
	}
	if got.End == nil || got.End.Result != scheduler.ResultPartial || got.State != scheduler.StateEnded {
		t.Errorf("after Dismiss the end is %+v state %q; want partial and ended still", got.End, got.State)
	}
}

func dismissRepeat(t *testing.T, r scheduler.Records) {
	f := &fixture{t: t, r: r}
	rec := f.batch()
	if err := r.Dismiss(t.Context(), rec.ID, 1); err != nil {
		t.Fatalf("Dismiss = %v", err)
	}
	once := f.get(rec.ID)
	for _, line := range []int{1, 0, 2} {
		if err := r.Dismiss(t.Context(), rec.ID, line); err != nil {
			t.Errorf("Dismiss(line %d, not in review) = %v, want nil", line, err)
		}
	}
	if got := f.get(rec.ID); got.Rev != once.Rev || !slices.EqualFunc(got.Lines, once.Lines, sameLine) {
		t.Errorf("after a repeat: rev %d lines %+v; want rev %d lines %+v", got.Rev, got.Lines, once.Rev, once.Lines)
	}
}

func dismissUnknown(t *testing.T, r scheduler.Records) {
	f := &fixture{t: t, r: r}
	rec := f.batch()
	plain := f.ran(kindScan, "", scheduler.ResultOK)
	for name, c := range map[string]struct {
		want error
		id   scheduler.ID
		line int
	}{
		"past the last line":     {scheduler.ErrUnknownLine, rec.ID, 3},
		"a negative line":        {scheduler.ErrUnknownLine, rec.ID, -1},
		"a record with no lines": {scheduler.ErrUnknownLine, plain.ID, 0},
		"an unknown id":          {scheduler.ErrUnknownJob, unknownID, 0},
	} {
		if err := r.Dismiss(t.Context(), c.id, c.line); !errors.Is(err, c.want) {
			t.Errorf("Dismiss with %s = %v, want %v", name, err, c.want)
		}
	}
}

func sameLine(a, b scheduler.Line) bool {
	return a.State == b.State && a.Reason == b.Reason && string(a.Facts) == string(b.Facts)
}

func live(t *testing.T, r scheduler.Records) {
	f := &fixture{t: t, r: r}
	queued := f.insert(f.record(kindScan, "a"), nil)
	running := f.start(f.insert(f.record(kindScan, "b"), nil))
	old := f.ran(kindScan, "c", scheduler.ResultOK)
	time.Sleep(time.Minute)
	ended := make([]scheduler.ID, 0, 51)
	for range 51 {
		ended = append(ended, f.ran(kindScan, "d", scheduler.ResultOK).ID)
		time.Sleep(time.Second)
	}

	got, err := r.Live(t.Context(), time.Now())
	if err != nil {
		t.Fatalf("Live = %v", err)
	}
	ids := idsOf(got)
	for name, id := range map[string]scheduler.ID{"queued": queued.ID, "running": running.ID} {
		if !slices.Contains(ids, id) {
			t.Errorf("Live misses the %s record", name)
		}
	}
	if slices.Contains(ids, old.ID) || slices.Contains(ids, ended[0]) {
		t.Error("Live holds an ended record past the newest 50")
	}
	for _, id := range ended[1:] {
		if !slices.Contains(ids, id) {
			t.Errorf("Live misses ended record %s, one of the newest 50", id)
		}
	}
	if len(got) != 52 {
		t.Errorf("Live answered %d records, want 2 not ended and 50 ended", len(got))
	}

	got, err = r.Live(t.Context(), time.Now().Add(15*time.Minute+51*time.Second))
	if err != nil {
		t.Fatalf("Live = %v", err)
	}
	if ids := idsOf(got); len(ids) != 2 || !slices.Contains(ids, queued.ID) || !slices.Contains(ids, running.ID) {
		t.Errorf("Live 15 minutes after every end = %v, want only the queued and running records", ids)
	}
}

func history(t *testing.T, open func() scheduler.Records) {
	r := open()
	f := &fixture{t: t, r: r}
	scans := make([]scheduler.ID, 0, 5)
	for i := range 5 {
		scans = append(scans, f.ran(kindScan, "", scheduler.ResultOK).ID)
		time.Sleep(time.Second)
		if i == 2 {
			f.ran(kindRefresh, "", scheduler.ResultOK)
			time.Sleep(time.Second)
		}
	}
	f.start(f.insert(f.record(kindScan, ""), nil))
	slices.Reverse(scans)

	var pages [][]scheduler.ID
	var offsets []int64
	var first, last scheduler.List[scheduler.Record]
	page := scheduler.Page{Limit: 2}
	for range 4 {
		l := historyPage(t, r, onlyScan, page, 5)
		pages = append(pages, idsOf(l.Items))
		offsets = append(offsets, l.Offset)
		if len(pages) == 1 {
			first = l
		}
		last = l
		if l.NextCursor == "" {
			break
		}
		page.Cursor = l.NextCursor
	}
	want := [][]scheduler.ID{scans[:2], scans[2:4], scans[4:]}
	if !slices.EqualFunc(pages, want, slices.Equal[[]scheduler.ID]) || !slices.Equal(offsets, []int64{0, 2, 4}) {
		t.Errorf("History(scan) in pages of 2 = %v at offsets %v, want newest first %v at 0, 2 and 4", pages, offsets, want)
	}

	historyBack(t, r, scans, last)
	historyCursors(t, r, &cursors{
		next:       first.NextCursor,
		prev:       last.PrevCursor,
		oldest:     endsAtRefresh(t, r),
		everyKind:  historyPage(t, r, nil, scheduler.Page{Limit: 1}, 6).NextCursor,
		otherStore: otherStoreCursor(t, open, scans),
	})

	all := historyPage(t, r, nil, scheduler.Page{Limit: 10}, 6)
	if len(all.Items) != 6 || all.NextCursor != "" || all.PrevCursor != "" {
		t.Errorf("History(every kind) = %d records, cursors %q and %q; want the 6 ended on one page", len(all.Items), all.NextCursor, all.PrevCursor)
	}

	if _, err := r.History(t.Context(), nil, scheduler.Page{}); err == nil {
		t.Error("History(Limit 0) answered no error")
	}

	historySets(t, r, all)

	historyMaxLimit(t, f)
}

// historySets checks a query of several kinds against all, the every-kind
// page of the same six records: nil and an empty set are every kind, "" and
// an unknown kind match nothing, order and repeats change nothing, the
// argument is not modified, and both cursors are bound to their set.
func historySets(t *testing.T, r scheduler.Records, all scheduler.List[scheduler.Record]) {
	t.Helper()
	both := []scheduler.Kind{kindScan, kindRefresh}
	if got := historyPage(t, r, both, scheduler.Page{Limit: 10}, 6); !slices.Equal(idsOf(got.Items), idsOf(all.Items)) {
		t.Errorf("History(%q) = %v, want the every-kind page %v", both, idsOf(got.Items), idsOf(all.Items))
	}
	if got := historyPage(t, r, []scheduler.Kind{}, scheduler.Page{Limit: 10}, 6); !slices.Equal(idsOf(got.Items), idsOf(all.Items)) {
		t.Errorf("History(an empty set) = %v, want the every-kind page %v", idsOf(got.Items), idsOf(all.Items))
	}
	scans := idsOf(slices.DeleteFunc(slices.Clone(all.Items), func(rec scheduler.Record) bool { return rec.Kind != kindScan }))
	for _, set := range [][]scheduler.Kind{{kindScan, kindNeverRan}, {kindScan, ""}} {
		if got := historyPage(t, r, set, scheduler.Page{Limit: 10}, 5); !slices.Equal(idsOf(got.Items), scans) {
			t.Errorf("History(%q) = %v, want the scan records %v", set, idsOf(got.Items), scans)
		}
	}
	historyPage(t, r, []scheduler.Kind{""}, scheduler.Page{Limit: 10}, 0)

	every := historyPage(t, r, nil, scheduler.Page{Limit: 2}, 6)
	if next := historyPage(t, r, []scheduler.Kind{}, scheduler.Page{Cursor: every.NextCursor, Limit: 2}, 6); next.Offset != 2 {
		t.Errorf("History(an empty set, nil's next cursor) at offset %d, want 2", next.Offset)
	}

	asked := []scheduler.Kind{kindRefresh, kindScan, kindRefresh}
	first := historyPage(t, r, both, scheduler.Page{Limit: 2}, 6)
	next := historyPage(t, r, asked, scheduler.Page{Cursor: first.NextCursor, Limit: 2}, 6)
	if next.Offset != 2 || !slices.Equal(idsOf(next.Items), idsOf(all.Items[2:4])) {
		t.Errorf("History(%q, the next cursor of %q) = %v at offset %d, want %v at 2", asked, both, idsOf(next.Items), next.Offset, idsOf(all.Items[2:4]))
	}
	if !slices.Equal(asked, []scheduler.Kind{kindRefresh, kindScan, kindRefresh}) {
		t.Errorf("History modified its kinds argument to %q", asked)
	}
	historySetCursors(t, r, both, setCursors{next: first.NextCursor, prev: next.PrevCursor})
}

// setCursors are a next and a prev cursor answered for one set.
type setCursors struct{ next, prev string }

// historySetCursors checks that c, answered for both, is refused by every
// other set, and that a cursor does not cross between a set and the same set
// plus "".
func historySetCursors(t *testing.T, r scheduler.Records, both []scheduler.Kind, c setCursors) {
	t.Helper()
	for _, other := range [][]scheduler.Kind{nil, onlyScan, onlyRefresh, {kindRefresh, "sync"}, {kindScan, kindNeverRan}, {kindScan, kindRefresh, kindNeverRan}} {
		for _, page := range []scheduler.Page{{Cursor: c.next, Limit: 2}, {Cursor: c.prev, Limit: 2, Backward: true}} {
			if _, err := r.History(t.Context(), other, page); !errors.Is(err, scheduler.ErrCursorInvalid) {
				t.Errorf("History(%q, a cursor answered for %q, backward %t) = %v, want an error matching ErrCursorInvalid", other, both, page.Backward, err)
			}
		}
	}

	withEmpty := []scheduler.Kind{kindScan, ""}
	for _, pair := range [][2][]scheduler.Kind{{onlyScan, withEmpty}, {withEmpty, onlyScan}} {
		l := historyPage(t, r, pair[0], scheduler.Page{Limit: 2}, 5)
		if _, err := r.History(t.Context(), pair[1], scheduler.Page{Cursor: l.NextCursor, Limit: 2}); !errors.Is(err, scheduler.ErrCursorInvalid) {
			t.Errorf("History(%q, a cursor answered for %q) = %v, want an error matching ErrCursorInvalid", pair[1], pair[0], err)
		}
	}
}

// historyMaxLimit reads the first of two ended records of its own kind with
// Limit 1, then sends that page's next cursor with the largest limit a
// caller can ask for: the page is the one record left, at offset 1 of 2.
func historyMaxLimit(t *testing.T, f *fixture) {
	t.Helper()
	const kind = scheduler.Kind("trim")
	f.ran(kind, "", scheduler.ResultOK)
	time.Sleep(time.Second)
	newest := f.ran(kind, "", scheduler.ResultOK)
	first := historyPage(t, f.r, []scheduler.Kind{kind}, scheduler.Page{Limit: 1}, 2)
	if !slices.Equal(idsOf(first.Items), []scheduler.ID{newest.ID}) {
		t.Errorf("History(%q, Limit 1) = %v, want the newest record %s alone", kind, idsOf(first.Items), newest.ID)
	}
	rest, err := f.r.History(t.Context(), []scheduler.Kind{kind}, scheduler.Page{Cursor: first.NextCursor, Limit: math.MaxInt})
	if err != nil {
		t.Fatalf("History(that page's next cursor, Limit math.MaxInt) = %v", err)
	}
	if len(rest.Items) != 1 || rest.Offset != 1 || rest.Total != 2 {
		t.Errorf("History(that page's next cursor, Limit math.MaxInt) = %v at offset %d of %d; want the one record left at offset 1 of 2",
			idsOf(rest.Items), rest.Offset, rest.Total)
	}
}

// otherStoreCursor answers a next cursor from an independent store holding
// the same ended records in the same order, so only the store it came from
// tells it apart from one of r's own.
func otherStoreCursor(t *testing.T, open func() scheduler.Records, scans []scheduler.ID) string {
	t.Helper()
	other := open()
	f := &fixture{t: t, r: other}
	for _, id := range slices.Backward(scans) {
		rec := f.record(kindScan, "")
		rec.ID = id
		started := f.start(f.insert(rec, nil))
		f.end(started.ID, scheduler.End{Result: scheduler.ResultOK})
		time.Sleep(time.Second)
	}
	return historyPage(t, other, onlyScan, scheduler.Page{Limit: 2}, int64(len(scans))).NextCursor
}

// historyBack pages back from last, the last of the 5 scans' pages of 2,
// scans newest first.
func historyBack(t *testing.T, r scheduler.Records, scans []scheduler.ID, last scheduler.List[scheduler.Record]) {
	t.Helper()
	back := historyPage(t, r, onlyScan, scheduler.Page{Cursor: last.PrevCursor, Limit: 2, Backward: true}, 5)
	if !slices.Equal(idsOf(back.Items), scans[2:4]) || back.Offset != 2 {
		t.Errorf("History(the last page's prev cursor) = %v at offset %d, want %v at 2", idsOf(back.Items), back.Offset, scans[2:4])
	}
	back = historyPage(t, r, onlyScan, scheduler.Page{Cursor: back.PrevCursor, Limit: 2, Backward: true}, 5)
	if !slices.Equal(idsOf(back.Items), scans[:2]) || back.Offset != 0 {
		t.Errorf("History(the middle page's prev cursor) = %v at offset %d, want the first page %v", idsOf(back.Items), back.Offset, scans[:2])
	}

	one := historyPage(t, r, onlyScan, scheduler.Page{Limit: 1}, 5)
	two := historyPage(t, r, onlyScan, scheduler.Page{Cursor: one.NextCursor, Limit: 1}, 5)
	first := historyPage(t, r, onlyScan, scheduler.Page{Cursor: two.PrevCursor, Limit: 3, Backward: true}, 5)
	if !slices.Equal(idsOf(first.Items), scans[:3]) || first.Offset != 0 {
		t.Errorf("History(back 3 from offset 1) = %v at offset %d, want the first page %v", idsOf(first.Items), first.Offset, scans[:3])
	}
}

// endsAtRefresh answers the every-kind next cursor whose page ends at the one
// ended refresh record. Sent for kind refresh it names that kind's oldest
// record, so no page resumes after it.
func endsAtRefresh(t *testing.T, r scheduler.Records) string {
	t.Helper()
	page := scheduler.Page{Limit: 1}
	for range 6 {
		l := historyPage(t, r, nil, page, 6)
		if len(l.Items) == 1 && l.Items[0].Kind == kindRefresh {
			return l.NextCursor
		}
		if l.NextCursor == "" {
			break
		}
		page.Cursor = l.NextCursor
	}
	t.Fatal("History(every kind) answered no page ending at the ended refresh record")
	return ""
}

// cursors holds the tokens historyCursors sends back: the scan query's first
// next cursor and its last page's prev cursor, the every-kind next cursor
// naming refresh's oldest record, the every-kind next cursor whose anchor is
// the newest scan, and an independent store's next cursor.
type cursors struct {
	next, prev, oldest, everyKind, otherStore string
}

// historyCursors checks that History refuses, with ErrCursorInvalid, a
// malformed cursor, each cursor sent for another query or in the other
// direction, a next cursor naming its kind's oldest record, past which no
// page resumes, and a cursor another store answered. The two query switches
// are anchored where the query they are sent for has a record after the
// anchor, so only the query the cursor was answered for refuses them.
func historyCursors(t *testing.T, r scheduler.Records, c *cursors) {
	t.Helper()
	for _, row := range []struct {
		name  string
		kinds []scheduler.Kind
		page  scheduler.Page
	}{
		{"a malformed cursor", onlyScan, scheduler.Page{Cursor: "not a cursor", Limit: 2}},
		{"a scan cursor for refresh", onlyRefresh, scheduler.Page{Cursor: c.next, Limit: 2}},
		{"a next cursor sent backward", onlyScan, scheduler.Page{Cursor: c.next, Limit: 2, Backward: true}},
		{"a prev cursor sent forward", onlyScan, scheduler.Page{Cursor: c.prev, Limit: 2}},
		{"a next cursor naming refresh's oldest record", onlyRefresh, scheduler.Page{Cursor: c.oldest, Limit: 2}},
		{"an every-kind cursor sent for scan at a non-boundary anchor", onlyScan, scheduler.Page{Cursor: c.everyKind, Limit: 2}},
		{"a scan cursor sent for every kind at a non-boundary anchor", nil, scheduler.Page{Cursor: c.next, Limit: 2}},
		{"another store's cursor", onlyScan, scheduler.Page{Cursor: c.otherStore, Limit: 2}},
	} {
		if _, err := r.History(t.Context(), row.kinds, row.page); !errors.Is(err, scheduler.ErrCursorInvalid) {
			t.Errorf("History(%s) = %v, want an error matching ErrCursorInvalid", row.name, err)
		}
	}
}

// historyPage answers History's page and checks its counts and cursors
// against total, the records kinds match.
func historyPage(t *testing.T, r scheduler.Records, kinds []scheduler.Kind, page scheduler.Page, total int64) scheduler.List[scheduler.Record] {
	t.Helper()
	l, err := r.History(t.Context(), kinds, page)
	if err != nil {
		t.Fatalf("History(%q, %+v) = %v", kinds, page, err)
	}
	end := l.Offset + int64(len(l.Items))
	switch {
	case l.Total != total:
		t.Errorf("History(%q, %+v) total = %d, want %d", kinds, page, l.Total, total)
	case len(l.Items) > page.Limit:
		t.Errorf("History(%q, %+v) answered %d items, over the limit", kinds, page, len(l.Items))
	case (l.NextCursor == "") != (end == l.Total):
		t.Errorf("History(%q, %+v) next cursor %q for a page ending at %d of %d", kinds, page, l.NextCursor, end, l.Total)
	case (l.PrevCursor == "") != (l.Offset == 0):
		t.Errorf("History(%q, %+v) prev cursor %q at offset %d", kinds, page, l.PrevCursor, l.Offset)
	case len(l.NextCursor) > 1024 || len(l.PrevCursor) > 1024:
		t.Errorf("History(%q, %+v) cursor over 1,024 bytes", kinds, page)
	}
	return l
}

// lastEnds runs with no executor, so no scope here is scheduled: a store that
// answered scheduled scopes only would fail every check.
func lastEnds(t *testing.T, r scheduler.Records) {
	f := &fixture{t: t, r: r}
	f.ran(kindScan, "a", scheduler.ResultOK)
	time.Sleep(time.Second)
	failed := f.ran(kindScan, "a", scheduler.ResultFailed)
	time.Sleep(time.Second)
	f.ran(kindScan, "a", scheduler.ResultCancelled)
	time.Sleep(time.Second)
	f.ran(kindScan, "a", scheduler.ResultInterrupted)
	time.Sleep(time.Second)
	never := f.insert(f.record(kindScan, "a"), nil)
	f.end(never.ID, scheduler.End{Result: scheduler.ResultSkipped, Reasons: []scheduler.Reason{{Code: scheduler.ReasonCovered}}})

	skipped := f.ran("check", "", scheduler.ResultSkipped)
	onlyCancelled := f.start(f.insert(f.record("check", "b"), nil))
	f.end(onlyCancelled.ID, scheduler.End{Result: scheduler.ResultCancelled})

	got, err := r.LastEnds(t.Context())
	if err != nil {
		t.Fatalf("LastEnds = %v", err)
	}
	if le, ok := got[scheduler.ScheduledScope{Kind: kindScan, Scope: "a"}]; !ok || le.Result != scheduler.ResultFailed || !le.At.Equal(failed.EndedAt) {
		t.Errorf("LastEnds[scan a] = %+v found %v; want the failed end at %v, past the cancelled, interrupted and never-started ends",
			le, ok, failed.EndedAt)
	}
	if le, ok := got[scheduler.ScheduledScope{Kind: "check"}]; !ok || le.Result != scheduler.ResultSkipped || !le.At.Equal(skipped.EndedAt) {
		t.Errorf("LastEnds[check] = %+v found %v; want the skipped end its run returned at %v", le, ok, skipped.EndedAt)
	}
	if le, ok := got[scheduler.ScheduledScope{Kind: "check", Scope: "b"}]; ok {
		t.Errorf("LastEnds[check b] = %+v; want none, its only end was cancelled", le)
	}
}

// lastEndsBound writes a moving end in 10,001 distinct scopes, each a second
// after the one before: LastEnds keeps 10,000 of them, the oldest end going
// first.
func lastEndsBound(t *testing.T, r scheduler.Records) {
	f := &fixture{t: t, r: r}
	const scopes = 10_001
	for i := range scopes {
		f.ran(kindScan, fmt.Sprintf("scope-%05d", i), scheduler.ResultOK)
		time.Sleep(time.Second)
	}
	got, err := r.LastEnds(t.Context())
	if err != nil {
		t.Fatalf("LastEnds = %v", err)
	}
	if len(got) != scopes-1 {
		t.Errorf("LastEnds after moving ends in %d scopes = %d scopes, want %d", scopes, len(got), scopes-1)
	}
	oldest := scheduler.ScheduledScope{Kind: kindScan, Scope: fmt.Sprintf("scope-%05d", 0)}
	if le, ok := got[oldest]; ok {
		t.Errorf("LastEnds holds %+v for the oldest end's scope %q, want it dropped first", le, oldest.Scope)
	}
	newest := scheduler.ScheduledScope{Kind: kindScan, Scope: fmt.Sprintf("scope-%05d", scopes-1)}
	if _, ok := got[newest]; !ok {
		t.Errorf("LastEnds misses the newest end's scope %q", newest.Scope)
	}
}

// lastEndsBoundTie writes two scopes' ends at one instant, then enough later
// ends to pass the bound, so a store must drop the tied pair's lesser scope by
// Kind then Scope rather than whichever its map yields first. That is the
// executor's own tie order, so every store answers the same scope.
//
// A store that stamps each commit after the last cannot produce the tie. The
// case reads the pair back before it fills the bound to find out, and then only
// checks that one of the two went.
func lastEndsBoundTie(t *testing.T, r scheduler.Records) {
	f := &fixture{t: t, r: r}
	const scopes = 10_001
	lo := scheduler.ScheduledScope{Kind: kindScan, Scope: "scope-00000"}
	hi := scheduler.ScheduledScope{Kind: kindScan, Scope: "scope-00001"}
	f.ran(kindScan, lo.Scope, scheduler.ResultOK)
	f.ran(kindScan, hi.Scope, scheduler.ResultOK)
	before, err := r.LastEnds(t.Context())
	if err != nil {
		t.Fatalf("LastEnds = %v", err)
	}
	tied := before[lo].At.Equal(before[hi].At)
	for i := 2; i < scopes; i++ {
		time.Sleep(time.Second)
		f.ran(kindScan, fmt.Sprintf("scope-%05d", i), scheduler.ResultOK)
	}
	got, err := r.LastEnds(t.Context())
	if err != nil {
		t.Fatalf("LastEnds = %v", err)
	}
	if len(got) != scopes-1 {
		t.Fatalf("LastEnds after ends in %d scopes = %d scopes, want %d", scopes, len(got), scopes-1)
	}
	_, keptLo := got[lo]
	_, keptHi := got[hi]
	if !tied {
		if keptLo && keptHi {
			t.Errorf("LastEnds kept both %q and %q, want the oldest end dropped", lo.Scope, hi.Scope)
		}
		return
	}
	if keptLo {
		t.Errorf("LastEnds kept %q, want the tied pair's lesser scope dropped", lo.Scope)
	}
	if !keptHi {
		t.Errorf("LastEnds dropped %q, want only the tied pair's lesser scope dropped", hi.Scope)
	}
}

// lastEndsSupersedes writes several ends per scope and wants, of each scope's
// ends, the one scheduler.LastEnd.Supersedes puts last, so a store that keeps
// the first or the last written end is caught. Each expectation is folded from
// the stamps the store answered, so a store that stamps every commit after the
// last reads as correct here and one whose ends share a stamp is held to the
// tie order.
func lastEndsSupersedes(t *testing.T, r scheduler.Records) {
	f := &fixture{t: t, r: r}
	ok, partial := scheduler.ResultOK, scheduler.ResultPartial
	failed, skipped := scheduler.ResultFailed, scheduler.ResultSkipped
	cases := []struct {
		scope   string
		written []scheduler.Result
	}{
		{"a", []scheduler.Result{failed, ok, ok, ok}},
		{"b", []scheduler.Result{ok, partial, ok}},
		{"c", []scheduler.Result{skipped, partial, ok}},
		{"d", []scheduler.Result{ok, skipped, failed, partial}},
		{"e", []scheduler.Result{partial, ok}},
	}
	want := map[string]scheduler.LastEnd{}
	for _, c := range cases {
		for _, res := range c.written {
			ended := f.ran(kindScan, c.scope, res)
			le := scheduler.LastEnd{At: ended.EndedAt, Result: ended.End.Result}
			if have, seen := want[c.scope]; !seen || le.Supersedes(have) {
				want[c.scope] = le
			}
		}
	}
	got, err := r.LastEnds(t.Context())
	if err != nil {
		t.Fatalf("LastEnds = %v", err)
	}
	for _, c := range cases {
		w := want[c.scope]
		le, found := got[scheduler.ScheduledScope{Kind: kindScan, Scope: c.scope}]
		if !found || le.Result != w.Result || !le.At.Equal(w.At) {
			t.Errorf("LastEnds[scan %s] written %v = %+v found %v; want %s at %v, the end Supersedes puts last",
				c.scope, c.written, le, found, w.Result, w.At)
		}
	}
}

// prunedLastEnd wants a scope's end answered after prune deleted the record
// it came from, so a restart counts the scope from it as the running executor
// does. With no prune the case reads the record's own end.
func prunedLastEnd(t *testing.T, r scheduler.Records, prune func(scheduler.Records)) {
	f := &fixture{t: t, r: r}
	ended := f.ran("report", "only", scheduler.ResultOK)
	if prune != nil {
		prune(r)
		if _, found, err := r.Get(t.Context(), ended.ID); found || err != nil {
			t.Fatalf("Get after prune = found %v, %v; want the ended record deleted", found, err)
		}
	}
	got, err := r.LastEnds(t.Context())
	if err != nil {
		t.Fatalf("LastEnds = %v", err)
	}
	if le, ok := got[scheduler.ScheduledScope{Kind: "report", Scope: "only"}]; !ok || le.Result != scheduler.ResultOK || !le.At.Equal(ended.EndedAt) {
		t.Errorf("LastEnds[report only] after its record was pruned = %+v found %v; want the ok end at %v", le, ok, ended.EndedAt)
	}
}

func idsOf(rs []scheduler.Record) []scheduler.ID {
	ids := make([]scheduler.ID, 0, len(rs))
	for i := range rs {
		ids = append(ids, rs[i].ID)
	}
	return ids
}
