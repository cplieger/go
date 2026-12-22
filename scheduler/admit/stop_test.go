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

// stop is one way a running job's first stop can come.
type stop int

const (
	byCancel   stop = iota // Queue.Cancel
	byShutdown             // the end of Run's context
	byReturn               // the body returns nil
	byPanic                // the body panics
)

func (s stop) String() string {
	return [...]string{"cancel", "shutdown", "return", "panic"}[s]
}

// ended is what a job's end looks like from its view and from the context
// its body got.
type ended struct {
	ctxErr   error // the body's ctx.Err() after the job ended
	err      error // the view's Err, compared exactly
	state    admit.State
	cause    admit.Cause
	timeout  bool // context.Cause of the body's context is ErrTimeout
	panicked bool // the view's Err is the queue's fixed error after a panic
}

// at is when a stop comes, against a one-minute Timeout.
var at = map[string]time.Duration{
	"before": time.Minute - time.Nanosecond,
	"at":     time.Minute,
	"after":  time.Minute + time.Second,
}

// TestFirstStopWins pins one winner for every stop that meets Timeout,
// before, at and after the deadline: the context's Err and Cause and the
// job's final view name it, and Cancel reports whether it found the running
// job. At the deadline, the stop and the deadline's own timer are ready at
// one instant and either can run first; a stop that checks the clock at the
// deadline never ends the context, so either order gives the deadline the
// tie. The case repeats in fresh bubbles as stress coverage of both orders;
// no run waits to see either.
func TestFirstStopWins(t *testing.T) {
	timedOut := ended{ctxErr: context.DeadlineExceeded, timeout: true, state: admit.Failed, err: admit.ErrTimeout}
	own := map[stop]ended{
		byCancel:   {ctxErr: context.Canceled, state: admit.Cancelled, cause: admit.CauseCaller},
		byShutdown: {ctxErr: context.Canceled, state: admit.Cancelled, cause: admit.CauseShutdown},
		byReturn:   {ctxErr: context.Canceled, state: admit.Done},
		byPanic:    {ctxErr: context.Canceled, state: admit.Failed, panicked: true},
	}
	for _, s := range []stop{byCancel, byShutdown, byReturn, byPanic} {
		for _, when := range []string{"before", "at", "after"} {
			want := timedOut
			if when == "before" {
				want = own[s]
			}
			t.Run(s.String()+" "+when, func(t *testing.T) {
				runs := 1
				if when == "at" {
					runs = 32
				}
				for range runs {
					firstStop(t, s, at[when], want)
				}
			})
		}
	}
}

