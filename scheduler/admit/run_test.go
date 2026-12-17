package admit_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/scheduler/v3/admit"
)

// bodies is a Config.Run whose jobs each wait for their release, or for
// their context unless stubborn names them.
type bodies struct {
	started  chan string                // each job's payload as its body begins
	release  map[string]chan error      // sent to end the body
	ctxs     map[string]context.Context // each body's context
	stubborn map[string]bool            // bodies that ignore their context
	mu       sync.Mutex
}

func newBodies(jobs ...string) *bodies {
	b := &bodies{
		started:  make(chan string, len(jobs)+8),
		release:  map[string]chan error{},
		ctxs:     map[string]context.Context{},
		stubborn: map[string]bool{},
	}
	for _, j := range jobs {
		b.release[j] = make(chan error, 1)
	}
	return b
}

// run is the Config.Run: it reports the start, then waits for its release or
// its context, and answers what it received.
func (b *bodies) run(ctx context.Context, _ admit.ID, j string) error {
	b.mu.Lock()
	b.ctxs[j] = ctx
	rel, stubborn := b.release[j], b.stubborn[j]
	b.mu.Unlock()
	b.started <- j
	if stubborn {
		return <-rel
	}
	select {
	case err := <-rel:
		return err
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (b *bodies) ctx(j string) context.Context {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ctxs[j]
}

// sink is a Config.Moved that keeps every view.
type sink struct {
	views []admit.View[string]
	mu    sync.Mutex
}

func (s *sink) moved(v admit.View[string]) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.views = append(s.views, v)
}

// states answers the states the sink got for the job j, in order.
func (s *sink) states(j string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, v := range s.views {
		if v.Job == j {
			out = append(out, stateName(v.State))
		}
	}
	return out
}

// sequence answers every view the sink got, as "job state", in order.
func (s *sink) sequence() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.views))
	for _, v := range s.views {
		out = append(out, v.Job+" "+stateName(v.State))
	}
	return out
}

// running starts q.Run(ctx) on its own goroutine and answers its result.
func running(ctx context.Context, q *admit.Queue[string]) <-chan error {
	ran := make(chan error, 1)
	go func() { ran <- q.Run(ctx) }()
	return ran
}

func wait(t *testing.T, q *admit.Queue[string], id admit.ID) admit.View[string] {
	t.Helper()
	v, err := q.Wait(t.Context(), id)
	if err != nil {
		t.Fatalf("Wait(%s): %v", id, err)
	}
	return v
}

func TestRunRefusesAMisuse(t *testing.T) {
	q := newQueue(t, admit.Config[string]{})
	if err := q.Run(t.Context()); err == nil {
		t.Error("Run with no Config.Run answered no error")
	}
	if _, err := admit.New(admit.Config[string]{Timeout: -1}); err == nil {
		t.Error("New with a negative Timeout answered no error")
	}
	synctest.Test(t, func(t *testing.T) {
		b := newBodies()
		q := newQueue(t, admit.Config[string]{Run: b.run})
		v := enqueue(t, q, "a")
		if _, _, err := q.Take(v.ID); err == nil || errors.Is(err, admit.ErrUnknownJob) {
			t.Errorf("Take on a queue with Config.Run = %v, want its own refusal", err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		ran := running(ctx, q)
		synctest.Wait()
		if err := q.Run(ctx); err == nil {
			t.Error("a second Run answered no error")
		}
		cancel()
		if err := <-ran; err != nil {
			t.Errorf("Run after its context ended = %v, want nil", err)
		}
		if err := q.Run(t.Context()); err == nil {
			t.Error("a Run after the first returned answered no error")
		}
	})
}

// TestRunServesInReservationOrder pins the run order: a job published
// before an earlier reservation waits behind it.
func TestRunServesInReservationOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBodies("held", "later")
		s := &sink{}
		q := newQueue(t, admit.Config[string]{Run: b.run, Moved: s.moved, Finished: 4})
		held := reserve(t, q, "held")
		later := enqueue(t, q, "later")
		ctx, cancel := context.WithCancel(t.Context())
		ran := running(ctx, q)
		synctest.Wait()
		select {
		case j := <-b.started:
			t.Fatalf("%s ran while an earlier reservation was held", j)
		default:
		}
		q.Publish(held)
		if j := <-b.started; j != "held" {
			t.Fatalf("first body %s, want held", j)
		}
		b.release["held"] <- nil
		if j := <-b.started; j != "later" {
			t.Fatalf("second body %s, want later", j)
		}
		ownFailure := errors.New("own failure")
		b.release["later"] <- ownFailure
		if v := wait(t, q, later.ID); v.State != admit.Failed || v.Err != ownFailure {
			t.Errorf("later ended %s %v, want failed with its own error", stateName(v.State), v.Err)
		}
		cancel()
		if err := <-ran; err != nil {
			t.Fatal(err)
		}
		if got, want := s.states("held"), []string{"queued", "running", "done"}; !slices.Equal(got, want) {
			t.Errorf("held's views %v, want %v", got, want)
		}
		if got, want := s.states("later"), []string{"queued", "running", "failed"}; !slices.Equal(got, want) {
			t.Errorf("later's views %v, want %v", got, want)
		}
	})
}

