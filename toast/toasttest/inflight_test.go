package toasttest

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/internal/store"
	"github.com/cplieger/go/toast/internal/testhook"
	"github.com/cplieger/go/toast/toasttest/testdata"
)

// during runs fn once, while the next push of f is on its way.
func during(f *FakeSender, fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sending = func() {
		f.mu.Lock()
		f.sending = nil
		f.mu.Unlock()
		fn()
	}
}

// text is alice's toast on item:1 with words of its own.
func text(words string) toast.Toast {
	in := itemFailed("item:1")
	in.Facts["item"] = words
	return in
}

// raiseNow raises in one transaction and runs no step, as another goroutine
// would while a push is on its way.
func (r *rig) raiseNow(in toast.Toast) {
	r.update(func(tx *store.Tx) error { return r.svc.Raise(tx.Context(), tx.DB(), in) })
}

// closedIn answers the ids the last push takes away.
func closedIn(t *testing.T, f *FakeSender) []string {
	t.Helper()
	all := f.Sent()
	closes, _ := cp(t, all[len(all)-1])["closes"].([]any)
	var ids []string
	for _, c := range closes {
		pair, _ := c.([]any)
		id, _ := pair[0].(string)
		ids = append(ids, id)
	}
	return ids
}

func TestNewerWordsWhileOlderAreOnTheirWay(t *testing.T) {
	t.Run("accepted: the newer ones replace them silently 2 minutes later", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		during(f, func() { r.raise(text("new")) })
		r.raise(text("old"))
		r.h.Advance(2*time.Minute - time.Second)
		if n := sent(f); n != 1 {
			t.Errorf("pushes in the 2 minutes after the first = %d, want none more", n)
		}
		r.h.Advance(time.Second)
		got := f.Sent()
		if len(got) != 2 || notification(t, got[1])["title"] != "new failed" || notification(t, got[1])["silent"] != true {
			t.Errorf("pushes = %+v, want the newer words as a silent second", got)
		}
	})
	t.Run("refused for good: the newer ones go at once", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		f.Answer(http.StatusBadRequest, 0)
		during(f, func() { r.raise(text("new")) })
		r.raise(text("old"))
		r.h.Advance(time.Second)
		got := f.Sent()
		if len(got) != 2 || notification(t, got[1])["title"] != "new failed" || notification(t, got[1])["silent"] == true {
			t.Errorf("pushes = %+v, want the newer words aloud", got)
		}
	})
	t.Run("a push service that fails is not asked again at once", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		f.Answer(http.StatusServiceUnavailable, 0)
		r.raise(text("old"))
		r.raise(text("new"))
		if n := sent(f); n != 1 {
			t.Errorf("attempts right after the failed one = %d, want 1", n)
		}
		r.h.Advance(2 * time.Second)
		if n := sent(f); n != 2 {
			t.Errorf("attempts 2 seconds later = %d, want 2", n)
		}
	})
	t.Run("the account went while they were: the answer is counted and nothing written", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		during(f, func() {
			r.update(func(tx *store.Tx) error {
				_, err := tx.DeleteAccount(alice)
				return err
			})
		})
		r.raise(text("old"))
		if n := r.counter("toast_push_total", "accepted"); n != 1 {
			t.Errorf("toast_push_total{accepted} = %v, want 1", n)
		}
	})
	t.Run("the newer ones have tries of their own", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		for range 4 {
			f.Answer(http.StatusServiceUnavailable, 0)
		}
		r.raise(text("old"))
		r.h.Advance(2 * time.Second)
		if n := sent(f); n != 2 {
			t.Fatalf("attempts of the older words = %d, want 2 of its 3", n)
		}
		r.raise(text("new"))
		r.h.Advance(10 * time.Second)
		r.h.Advance(10 * time.Second)
		r.h.Advance(30 * time.Second)
		if n := sent(f); n != 5 {
			t.Errorf("attempts = %d, want 2 for the older words and 3 for the newer", n)
		}
	})
}

