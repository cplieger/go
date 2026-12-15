package toasttest

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/toasttest/testdata"
)

// twoDevices subscribes two installations of alice under one session, as
// Safari's Dock app and its tab do.
func twoDevices(t *testing.T, r *rig) (first, second toast.Created) {
	t.Helper()
	return r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1))), r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 2)))
}

func (r *rig) endGrants(e toast.End) {
	r.t.Helper()
	r.commit(func(s *toast.Service, txn toast.Txn) error { return s.EndGrants(txn, e) })
}

func TestAccountCalls(t *testing.T) {
	t.Run("an AccountWide end with a Tag keeps only that installation's grant when two share the kept session", func(t *testing.T) {
		r := newGrantRig(t)
		kept, other := twoDevices(t, r)
		r.endGrants(toast.End{Account: alice, Seq: 9, AccountWide: true, KeptSession: "session-alice", Tag: kept.Installation})
		if row, _ := r.subscription(kept.ID); row.EndSeq != 0 {
			t.Errorf("the tagged grant ended at %d, want kept", row.EndSeq)
		}
		if row, _ := r.subscription(other.ID); row.EndSeq != 9 {
			t.Errorf("the other grant's end_seq = %d, want 9", row.EndSeq)
		}
		if inst, _ := r.installation(other.Installation); !inst.EndedAt.Equal(r.clock.Now()) {
			t.Error("the installation left with no live grant has no ended_at")
		}
		if inst, _ := r.installation(kept.Installation); !inst.EndedAt.IsZero() {
			t.Error("the kept installation was ended")
		}
	})
	t.Run("an AccountWide end keeps none with no Tag, or a Tag whose grant another session renewed", func(t *testing.T) {
		for name, e := range map[string]toast.End{
			"no tag":              {Account: alice, Seq: 9, AccountWide: true, KeptSession: "session-alice"},
			"another session":     {Account: alice, Seq: 9, AccountWide: true, KeptSession: "session-2"},
			"a disable or delete": {Account: alice, Seq: 9, AccountWide: true},
		} {
			t.Run(name, func(t *testing.T) {
				r := newGrantRig(t)
				first, second := twoDevices(t, r)
				e.Tag = first.Installation
				if name == "no tag" {
					e.Tag = ""
				}
				r.endGrants(e)
				for _, c := range []toast.Created{first, second} {
					if row, _ := r.subscription(c.ID); row.EndSeq != 9 {
						t.Errorf("grant %s end_seq = %d, want 9", c.ID, row.EndSeq)
					}
				}
			})
		}
	})
	t.Run("an AccountWide end with no kept session ends a grant no session renewed, even under its Tag", func(t *testing.T) {
		r := newGrantRig(t)
		c := r.subscribe(session(alice, ""), subscribeReq(newDevice(t, 1)))
		r.endGrants(toast.End{Account: alice, Seq: 9, AccountWide: true, Tag: c.Installation})
		if row, _ := r.subscription(c.ID); row.EndSeq != 9 {
			t.Errorf("the grant's end_seq = %d, want 9", row.EndSeq)
		}
	})
	t.Run("a partial end ends only the grants its sessions renewed, on that account", func(t *testing.T) {
		r := newGrantRig(t)
		ended := r.subscribe(session(alice, "s1"), subscribeReq(newDevice(t, 1)))
		live := r.subscribe(session(alice, "s2"), subscribeReq(newDevice(t, 2)))
		bobs := r.subscribe(session(bob, "s1"), subscribeReq(newDevice(t, 3)))
		r.endGrants(toast.End{Account: alice, Seq: 9, Sessions: []string{"s1"}})
		for id, want := range map[string]uint64{ended.ID: 9, live.ID: 0, bobs.ID: 0} {
			if row, _ := r.subscription(id); row.EndSeq != want {
				t.Errorf("grant %s end_seq = %d, want %d", id, row.EndSeq, want)
			}
		}
		r.endGrants(toast.End{Account: alice, Seq: 12, AccountWide: true})
		if row, _ := r.subscription(ended.ID); row.EndSeq != 9 {
			t.Errorf("a later end moved an ended grant's end_seq to %d, want 9 kept", row.EndSeq)
		}
	})
	t.Run("EndGrants with Seq 0 is refused", func(t *testing.T) {
		r := newGrantRig(t)
		err := r.store.Update(t.Context(), func(tx toast.Tx) error {
			return r.svc.EndGrants(toast.WrapTxn(tx), toast.End{Account: alice, AccountWide: true})
		})
		if err == nil {
			t.Error("EndGrants with Seq 0 answered nil")
		}
	})
	t.Run("EndGrants then Forget in one transaction drains only after owed locked deliveries settle", func(t *testing.T) {
		testForget(t)
	})
	t.Run("Discontinue ends every grant and keeps every installation and stop marker", func(t *testing.T) {
		testDiscontinue(t)
	})
	t.Run("Reset clears the person data and makes a new key under the epoch", func(t *testing.T) {
		testReset(t)
	})
	t.Run("ReadCursor and Advance", func(t *testing.T) {
		r := newRig(t)
		var (
			c     toast.Cursor
			found bool
		)
		r.commit(func(s *toast.Service, txn toast.Txn) error {
			var err error
			c, found, err = s.ReadCursor(txn)
			return err
		})
		if found {
			t.Errorf("ReadCursor after a first start = %+v, want none", c)
		}
		r.commit(func(s *toast.Service, txn toast.Txn) error {
			return s.Advance(txn, toast.Cursor{Seq: 41, Epoch: "epoch-1"})
		})
		r.commit(func(s *toast.Service, txn toast.Txn) error {
			var err error
			c, found, err = s.ReadCursor(txn)
			return err
		})
		if !found || c != (toast.Cursor{Seq: 41, Epoch: "epoch-1"}) {
			t.Errorf("ReadCursor = %+v, %v; want 41 under epoch-1", c, found)
		}
		if cp := r.checkpoint(); cp != 41 {
			t.Errorf("Checkpoint = %d, want 41", cp)
		}
	})
}

