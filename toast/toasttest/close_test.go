package toasttest

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/internal/store"
	"github.com/cplieger/go/toast/toasttest/testdata"
)

func TestClose(t *testing.T) {
	for _, cause := range []toast.Cause{toast.Resolved, toast.Muted} {
		t.Run(fmt.Sprintf("cause %d ends the pending deliveries expired", cause), func(t *testing.T) {
			r := newRig(t)
			r.raise(itemFailed("item:1"))
			row, _ := r.open(alice, "item:1")
			r.update(func(tx *store.Tx) error {
				return errors.Join(
					putSub(tx, store.Subscription{ID: "s1", Account: alice}, ""),
					putSub(tx, store.Subscription{ID: "s2", Account: alice}, ""),
					tx.PutPush(row.ID, store.Push{State: toast.PushSent}),
					tx.PutDelivery(&store.Delivery{ToastID: row.ID, SubscriptionID: "s1", State: store.DeliveryPending, NextAt: serviceStart}),
					tx.PutDelivery(&store.Delivery{ToastID: row.ID, SubscriptionID: "s2", State: store.DeliveryAccepted, SettledAt: serviceStart}),
				)
			})
			r.closeSubject("item:1", cause)
			ds := r.deliveries(row.ID)
			if len(ds) != 2 || ds[0].State != store.DeliveryExpired || ds[1].State != store.DeliveryAccepted {
				t.Errorf("deliveries = %+v, want s1 expired and s2 kept", ds)
			}
			got := r.toast(row.ID)
			want := store.CauseResolved
			if cause == toast.Muted {
				want = store.CauseMuted
			}
			if got.State != toast.Closed || got.Cause != want || !got.ClosedAt.Equal(serviceStart) {
				t.Errorf("row = %+v, want closed %v now", got, want)
			}
		})
	}
	for _, state := range []toast.PushState{toast.PushHeld, toast.PushCapped, toast.PushNew} {
		t.Run(fmt.Sprintf("a row in push state %d never writes a delivery", state), func(t *testing.T) {
			r := newRig(t)
			r.raise(itemFailed("item:1"))
			row, _ := r.open(alice, "item:1")
			r.update(func(tx *store.Tx) error { return tx.PutPush(row.ID, store.Push{State: state, HoldUntil: serviceStart}) })
			r.closeSubject("item:1", toast.Resolved)
			if got := r.toast(row.ID); got.Push.State != toast.PushNone {
				t.Errorf("Push = %v, want PushNone, so the loop never sends it", got.Push.State)
			}
		})
	}
	t.Run("every receiver's open toast of the subject, and nothing for none", func(t *testing.T) {
		r := newRig(t)
		r.raise(release(testdata.KindReleaseBetter, "release:1", "sonarr", "S"))
		r.closeSubject("release:1", toast.Resolved)
		r.closeSubject("release:none", toast.Resolved)
		if _, ok := r.open(alice, "release:1"); ok {
			t.Error("alice's row is open")
		}
		if _, ok := r.open(bob, "release:1"); ok {
			t.Error("bob's row is open")
		}
	})
}