// TestTimeout pins Timeout with one stop at a time: a job that outlives it
// ends Failed with ErrTimeout, a body's own deadline error is kept, a lone
// cancel just before the deadline wins, and one at the deadline does not.
func TestTimeout(t *testing.T) {
	for _, tc := range []struct {
		act   func(q *admit.Queue[string], id admit.ID, b *bodies)
		name  string
		state admit.State
		cause admit.Cause
		err   error
	}{
		{name: "outlives Timeout", act: func(*admit.Queue[string], admit.ID, *bodies) { time.Sleep(time.Hour) }, state: admit.Failed, err: admit.ErrTimeout},
		{name: "own deadline error", act: func(_ *admit.Queue[string], _ admit.ID, b *bodies) {
			b.release["job"] <- context.DeadlineExceeded
		}, state: admit.Failed, err: context.DeadlineExceeded},
		{name: "cancel before the deadline", act: func(q *admit.Queue[string], id admit.ID, _ *bodies) {
			time.Sleep(time.Minute - time.Nanosecond)
			q.Cancel(id)
		}, state: admit.Cancelled, cause: admit.CauseCaller},
		{name: "cancel at the deadline", act: func(q *admit.Queue[string], id admit.ID, _ *bodies) {
			time.Sleep(time.Minute)
			q.Cancel(id)
		}, state: admit.Failed, err: admit.ErrTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBodies("job")
				q := newQueue(t, admit.Config[string]{Run: b.run, Timeout: time.Minute, Finished: 1})
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				ran := running(ctx, q)
				v := enqueue(t, q, "job")
				<-b.started
				tc.act(q, v.ID, b)
				got := wait(t, q, v.ID)
				if got.State != tc.state || got.Cause != tc.cause || got.Err != tc.err {
					t.Errorf("ended %s cause %d err %v, want %s cause %d err %v", stateName(got.State), got.Cause, got.Err, stateName(tc.state), tc.cause, tc.err)
				}
				if tc.err == context.DeadlineExceeded && errors.Is(got.Err, admit.ErrTimeout) {
					t.Error("a body's own deadline error reads as the queue's timeout")
				}
				cancel()
				if err := <-ran; err != nil {
					t.Fatal(err)
				}
			})
		})
	}
	if !errors.Is(admit.ErrTimeout, context.DeadlineExceeded) {
		t.Error("ErrTimeout does not wrap context.DeadlineExceeded")
	}
}

