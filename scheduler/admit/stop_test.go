package admit_test

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/scheduler/v3/admit"
)

// TestStopAndDeadlineAgree pins one winner for a stop that meets Timeout:
// the job's context and its view name the same one, before, at and after
// the deadline, for a Cancel and for a shutdown, while the body is held.
func TestStopAndDeadlineAgree(t *testing.T) {
	for _, tc := range []struct {
		name     string
		after    time.Duration
		shutdown bool
		state    admit.State
		cause    admit.Cause
		ctxCause error
	}{
		{name: "cancel before", after: time.Minute - time.Nanosecond, state: admit.Cancelled, cause: admit.CauseCaller, ctxCause: context.Canceled},
		{name: "cancel at", after: time.Minute, state: admit.Failed, ctxCause: admit.ErrTimeout},
		{name: "cancel after", after: time.Minute + time.Second, state: admit.Failed, ctxCause: admit.ErrTimeout},
		{name: "shutdown before", after: time.Minute - time.Nanosecond, shutdown: true, state: admit.Cancelled, cause: admit.CauseShutdown, ctxCause: context.Canceled},
		{name: "shutdown at", after: time.Minute, shutdown: true, state: admit.Failed, ctxCause: admit.ErrTimeout},
		{name: "shutdown after", after: time.Minute + time.Second, shutdown: true, state: admit.Failed, ctxCause: admit.ErrTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBodies("job")
				b.stubborn["job"] = true
				q := newQueue(t, admit.Config[string]{Run: b.run, Timeout: time.Minute, Finished: 1})
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				ran := running(ctx, q)
				v := enqueue(t, q, "job")
				<-b.started
				time.Sleep(tc.after)
				if tc.shutdown {
					cancel()
					synctest.Wait()
				} else {
					q.Cancel(v.ID)
				}
				synctest.Wait() // a deadline that won ends the context through its own timer
				jctx := b.ctx("job")
				if got := context.Cause(jctx); got != tc.ctxCause {
					t.Errorf("the held body's context cause = %v, want %v", got, tc.ctxCause)
				}
				wantErr := context.Canceled
				if tc.ctxCause == admit.ErrTimeout {
					wantErr = context.DeadlineExceeded
				}
				if got := jctx.Err(); got != wantErr {
					t.Errorf("the held body's ctx.Err() = %v, want %v", got, wantErr)
				}
				b.release["job"] <- nil
				got := wait(t, q, v.ID)
				if got.State != tc.state || got.Cause != tc.cause {
					t.Errorf("ended %s cause %d, want %s cause %d", stateName(got.State), got.Cause, stateName(tc.state), tc.cause)
				}
				if (tc.ctxCause == admit.ErrTimeout) != errors.Is(got.Err, admit.ErrTimeout) {
					t.Errorf("view Err %v disagrees with the context cause %v", got.Err, tc.ctxCause)
				}
				cancel()
				if err := <-ran; err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

// TestTimeoutAtTheHandoff pins the start boundary: a job whose deadline
// passes while its Running view is delivered never starts its body.
func TestTimeoutAtTheHandoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBodies("job")
		q := newQueue(t, admit.Config[string]{Run: b.run, Timeout: time.Minute, Finished: 1, Moved: func(v admit.View[string]) {
			if v.State == admit.Running {
				time.Sleep(time.Minute)
			}
		}})
		v := enqueue(t, q, "job") // queued before Run, so Run's worker delivers the Running view
		ctx, cancel := context.WithCancel(t.Context())
		ran := running(ctx, q)
		if got := wait(t, q, v.ID); got.State != admit.Failed || !errors.Is(got.Err, admit.ErrTimeout) {
			t.Errorf("ended %s %v, want failed with ErrTimeout", stateName(got.State), got.Err)
		}
		select {
		case <-b.started:
			t.Error("the body started after its deadline passed")
		default:
		}
		cancel()
		if err := <-ran; err != nil {
			t.Fatal(err)
		}
	})
}

