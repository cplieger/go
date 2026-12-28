package toasttest

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/internal/store"
	"github.com/cplieger/go/toast/internal/testhook"
	"github.com/cplieger/go/toast/toasttest/testdata"
)

// eventually polls cond until it holds, failing t after 5 s.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen within 5 s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestRunLoops runs Run's own goroutines, the delivery loop, the senders
// and their queue, on the Clock: a held raise pushes once the clock passes
// its hold, and Run returns once ctx ends.
func TestRunLoops(t *testing.T) {
	clk := NewClock(serviceStart)
	db := newDB(t)
	f := &FakeSender{}
	h := &Harness{t: t, db: db, clock: clk}
	d, err := testhook.New(h.config(testdata.Table(), &harnessOptions{sender: f}), testhook.Hooks{Clock: clk.m, NewSender: f.newSender(clk.Now, h.subscriptionOf), AddLoops: idleLoops})
	if err != nil {
		t.Fatalf("testhook.New: %v", err)
	}
	svc, _ := d.Service().(*toast.Service)
	svc.MarkReady()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	eventually(t, "the key's opening", func() bool { _, err := svc.Key(ctx); return err == nil })
	if err := save(ctx, db, clk, 0, func(tx *store.Tx) error {
		return tx.PutPreferences(&store.Preferences{Account: alice, Preset: testdata.PresetEverything})
	}); err != nil {
		t.Fatalf("PutPreferences: %v", err)
	}
	if _, err := svc.Subscribe(ctx, testdata.Session(alice), subscribeReq(newDevice(t, 1))); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	for _, subject := range []string{"item:1", "item:2"} {
		if err := save(ctx, db, clk, 0, func(tx *store.Tx) error { return svc.Raise(tx.Context(), tx.DB(), itemFailed(subject)) }); err != nil {
			t.Fatalf("Raise: %v", err)
		}
	}
	eventually(t, "the loop's hold decision", func() bool {
		var held int
		_ = read(ctx, db, clk, func(tx *store.Tx) error {
			rows, err := tx.Waiting(serviceStart.Add(time.Hour), true, 10)
			held = len(rows)
			return err
		})
		return held == 2
	})
	if n := len(f.Sent()); n != 0 {
		t.Fatalf("pushes inside the start's hold = %d, want 0", n)
	}
	clk.Advance(30 * time.Second)
	eventually(t, "both pushes", func() bool { return len(f.Sent()) == 2 })
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after ctx ended")
	}
}

// TestSendEndsWithItsContext cancels a sender that waits for the app's log,
// which answers no more: the delivery stays pending and nothing waits on.
func TestSendEndsWithItsContext(t *testing.T) {
	var (
		reads atomic.Int64
		armed atomic.Bool
	)
	stuck := make(chan struct{})
	r, f, _ := newPushRig(t, WithConfig(func(cfg *toast.Config) {
		head := cfg.Head
		cfg.Head = func(ctx context.Context, tx *sqlitestore.Tx) (uint64, error) {
			// The pass reads the log first and the send it hands off second.
			if reads.Add(1) != 2 || !armed.Load() {
				return head(ctx, tx)
			}
			close(stuck)
			<-ctx.Done()
			return 0, ctx.Err()
		}
	}))
	r.update(func(tx *store.Tx) error { return r.svc.Raise(tx.Context(), tx.DB(), password("acc:1")) })
	reads.Store(0)
	armed.Store(true)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- r.h.driver.Step(ctx) }()
	<-stuck
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the send waits on after its context ended")
	}
	row, _ := r.open(alice, "acc:1")
	if ds := r.deliveries(row.ID); len(f.Sent()) != 0 || len(ds) != 1 || ds[0].State != store.DeliveryPending || ds[0].Attempts != 0 {
		t.Errorf("deliveries = %+v after %d pushes, want one still pending and untried", ds, len(f.Sent()))
	}
}