// TestShutdown pins Run's one shutdown transition, seen by every call at one
// moment, while the running body is still held.
func TestShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBodies("run", "queued")
		b.stubborn["run"] = true
		s := &sink{}
		q := newQueue(t, admit.Config[string]{
			Run: b.run, Moved: s.moved, Finished: 4,
			Coalesce: func(queued string, _ bool, arriving string) bool { return queued == arriving },
		})
		ctx, cancel := context.WithCancel(t.Context())
		ran := running(ctx, q)
		run := enqueue(t, q, "run")
		<-b.started
		queued := enqueue(t, q, "queued")
		held := reserve(t, q, "held")
		blocked := make(chan error, 1)
		go func() { // joins the held reservation and waits on it
			_, _, err := q.Enqueue("held")
			blocked <- err
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()

		if err := <-blocked; !errors.Is(err, admit.ErrShuttingDown) {
			t.Errorf("Enqueue waiting on a reservation at shutdown = %v, want ErrShuttingDown", err)
		}
		if v := wait(t, q, queued.ID); v.State != admit.Cancelled || v.Cause != admit.CauseShutdown {
			t.Errorf("queued job ended %s cause %d, want cancelled by shutdown", stateName(v.State), v.Cause)
		}
		if context.Cause(b.ctx("run")) == nil {
			t.Error("the running job's context did not end at shutdown")
		}
		if q.Cancel(queued.ID) {
			t.Error("Cancel found a queued job after shutdown drained it")
		}
		if !q.Cancel(run.ID) {
			t.Error("Cancel did not find the running job after shutdown")
		}
		if _, _, _, err := q.Reserve("new"); !errors.Is(err, admit.ErrShuttingDown) {
			t.Errorf("Reserve after shutdown = %v, want ErrShuttingDown", err)
		}
		if _, _, err := q.Enqueue("new"); !errors.Is(err, admit.ErrShuttingDown) {
			t.Errorf("Enqueue after shutdown = %v, want ErrShuttingDown", err)
		}
		if active, queuedViews, _ := q.Snapshot(); active == nil || active.ID != run.ID || len(queuedViews) != 0 {
			t.Errorf("Snapshot after shutdown = %v %v, want the running job and no queued one", active, queuedViews)
		}
		q.Touch(queued.ID) // a drained job is ended: no view
		if pv := q.Publish(held); pv.State != admit.Cancelled || pv.Cause != admit.CauseShutdown {
			t.Errorf("Publish after shutdown = %s cause %d, want cancelled by shutdown", stateName(pv.State), pv.Cause)
		}
		select {
		case err := <-ran:
			t.Fatalf("Run returned %v while the running body was held", err)
		default:
		}
		b.release["run"] <- nil // a body that ignores its context still ends Cancelled
		if err := <-ran; err != nil {
			t.Fatal(err)
		}
		if v := wait(t, q, run.ID); v.State != admit.Cancelled || v.Cause != admit.CauseShutdown {
			t.Errorf("running job ended %s cause %d, want cancelled by shutdown: the first cause wins", stateName(v.State), v.Cause)
		}
		if got, want := s.states("queued"), []string{"queued", "cancelled"}; !slices.Equal(got, want) {
			t.Errorf("queued's views %v, want %v: Touch of a drained job is a no-op", got, want)
		}
		if got, want := s.states("held"), []string{"cancelled"}; !slices.Equal(got, want) {
			t.Errorf("held's views %v, want %v", got, want)
		}
	})
}

// TestShutdownAppliesWithNoCaller pins the watcher: shutdown lands when ctx
// ends, with no call on the queue, while the running body is held.
func TestShutdownAppliesWithNoCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBodies("run", "queued")
		b.stubborn["run"] = true
		q := newQueue(t, admit.Config[string]{Run: b.run, Finished: 2})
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
		go func() { // a Fatalf here would end only this goroutine, so it reports back
			v, err := q.Wait(t.Context(), queued.ID)
			waited <- result{err: err, v: v}
		}()
		synctest.Wait()
		cancel()
		if r := <-waited; r.err != nil || r.v.State != admit.Cancelled || r.v.Cause != admit.CauseShutdown {
			t.Errorf("Wait on a queued job at shutdown = %s cause %d, %v; want cancelled by shutdown while the body runs", stateName(r.v.State), r.v.Cause, r.err)
		}
		b.release["run"] <- nil
		if err := <-ran; err != nil {
			t.Fatal(err)
		}
	})
}