// TestBodyPanicAroundTheDeadline pins how a body panic ends its job: Failed
// with the fixed error before the deadline, Failed with ErrTimeout at it.
func TestBodyPanicAroundTheDeadline(t *testing.T) {
	for _, tc := range []struct {
		name    string
		after   time.Duration
		timeout bool
	}{
		{name: "before", after: time.Minute - time.Nanosecond},
		{name: "at", after: time.Minute, timeout: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				q := newQueue(t, admit.Config[string]{Finished: 1, Timeout: time.Minute, Run: func(context.Context, admit.ID, string) error {
					time.Sleep(tc.after)
					panic(errBoom)
				}})
				v := enqueue(t, q, "job")
				if p := recoverPanic(func() { _ = q.Run(t.Context()) }); p != errBoom {
					t.Fatalf("Run panicked with %v, want the body's panic", p)
				}
				got := wait(t, q, v.ID)
				if got.State != admit.Failed || got.Err == nil || errors.Is(got.Err, admit.ErrTimeout) != tc.timeout {
					t.Errorf("ended %s %v, want failed, timeout %v", stateName(got.State), got.Err, tc.timeout)
				}
			})
		})
	}
}

// TestWorkerMovedPanicStillDeliversShutdown pins one delivery owner after a
// Moved panic on Run's own goroutine: the views shutdown queues still reach
// Moved, and Run raises the first panic.
func TestWorkerMovedPanicStillDeliversShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBodies("job")
		s := &sink{}
		q := newQueue(t, admit.Config[string]{Run: b.run, Finished: 4, Moved: func(v admit.View[string]) {
			if v.Job == "job" && v.State == admit.Running {
				panic(errBoom)
			}
			s.moved(v)
		}})
		job := enqueue(t, q, "job") // both queued before Run: its worker delivers the Running view
		queued := enqueue(t, q, "queued")
		if p := recoverPanic(func() { _ = q.Run(t.Context()) }); p != errBoom {
			t.Fatalf("Run panicked with %v, want Moved's panic", p)
		}
		if got, want := s.states("job"), []string{"queued", "failed"}; !slices.Equal(got, want) {
			t.Errorf("job's views %v, want %v", got, want)
		}
		if got, want := s.states("queued"), []string{"queued", "cancelled"}; !slices.Equal(got, want) {
			t.Errorf("queued's views %v, want %v: shutdown's views reach Moved", got, want)
		}
		if v := wait(t, q, job.ID); v.State != admit.Failed {
			t.Errorf("job ended %s, want failed", stateName(v.State))
		}
		if v := wait(t, q, queued.ID); v.Cause != admit.CauseShutdown {
			t.Errorf("queued job cause %d, want shutdown", v.Cause)
		}
	})
}

// TestRunWithAnEndedContext pins Run on a context already ended: it shuts
// the queue down, runs no body and returns once the views are out.
func TestRunWithAnEndedContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBodies("a")
		s := &sink{}
		q := newQueue(t, admit.Config[string]{Run: b.run, Moved: s.moved, Finished: 1})
		a := enqueue(t, q, "a")
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := q.Run(ctx); err != nil {
			t.Fatal(err)
		}
		if got, want := s.states("a"), []string{"queued", "cancelled"}; !slices.Equal(got, want) {
			t.Errorf("a's views %v, want %v before Run returned", got, want)
		}
		if v := wait(t, q, a.ID); v.Cause != admit.CauseShutdown {
			t.Errorf("a cause %d, want shutdown", v.Cause)
		}
		select {
		case <-b.started:
			t.Error("a body ran on an ended context")
		default:
		}
	})
}

