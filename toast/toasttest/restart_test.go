package toasttest

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/internal/store"
	"github.com/cplieger/go/toast/toasttest/testdata"
)

// restart replaces the rig's Harness with a new one over the same clock
// and store, as the next process.
func (r *rig) restart(opts ...HarnessOption) {
	r.t.Helper()
	r.h = r.harness(testdata.Table(), opts...)
	r.svc = r.h.Service()
}

// readyAt marks the Service ready with the head and the reader's
// checkpoint at seq.
func (r *rig) readyAt(seq uint64) {
	r.t.Helper()
	r.svc.MarkReady()
	r.h.SetHead(seq)
	r.update(func(tx *store.Tx) error { return tx.PutCursor(store.Cursor{Seq: seq}) })
}

// offeredTo raises a toast while alice has a page open.
func offeredTo(r *rig) store.Toast {
	r.t.Helper()
	r.h.OpenPage(alice)
	r.raise(itemFailed("item:1"))
	row, _ := r.open(alice, "item:1")
	if row.Push.State != toast.PushOffered || !row.Push.HoldUntil.Equal(r.clock.Now().Add(10*time.Second)) {
		r.t.Fatalf("raise = %+v, want offered for 10 s", row.Push)
	}
	return row
}

func TestRestartWithOfferedRow(t *testing.T) {
	r, f, _ := newPushRig(t)
	row := offeredTo(r)
	r.advance(5 * time.Second)
	f2 := &FakeSender{}
	r.restart(WithSender(f2))
	r.readyAt(5)
	for i := 1; i < 10; i++ {
		r.h.Advance(time.Second)
		if n := len(f2.Sent()); n != 0 {
			t.Fatalf("pushes %d s into the new process = %d, want 0 until its 10 s", i, n)
		}
	}
	r.h.Advance(time.Second)
	if got := pushesOf(t, f2, row.ID); len(got) != 1 {
		t.Errorf("pushes at the new process's 10 s mark = %d, want 1", len(got))
	}
	if n := len(f.Sent()); n != 0 {
		t.Errorf("the stopped process pushed %d", n)
	}
}

func TestRestartWithOverdueRow(t *testing.T) {
	t.Run("the start pass leaves the offer and the pass at the 10 s mark pushes it", func(t *testing.T) {
		r, _, _ := newPushRig(t)
		row := offeredTo(r)
		r.advance(5 * time.Minute)
		f2 := &FakeSender{}
		h := NewHarness(t, testdata.Table(), r.clock, r.db, WithSender(f2))
		h.SetHead(5)
		if got := r.toast(row.ID); got.Push != row.Push {
			t.Fatalf("after the start pass = %+v, want %+v as it was", got.Push, row.Push)
		}
		before := saves(t, r.db)
		for range 9 {
			h.Advance(time.Second)
		}
		if n := saves(t, r.db) - before; n != 0 {
			t.Fatalf("saves in the first 9 s = %d, want no pass", n)
		}
		h.Advance(time.Second)
		if got := r.toast(row.ID); got.Push.State != toast.PushSent {
			t.Errorf("at the 10 s mark = %+v, want sent", got.Push)
		}
		h.Service().MarkReady()
		h.Advance(0)
		if got := pushesOf(t, f2, row.ID); len(got) != 1 {
			t.Errorf("pushes once ready = %d, want 1", len(got))
		}
	})
	// retryAfterRestart leaves a locked delivery due again in 2 s and
	// starts a new Harness a minute later at head.
	retryAfterRestart := func(t *testing.T, head uint64) (*Harness, *FakeSender) {
		t.Helper()
		r, f, _ := newPushRig(t)
		f.Answer(503, 0)
		r.raise(password("acc:1"))
		if n := len(f.Sent()); n != 1 {
			t.Fatalf("first attempts = %d, want 1", n)
		}
		r.advance(time.Minute)
		f2 := &FakeSender{}
		h := NewHarness(t, testdata.Table(), r.clock, r.db, WithSender(f2))
		h.SetHead(head)
		return h, f2
	}
	quiet := func(t *testing.T, h *Harness, f *FakeSender) {
		t.Helper()
		h.Advance(10 * time.Second) // the process's first seconds end in a pass
		before := saves(t, h.db)
		for range 10 {
			h.Advance(time.Second)
		}
		if n := saves(t, h.db) - before; n != 0 {
			t.Errorf("saves while the retry waits = %d, want no pass", n)
		}
		if n := len(f.Sent()); n != 0 {
			t.Errorf("pushes while the retry waits = %d, want 0", n)
		}
	}
	t.Run("a retry behind the head runs no pass until the reader's commit", func(t *testing.T) {
		h, f := retryAfterRestart(t, 7)
		h.Service().MarkReady()
		h.Advance(0)
		quiet(t, h, f)
		h.Commit(func(ctx context.Context, tx *sqlitestore.Tx) error {
			return h.Service().Advance(ctx, tx, toast.Cursor{Seq: 7})
		})
		if n := len(f.Sent()); n != 1 {
			t.Errorf("pushes after the reader's commit = %d, want 1", n)
		}
	})
	t.Run("a retry before MarkReady runs no pass until MarkReady", func(t *testing.T) {
		h, f := retryAfterRestart(t, 5)
		quiet(t, h, f)
		h.Service().MarkReady()
		h.Advance(0)
		if n := len(f.Sent()); n != 1 {
			t.Errorf("pushes after MarkReady = %d, want 1", n)
		}
	})
}