func TestClosePrefix(t *testing.T) {
	t.Run("closes under the prefix and not past its separator", func(t *testing.T) {
		r := newRig(t)
		r.raise(itemFailed("entry:12:a"), itemFailed("entry:12:b"), itemFailed("entry:123:a"))
		r.raise(release(testdata.KindReleaseBetter, "entry:12:c", "sonarr", "S"))
		r.closePrefix("entry:12:", toast.Muted)
		for _, s := range []string{"entry:12:a", "entry:12:b", "entry:12:c"} {
			if _, ok := r.open(alice, s); ok {
				t.Errorf("%s is open", s)
			}
		}
		if _, ok := r.open(bob, "entry:12:c"); ok {
			t.Error("bob's entry:12:c is open")
		}
		if _, ok := r.open(alice, "entry:123:a"); !ok {
			t.Error("entry:123:a closed")
		}
	})
	t.Run("300 matching toasts close in one call", func(t *testing.T) {
		r := newRig(t)
		ts := make([]toast.Toast, 300)
		for i := range ts {
			ts[i] = itemFailed(fmt.Sprintf("p:%03d", i))
		}
		r.raise(ts...)
		r.closePrefix("p:", toast.Resolved)
		for _, row := range r.rows(alice) {
			if row.State == toast.Open {
				t.Fatalf("%s still open", row.Subject)
			}
		}
	})
	for _, prefix := range []string{"", string(make([]byte, 129))} {
		t.Run(fmt.Sprintf("a prefix of %d bytes closes nothing", len(prefix)), func(t *testing.T) {
			r := newRig(t)
			r.raise(itemFailed("item:1"))
			r.closePrefix(prefix, toast.Resolved)
			r.closePrefix(prefix, toast.Resolved)
			if _, ok := r.open(alice, "item:1"); !ok {
				t.Error("the row closed")
			}
			if lines := r.log.named("toast.call.refused"); len(lines) != 1 || lines[0].attrs["code"] != "prefix" {
				t.Errorf("toast.call.refused = %+v, want one with code prefix", lines)
			}
		})
	}
	t.Run("a present condition it closed raises nothing at the next Sync", func(t *testing.T) {
		r := newRig(t)
		r.sync(testdata.KindItemStalled)
		r.sync(testdata.KindItemStalled, itemStalled("job:1", "copy"))
		r.closePrefix("job:", toast.Resolved)
		r.sync(testdata.KindItemStalled, itemStalled("job:1", "copy"))
		if _, ok := r.open(alice, "job:1"); ok {
			t.Error("the next Sync raised the closed condition again")
		}
	})
}

func TestClosePrefixPastLockedRows(t *testing.T) {
	table := testdata.Table()
	for i := range table.Kinds {
		if table.Kinds[i].Name == testdata.KindRoundDigest {
			table.Kinds[i].Subject = "a:0:{profile}:{date}"
		}
	}
	r := newRigOn(t, table, 0)
	r.everything(alice)
	locked := make([]toast.Toast, 0, 257)
	for i := range 256 {
		locked = append(locked, password(fmt.Sprintf("a0-%03d", i)))
	}
	locked = append(locked, password("a:m:150x"))
	r.raise(locked...)
	unlocked := make([]toast.Toast, 300)
	for i := range unlocked {
		unlocked[i] = itemFailed(fmt.Sprintf("a:m:%03d", i))
	}
	r.raise(unlocked...)
	r.raise(round("a:r:1", alice, "hd"), round("a:r:2", alice, "hd"))
	r.commit(func(ctx context.Context, s *toast.Service, tx *sqlitestore.Tx) error {
		return s.DigestDue(ctx, tx, testdata.KindRoundDigest)
	})
	digest, ok := r.open(alice, "a:0:hd:2026-12-17")
	if !ok {
		t.Fatal("no digest under a")
	}
	r.closePrefix("a", toast.Muted)
	open, members := 0, 0
	for _, row := range r.rows(alice) {
		switch {
		case row.State == toast.Open:
			open++
			if !row.Locked {
				t.Errorf("unlocked %s left open", row.Subject)
			}
		case row.Kind == testdata.KindRound:
			members++
			if row.Cause != store.CauseMuted {
				t.Errorf("member %s cause = %v, want muted, not folded", row.Subject, row.Cause)
			}
		}
	}
	if open != 257 || members != 2 {
		t.Errorf("open = %d, members closed = %d, want 257 and 2", open, members)
	}
	if got := r.toast(digest.ID); got.State != toast.Closed || got.Cause != store.CauseMuted {
		t.Errorf("digest = state %v cause %v, want closed muted with its last member", got.State, got.Cause)
	}
}