// TestWaitOnRunsContext pins Wait on the context that ends Run, with no
// ended job kept: shutdown's end of the job wins over the context.
func TestWaitOnRunsContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBodies("run")
		q := newQueue(t, admit.Config[string]{Run: b.run})
		ctx, cancel := context.WithCancel(t.Context())
		ran := running(ctx, q)
		enqueue(t, q, "run")
		<-b.started
		queued := enqueue(t, q, "queued")
		type result struct {
			err error
			v   admit.View[string]
		}
		waited := make(chan result, 1)
		go func() {
			v, err := q.Wait(ctx, queued.ID)
			waited <- result{err: err, v: v}
		}()
		synctest.Wait()
		cancel()
		if r := <-waited; r.err != nil || r.v.State != admit.Cancelled || r.v.Cause != admit.CauseShutdown {
			t.Errorf("Wait = %s cause %d, %v; want cancelled by shutdown", stateName(r.v.State), r.v.Cause, r.err)
		}
		if err := <-ran; err != nil {
			t.Fatal(err)
		}
	})
}

// TestWatcherGoexitEndsRun pins that a Moved that calls runtime.Goexit on
// the watcher, as t.FailNow would, never leaves Run waiting on the views
// still queued behind it.
func TestWatcherGoexitEndsRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBodies("run")
		b.stubborn["run"] = true
		q := newQueue(t, admit.Config[string]{Run: b.run, Moved: func(v admit.View[string]) {
			if v.State == admit.Cancelled {
				runtime.Goexit()
			}
		}})
		ctx, cancel := context.WithCancel(t.Context())
		ran := running(ctx, q)
		enqueue(t, q, "run")
		<-b.started
		enqueue(t, q, "first")
		enqueue(t, q, "second") // shutdown queues two views: the watcher exits on the first
		cancel()
		synctest.Wait()
		b.release["run"] <- nil
		if err := <-ran; err != nil {
			t.Fatal(err)
		}
	})
}

// TestPublishAfterRunReturns pins a reservation published after Run has
// returned: it ends Cancelled with CauseShutdown and its call delivers it.
func TestPublishAfterRunReturns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBodies()
		s := &sink{}
		q := newQueue(t, admit.Config[string]{Run: b.run, Moved: s.moved})
		held := reserve(t, q, "held")
		ctx, cancel := context.WithCancel(t.Context())
		ran := running(ctx, q)
		cancel()
		if err := <-ran; err != nil {
			t.Fatal(err)
		}
		if v := q.Publish(held); v.State != admit.Cancelled || v.Cause != admit.CauseShutdown {
			t.Errorf("Publish = %s cause %d, want cancelled by shutdown", stateName(v.State), v.Cause)
		}
		if got, want := s.states("held"), []string{"cancelled"}; !slices.Equal(got, want) {
			t.Errorf("held's views %v, want %v", got, want)
		}
	})
}

// TestSnapshotKeepsReservationOrder pins Snapshot's run order when jobs
// are published in the reverse of their reservations.
func TestSnapshotKeepsReservationOrder(t *testing.T) {
	s := &sink{}
	q := newQueue(t, admit.Config[string]{Run: newBodies().run, Moved: s.moved})
	first, second := reserve(t, q, "first"), reserve(t, q, "second")
	if active, queued, _ := q.Snapshot(); active != nil || len(queued) != 0 {
		t.Errorf("Snapshot with only reservations = %v %v, want none", active, queued)
	}
	q.Touch(first) // a reservation: no view
	q.Publish(second)
	q.Publish(first)
	q.Touch(second)
	s.mu.Lock()
	var got []string
	for _, v := range s.views {
		got = append(got, v.Job+" "+stateName(v.State))
	}
	s.mu.Unlock()
	if want := []string{"second queued", "first queued", "second queued"}; !slices.Equal(got, want) {
		t.Errorf("views %v, want %v", got, want)
	}
	active, queued, _ := q.Snapshot()
	if active == nil || active.ID != first || len(queued) != 2 || queued[0].ID != first || queued[1].ID != second {
		t.Errorf("Snapshot = %v %v, want first then second", active, queued)
	}
}