func TestRestartWithUndecidedRaise(t *testing.T) {
	r, _, _ := newPushRig(t)
	r.update(func(tx *store.Tx) error {
		return errors.Join(r.svc.Raise(tx.Context(), tx.DB(), password("acc:1")), r.svc.Raise(tx.Context(), tx.DB(), itemFailed("item:1")))
	})
	locked, _ := r.open(alice, "acc:1")
	f2 := &FakeSender{}
	r.restart(WithSender(f2))
	var undecided int
	r.update(func(tx *store.Tx) error {
		rows, err := tx.Undecided(10)
		undecided = len(rows)
		return err
	})
	if undecided != 0 {
		t.Fatalf("undecided after the start pass = %d, want 0", undecided)
	}
	if row, _ := r.open(alice, "item:1"); row.Push.State != toast.PushOffered {
		t.Errorf("the unlocked raise = %+v, want offered by the start pass", row.Push)
	}
	r.readyAt(5)
	r.h.Advance(0)
	if got := pushesOf(t, f2, locked.ID); len(got) != 1 {
		t.Errorf("the locked raise's pushes = %d, want 1", len(got))
	}
}

func TestRestartWithCappedRows(t *testing.T) {
	r, _, _ := newPushRig(t)
	for i := range 23 {
		r.raise(itemFailed(fmt.Sprintf("item:%d", i)))
	}
	capped := []string{"item:20", "item:21", "item:22"}
	r.advance(10 * time.Minute)
	f2 := &FakeSender{}
	r.restart(WithSender(f2))
	r.readyAt(5)
	r.h.Advance(49 * time.Minute) // 10:00, the capped rows' hour end
	end := time.Date(2026, time.December, 17, 10, 0, 0, 0, time.UTC)
	fold, ok := r.open(alice, fmt.Sprintf("toast:capped:%d", end.Unix()))
	if !ok || fold.Facts["n"] != int64(3) {
		t.Fatalf("the cap's fold = %+v (open %v), want one counting 3", fold, ok)
	}
	for _, s := range capped {
		row, _ := r.open(alice, s)
		if row.Push.State != toast.PushNone || len(pushesOf(t, f2, row.ID)) != 0 {
			t.Errorf("%s = %+v, want no push", s, row.Push)
		}
	}
	var due int
	r.update(func(tx *store.Tx) error {
		rows, err := tx.Capped(end.Add(time.Hour), 10)
		due = len(rows)
		return err
	})
	if due != 0 {
		t.Errorf("Capped = %d rows, want 0", due)
	}
}

