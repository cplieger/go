package callgate

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/cplieger/go/masked"
)

func TestSlots_anEndedContextTakesNoFreeSlot(t *testing.T) {
	for _, first := range []bool{true, false} {
		s := &slots{stop: make(chan struct{}), free: 1}
		ended, cancel := context.WithCancel(t.Context())
		cancel()
		if err := s.acquire(ended, first); !errors.Is(err, context.Canceled) {
			t.Errorf("acquire(first=%v) on an ended context = %v, want context.Canceled", first, err)
		}
		if s.free != 1 {
			t.Errorf("free slots after acquire(first=%v) refused = %d, want 1", first, s.free)
		}
	}
}

func TestWaitFor_anEndAlwaysWinsOverReady(t *testing.T) {
	ready := make(chan struct{})
	close(ready)
	stopped := make(chan struct{})
	close(stopped)
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	for range 64 {
		if err := waitFor(ended, ready, make(chan struct{})); !errors.Is(err, context.Canceled) {
			t.Fatalf("waitFor with ready and an ended context = %v, want context.Canceled", err)
		}
		if err := waitFor(t.Context(), ready, stopped); !errors.Is(err, errLeft) {
			t.Fatalf("waitFor with ready and the gate stopped = %v, want errLeft", err)
		}
	}
	if err := waitFor(t.Context(), ready, make(chan struct{})); err != nil {
		t.Errorf("waitFor with only ready = %v, want nil", err)
	}
}

func TestLockRecords_anEndedContextLeavesTheLockFree(t *testing.T) {
	g := endedTestGate(t)
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	for range 64 {
		if err := g.lockRecords(ended); !errors.Is(err, context.Canceled) {
			t.Fatalf("lockRecords on an ended context = %v, want context.Canceled", err)
		}
		if n := len(g.records); n != 0 {
			t.Fatalf("records lock held (%d) after a refused lockRecords", n)
		}
	}
}

func TestWaitFor_theContextOutranksAStop(t *testing.T) {
	ready, stopped := make(chan struct{}), make(chan struct{})
	close(ready)
	close(stopped)
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	for range 64 {
		if err := waitFor(ended, ready, stopped); !errors.Is(err, context.Canceled) {
			t.Fatalf("waitFor with an ended context, a stop and ready = %v, want context.Canceled", err)
		}
	}
	if err := waitFor(t.Context(), ready, nil); err != nil {
		t.Errorf("waitFor with ready and a nil stop = %v, want nil", err)
	}
}

func TestSlots_anEndedWaiterPassesAHandedSlotOn(t *testing.T) {
	for range 64 {
		synctest.Test(t, func(t *testing.T) {
			s := &slots{stop: make(chan struct{})}
			ended, cancel := context.WithCancel(t.Context())
			endedErr, liveErr := make(chan error, 1), make(chan error, 1)
			go func() { endedErr <- s.acquire(ended, false) }()
			synctest.Wait()
			go func() { liveErr <- s.acquire(t.Context(), false) }()
			synctest.Wait()
			cancel()
			s.release()
			if err := <-endedErr; !errors.Is(err, context.Canceled) {
				t.Fatalf("the ended waiter's acquire = %v, want context.Canceled", err)
			}
			if err := <-liveErr; err != nil {
				t.Fatalf("the live waiter's acquire = %v, want the handed slot", err)
			}
			if s.free != 0 {
				t.Fatalf("free slots = %d, want 0 (the one slot is the live waiter's)", s.free)
			}
		})
	}
}

func TestLockRecords_aWaiterEndedAsTheLockFreesLeavesItFree(t *testing.T) {
	for range 64 {
		synctest.Test(t, func(t *testing.T) {
			g := endedTestGate(t)
			g.records <- struct{}{}
			ctx, cancel := context.WithCancel(t.Context())
			res := make(chan error, 1)
			go func() { res <- g.lockRecords(ctx) }()
			synctest.Wait()
			cancel()
			g.unlockRecords()
			if err := <-res; !errors.Is(err, context.Canceled) {
				t.Fatalf("lockRecords ended as the lock freed = %v, want context.Canceled", err)
			}
			if n := len(g.records); n != 0 {
				t.Fatalf("records lock held (%d) after the ended waiter", n)
			}
		})
	}
}

func TestPace_theContextOutranksTheGateLeaving(t *testing.T) {
	g := endedTestGate(t)
	g.leave(ErrRemoved)
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	for range 64 {
		if err := g.pace(ended, &starter{}); !errors.Is(err, context.Canceled) {
			t.Fatalf("pace on an ended context with the gate gone = %v, want context.Canceled", err)
		}
	}
}

func TestAct_aQueuedCallWhoseContextEndsIsRefusedUnsent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := endedTestGate(t).Bind(t.Context(), masked.Secret{})
		hold := make(chan struct{})
		for range maxInFlight {
			go func() { _ = b.Call(t.Context(), Person, func(context.Context) error { <-hold; return nil }) }()
		}
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		called := false
		res := make(chan Result, 1)
		go func() { res <- b.Act(ctx, Person, func(context.Context) error { called = true; return nil }) }()
		synctest.Wait()
		cancel()
		r := <-res
		close(hold)
		if r.Outcome != OutcomeRefused || !errors.Is(r.Err, context.Canceled) {
			t.Errorf("Act ended in the slot queue = %+v, want OutcomeRefused with context.Canceled", r)
		}
		if called {
			t.Error("fn ran for an Act whose context ended in the slot queue")
		}
	})
}

// endedTestGate is a plain gate with no records.
func endedTestGate(t *testing.T) *Gate {
	t.Helper()
	dests, _ := ParseDestinations([]string{"http://svc.test/"})
	g, err := New(Config{Service: "svc", Destinations: dests, Classify: func(error) Answer { return Answer{Kind: OK} }, Disables: &noRecords{}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return g
}
