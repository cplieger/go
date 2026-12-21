package coalesce

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

// TestDo_anEndedCallerStartsNoRun: a caller whose context has ended gets its
// error and starts no run.
func TestDo_anEndedCallerStartsNoRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGroup(nil)
		ended, cancel := context.WithCancel(t.Context())
		cancel()
		var runs atomic.Int32
		_, err := g.Do(ended, "k", func(context.Context) (int, error) { runs.Add(1); return 1, nil })
		synctest.Wait()
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Do on an ended context = %v, want context.Canceled", err)
		}
		if n := runs.Load(); n != 0 {
			t.Errorf("fn ran %d times for an ended caller, want 0", n)
		}
	})
}

// TestRun_anEndedRunContextRunsNothing: a run whose context ended before its
// goroutine started never calls fn, and its callers get the context's error.
func TestRun_anEndedRunContextRunsNothing(t *testing.T) {
	g := newGroup(nil)
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	r := &run[int]{done: make(chan struct{}), cancel: func() {}}
	g.mu.Lock()
	g.runs["k"], g.live[r] = r, struct{}{}
	g.mu.Unlock()
	called := false
	g.run(ended, "k", r, func(context.Context) (int, error) { called = true; return 1, nil })
	if called {
		t.Error("fn ran on an ended run context")
	}
	select {
	case <-r.done:
	default:
		t.Fatal("the run did not finish")
	}
	if !errors.Is(r.err, context.Canceled) {
		t.Errorf("the run's error = %v, want context.Canceled", r.err)
	}
}

// TestClose_anEndedContextAnswersItsError: a Close whose context has ended
// answers its error even when the runs end at the same time.
func TestClose_anEndedContextAnswersItsError(t *testing.T) {
	for range 64 {
		synctest.Test(t, func(t *testing.T) {
			g := newGroup(nil)
			go func() {
				_, _ = g.Do(t.Context(), "k", func(ctx context.Context) (int, error) { <-ctx.Done(); return 0, ctx.Err() })
			}()
			synctest.Wait()
			ended, cancel := context.WithCancel(t.Context())
			cancel()
			if err := g.Close(ended); !errors.Is(err, context.Canceled) {
				t.Fatalf("Close on an ended context = %v, want context.Canceled", err)
			}
		})
	}
}