// firstStop runs one job under a one-minute Timeout, stops it with s once
// it has run for after, and checks its end against want.
func firstStop(t *testing.T, s stop, after time.Duration, want ended) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan bool, 1) // true panics
		jctx := make(chan context.Context, 1)
		q := newQueue(t, admit.Config[string]{Timeout: time.Minute, Finished: 1, Run: func(ctx context.Context, _ admit.ID, _ string) error {
			jctx <- ctx
			if <-release {
				panic(errBoom)
			}
			return nil
		}})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ran := make(chan any, 1)
		go func() { ran <- recoverPanic(func() { _ = q.Run(ctx) }) }()
		v := enqueue(t, q, "job")
		body := <-jctx
		child, stopChild := context.WithCancel(body) // a context the body derives
		defer stopChild()
		time.Sleep(after)
		switch s {
		case byCancel:
			if !q.Cancel(v.ID) {
				t.Error("Cancel did not find the running job")
			}
			release <- false
		case byShutdown:
			cancel()
			synctest.Wait()
			release <- false
		case byReturn:
			release <- false
		case byPanic:
			release <- true
		}
		got := wait(t, q, v.ID)
		if got.State != want.state || got.Cause != want.cause {
			t.Errorf("ended %s cause %d, want %s cause %d", stateName(got.State), got.Cause, stateName(want.state), want.cause)
		}
		switch {
		case want.panicked:
			if got.Err == nil || errors.Is(got.Err, admit.ErrTimeout) || errors.Is(got.Err, context.Canceled) {
				t.Errorf("view Err = %v, want the queue's fixed panic error", got.Err)
			}
		case got.Err != want.err:
			t.Errorf("view Err = %v, want %v", got.Err, want.err)
		}
		if err, cause := child.Err(), context.Cause(child); err != want.ctxErr || cause != context.Cause(body) {
			t.Errorf("a child of the body's context: Err %v, Cause %v; want %v and the body's own cause", err, cause, want.ctxErr)
		}
		if err := body.Err(); err != want.ctxErr {
			t.Errorf("the body's ctx.Err() = %v, want %v", err, want.ctxErr)
		}
		cause := context.Cause(body)
		if (cause == admit.ErrTimeout) != want.timeout || !errors.Is(cause, want.ctxErr) {
			t.Errorf("the body's context.Cause = %v, want ErrTimeout %v, wrapping %v", cause, want.timeout, want.ctxErr)
		}
		if s == byCancel && q.Cancel(v.ID) {
			t.Error("Cancel found the job after it ended")
		}
		cancel()
		if p := <-ran; s == byPanic {
			if v := panicValue(t, p); v != errBoom {
				t.Errorf("Run's PanicError holds %v, want the body's panic", v)
			}
		} else if p != nil {
			t.Errorf("Run panicked with %v", p)
		}
	})
}

// TestTimeoutAtTheHandoff pins the start boundary: a job whose deadline
// comes while its Running view is delivered never starts its body, in
// either order of that delivery's end and the deadline's timer.
func TestTimeoutAtTheHandoff(t *testing.T) {
	for range 16 {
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
			if got := wait(t, q, v.ID); got.State != admit.Failed || !errors.Is(got.Err, admit.ErrTimeout) || got.Cause != 0 {
				t.Errorf("ended %s cause %d %v, want failed with ErrTimeout", stateName(got.State), got.Cause, got.Err)
			}
			select {
			case <-b.started:
				t.Error("the body started after its deadline came")
			default:
			}
			cancel()
			if err := <-ran; err != nil {
				t.Fatal(err)
			}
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
		if v := panicValue(t, recoverPanic(func() { _ = q.Run(t.Context()) })); v != errBoom {
			t.Fatalf("Run's PanicError holds %v, want Moved's panic", v)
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

// TestWaitsOwnContextOnARunQueue pins Wait on a context of its own that
// ends while Run serves the queue and the job is still queued: Wait answers
// that context's error, the job keeps its place, and Run starts it next.
func TestWaitsOwnContextOnARunQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBodies("run", "queued")
		q := newQueue(t, admit.Config[string]{Run: b.run})
		ctx, cancel := context.WithCancel(t.Context())
		ran := running(ctx, q)
		enqueue(t, q, "run")
		<-b.started
		queued := enqueue(t, q, "queued")
		wctx, wcancel := context.WithCancel(t.Context())
		waited := make(chan error, 1)
		go func() {
			_, err := q.Wait(wctx, queued.ID)
			waited <- err
		}()
		synctest.Wait()
		wcancel()
		if err := <-waited; err != wctx.Err() {
			t.Errorf("Wait = %v, want its own context's error %v", err, wctx.Err())
		}
		if _, waiting, _ := q.Snapshot(); len(waiting) != 1 || waiting[0].ID != queued.ID || waiting[0].State != admit.Queued {
			t.Errorf("queued jobs %v, want the waited job still queued", waiting)
		}
		b.release["run"] <- nil
		synctest.Wait()
		select {
		case j := <-b.started:
			if j != "queued" {
				t.Errorf("started %s after the first job, want the waited job", j)
			}
		default:
			t.Error("the waited job did not start after the first job ended")
		}
		cancel()
		if err := <-ran; err != nil {
			t.Fatal(err)
		}
	})
}

