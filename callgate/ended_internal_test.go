package callgate

import (
	"context"
	"errors"
	"testing"
)

// TestSlots_anEndedContextTakesNoFreeSlot: a free slot is never taken for a
// caller whose context has ended.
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

// TestWaitFor_anEndAlwaysWinsOverReady: with ready and an end both ready, a
// bare select picks either at random; the end is the answer every time.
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

// TestLockRecords_anEndedContextLeavesTheLockFree: with the lock free and the
// context ended, both cases of the select are ready; the call answers the
// context's error and leaves the lock free every time.
func TestLockRecords_anEndedContextLeavesTheLockFree(t *testing.T) {
	dests, _ := ParseDestinations([]string{"http://svc.test/"})
	g, err := New(Config{Service: "svc", Destinations: dests, Classify: func(error) Answer { return Answer{Kind: OK} }, Disables: &noRecords{}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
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