func (r *rig) checkpoint() uint64 {
	r.t.Helper()
	var cp uint64
	if err := r.store.View(r.t.Context(), func(tx toast.Tx) error {
		var err error
		cp, _, err = tx.Checkpoint()
		return err
	}); err != nil {
		r.t.Fatalf("Checkpoint: %v", err)
	}
	return cp
}

func testForget(t *testing.T) {
	f := &FakeSender{}
	f.Answer(http.StatusServiceUnavailable, 0)
	f.Answer(http.StatusServiceUnavailable, 0)
	r := newGrantRig(t, WithSender(f))
	c := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1)))
	bobs := r.subscribe(testdata.Session(bob), subscribeReq(newDevice(t, 2)))
	r.everything(alice)
	r.raise(itemFailed("job:1"))
	r.commit(func(s *toast.Service, txn toast.Txn) error {
		deleted := password("acc:9")
		deleted.Devices = toast.AtSeq(9)
		return errors.Join(
			s.Raise(txn, deleted),
			s.EndGrants(txn, toast.End{Account: alice, Seq: 9, AccountWide: true}),
			s.Forget(txn, alice),
		)
	})
	notice, found := r.open(alice, "acc:9")
	ds := r.deliveries(notice.ID)
	if !found || len(ds) != 1 || ds[0].SubscriptionID != c.ID || ds[0].State != toast.DeliveryPending {
		t.Fatalf("the deletion notice = %+v with deliveries %+v, want one pending to the ended grant", notice, ds)
	}
	r.h.Advance(time.Minute)
	if rows := r.rows(alice); len(rows) != 2 {
		t.Errorf("alice's rows while a locked delivery is owed = %d, want 2 kept", len(rows))
	}
	if _, found := r.subscription(c.ID); !found {
		t.Error("the grant owed a locked delivery was deleted")
	}
	r.update(func(tx toast.Tx) error {
		ds[0].State, ds[0].SettledAt = toast.DeliveryAccepted, r.clock.Now()
		return tx.PutDelivery(ds[0])
	})
	r.h.Advance(time.Minute)
	if rows := r.rows(alice); len(rows) != 0 {
		t.Errorf("alice's rows after the owed delivery settled = %+v, want none", rows)
	}
	if _, found := r.subscription(c.ID); found {
		t.Error("alice's subscription survived the drain")
	}
	if _, found := r.installation(c.Installation); found {
		t.Error("alice's installation survived the drain")
	}
	if p, err := r.svc.Preferences(t.Context(), testdata.Session(alice)); err != nil || p.Revision != "" {
		t.Errorf("alice's preferences after the drain = %+v, %v; want none stored", p, err)
	}
	if _, found := r.subscription(bobs.ID); !found {
		t.Error("bob's grant went with alice's data")
	}
	var marked []string
	if err := r.store.View(t.Context(), func(tx toast.Tx) error {
		var err error
		marked, _, err = tx.Forgotten("", 10)
		return err
	}); err != nil || len(marked) != 0 {
		t.Errorf("Forgotten after the drain = %v, %v; want none", marked, err)
	}
}