func TestRestartPastTTL(t *testing.T) {
	r := newRig(t)
	r.everything(alice)
	r.raise(release(testdata.KindReleaseBetter, "release:1", "sonarr", "A"), release(testdata.KindReleaseBetter, "release:2", "sonarr", "B"))
	first, _ := r.open(alice, "release:1")
	second, _ := r.open(alice, "release:2")
	second.ExpiresAt = second.ExpiresAt.Add(3 * time.Hour)
	r.update(func(tx *store.Tx) error { return tx.PutToast(&second) })
	r.advance(2 * time.Hour)
	r.restart()
	if got := r.toast(first.ID); got.State != toast.Expired {
		t.Errorf("the toast past its TTL = %v, want expired at the start pass", got.State)
	}
	if got := r.toast(second.ID); got.State != toast.Open {
		t.Errorf("the toast inside its TTL = %v, want open", got.State)
	}
	if w, _ := r.window(first.Window); w.Open != 1 || w.Members != 2 {
		t.Errorf("window = Open %d of %d members, want 1 of 2", w.Open, w.Members)
	}
}

func diskFull(volume string) toast.Present {
	return toast.Present{Subject: "disk:" + volume, To: toast.Role(admins), Facts: map[string]any{"volume": volume}}
}

func TestRaiseAfterClearPush(t *testing.T) {
	// firstSync is each kind's first Sync after a start, a first
	// start or a restore: the RaiseAfterClear kind raises and pushes after its 10
	// minute Hold, and the other kind baselines.
	firstSync := func(t *testing.T, r *rig, f *FakeSender) {
		t.Helper()
		r.sync(testdata.KindDiskFull, diskFull("/a"))
		r.sync(testdata.KindArrDown, arrDown("arr:x", "refused"))
		disk, ok := r.open(alice, "disk:/a")
		if !ok {
			t.Fatal("the RaiseAfterClear kind raised nothing")
		}
		if _, ok := r.open(alice, "arr:x"); ok {
			t.Error("the other kind's first Sync raised")
		}
		r.h.Advance(10*time.Minute - time.Second)
		if got := pushesOf(t, f, disk.ID); len(got) != 0 {
			t.Fatalf("pushes inside the Hold = %d, want 0", len(got))
		}
		r.h.Advance(time.Second)
		if got := pushesOf(t, f, disk.ID); len(got) != 1 {
			t.Errorf("pushes at the Hold's end = %d, want 1", len(got))
		}
	}
	t.Run("after a first start", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		firstSync(t, r, f)
	})
	t.Run("after a restore, which brings back only what people have set", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		firstSync(t, r, f)
		r.db = newDB(t)
		f2 := &FakeSender{}
		r.restart(WithSender(f2))
		r.readyAt(5)
		r.everything(alice)
		r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 2)))
		r.h.Advance(time.Minute)
		firstSync(t, r, f2)
	})
}

func TestCondition(t *testing.T) {
	r := newRig(t)
	r.svc.MarkReady()
	r.sync(testdata.KindArrDown)
	r.sync(testdata.KindArrDown, arrDown("arr:x", "refused"))
	first, ok := r.open(alice, "arr:x")
	if !ok {
		t.Fatal("a new condition raised nothing")
	}
	if err := r.svc.Dismiss(t.Context(), testdata.Session(alice), first.ID); err != nil {
		t.Fatalf("Dismiss: %v", err)
	}
	r.sync(testdata.KindArrDown, arrDown("arr:x", "refused"))
	if row, ok := r.open(alice, "arr:x"); ok {
		t.Errorf("the dismissed condition reappeared while it holds: %+v", row)
	}
	r.sync(testdata.KindArrDown)
	r.h.Advance(11 * time.Minute)
	r.sync(testdata.KindArrDown, arrDown("arr:x", "refused"))
	again, ok := r.open(alice, "arr:x")
	if !ok || again.ID == first.ID || again.Quiet {
		t.Errorf("after a clear and a new appearance = %+v (open %v), want a new toast that pops", again, ok)
	}
}
