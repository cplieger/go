package toasttest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/toast"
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
	r.update(func(tx toast.Tx) error { return tx.PutCursorAndCheckpoint(toast.Cursor{Seq: seq}) })
}

// countStore counts the Updates a Harness opens on a MemStore.
type countStore struct {
	*MemStore
	updates atomic.Int64
}

func (c *countStore) Update(ctx context.Context, fn func(toast.Tx) error) error {
	c.updates.Add(1)
	return c.MemStore.Update(ctx, fn)
}

// awayAndHeld makes alice look and leave, then raises a toast that holds
// until 30 s after her look.
func awayAndHeld(r *rig) toast.ToastRow {
	r.t.Helper()
	r.h.Look(alice, "page")
	r.h.Away(alice, "page")
	r.raise(itemFailed("item:1"))
	row, _ := r.open(alice, "item:1")
	if row.Push.State != toast.PushHeld || !row.Push.HoldUntil.Equal(r.clock.Now().Add(30*time.Second)) {
		r.t.Fatalf("raise = %+v, want held 30 s", row.Push)
	}
	return row
}

func TestRestartWithHeldRow(t *testing.T) {
	r, f, _ := newPushRig(t)
	row := awayAndHeld(r)
	r.advance(10 * time.Second)
	f2 := &FakeSender{}
	r.restart(WithSender(f2))
	r.readyAt(5)
	for i := 1; i < 30; i++ {
		r.h.Advance(time.Second)
		if n := len(f2.Sent()); n != 0 {
			t.Fatalf("pushes %d s into the new process = %d, want 0 until its 30 s", i, n)
		}
	}
	r.h.Advance(time.Second)
	if got := pushesOf(t, f2, row.ID); len(got) != 1 {
		t.Errorf("pushes at the new process's 30 s mark = %d, want 1", len(got))
	}
	if n := len(f.Sent()); n != 0 {
		t.Errorf("the stopped process pushed %d", n)
	}
}

func TestRestartWithOverdueHeldRow(t *testing.T) {
	t.Run("the start pass holds it and the pass at the 30 s mark pushes it", func(t *testing.T) {
		r, _, _ := newPushRig(t)
		row := awayAndHeld(r)
		r.advance(5 * time.Minute)
		cs := &countStore{MemStore: r.store}
		f2 := &FakeSender{}
		start := r.clock.Now()
		h := NewHarness(t, testdata.Table(), r.clock, cs, r.store.Expire, WithSender(f2))
		h.SetHead(5)
		if got := r.toast(row.ID); got.Push.State != toast.PushHeld || !got.Push.HoldUntil.Equal(start.Add(30*time.Second)) {
			t.Fatalf("after the start pass = %+v, want held to the new process's 30 s", got.Push)
		}
		before := cs.updates.Load()
		for range 29 {
			h.Advance(time.Second)
		}
		if n := cs.updates.Load() - before; n != 0 {
			t.Fatalf("Updates in the first 29 s = %d, want no pass", n)
		}
		h.Advance(time.Second)
		if cs.updates.Load() == before {
			t.Fatal("no pass ran at the 30 s mark")
		}
		if got := r.toast(row.ID); got.Push.State != toast.PushSent {
			t.Errorf("at the 30 s mark = %+v, want sent", got.Push)
		}
		h.Service().MarkReady()
		h.Advance(0)
		if got := pushesOf(t, f2, row.ID); len(got) != 1 {
			t.Errorf("pushes once ready = %d, want 1", len(got))
		}
	})
	// retryAfterRestart leaves a locked delivery due again in 2 s and
	// starts a new Harness a minute later at head.
	retryAfterRestart := func(t *testing.T, head uint64) (*Harness, *countStore, *FakeSender) {
		t.Helper()
		r, f, _ := newPushRig(t)
		f.Answer(503, 0)
		r.raise(password("acc:1"))
		if n := len(f.Sent()); n != 1 {
			t.Fatalf("first attempts = %d, want 1", n)
		}
		r.advance(time.Minute)
		cs := &countStore{MemStore: r.store}
		f2 := &FakeSender{}
		h := NewHarness(t, testdata.Table(), r.clock, cs, r.store.Expire, WithSender(f2))
		h.SetHead(head)
		return h, cs, f2
	}
	quiet := func(t *testing.T, h *Harness, cs *countStore, f *FakeSender) {
		t.Helper()
		before := cs.updates.Load()
		for range 10 {
			h.Advance(time.Second)
		}
		if n := cs.updates.Load() - before; n != 0 {
			t.Errorf("Updates while the retry waits = %d, want no pass", n)
		}
		if n := len(f.Sent()); n != 0 {
			t.Errorf("pushes while the retry waits = %d, want 0", n)
		}
	}
	t.Run("a retry behind the head runs no pass until the reader's commit", func(t *testing.T) {
		h, cs, f := retryAfterRestart(t, 7)
		h.Service().MarkReady()
		h.Advance(0)
		quiet(t, h, cs, f)
		h.Commit(func(txn toast.Txn) error { return h.Service().Advance(txn, toast.Cursor{Seq: 7}) })
		if n := len(f.Sent()); n != 1 {
			t.Errorf("pushes after the reader's commit = %d, want 1", n)
		}
	})
	t.Run("a retry before MarkReady runs no pass until MarkReady", func(t *testing.T) {
		h, cs, f := retryAfterRestart(t, 5)
		quiet(t, h, cs, f)
		h.Service().MarkReady()
		h.Advance(0)
		if n := len(f.Sent()); n != 1 {
			t.Errorf("pushes after MarkReady = %d, want 1", n)
		}
	})
}