// forgottenTx counts Forgotten reads, as a write transaction's.
type forgottenTx struct {
	toast.Tx
	reads *atomic.Int64
}

func (f forgottenTx) Forgotten(from string, limit int) ([]string, string, error) {
	f.reads.Add(1)
	return f.Tx.Forgotten(from, limit)
}

func TestForgetOwedWritesNothing(t *testing.T) {
	r := newGrantRig(t)
	r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1)))
	f := &FakeSender{}
	for range 100 {
		f.Answer(http.StatusServiceUnavailable, 0)
	}
	var reads atomic.Int64
	store := &txStore{MemStore: r.store, update: func(tx toast.Tx) toast.Tx { return forgottenTx{tx, &reads} }}
	h := NewHarness(t, testdata.Table(), r.clock, store, r.store.Expire, WithSender(f))
	h.SetHead(5)
	h.Service().MarkReady()
	h.Commit(func(txn toast.Txn) error {
		return errors.Join(h.Service().Raise(txn, password("acc:9")), h.Service().Forget(txn, alice))
	})
	for range 3 {
		h.Advance(time.Minute)
	}
	if n := reads.Load(); n != 0 {
		t.Errorf("Forgotten reads in write transactions while a locked delivery is owed = %d, want 0", n)
	}
	if rows := r.rows(alice); len(rows) != 1 {
		t.Errorf("alice's rows = %d, want the owed notice kept", len(rows))
	}
}

func testDiscontinue(t *testing.T) {
	r := newGrantRig(t)
	here, there := twoDevices(t, r)
	if err := r.svc.Stop(t.Context(), testdata.Session(alice), r.proof(here), there.ID, nil); err == nil {
		t.Fatal("Stop of another installation with a nil confirmOther answered nil")
	}
	if err := r.svc.Stop(t.Context(), testdata.Session(alice), r.proof(here), there.ID, func(context.Context) error { return nil }); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	third := r.subscribe(testdata.Session(bob), subscribeReq(newDevice(t, 3)))
	r.update(func(tx toast.Tx) error {
		return tx.PutDelivery(toast.DeliveryRow{ToastID: toast1, SubscriptionID: third.ID, State: toast.DeliveryPending, NextAt: serviceStart})
	})
	r.commit(func(s *toast.Service, txn toast.Txn) error {
		return s.Advance(txn, toast.Cursor{Seq: 5, Epoch: "epoch-1"})
	})
	r.commit(func(s *toast.Service, txn toast.Txn) error { return s.Discontinue(txn, 12) })
	if n := r.subscriptionCount(); n != 0 {
		t.Errorf("SubscriptionCount = %d, want 0", n)
	}
	if ds := r.deliveries(toast1); len(ds) != 1 || ds[0].State != toast.DeliveryExpired {
		t.Errorf("the pending delivery = %+v, want expired with nothing sent", ds)
	}
	for _, id := range []string{here.Installation, there.Installation, third.Installation} {
		if _, found := r.installation(id); !found {
			t.Errorf("installation %s was deleted", id)
		}
	}
	if inst, _ := r.installation(there.Installation); inst.StoppedAt.IsZero() {
		t.Error("the stop marker did not survive")
	}
	var c toast.Cursor
	r.commit(func(s *toast.Service, txn toast.Txn) error {
		var err error
		c, _, err = s.ReadCursor(txn)
		return err
	})
	if c != (toast.Cursor{Seq: 12, Epoch: "epoch-1"}) || r.checkpoint() != 12 {
		t.Errorf("the cursor = %+v, checkpoint %d; want head 12 under the kept epoch", c, r.checkpoint())
	}
	lines := r.log.named("toast.grants.discontinued")
	if len(lines) != 1 || lines[0].level != slog.LevelWarn || lines[0].attrs["head"] != "12" || lines[0].attrs["grants"] != "2" {
		t.Errorf("toast.grants.discontinued lines = %+v, want one warn at head 12 for 2 grants", lines)
	}
}