// TestStartCommitment pins the last look before the body: a Moved that
// cancels the job on its Running view skips the body.
func TestStartCommitment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBodies("job")
		var q *admit.Queue[string]
		q = newQueue(t, admit.Config[string]{Run: b.run, Finished: 1, Moved: func(v admit.View[string]) {
			if v.State == admit.Running {
				q.Cancel(v.ID)
			}
		}})
		v := enqueue(t, q, "job") // its Queued view is out before the worker exists
		ctx, cancel := context.WithCancel(t.Context())
		ran := running(ctx, q)
		if got := wait(t, q, v.ID); got.State != admit.Cancelled || got.Cause != admit.CauseCaller {
			t.Errorf("ended %s cause %d, want cancelled by the caller", stateName(got.State), got.Cause)
		}
		select {
		case <-b.started:
			t.Error("the body ran after its Running view's Moved cancelled it")
		default:
		}
		cancel()
		if err := <-ran; err != nil {
			t.Fatal(err)
		}
	})
}

// recoverPanic runs f and answers what it panicked with.
func recoverPanic(f func()) (v any) {
	defer func() { v = recover() }()
	f()
	return nil
}

// panicValue answers the value inside the *admit.PanicError that Run
// panicked with, failing when Run raised anything else.
func panicValue(t *testing.T, p any) any {
	t.Helper()
	pe, ok := p.(*admit.PanicError)
	if !ok {
		t.Fatalf("Run panicked with %T, want a *admit.PanicError", p)
	}
	if got, want := pe.Error(), "admit: a callback panicked in Run"; got != want {
		t.Errorf("PanicError.Error() = %q, want the fixed %q", got, want)
	}
	return pe.Value()
}

var (
	errBoom  = errors.New("boom")
	errAgain = errors.New("again")
)

// TestBodyPanic pins abandon: a body panic ends the job, stops the queue and
// leaves through Run, after the job's view went out; after shutdown the job
// keeps CauseShutdown.
func TestBodyPanic(t *testing.T) {
	for _, afterShutdown := range []bool{false, true} {
		name := map[bool]string{false: "while serving", true: "after shutdown"}[afterShutdown]
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				release := make(chan struct{})
				s := &sink{}
				q := newQueue(t, admit.Config[string]{Finished: 4, Moved: s.moved, Run: func(context.Context, admit.ID, string) error {
					<-release
					panic(errBoom)
				}})
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				panicked := make(chan any, 1)
				go func() { panicked <- recoverPanic(func() { _ = q.Run(ctx) }) }()
				job := enqueue(t, q, "job")
				queued := enqueue(t, q, "queued")
				synctest.Wait()
				if afterShutdown {
					cancel()
					synctest.Wait()
				}
				close(release)
				if v := panicValue(t, <-panicked); v != errBoom {
					t.Fatalf("Run's PanicError holds %v, want the body's panic", v)
				}
				v := wait(t, q, job.ID)
				wantState, wantCause := admit.Failed, admit.Cause(0)
				if afterShutdown {
					wantState, wantCause = admit.Cancelled, admit.CauseShutdown
				}
				if v.State != wantState || v.Cause != wantCause {
					t.Errorf("job ended %s cause %d, want %s cause %d", stateName(v.State), v.Cause, stateName(wantState), wantCause)
				}
				if v := wait(t, q, queued.ID); v.State != admit.Cancelled || v.Cause != admit.CauseShutdown {
					t.Errorf("queued job ended %s cause %d, want cancelled: the queue stopped", stateName(v.State), v.Cause)
				}
				if _, _, err := q.Enqueue("new"); !errors.Is(err, admit.ErrShuttingDown) {
					t.Errorf("Enqueue after Run panicked = %v, want ErrShuttingDown", err)
				}
				if got := s.states("job"); len(got) == 0 || got[len(got)-1] != stateName(wantState) {
					t.Errorf("job's views %v, want its end delivered", got)
				}
			})
		})
	}
}