// TestADeviceKeepsWhatItHas follows a toast a device accepted, whatever
// ended its delivery: a later push takes it away once it is closed.
func TestADeviceKeepsWhatItHas(t *testing.T) {
	t.Run("shown on a page while the push was on its way", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		var id string
		during(f, func() {
			one := shown(r, "item:1")
			id = one.ID
			if err := r.svc.Shown(t.Context(), testdata.Session(alice), []toast.Shown{one}); err != nil {
				t.Errorf("Shown: %v", err)
			}
		})
		r.raise(itemFailed("item:1"))
		r.closeSubject("item:1", toast.Resolved)
		r.raise(itemFailed("item:2"))
		if got := closedIn(t, f); !slices.Equal(got, []string{id}) {
			t.Errorf("closes = %v, want %s", got, id)
		}
		if n := r.counter("toast_push_total", "accepted"); n != 2 {
			t.Errorf("toast_push_total{accepted} = %v, want 2", n)
		}
	})
	t.Run("shown on a page while a replacement waited", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		r.raise(text("old"))
		r.h.OpenPage(alice)
		r.raise(text("new"))
		one := shown(r, "item:1")
		r.h.Shown(alice, one)
		r.raise(text("newest"))
		r.h.Advance(2 * time.Minute)
		got := f.Sent()
		if len(got) != 2 || notification(t, got[1])["silent"] != true {
			t.Errorf("pushes = %+v, want the newest words as a silent second", got)
		}
		r.raise(text("last"))
		r.h.Shown(alice, shown(r, "item:1"))
		r.closeSubject("item:1", toast.Resolved)
		r.raise(itemFailed("item:2"))
		r.h.Advance(10 * time.Second)
		if got := closedIn(t, f); !slices.Equal(got, []string{one.ID}) {
			t.Errorf("closes = %v, want %s", got, one.ID)
		}
	})
}

func TestLockedOutlivesTheNext(t *testing.T) {
	t.Run("a mute after a dismissal", func(t *testing.T) {
		f := &FakeSender{}
		f.Answer(http.StatusServiceUnavailable, 0)
		r, _, _ := newPushRig(t, WithSender(f))
		r.raise(password("acc:1"))
		if err := r.svc.Dismiss(t.Context(), testdata.Session(alice), shown(r, "acc:1").ID); err != nil {
			t.Fatalf("Dismiss: %v", err)
		}
		r.closeSubject("acc:1", toast.Muted)
		r.h.Advance(time.Minute)
		if n := sent(f); n != 2 {
			t.Errorf("pushes = %d, want the attempt and its retry", n)
		}
	})
	t.Run("a second notice on its subject, for a device the first one signed out", func(t *testing.T) {
		r, f, _ := newPushRig(t)
		at := func(seq uint64) toast.Toast {
			in := password("acc:1")
			in.Devices = toast.AtSeq(seq)
			return in
		}
		r.commit(func(ctx context.Context, s *toast.Service, tx *sqlitestore.Tx) error {
			if err := s.Raise(ctx, tx, at(6)); err != nil {
				return err
			}
			if err := s.EndGrants(ctx, tx, toast.End{Account: alice, Seq: 6, AccountWide: true}); err != nil {
				return err
			}
			return s.Raise(ctx, tx, at(7))
		})
		if n := sent(f); n != 1 {
			t.Errorf("pushes = %d, want the first notice, which the device is owed", n)
		}
	})
}

// TestLockedPushesStandApart gives each notice about an account a place of
// its own at the push service and on the device, where an ordinary toast's
// newer words take the older ones'.
func TestLockedPushesStandApart(t *testing.T) {
	r, f, _ := newPushRig(t)
	r.raise(password("acc:1"))
	r.raise(password("acc:1"))
	r.raise(text("old"))
	r.raise(text("new"))
	r.h.Advance(2 * time.Minute)
	got := f.Sent()
	if len(got) != 4 {
		t.Fatalf("pushes = %d, want 4", len(got))
	}
	tag := func(i int) any { return notification(t, got[i])["tag"] }
	if got[0].Topic == got[1].Topic || tag(0) == tag(1) {
		t.Errorf("two notices share topic %q and tag %v, want each its own", got[0].Topic, tag(0))
	}
	if got[2].Topic != got[3].Topic || tag(2) != tag(3) {
		t.Errorf("an ordinary toast's topics %q and %q, tags %v and %v; want one of each", got[2].Topic, got[3].Topic, tag(2), tag(3))
	}
}

