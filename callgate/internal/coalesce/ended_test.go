package coalesce

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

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

func TestClose_anEndedContextAnswersItsError(t *testing.T) {
	for range 64 {
		synctest.Test(t, func(t *testing.T) {
			g := newGroup(nil)
			started := make(chan struct{})
			go func() {
				_, _ = g.Do(t.Context(), "k", func(ctx context.Context) (int, error) {
					close(started)
					<-ctx.Done()
					return 0, ctx.Err()
				})
			}()
			<-started
			ctx, cancel := context.WithCancel(t.Context())
			b := &barrierContext{Context: ctx, entered: make(chan struct{}), pass: make(chan struct{})}
			res := make(chan error, 1)
			go func() { res <- g.Close(b) }()
			<-b.entered
			synctest.Wait()
			cancel()
			close(b.pass)
			if err := <-res; !errors.Is(err, context.Canceled) {
				t.Fatalf("Close ended as its last run finished = %v, want context.Canceled", err)
			}
		})
	}
}

// barrierContext pauses its first Done call until pass closes, so the test
// can let the run finish and end the context before Close's select reads
// either case.
type barrierContext struct {
	context.Context
	entered, pass chan struct{}
	once          sync.Once
}

func (c *barrierContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.entered); <-c.pass })
	return c.Context.Done()
}