// TestAWatcherGoexitHandsOver pins the watcher's hand-over when a Moved
// calls runtime.Goexit on it, as t.FailNow would, twice: a new watcher
// delivers the views left, each tried once and in order, so a body that
// waits for a later view still gets it, and the panic caught before still
// leaves through Run.
func TestAWatcherGoexitHandsOver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{}, 1)
		terminal := make(chan struct{})
		s := &sink{} // every Moved call, kept before it panics or exits
		q := newQueue(t, admit.Config[string]{Run: func(ctx context.Context, _ admit.ID, j string) error {
			if j == "run" {
				started <- struct{}{}
				<-ctx.Done()
				<-terminal // after's end, through Moved
			}
			return nil
		}, Moved: func(v admit.View[string]) {
			s.moved(v)
			if v.State == admit.Cancelled {
				switch v.Job {
				case "panics":
					panic(errBoom)
				case "exits", "exits again":
					runtime.Goexit()
				case "after":
					close(terminal)
				}
			}
		}})
		ctx, cancel := context.WithCancel(t.Context())
		panicked := make(chan any, 1)
		go func() { panicked <- recoverPanic(func() { _ = q.Run(ctx) }) }()
		enqueue(t, q, "run")
		<-started
		for _, j := range []string{"panics", "exits", "exits again", "after"} {
			enqueue(t, q, j) // shutdown ends them in this order
		}
		cancel()
		if v := panicValue(t, <-panicked); v != errBoom {
			t.Fatalf("Run's PanicError holds %v, want the panic the watcher caught", v)
		}
		want := []string{
			"run queued", "run running",
			"panics queued", "exits queued", "exits again queued", "after queued",
			"panics cancelled", "exits cancelled", "exits again cancelled", "after cancelled",
			"run cancelled",
		}
		if got := s.sequence(); !slices.Equal(got, want) {
			t.Errorf("Moved calls %v, want %v: each view tried once, in order, across both hand-overs", got, want)
		}
	})
}

// TestAWatcherNilPanic pins the watcher's record of a panic(nil) under both
// panicnil settings: the panic leaves through Run, and Value answers what
// recover observed, a *runtime.PanicNilError by default and nil under
// GODEBUG=panicnil=1. Not parallel, since it writes the environment.
func TestAWatcherNilPanic(t *testing.T) {
	for _, setting := range []string{"panicnil=0", "panicnil=1"} {
		t.Run(setting, func(t *testing.T) {
			t.Setenv("GODEBUG", setting)
			legacy := recoverPanic(func() { panic(nil) }) == nil
			if legacy != (setting == "panicnil=1") {
				t.Skipf("this runtime did not apply GODEBUG=%s", setting)
			}
			synctest.Test(t, func(t *testing.T) {
				b := newBodies("body")
				s := &sink{} // every Moved call, kept before it panics
				q := newQueue(t, admit.Config[string]{Run: b.run, Moved: func(v admit.View[string]) {
					s.moved(v)
					if v.State == admit.Cancelled {
						switch v.Job {
						case "panics":
							panic(nil)
						case "panics again":
							panic(errAgain) // a later panic, which must not replace the nil one
						}
					}
				}})
				ctx, cancel := context.WithCancel(t.Context())
				panicked := make(chan any, 1)
				go func() { panicked <- recoverPanic(func() { _ = q.Run(ctx) }) }()
				enqueue(t, q, "body")
				<-b.started
				enqueue(t, q, "panics")
				enqueue(t, q, "panics again")
				cancel()
				wantObserved(t, panicValue(t, <-panicked), legacy)
				want := []string{
					"body queued", "body running", "panics queued", "panics again queued",
					"panics cancelled", "panics again cancelled", "body cancelled",
				}
				if got := s.sequence(); !slices.Equal(got, want) {
					t.Errorf("Moved calls %v, want %v: the later panic ran and did not replace the nil one", got, want)
				}
			})
			synctest.Test(t, func(t *testing.T) { // a body's panic(nil) leaves through Run too
				q := newQueue(t, admit.Config[string]{Run: func(context.Context, admit.ID, string) error { panic(nil) }})
				enqueue(t, q, "body")
				wantObserved(t, panicValue(t, recoverPanic(func() { _ = q.Run(t.Context()) })), legacy)
			})
		})
	}
}