func testReset(t *testing.T) {
	r := newGrantRig(t)
	c := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1)))
	r.everything(alice)
	r.raise(itemFailed("job:1"))
	r.sync(testdata.KindItemStalled)
	old, _ := serverKey(t, r.store)
	// No Harness step runs after this commit, so Key must find the new pair itself.
	r.update(func(tx toast.Tx) error { return r.svc.Reset(toast.WrapTxn(tx), "epoch-2", 30) })
	if rows := r.rows(alice); len(rows) != 0 {
		t.Errorf("toasts after Reset = %+v, want none", rows)
	}
	if _, found := r.installation(c.Installation); found || r.subscriptionCount() != 0 {
		t.Error("an installation or subscription survived Reset")
	}
	if p, _ := r.svc.Preferences(t.Context(), testdata.Session(alice)); p.Revision != "" {
		t.Error("the preference row survived Reset")
	}
	r.update(func(tx toast.Tx) error {
		_, found, err := tx.Condition(testdata.KindItemStalled, "")
		if found {
			t.Error("the kind's baseline row survived Reset")
		}
		return err
	})
	key, _ := serverKey(t, r.store)
	if key.KeyID == old.KeyID || key.Epoch != "epoch-2" {
		t.Errorf("the key after Reset = %s under %q, want a new pair under epoch-2", key.KeyID, key.Epoch)
	}
	k, err := r.svc.Key(t.Context())
	if err != nil || k.KeyID != key.KeyID || k.PublicKey != base64.RawURLEncoding.EncodeToString(key.Public) || k.AccountsEpoch != "epoch-2" {
		t.Errorf("Key after Reset = %+v, %v; want the new pair under epoch-2", k, err)
	}
	if r.checkpoint() != 30 {
		t.Errorf("checkpoint = %d, want 30", r.checkpoint())
	}
	if lines := r.log.named("toast.people.reset"); len(lines) != 1 || lines[0].level != slog.LevelWarn || lines[0].attrs["head"] != "30" {
		t.Errorf("toast.people.reset lines = %+v, want one warn at head 30", lines)
	}
}

func TestVerifyProof(t *testing.T) {
	r := newGrantRig(t)
	c := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1)))
	if id, err := r.svc.VerifyProof(t.Context(), alice, c.Proof); err != nil || id != c.Installation {
		t.Errorf("VerifyProof = %q, %v; want the installation", id, err)
	}
	wrong := []byte(c.Proof)
	wrong[len(wrong)-2] ^= 1
	for name, c := range map[string]struct{ account, header string }{
		"malformed":       {alice, c.Proof[:75]},
		"unknown":         {alice, strings.Repeat("0", 32) + c.Proof[32:]},
		"a wrong secret":  {alice, string(wrong)},
		"another account": {bob, c.Proof},
	} {
		t.Run(name, func(t *testing.T) {
			if id, err := r.svc.VerifyProof(t.Context(), c.account, c.header); err != nil || id != "" {
				t.Errorf("VerifyProof = %q, %v; want none", id, err)
			}
		})
	}
	stopped := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 2)))
	if err := r.svc.Stop(t.Context(), testdata.Session(alice), r.proof(c), stopped.ID, func(context.Context) error { return nil }); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if id, err := r.svc.VerifyProof(t.Context(), alice, stopped.Proof); err != nil || id != stopped.Installation {
		t.Errorf("VerifyProof of a stopped installation = %q, %v; want its installation", id, err)
	}
	r.commit(func(s *toast.Service, txn toast.Txn) error {
		return s.Advance(txn, toast.Cursor{Seq: 5, Epoch: "epoch-2"})
	})
	if id, err := r.svc.VerifyProof(t.Context(), alice, c.Proof); err != nil || id != "" {
		t.Errorf("VerifyProof under another epoch = %q, %v; want none", id, err)
	}
	if _, found := r.installation(c.Installation); !found {
		t.Error("VerifyProof deleted the other epoch's installation; it only reads")
	}
}

func TestVerifyProofReturnsAFailedRead(t *testing.T) {
	r := newGrantRig(t)
	c := r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1)))
	store := &failViewStore{MemStore: r.store}
	r2 := r.restartOn(store, &FakeSender{})
	store.fail.Store(true)
	id, err := r2.svc.VerifyProof(t.Context(), alice, c.Proof)
	store.fail.Store(false)
	if !errors.Is(err, errReadDown) || id != "" {
		t.Errorf("VerifyProof with the store's reads down = %q, %v; want the read's error", id, err)
	}
}