// TestMovedPanicUnwindsOnlyTheDeliveringCall pins delivery: a Moved
// panic reaches the call that delivered the view, a call that queued no
// view is never unwound, and a later job still runs.
func TestMovedPanicUnwindsOnlyTheDeliveringCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBodies("first", "second", "third")
		b.release["first"] <- nil
		b.release["second"] <- nil
		s := &sink{}
		panics := 2
		var mu sync.Mutex
		q := newQueue(t, admit.Config[string]{Run: b.run, Finished: 4, Moved: func(v admit.View[string]) {
			mu.Lock()
			p := panics > 0 && v.State == admit.Queued
			if p {
				panics--
			}
			mu.Unlock()
			if p {
				panic(errBoom)
			}
			s.moved(v)
		}})
		for _, j := range []string{"first", "second"} {
			if v := recoverPanic(func() { q.Enqueue(j) }); v != errBoom {
				t.Fatalf("Enqueue(%s) panicked with %v, want Moved's panic", j, v)
			}
		}
		if v := recoverPanic(func() { q.Release(reserve(t, q, "dropped")) }); v != nil {
			t.Fatalf("Reserve and Release, which queue no view, panicked with %v", v)
		}
		ctx, cancel := context.WithCancel(t.Context())
		ran := running(ctx, q)
		third := enqueue(t, q, "third")
		for _, want := range []string{"first", "second", "third"} {
			if j := <-b.started; j != want {
				t.Fatalf("body %s, want %s", j, want)
			}
		}
		b.release["third"] <- nil
		if v := wait(t, q, third.ID); v.State != admit.Done {
			t.Errorf("third ended %s, want done after two recovered Moved panics", stateName(v.State))
		}
		cancel()
		if err := <-ran; err != nil {
			t.Fatal(err)
		}
		if got, want := s.states("first"), []string{"running", "done"}; !slices.Equal(got, want) {
			t.Errorf("first's views %v, want %v: only the view Moved panicked on is lost", got, want)
		}
	})
}

// TestRunReturnsAfterItsViewsAreDelivered pins Run's exit: a Moved still
// delivering when the body ends holds Run until every view is out.
func TestRunReturnsAfterItsViewsAreDelivered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBodies("job")
		gate := make(chan struct{})
		var mu sync.Mutex
		var got []string
		q := newQueue(t, admit.Config[string]{Run: b.run, Moved: func(v admit.View[string]) {
			if v.State == admit.Cancelled {
				<-gate
			}
			mu.Lock()
			got = append(got, stateName(v.State))
			mu.Unlock()
		}})
		ctx, cancel := context.WithCancel(t.Context())
		ran := running(ctx, q)
		enqueue(t, q, "job")
		<-b.started
		cancel()
		synctest.Wait()
		select {
		case err := <-ran:
			t.Fatalf("Run returned %v while Moved still held a view", err)
		default:
		}
		close(gate)
		if err := <-ran; err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		if want := []string{"queued", "running", "cancelled"}; !slices.Equal(got, want) {
			t.Errorf("views %v, want %v, all delivered before Run returned", got, want)
		}
	})
}