func TestLockedRaiseEndsAFold(t *testing.T) {
	r := newRig(t)
	r.update(func(tx *store.Tx) error {
		now := r.clock.Now()
		return tx.PutToast(&store.Toast{
			ID: "fold", Receiver: alice, Kind: testdata.KindReleaseFold, Subject: "acc:1", Route: "/", Facts: map[string]any{"n": int64(2)},
			RaisedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Hour), State: toast.Open, Push: store.Push{State: toast.PushSent},
		})
	})
	r.raise(password("acc:1"))
	if row, _ := r.open(alice, "acc:1"); row.Kind != testdata.KindPassword {
		t.Errorf("open on the subject = %q, want the notice about the account", row.Kind)
	}
}

// TestManyPushes sends more than one hand-off holds.
func TestManyPushes(t *testing.T) {
	r, f, _ := newPushRig(t)
	many := make([]toast.Toast, 300)
	for i := range many {
		many[i] = toast.Toast{Kind: testdata.KindDiskFull, Subject: fmt.Sprintf("disk:/%d", i), To: toast.Role(admins), Facts: map[string]any{"volume": "/a"}}
	}
	r.raise(many...)
	r.h.Advance(time.Second)
	if n := sent(f); n != len(many) {
		t.Errorf("pushes = %d, want %d", n, len(many))
	}
}

// TestForgetPastTheTTL forgets an account whose last notice could not be
// sent within its TTL, because the app's log was never read to its end.
func TestForgetPastTheTTL(t *testing.T) {
	r, f, _ := newPushRig(t)
	r.h.SetHead(100)
	r.raise(password("acc:1"))
	r.commit(func(ctx context.Context, s *toast.Service, tx *sqlitestore.Tx) error { return s.Forget(ctx, tx, alice) })
	if len(r.rows(alice)) == 0 {
		t.Fatal("the account's rows went while it was owed a notice")
	}
	r.h.Advance(8 * 24 * time.Hour)
	if rows := r.rows(alice); len(rows) != 0 || sent(f) != 0 {
		t.Errorf("rows = %d after the notice's TTL with %d pushes, want the account gone", len(rows), sent(f))
	}
}

// TestShownWhileItWaitsAtTheGate shows a toast on a page while its push
// waits behind two that hang: the checks run once it is its turn.
func TestShownWhileItWaitsAtTheGate(t *testing.T) {
	clk := NewClock(serviceStart)
	db := newDB(t)
	f := &FakeSender{}
	h := &Harness{t: t, db: db, clock: clk}
	d, err := testhook.New(h.config(testdata.Table(), &harnessOptions{sender: f}), testhook.Hooks{Clock: clk.m, NewSender: f.newSender(clk.Now, h.subscriptionOf), AddLoops: idleLoops})
	if err != nil {
		t.Fatalf("testhook.New: %v", err)
	}
	svc, _ := d.Service().(*toast.Service)
	r := &rig{t: t, h: h, db: db, clock: clk, svc: svc}
	svc.MarkReady()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	eventually(t, "the key's opening", func() bool { _, err := svc.Key(ctx); return err == nil })
	r.everything(alice)
	if _, err := svc.Subscribe(ctx, testdata.Session(alice), subscribeReq(newDevice(t, 1))); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	onTheirWay, release := make(chan struct{}, 3), make(chan struct{})
	f.mu.Lock()
	f.sending = func() {
		onTheirWay <- struct{}{}
		<-release
	}
	f.mu.Unlock()
	clk.Advance(time.Minute)
	r.raiseNow(itemFailed("item:1"))
	r.raiseNow(itemFailed("item:2"))
	<-onTheirWay
	<-onTheirWay
	r.raiseNow(itemFailed("item:3"))
	eventually(t, "the third one's decision", func() bool { return r.pushState("item:3") == toast.PushSent })
	time.Sleep(50 * time.Millisecond) // the third sender reaches the gate; too short a wait hides a fault and never makes one
	if err := svc.Shown(ctx, testdata.Session(alice), []toast.Shown{shown(r, "item:3")}); err != nil {
		t.Fatalf("Shown: %v", err)
	}
	close(release)
	eventually(t, "the first two pushes", func() bool { return sent(f) >= 2 })
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
	if n := sent(f); n != 2 {
		t.Errorf("pushes = %d, want the two without the one a page has shown", n)
	}
}