func TestRestartWithUndecidedRaise(t *testing.T) {
	r, _, _ := newPushRig(t)
	r.update(func(tx toast.Tx) error {
		txn := toast.WrapTxn(tx)
		return errors.Join(r.svc.Raise(txn, password("acc:1")), r.svc.Raise(txn, itemFailed("item:1")))
	})
	locked, _ := r.open(alice, "acc:1")
	f2 := &FakeSender{}
	r.restart(WithSender(f2))
	var undecided int
	r.update(func(tx toast.Tx) error {
		rows, err := tx.Undecided(10)
		undecided = len(rows)
		return err
	})
	if undecided != 0 {
		t.Fatalf("undecided after the start pass = %d, want 0", undecided)
	}
	if row, _ := r.open(alice, "item:1"); row.Push.State != toast.PushHeld {
		t.Errorf("the unlocked raise = %+v, want held by the start pass", row.Push)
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
	r.update(func(tx toast.Tx) error {
		rows, err := tx.CappedDue(end.Add(time.Hour), 10)
		due = len(rows)
		return err
	})
	if due != 0 {
		t.Errorf("CappedDue = %d rows, want 0", due)
	}
}

func TestRestartPastTTL(t *testing.T) {
	r := newRig(t)
	r.everything(alice)
	r.raise(release(testdata.KindReleaseBetter, "release:1", "sonarr", "A"), release(testdata.KindReleaseBetter, "release:2", "sonarr", "B"))
	first, _ := r.open(alice, "release:1")
	second, _ := r.open(alice, "release:2")
	second.ExpiresAt = second.ExpiresAt.Add(3 * time.Hour)
	r.update(func(tx toast.Tx) error { return tx.PutToast(second) })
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
	// firstSync is each kind's first Sync after a start, a clear or a
	// restore: the RaiseAfterClear kind raises and pushes after its 10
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
	for _, table := range []string{"toasts", "conditions"} {
		t.Run("after a clear of "+table, func(t *testing.T) {
			r, f, _ := newPushRig(t)
			firstSync(t, r, f)
			if table == "conditions" {
				r.sync(testdata.KindDiskFull)
				r.sync(testdata.KindArrDown)
				r.h.Advance(11 * time.Minute)
			}
			if err := r.store.reportClear(t.Context(), table); err != nil {
				t.Fatalf("reportClear: %v", err)
			}
			f2 := &FakeSender{}
			r.restart(WithSender(f2))
			r.readyAt(5)
			firstSync(t, r, f2)
		})
	}
	t.Run("after a restore that opens both namespaces empty", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		firstSync(t, r, f)
		r.store = NewMemStore(0, r.clock.Now)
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

func TestReconcile(t *testing.T) {
	t.Run("a grants-group clear expires orphaned deliveries, ends installations and makes a new key", func(t *testing.T) {
		r, f, c := newPushRig(t)
		f.Answer(503, 0)
		r.raise(password("acc:1"))
		locked, _ := r.open(alice, "acc:1")
		if ds := r.deliveries(locked.ID); len(ds) != 1 || ds[0].State != toast.DeliveryPending {
			t.Fatalf("deliveries = %+v, want one pending retry", ds)
		}
		old, err := r.svc.Key(t.Context())
		if err != nil {
			t.Fatalf("Key: %v", err)
		}
		if err := r.store.reportClear(t.Context(), "server_key"); err != nil {
			t.Fatalf("reportClear: %v", err)
		}
		// A grant written between the clear and the pass that reconciles it,
		// as a start's goroutines may race.
		later := toast.SubscriptionRow{
			ID: "sub-later", Account: alice, Installation: strings.Repeat("b", 32), Endpoint: "https://fcm.googleapis.com/fcm/send/later",
			CreatedAt: r.clock.Now(), CreatedSeq: 5,
		}
		r.update(func(tx toast.Tx) error {
			return errors.Join(
				tx.PutInstallation(toast.InstallationRow{ID: later.Installation, Account: alice, CreatedAt: r.clock.Now()}),
				tx.PutSubscription(later),
			)
		})
		r.raise(password("acc:2")) // a wake, so a pass reconciles
		if ds := r.deliveries(locked.ID); len(ds) != 1 || ds[0].State != toast.DeliveryExpired {
			t.Errorf("deliveries = %+v, want the orphan expired", ds)
		}
		second, _ := r.open(alice, "acc:2")
		if ds := r.deliveries(second.ID); len(ds) != 1 || ds[0].SubscriptionID != later.ID || ds[0].State != toast.DeliveryPending {
			t.Errorf("deliveries to the grant made after the clear = %+v, want one kept pending", ds)
		}
		var (
			inst  toast.InstallationRow
			key   toast.ServerKeyRow
			found bool
		)
		r.update(func(tx toast.Tx) error {
			var err error
			if inst, _, err = tx.Installation(c.Installation); err != nil {
				return err
			}
			key, found, err = tx.ServerKey()
			return err
		})
		if !inst.EndedAt.Equal(r.clock.Now()) {
			t.Errorf("installation EndedAt = %v, want now", inst.EndedAt)
		}
		var kept toast.InstallationRow
		r.update(func(tx toast.Tx) error {
			var err error
			kept, _, err = tx.Installation(later.Installation)
			return err
		})
		if !kept.EndedAt.IsZero() {
			t.Errorf("the installation subscribed after the clear ended at %v, want live", kept.EndedAt)
		}
		if !found || key.KeyID == old.KeyID {
			t.Errorf("server key = %+v (found %v), want a new pair", key, found)
		}
		if now, err := r.svc.Key(t.Context()); err != nil || now.KeyID != key.KeyID {
			t.Errorf("Key = %+v, %v, want the new pair", now, err)
		}
		if clears := r.clears(); len(clears) != 0 {
			t.Errorf("clears left = %+v, want none", clears)
		}
	})
	t.Run("a toasts clear takes windows, values and deliveries, and the next Sync baselines", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		r.sync(testdata.KindArrDown)
		r.sync(testdata.KindArrDown, arrDown("arr:x", "refused"))
		r.raise(release(testdata.KindReleaseBetter, "release:1", "sonarr", "A"))
		member, _ := r.open(alice, "release:1")
		f.Answer(503, 0)
		r.raise(password("acc:1"))
		if err := r.store.reportClear(t.Context(), "toasts"); err != nil {
			t.Fatalf("reportClear: %v", err)
		}
		r.restart()
		if _, found := r.window(member.Window); found {
			t.Error("the window outlived the toasts clear")
		}
		var due int
		r.update(func(tx toast.Tx) error {
			rows, err := tx.DueDeliveries(farFuture, 10)
			due = len(rows)
			return err
		})
		if due != 0 {
			t.Errorf("pending deliveries = %d, want none naming a gone toast", due)
		}
		r.sync(testdata.KindArrDown, arrDown("arr:x", "refused"), arrDown("arr:y", "refused"))
		for _, s := range []string{"arr:x", "arr:y"} {
			if _, ok := r.open(alice, s); ok {
				t.Errorf("%s raised at the Sync after the clear, want its baseline", s)
			}
		}
		if clears := r.clears(); len(clears) != 0 {
			t.Errorf("clears left = %+v, want none", clears)
		}
	})
}

var farFuture = time.Date(9999, time.December, 31, 0, 0, 0, 0, time.UTC)

func (r *rig) clears() []toast.Clear {
	r.t.Helper()
	var out []toast.Clear
	r.update(func(tx toast.Tx) error {
		var err error
		out, err = tx.Clears()
		return err
	})
	return out
}

// tokenStore records, per Update, the clear tokens Clears answered and the
// tokens AckClear took.
type tokenStore struct {
	*MemStore
	updates []*tokenUpdate
	mu      sync.Mutex
}

type tokenUpdate struct{ read, acked []string }

type tokenTx struct {
	toast.Tx
	u *tokenUpdate
}

func (s *tokenStore) Update(ctx context.Context, fn func(toast.Tx) error) error {
	u := &tokenUpdate{}
	err := s.MemStore.Update(ctx, func(tx toast.Tx) error { return fn(&tokenTx{Tx: tx, u: u}) })
	if err == nil {
		s.mu.Lock()
		s.updates = append(s.updates, u)
		s.mu.Unlock()
	}
	return err
}

func (t *tokenTx) Clears() ([]toast.Clear, error) {
	cs, err := t.Tx.Clears()
	for i := range cs {
		t.u.read = append(t.u.read, cs[i].Token)
	}
	return cs, err
}

func (t *tokenTx) AckClear(token string) error {
	t.u.acked = append(t.u.acked, token)
	return t.Tx.AckClear(token)
}

func TestReconcileToken(t *testing.T) {
	clk := NewClock(serviceStart)
	m := NewMemStore(0, clk.Now)
	if err := m.Update(t.Context(), func(tx toast.Tx) error {
		return errors.Join(
			tx.PutCondition(toast.ConditionRow{Kind: testdata.KindArrDown, Present: true, Since: serviceStart}),
			tx.PutCondition(toast.ConditionRow{Kind: testdata.KindArrDown, Subject: "arr:x", Present: true, Since: serviceStart}),
			tx.PutInstallation(toast.InstallationRow{ID: strings.Repeat("a", 32), Account: alice, CreatedAt: serviceStart}),
		)
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	for _, table := range []string{"toasts", "server_key"} {
		if err := m.reportClear(t.Context(), table); err != nil {
			t.Fatalf("reportClear: %v", err)
		}
	}
	ts := &tokenStore{MemStore: m}
	NewHarness(t, testdata.Table(), clk, ts, m.Expire)
	var reconciled int
	for _, u := range ts.updates {
		if len(u.read) == 0 {
			continue
		}
		reconciled++
		read, acked := slices.Sorted(slices.Values(u.read)), slices.Sorted(slices.Values(u.acked))
		if !slices.Equal(read, acked) {
			t.Errorf("an Update read tokens %v and acknowledged %v", read, acked)
		}
	}
	if reconciled != 1 {
		t.Errorf("Updates that read clears = %d, want the one that reconciled", reconciled)
	}
	var rows []string
	if err := m.View(t.Context(), func(tx toast.Tx) error {
		key, _, err := tx.ServerKey()
		rows = append(rows, fmt.Sprintf("%+v", key))
		insts, _, ierr := tx.Installations("", 10)
		rows = append(rows, fmt.Sprintf("%+v", insts))
		conds, cerr := collect(tx.ConditionsOf(testdata.KindArrDown))
		rows = append(rows, fmt.Sprintf("%+v", conds))
		left, lerr := tx.Clears()
		if len(left) != 0 {
			t.Errorf("clears left = %+v, want none", left)
		}
		return errors.Join(err, ierr, cerr, lerr)
	}); err != nil {
		t.Fatalf("View: %v", err)
	}
	for _, row := range rows {
		if strings.Contains(row, "clear-") {
			t.Errorf("a row holds a clear token: %s", row)
		}
	}
}