// TestShutdownDeliversAfterAMovedPanic pins the watcher's delivery: at
// shutdown it delivers the views it queued, keeps going past Moved panics
// on two of them, so a body that waits for a later view through Moved still
// gets it, and Run raises the first of those panics once its worker has
// stopped.
func TestShutdownDeliversAfterAMovedPanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		terminal := make(chan admit.View[string], 4)
		s := &sink{} // every Moved call, kept before it panics
		q := newQueue(t, admit.Config[string]{Run: func(ctx context.Context, _ admit.ID, _ string) error {
			<-ctx.Done()
			<-terminal // the queued job's end, through Moved
			return nil
		}, Moved: func(v admit.View[string]) {
			s.moved(v)
			if v.State != admit.Cancelled {
				return
			}
			switch v.Job {
			case "panics":
				panic(errBoom)
			case "panics again":
				panic(errAgain)
			}
			if v.Job == "queued" {
				terminal <- v
			}
		}})
		ctx, cancel := context.WithCancel(t.Context())
		panicked := make(chan any, 1)
		go func() { panicked <- recoverPanic(func() { _ = q.Run(ctx) }) }()
		enqueue(t, q, "body")
		synctest.Wait()
		enqueue(t, q, "panics") // ends first at shutdown, so its view goes out first
		enqueue(t, q, "panics again")
		enqueue(t, q, "queued")
		cancel()
		if v := panicValue(t, <-panicked); v != errBoom {
			t.Fatalf("Run's PanicError holds %v, want the first Moved panic the watcher caught", v)
		}
		want := []string{
			"body queued", "body running", "panics queued", "panics again queued", "queued queued",
			"panics cancelled", "panics again cancelled", "queued cancelled", "body cancelled",
		}
		if got := s.sequence(); !slices.Equal(got, want) {
			t.Errorf("Moved calls %v, want %v: the later panic ran and did not replace the first", got, want)
		}
	})
}

// TestADoneThatCallsTheQueue pins that Run reads ctx.Done once, outside the
// lock, so a context whose Done calls the queue does not deadlock it.
func TestADoneThatCallsTheQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBodies("job")
		q := newQueue(t, admit.Config[string]{Run: b.run})
		ctx, cancel := context.WithCancel(t.Context())
		c := &callingCtx{Context: ctx, q: q}
		ran := running(c, q)
		enqueue(t, q, "job")
		<-b.started
		cancel()
		if err := <-ran; err != nil {
			t.Fatal(err)
		}
		if n := c.calls.Load(); n != 1 {
			t.Errorf("Run called Done %d times, want once", n)
		}
	})
}

// callingCtx is a context whose Done calls the queue first, and counts its
// calls.
type callingCtx struct {
	context.Context
	q     *admit.Queue[string]
	calls atomic.Int32
}

func (c *callingCtx) Done() <-chan struct{} {
	c.calls.Add(1)
	c.q.Snapshot()
	return c.Context.Done()
}

// TestTakeHandoffPanic pins Take's cleanup: a Moved panic on the Running
// view ends the job, so no job is left running with no done function, and
// that end goes out at the next call that queues a view. In a bubble, so a
// cleanup that leaves the job running fails as a deadlock, not a hang.
func TestTakeHandoffPanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &sink{}
		q := newQueue(t, admit.Config[string]{Finished: 1, Moved: func(v admit.View[string]) {
			if v.State == admit.Running {
				panic(errBoom)
			}
			s.moved(v)
		}})
		v := enqueue(t, q, "job")
		if p := recoverPanic(func() { _, _, _ = q.Take(v.ID) }); p != errBoom {
			t.Fatalf("Take panicked with %v, want Moved's panic as it raised it", p)
		}
		if got := wait(t, q, v.ID); got.State != admit.Failed || got.Err == nil {
			t.Errorf("job ended %s %v, want failed with a fixed error", stateName(got.State), got.Err)
		}
		enqueue(t, q, "next")
		if got, want := s.sequence(), []string{"job queued", "job failed", "next queued"}; !slices.Equal(got, want) {
			t.Errorf("views %v, want %v: the job's end goes out at the next view-adding call", got, want)
		}
	})
}

