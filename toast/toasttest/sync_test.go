package toasttest

import (
	"slices"
	"testing"
	"time"

	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/internal/store"
	"github.com/cplieger/go/toast/toasttest/testdata"
)

func arrDown(subject, code string) toast.Present {
	return toast.Present{Subject: subject, To: toast.Role(admins), Facts: map[string]any{"arr": subject, "code": code}}
}

func TestSettleWindow(t *testing.T) {
	r := newRig(t)
	r.sync(testdata.KindItemStalled, itemStalled("job:1", "copy"))
	if rows := r.rows(alice); len(rows) != 0 {
		t.Fatalf("the baseline Sync raised %+v", rows)
	}
	r.sync(testdata.KindItemStalled, itemStalled("job:1", "copy"), itemStalled("job:2", "copy"))
	if _, ok := r.open(alice, "job:1"); ok {
		t.Error("a subject the baseline found raised at the next Sync")
	}
	row, ok := r.open(alice, "job:2")
	if !ok {
		t.Fatal("a new subject after the baseline raised nothing")
	}
	if row.Push.State != toast.PushHeld || !row.Push.HoldUntil.Equal(serviceStart.Add(10*time.Minute)) {
		t.Errorf("Push = %+v, want held for the default 10 minutes", row.Push)
	}
	r.sync(testdata.KindItemStalled, itemStalled("job:1", "copy"))
	if got := r.toast(row.ID); got.State != toast.Closed || got.Cause != store.CauseResolved {
		t.Errorf("an absent subject = state %v cause %v, want closed resolved", got.State, got.Cause)
	}
	r.sync(testdata.KindItemStalled)
	r.advance(11 * time.Minute)
	r.sync(testdata.KindItemStalled, itemStalled("job:1", "copy"))
	if _, ok := r.open(alice, "job:1"); !ok {
		t.Error("a baseline subject that cleared and came back raised nothing")
	}
}

func TestMaterial(t *testing.T) {
	r := newRig(t)
	r.sync(testdata.KindArrDown)
	r.sync(testdata.KindArrDown, arrDown("sonarr", "refused"))
	first, _ := r.open(alice, "sonarr")
	if !first.Push.HoldUntil.Equal(serviceStart.Add(5 * time.Minute)) {
		t.Errorf("HoldUntil = %v, want the kind's 5 minute Hold", first.Push.HoldUntil)
	}
	r.sync(testdata.KindArrDown, arrDown("sonarr", "refused"))
	if got := r.toast(first.ID); got.Rev != first.Rev {
		t.Error("a Sync with the same material facts rewrote the row")
	}
	r.advance(time.Minute)
	r.sync(testdata.KindArrDown, arrDown("sonarr", "timeout"))
	got := r.toast(first.ID)
	if got.Rev <= first.Rev || got.Facts["code"] != "timeout" || !got.RaisedAt.Equal(serviceStart.Add(time.Minute)) || got.Push != first.Push {
		t.Errorf("after a material change = %+v, want the facts in place under a higher rev, raised now, the hold kept", got)
	}
	r.update(func(tx *store.Tx) error {
		got.State, got.ClosedAt = toast.Dismissed, r.clock.Now()
		return tx.PutToast(&got)
	})
	r.sync(testdata.KindArrDown, arrDown("sonarr", "dns"))
	got = r.toast(first.ID)
	if got.State != toast.Dismissed || got.Facts["code"] != "dns" {
		t.Errorf("a dismissed toast = %+v, want the new facts and its dismissal kept", got)
	}
	r.sync(testdata.KindArrDown, arrDown("sonarr", "dns"))
	if _, ok := r.open(alice, "sonarr"); ok {
		t.Error("a dismissed condition toast came back while the condition held")
	}
	r.sync(testdata.KindArrDown)
	r.advance(11 * time.Minute)
	r.sync(testdata.KindArrDown, arrDown("sonarr", "dns"))
	if _, ok := r.open(alice, "sonarr"); !ok {
		t.Error("a condition that cleared and came back raised nothing")
	}
}

func TestReopen(t *testing.T) {
	r := newRig(t)
	r.sync(testdata.KindItemStalled)
	r.sync(testdata.KindItemStalled, itemStalled("job:1", "copy"))
	first, _ := r.open(alice, "job:1")
	r.sync(testdata.KindItemStalled)
	r.advance(9 * time.Minute)
	r.sync(testdata.KindItemStalled, itemStalled("job:1", "copy"))
	again, ok := r.open(alice, "job:1")
	if !ok || again.ID == first.ID || again.Push.State != toast.PushNone || !again.Quiet {
		t.Errorf("a reopen inside 10 minutes = %+v, want a fresh quiet id with no push", again)
	}
	r.svc.MarkReady()
	if v, err := r.svc.Get(t.Context(), testdata.Session(alice), again.ID, "en"); err != nil || !v.Quiet {
		t.Errorf("Get of the reopened toast = Quiet %v, %v; want quiet", v.Quiet, err)
	}
	if page := r.list(testdata.Session(alice), toast.ListQuery{}); len(page.Toasts) == 0 || !page.Toasts[0].Quiet || page.OpenTotal != 1 {
		t.Errorf("List = %+v, want the reopened toast listed quiet and counted", page)
	}
	r.sync(testdata.KindItemStalled)
	r.advance(10 * time.Minute)
	r.sync(testdata.KindItemStalled, itemStalled("job:1", "copy"))
	if late, _ := r.open(alice, "job:1"); late.Push.State != toast.PushHeld || late.Quiet {
		t.Errorf("a return 10 minutes after the close = %v quiet %v, want held as a new raise and not quiet", late.Push.State, late.Quiet)
	}
	if first.Quiet {
		t.Error("the first raise of the subject is quiet")
	}
}