// TestABodyGoexitShutsTheQueueDown pins Run's exit when a body calls
// runtime.Goexit, as t.FailNow would: Run's goroutine ends without
// returning, and only after it ended the job Failed with the worker's fixed
// error, shut the queue down and let its watcher deliver the views that
// left, in order.
func TestABodyGoexitShutsTheQueueDown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &sink{}
		gate := make(chan struct{})
		q := newQueue(t, admit.Config[string]{Finished: 2, Moved: func(v admit.View[string]) {
			if v.Job == "queued" && v.State == admit.Cancelled {
				<-gate // the last view the shutdown queued
			}
			s.moved(v)
		}, Run: func(context.Context, admit.ID, string) error {
			runtime.Goexit()
			return nil
		}})
		job := enqueue(t, q, "job")
		queued := enqueue(t, q, "queued")
		ended := make(chan bool, 1)
		go func() {
			returned := false
			defer func() { ended <- returned }()
			_ = q.Run(t.Context())
			returned = true
		}()
		synctest.Wait()
		select {
		case <-ended:
			close(gate) // so the held watcher can leave
			t.Fatal("Run's goroutine ended while the watcher still held the last view")
		default:
		}
		close(gate)
		if <-ended {
			t.Fatal("Run returned after its body called runtime.Goexit")
		}
		want := []string{"job queued", "queued queued", "job running", "job failed", "queued cancelled"}
		if got := s.sequence(); !slices.Equal(got, want) {
			t.Fatalf("views %v, want %v, all delivered before Run's goroutine ended", got, want)
		}
		const workerLeft = "admit: Run's worker left on a panic or runtime.Goexit"
		if v := wait(t, q, job.ID); v.State != admit.Failed || v.Err == nil || v.Err.Error() != workerLeft {
			t.Errorf("job ended %s with %v, want failed with %q", stateName(v.State), v.Err, workerLeft)
		}
		if v := wait(t, q, queued.ID); v.State != admit.Cancelled || v.Cause != admit.CauseShutdown {
			t.Errorf("queued ended %s cause %d, want cancelled by shutdown", stateName(v.State), v.Cause)
		}
		if _, _, err := q.Enqueue("new"); !errors.Is(err, admit.ErrShuttingDown) {
			t.Errorf("Enqueue after the Goexit = %v, want ErrShuttingDown", err)
		}
		if got := s.sequence(); !slices.Equal(got, want) {
			t.Errorf("views %v after Wait and Enqueue, want %v: neither adds a view", got, want)
		}
	})
}

// TestAZeroPanicErrorHoldsNoValue pins the zero PanicError: no value and
// the fixed text.
func TestAZeroPanicErrorHoldsNoValue(t *testing.T) {
	var pe admit.PanicError
	if v := pe.Value(); v != nil {
		t.Errorf("zero PanicError.Value() = %v, want nil", v)
	}
	if got, want := pe.Error(), "admit: a callback panicked in Run"; got != want {
		t.Errorf("zero PanicError.Error() = %q, want %q", got, want)
	}
}

// wantObserved checks a PanicError's Value for a panic(nil): nil under
// GODEBUG=panicnil=1, else the non-nil *runtime.PanicNilError recover
// observed.
func wantObserved(t *testing.T, v any, legacy bool) {
	t.Helper()
	if nilErr, isNilError := v.(*runtime.PanicNilError); (legacy && v != nil) || (!legacy && (!isNilError || nilErr == nil)) {
		t.Errorf("PanicError.Value() = %#v, want what recover observed for a panic(nil), legacy %v", v, legacy)
	}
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