// TestReleaseWakesTheWorker pins the worker's wake on Release: Run parked
// behind a held reservation starts the later body once that reservation is
// dropped, with no other call, and while it is parked Snapshot's fallback
// is the oldest published job.
func TestReleaseWakesTheWorker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBodies("later")
		q := newQueue(t, admit.Config[string]{Run: b.run})
		held := reserve(t, q, "held")
		later := enqueue(t, q, "later")
		ctx, cancel := context.WithCancel(t.Context())
		ran := running(ctx, q)
		synctest.Wait()
		if active, _, _ := q.Snapshot(); active == nil || active.ID != later.ID || active.State != admit.Queued {
			t.Errorf("Snapshot's job while Run is parked = %v, want the oldest published job, queued", active)
		}
		select {
		case j := <-b.started:
			t.Fatalf("%s started past the held reservation", j)
		default:
		}
		q.Release(held)
		synctest.Wait()
		select {
		case j := <-b.started:
			if j != "later" {
				t.Errorf("body %s, want later", j)
			}
		default:
			t.Error("the later body did not start after Release: the worker was not woken")
		}
		b.release["later"] <- nil
		cancel()
		if err := <-ran; err != nil {
			t.Fatal(err)
		}
	})
}

// TestAPanicsBacklogWaitsForAViewAddingCall pins who delivers after an
// app call's Moved panic: a view another call queued while that delivery
// ran stays queued through Snapshot, Reserve and Release, which queue none,
// and goes out at the next call that queues a view.
func TestAPanicsBacklogWaitsForAViewAddingCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		s := &sink{}
		q := newQueue(t, admit.Config[string]{Run: newBodies().run, Moved: func(v admit.View[string]) {
			if v.Job == "first" {
				<-gate
				panic(errBoom)
			}
			s.moved(v)
		}})
		recovered := make(chan any, 1)
		go func() { recovered <- recoverPanic(func() { _, _, _ = q.Enqueue("first") }) }()
		synctest.Wait()         // first's call delivers, held at the gate
		enqueue(t, q, "second") // returns: its view waits behind that delivery
		close(gate)
		if p := <-recovered; p != errBoom {
			t.Fatalf("first's Enqueue recovered %v, want Moved's panic", p)
		}
		q.Snapshot()
		q.Release(reserve(t, q, "held"))
		if got := s.sequence(); len(got) != 0 {
			t.Errorf("views %v delivered by calls that queue none, want second's view still queued", got)
		}
		enqueue(t, q, "third")
		if got, want := s.sequence(), []string{"second queued", "third queued"}; !slices.Equal(got, want) {
			t.Errorf("views %v, want %v from the next view-adding call", got, want)
		}
	})
}

// TestRunPanicValueStaysBehindValue pins where a caught panic value sits:
// neither the queue nor the *PanicError renders it through fmt or a log
// handler after Run has panicked, and Value still answers it.
func TestRunPanicValueStaysBehindValue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const secret = "s3cret-panic-value"
		b := newBodies("body")
		q := newQueue(t, admit.Config[string]{Run: b.run, Moved: func(v admit.View[string]) {
			if v.Job == "panics" && v.State == admit.Cancelled {
				panic(secret)
			}
		}})
		ctx, cancel := context.WithCancel(t.Context())
		panicked := make(chan any, 1)
		go func() { panicked <- recoverPanic(func() { _ = q.Run(ctx) }) }()
		enqueue(t, q, "body")
		<-b.started
		enqueue(t, q, "panics")
		cancel()
		p := <-panicked
		if v := panicValue(t, p); v != secret {
			t.Fatalf("Run's PanicError holds %v, want the watcher's caught panic", v)
		}
		var buf bytes.Buffer
		slog.New(slog.NewTextHandler(&buf, nil)).Error("run failed", "queue", q, "panic", p)
		slog.New(slog.NewJSONHandler(&buf, nil)).Error("run failed", "queue", q, "panic", p)
		for _, s := range []string{fmt.Sprintf("%v %+v %#v", q, q, q), fmt.Sprintf("%v %+v %#v", p, p, p), buf.String()} {
			if strings.Contains(s, secret) {
				t.Errorf("%q renders the panic value", s)
			}
		}
	})
}