func TestRaiseAfterClear(t *testing.T) {
	r := newRig(t)
	r.sync(testdata.KindDiskFull, toast.Present{Subject: "disk:/data", To: toast.Role(admins), Facts: map[string]any{"volume": "/data"}})
	r.sync(testdata.KindArrDown, arrDown("sonarr", "refused"))
	row, ok := r.open(alice, "disk:/data")
	if !ok || row.Push.State != toast.PushHeld || !row.Push.HoldUntil.Equal(serviceStart.Add(10*time.Minute)) {
		t.Errorf("the RaiseAfterClear kind's first Sync = %+v (open %v), want raised and held 10 minutes", row, ok)
	}
	if _, ok := r.open(alice, "sonarr"); ok {
		t.Error("another kind's first Sync raised")
	}
	t.Run("Material, Hold and RaiseAfterClear change nothing on a Raise", func(t *testing.T) {
		r := newRig(t)
		r.raise(toast.Toast{Kind: testdata.KindArrDown, Subject: "radarr", To: toast.Role(admins), Facts: map[string]any{"arr": "radarr", "code": "x"}})
		r.raise(toast.Toast{Kind: testdata.KindDiskFull, Subject: "disk:/a", To: toast.Role(admins), Facts: map[string]any{"volume": "/a"}})
		for _, s := range []string{"radarr", "disk:/a"} {
			if row, _ := r.open(alice, s); !offered(row.Push) {
				t.Errorf("%s Push = %+v, want offered at once, not the kind's Hold", s, row.Push)
			}
		}
	})
}

func TestSyncDrops(t *testing.T) {
	r := newRig(t)
	r.sync(testdata.KindReviewFold)
	r.sync(testdata.KindItemStalled)
	r.sync(testdata.KindItemStalled, toast.Present{Subject: "job:1", To: toast.Starter(alice), Facts: map[string]any{"item": "x"}}, itemStalled("job:2", "copy"))
	if got := r.counter("toast_dropped_total", "unknown_kind"); got != 1 {
		t.Errorf("toast_dropped_total{unknown_kind} = %v, want 1 for the fold kind", got)
	}
	if got := r.counter("toast_dropped_total", "fact_missing"); got != 1 {
		t.Errorf("toast_dropped_total{fact_missing} = %v, want 1", got)
	}
	if _, ok := r.open(alice, "job:2"); !ok {
		t.Error("a dropped subject stopped the rest of the Sync")
	}
}

// TestSyncUnchanged reports the same facts again, a time and a number among
// them: neither the condition nor its toast is written.
func TestSyncUnchanged(t *testing.T) {
	const since, tries = "since", "tries"
	tb := testdata.Table()
	i := slices.IndexFunc(tb.Kinds, func(k toast.Kind) bool { return k.Name == testdata.KindItemStalled })
	k := tb.Kinds[i]
	k.Facts = append(slices.Clone(k.Facts), toast.Fact{Name: since, Cap: 16, Time: true}, toast.Fact{Name: tries, Cap: 4})
	k.Material, k.RaiseAfterClear = []string{"stage", since, tries}, true
	for _, entries := range tb.Words.Entries {
		if w, ok := entries[k.Name]; ok {
			w.Body += " {since} {tries}"
			entries[k.Name] = w
		}
	}
	tb.Kinds[i] = k
	r := newRigOn(t, tb, 0)
	at := serviceStart.Add(-time.Hour + 1234567*time.Nanosecond) // finer than a file keeps it
	report := func(since time.Time) store.Toast {
		r.sync(k.Name, toast.Present{Subject: "item:x", To: toast.Starter(alice), Facts: map[string]any{"item": "x", "stage": "copy", "since": since, "tries": 3}})
		row, _ := r.open(alice, "item:x")
		return row
	}
	first := report(at)
	if first.ID == "" {
		t.Fatal("the first Sync raised nothing")
	}
	r.advance(time.Minute)
	if again := report(at.In(time.FixedZone("UTC+1", 3600))); again.Rev != first.Rev || !again.RaisedAt.Equal(first.RaisedAt) {
		t.Errorf("after an unchanged Sync: rev %d raised %v, want %d raised %v", again.Rev, again.RaisedAt, first.Rev, first.RaisedAt)
	}
	if moved := report(at.Add(time.Second)); moved.Rev == first.Rev {
		t.Error("a Sync with another time changed nothing")
	}
}