// TestSnapshotAndTouch pins Snapshot's answer and Touch's reach.
func TestSnapshotAndTouch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBodies("a", "b")
		s := &sink{}
		q := newQueue(t, admit.Config[string]{Run: b.run, Moved: s.moved, Finished: 2})
		a := enqueue(t, q, "a")
		reserve(t, q, "hidden")
		bv := enqueue(t, q, "b")
		if active, queued, _ := q.Snapshot(); active == nil || active.ID != a.ID || len(queued) != 2 {
			t.Errorf("Snapshot before Run = %v %v, want the oldest queued job active and two queued", active, queued)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ran := running(ctx, q)
		<-b.started
		q.Touch(a.ID)
		q.Touch(bv.ID)
		q.Touch("never")
		if active, queued, finished := q.Snapshot(); active == nil || active.ID != a.ID || len(queued) != 1 || queued[0].ID != bv.ID || len(finished) != 0 {
			t.Errorf("Snapshot while a runs = %v %v %v, want a active and b queued", active, queued, finished)
		}
		b.release["a"] <- nil
		synctest.Wait() // a ends; the worker waits behind the hidden reservation
		cancel()
		if err := <-ran; err != nil {
			t.Fatal(err)
		}
		q.Touch(a.ID) // ended: no view
		if _, _, finished := q.Snapshot(); len(finished) != 2 || finished[0].ID != bv.ID || finished[1].ID != a.ID {
			t.Errorf("finished %v, want b then a, newest first", finished)
		}
		want := []string{"a queued", "b queued", "a running", "a running", "b queued", "a done", "b cancelled"}
		if got := s.sequence(); !slices.Equal(got, want) {
			t.Errorf("views %v, want %v", got, want)
		}
	})
}

// TestShutdownRacesEveryCall runs every call while ctx ends, with a body
// running and calls in flight; run it with -race. It is stress coverage
// only: the callers can finish before cancel, so the orderings that matter
// are pinned by the deterministic fixtures.
func TestShutdownRacesEveryCall(t *testing.T) {
	for range 50 {
		started, exit := make(chan struct{}), make(chan struct{})
		q := newQueue(t, admit.Config[string]{Finished: 8, Run: func(ctx context.Context, _ admit.ID, j string) error {
			if j == "body" { // runs until every call and the shutdown are done
				close(started)
				<-exit
				return nil
			}
			<-ctx.Done()
			return nil
		}, Moved: func(admit.View[string]) {}})
		ctx, cancel := context.WithCancel(t.Context())
		ran := running(ctx, q)
		body, _, err := q.Enqueue("body")
		if err != nil {
			t.Fatal(err)
		}
		<-started
		var wg, inFlight sync.WaitGroup
		inFlight.Add(4)
		for range 4 {
			wg.Go(func() {
				for i := range 20 {
					if id, _, _, err := q.Reserve("r"); err == nil {
						q.Publish(id)
						q.Touch(id)
						q.Cancel(id)
						wctx, wcancel := context.WithTimeout(t.Context(), time.Millisecond)
						_, _ = q.Wait(wctx, id)
						wcancel()
					}
					if id, _, _, err := q.Reserve("dropped"); err == nil {
						q.Release(id)
					}
					if v, _, err := q.Enqueue("e"); err == nil {
						q.Cancel(v.ID)
					}
					q.Snapshot()
					if i == 0 {
						inFlight.Done()
					}
					if i == 10 {
						q.Cancel(body.ID) // the running body, while the others still call
					}
				}
			})
		}
		inFlight.Wait() // every goroutine is past its first round before shutdown
		cancel()
		wg.Wait()
		close(exit)
		if err := <-ran; err != nil {
			t.Fatal(err)
		}
		if v := wait(t, q, body.ID); v.State != admit.Cancelled || (v.Cause != admit.CauseCaller && v.Cause != admit.CauseShutdown) {
			t.Fatalf("body ended %s cause %d, want cancelled by the Cancel or the shutdown", stateName(v.State), v.Cause)
		}
	}
}
