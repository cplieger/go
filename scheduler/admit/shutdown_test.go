package admit_test

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"weak"

	"github.com/cplieger/go/scheduler/v3/admit"
)

// TestAdmissionLooksAgainAfterTheCallbacks pins the last look of Reserve:
// Run's context ending inside Coalesce, Exempt or NewID refuses the job
// with ErrShuttingDown and reserves nothing.
func TestAdmissionLooksAgainAfterTheCallbacks(t *testing.T) {
	for _, hook := range []string{"Coalesce", "Exempt", "NewID"} {
		t.Run(hook, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				n := 0
				c := admit.Config[string]{Run: newBodies().run, MaxQueued: 4}
				end := func(j string) {
					if j == "late" {
						cancel()
					}
				}
				switch hook {
				case "Coalesce":
					c.Coalesce = func(_ string, _ bool, arriving string) bool { end(arriving); return false }
				case "Exempt":
					c.Exempt = func(j string) bool { end(j); return false }
				case "NewID":
					c.NewID = func() admit.ID {
						n++
						if n == 2 {
							cancel()
						}
						return admit.ID("id-" + strconv.Itoa(n))
					}
				}
				q := newQueue(t, c)
				held := reserve(t, q, "held") // the worker waits behind it; Coalesce is asked about it
				ran := running(ctx, q)
				synctest.Wait()
				if id, _, _, err := q.Reserve("late"); !errors.Is(err, admit.ErrShuttingDown) || id != "" {
					t.Errorf("Reserve whose %s ended Run's context = %q, %v; want ErrShuttingDown", hook, id, err)
				}
				q.Release(held)
				if err := <-ran; err != nil {
					t.Fatal(err)
				}
				if active, queued, _ := q.Snapshot(); active != nil || len(queued) != 0 {
					t.Errorf("Snapshot = %v %v, want nothing queued", active, queued)
				}
			})
		})
	}
}

// TestAJoinLooksAgainAfterCoalesce pins the last look on a join: a Coalesce
// that ends Run's context and answers a match, for a reserved or a published
// job, still refuses with ErrShuttingDown and joins nothing.
func TestAJoinLooksAgainAfterCoalesce(t *testing.T) {
	for _, reserved := range []bool{true, false} {
		t.Run(map[bool]string{true: "reserved", false: "published"}[reserved], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				q := newQueue(t, admit.Config[string]{Run: newBodies().run, Coalesce: func(queued string, _ bool, arriving string) bool {
					if arriving != "late" || queued != "match" {
						return false
					}
					cancel() // only at the match, so the join's own last look decides
					return true
				}})
				blocker := reserve(t, q, "blocker") // the worker waits behind it, so a published match stays queued
				match := reserve(t, q, "match")
				if !reserved {
					q.Publish(match)
				}
				ran := running(ctx, q)
				synctest.Wait()
				if id, joined, w, err := q.Reserve("late"); !errors.Is(err, admit.ErrShuttingDown) || id != "" || joined || w != nil {
					t.Errorf("Reserve whose Coalesce matched as Run's context ended = %q, %v, %v, %v; want ErrShuttingDown", id, joined, w, err)
				}
				q.Release(blocker)
				q.Release(match)
				if err := <-ran; err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

// TestWaitAppliesShutdownItself pins Wait's first look: a Wait that comes
// right after Run's context ends, before Run's watcher, applies shutdown
// itself, so a queued job that shutdown ends, with none kept, is unknown. A
// Wait that skipped its look would find the job queued and answer its
// cancelled view. With one P, the watcher that cancel wakes cannot run until
// the test's goroutine blocks, so the Wait looks first unless the runtime
// preempts it in between; the case runs in fresh bubbles for that.
func TestWaitAppliesShutdownItself(t *testing.T) {
	procs := runtime.GOMAXPROCS(1)
	t.Cleanup(func() { runtime.GOMAXPROCS(procs) })
	for range 8 {
		synctest.Test(t, func(t *testing.T) {
			b := newBodies("run")
			q := newQueue(t, admit.Config[string]{Run: b.run})
			ctx, cancel := context.WithCancel(t.Context())
			ran := running(ctx, q)
			enqueue(t, q, "run")
			<-b.started
			queued := enqueue(t, q, "queued")
			cancel()
			if v, err := q.Wait(t.Context(), queued.ID); !errors.Is(err, admit.ErrUnknownJob) {
				t.Errorf("Wait on a job shutdown ended, none kept = %s, %v; want ErrUnknownJob", stateName(v.State), err)
			}
			if err := <-ran; err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestADrainerHeldAcrossShutdown pins delivery ownership at shutdown: while
// an app's call is held in Moved, shutdown's views wait for it, no second
// delivery runs beside it, and Run returns only once that call has
// delivered them.
func TestADrainerHeldAcrossShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBodies("run")
		gate := make(chan struct{})
		var mu sync.Mutex
		var got []string
		inMoved, most := 0, 0
		q := newQueue(t, admit.Config[string]{Run: b.run, Moved: func(v admit.View[string]) {
			mu.Lock()
			inMoved++
			most = max(most, inMoved)
			got = append(got, v.Job+" "+stateName(v.State))
			n := len(got)
			mu.Unlock()
			if n == 4 { // queued's Touch view
				<-gate
			}
			mu.Lock()
			inMoved--
			mu.Unlock()
		}})
		ctx, cancel := context.WithCancel(t.Context())
		ran := running(ctx, q)
		enqueue(t, q, "run")
		<-b.started
		queued := enqueue(t, q, "queued")
		touched := make(chan struct{})
		go func() {
			q.Touch(queued.ID)
			close(touched)
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case err := <-ran:
			t.Fatalf("Run returned %v while an app's call held a delivery", err)
		default:
		}
		close(gate)
		<-touched
		if err := <-ran; err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		want := []string{"run queued", "run running", "queued queued", "queued queued", "queued cancelled", "run cancelled"}
		if !slices.Equal(got, want) {
			t.Errorf("views %v, want %v", got, want)
		}
		if most != 1 {
			t.Errorf("%d deliveries ran at once, want one", most)
		}
	})
}

// TestADrainerHeldOnTheLastView pins the delivery cutoff's wait for a
// delivery in progress: an app's call held in Moved on the last queued view,
// when shutdown has no job to end, still holds Run, which finds no view
// queued when it first looks.
func TestADrainerHeldOnTheLastView(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		q := newQueue(t, admit.Config[string]{Run: func(context.Context, admit.ID, string) error { return nil }, Moved: func(v admit.View[string]) {
			if v.State == admit.Cancelled {
				<-gate
			}
		}})
		reserve(t, q, "hidden") // the worker waits behind it, and shutdown keeps it
		ctx, cancel := context.WithCancel(t.Context())
		ran := running(ctx, q)
		queued := enqueue(t, q, "queued")
		cancelled := make(chan struct{})
		go func() {
			q.Cancel(queued.ID)
			close(cancelled)
		}()
		synctest.Wait() // Cancel's call holds the last view in Moved
		cancel()
		synctest.Wait()
		select {
		case err := <-ran:
			t.Fatalf("Run returned %v while an app's call held the last view", err)
		default:
		}
		close(gate)
		<-cancelled
		if err := <-ran; err != nil {
			t.Fatal(err)
		}
	})
}

// TestADrainerPanicLeavesItsBacklog pins delivery ownership after an app's
// Moved panics at shutdown with views still queued behind it: the call that
// delivered gets the panic, Run's watcher delivers the rest, and Run returns
// nil, since the panic was the call's, not Run's.
func TestADrainerPanicLeavesItsBacklog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBodies("run")
		gate := make(chan struct{})
		var mu sync.Mutex
		var got []string
		q := newQueue(t, admit.Config[string]{Run: b.run, Moved: func(v admit.View[string]) {
			mu.Lock()
			got = append(got, v.Job+" "+stateName(v.State))
			n := len(got)
			mu.Unlock()
			if n == 4 { // queued's Touch view
				<-gate
				panic("moved")
			}
		}})
		ctx, cancel := context.WithCancel(t.Context())
		ran := running(ctx, q)
		enqueue(t, q, "run")
		<-b.started
		queued := enqueue(t, q, "queued")
		recovered := make(chan any, 1)
		go func() {
			defer func() { recovered <- recover() }()
			q.Touch(queued.ID)
		}()
		synctest.Wait()
		cancel()
		synctest.Wait() // shutdown's two views wait behind the held one
		close(gate)
		if r := <-recovered; r != "moved" {
			t.Errorf("Touch's caller recovered %v, want its Moved panic", r)
		}
		if err := <-ran; err != nil {
			t.Fatalf("Run = %v, want nil", err)
		}
		mu.Lock()
		defer mu.Unlock()
		want := []string{"run queued", "run running", "queued queued", "queued queued", "queued cancelled", "run cancelled"}
		if !slices.Equal(got, want) {
			t.Errorf("views %v, want %v", got, want)
		}
	})
}

// TestTakeHandoffCancelThenPanic pins Take's cleanup after a Moved that
// cancels the job and then panics: the Cancel came first, so the job ends
// Cancelled with CauseCaller.
func TestTakeHandoffCancelThenPanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // a cleanup that leaves the job running fails as a deadlock
		var q *admit.Queue[string]
		q = newQueue(t, admit.Config[string]{Finished: 1, Moved: func(v admit.View[string]) {
			if v.State == admit.Running {
				if !q.Cancel(v.ID) {
					t.Error("Cancel inside Moved did not find the job")
				}
				panic(errBoom)
			}
		}})
		v := enqueue(t, q, "job")
		if p := recoverPanic(func() { _, _, _ = q.Take(v.ID) }); p != errBoom {
			t.Fatalf("Take panicked with %v, want Moved's panic", p)
		}
		if got := wait(t, q, v.ID); got.State != admit.Cancelled || got.Cause != admit.CauseCaller || got.Err != nil {
			t.Errorf("job ended %s cause %d %v, want cancelled by the caller", stateName(got.State), got.Cause, got.Err)
		}
	})
}

// TestBodyPanicThroughTouch pins the body-panic path for a Moved panic
// raised through the body's own Touch, under a Run context with no Done: the
// job ends Failed, the queue shuts down, and Run raises that first panic
// even when Moved panics again on the job's end.
func TestBodyPanicThroughTouch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var runningViews atomic.Int32
		var again atomic.Bool
		var q *admit.Queue[string]
		q = newQueue(t, admit.Config[string]{Finished: 2, Run: func(_ context.Context, id admit.ID, _ string) error {
			q.Touch(id)
			return nil
		}, Moved: func(v admit.View[string]) {
			switch {
			case v.Job != "job":
			case v.State == admit.Running && runningViews.Add(1) == 2: // the Touch
				panic(errBoom)
			case v.State == admit.Failed:
				again.Store(true)
				panic(errAgain)
			}
		}})
		job := enqueue(t, q, "job")
		queued := enqueue(t, q, "queued")
		if v := panicValue(t, recoverPanic(func() { _ = q.Run(context.Background()) })); v != errBoom {
			t.Fatalf("Run's PanicError holds %v, want the first Moved panic", v)
		}
		if v := wait(t, q, job.ID); v.State != admit.Failed || v.Err == nil || errors.Is(v.Err, admit.ErrTimeout) {
			t.Errorf("job ended %s %v, want failed with the fixed panic error", stateName(v.State), v.Err)
		}
		if v := wait(t, q, queued.ID); v.State != admit.Cancelled || v.Cause != admit.CauseShutdown {
			t.Errorf("queued ended %s cause %d, want cancelled by shutdown", stateName(v.State), v.Cause)
		}
		if !again.Load() {
			t.Error("Moved never got the job's Failed view, so the second panic was not tried")
		}
	})
}

// lockHold holds a queue's lock from inside its second NewID call, made by
// the Reserve that hold starts, until open. Its cleanup opens the gate and
// joins that Reserve, so a failing test leaves no goroutine behind.
type lockHold struct {
	n        int
	entered  chan struct{} // the holding Reserve is in NewID
	gate     chan struct{}
	open     func()
	reserved chan error    // the holding Reserve's answer
	left     chan struct{} // closed once the holding Reserve returned
}

func newLockHold(t *testing.T) *lockHold {
	h := &lockHold{entered: make(chan struct{}), gate: make(chan struct{}), reserved: make(chan error, 1), left: make(chan struct{})}
	h.open = sync.OnceFunc(func() { close(h.gate) })
	t.Cleanup(func() {
		h.open()
		select {
		case <-h.left:
		case <-time.After(10 * time.Second):
			t.Error("the holding Reserve did not return once the gate opened")
		}
	})
	return h
}

// newID is the queue's Config.NewID.
func (h *lockHold) newID() admit.ID {
	h.n++
	if h.n == 2 {
		close(h.entered)
		<-h.gate
	}
	return admit.ID("id-" + strconv.Itoa(h.n))
}

// hold starts the holding Reserve and waits until it holds the lock. The
// queue must have made its first NewID call already.
func (h *lockHold) hold(t *testing.T, q *admit.Queue[string]) {
	t.Helper()
	go func() {
		defer close(h.left)
		_, _, _, err := q.Reserve("held")
		h.reserved <- err
	}()
	select {
	case <-h.entered:
	case <-h.left:
		t.Fatal("the holding Reserve returned before it reached NewID")
	case <-time.After(10 * time.Second):
		t.Fatal("the holding Reserve did not reach NewID")
	}
}

// within fails the test unless c is ready within ten seconds.
func within[T any](t *testing.T, c <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(10 * time.Second):
		t.Fatal(what)
		panic("unreachable")
	}
}

// waitWithin is wait bounded by ten seconds.
func waitWithin(t *testing.T, q *admit.Queue[string], id admit.ID) admit.View[string] {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	v, err := q.Wait(ctx, id)
	if err != nil {
		t.Fatalf("Wait(%s): %v", id, err)
	}
	return v
}

// TestTheBodysEndStopsBeforeTheLock pins the body's end as its own stop,
// made before the queue's lock: a body that returns while another call
// holds that lock keeps its result, even when Run's context ends before
// the worker gets the lock. It uses the real clock: synctest cannot wait
// on a goroutine blocked on a mutex.
func TestTheBodysEndStopsBeforeTheLock(t *testing.T) {
	release := make(chan struct{})
	endBody := sync.OnceFunc(func() { close(release) })
	bodyCtx := make(chan context.Context, 1)
	h := newLockHold(t)
	q := newQueue(t, admit.Config[string]{Finished: 1, Run: func(ctx context.Context, _ admit.ID, _ string) error {
		bodyCtx <- ctx
		<-release
		return nil
	}, NewID: h.newID})
	ctx, cancel := context.WithCancel(t.Context())
	ran, left := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(left)
		ran <- q.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		h.open()
		endBody()
		select {
		case <-left:
		case <-time.After(10 * time.Second):
			t.Error("Run did not return")
		}
	})
	job := enqueue(t, q, "job")
	body := within(t, bodyCtx, "the body did not start")
	h.hold(t, q)
	endBody()
	within(t, body.Done(), "the body's end did not stop its context while the queue's lock was held")
	cancel()
	h.open()
	if err := within(t, h.reserved, "the holding Reserve did not return"); !errors.Is(err, admit.ErrShuttingDown) {
		t.Errorf("Reserve = %v, want ErrShuttingDown", err)
	}
	if v := waitWithin(t, q, job.ID); v.State != admit.Done || v.Cause != 0 || v.Err != nil {
		t.Errorf("job ended %s cause %d %v, want done: its end came before the shutdown", stateName(v.State), v.Cause, v.Err)
	}
	if err := within(t, ran, "Run did not return"); err != nil {
		t.Fatal(err)
	}
}

// TestTakesDoneStopsBeforeTheLock pins done as the taken job's own stop,
// made before the queue's lock: a Cancel that gets the lock after done was
// called finds the job already stopped, and the job keeps done's result.
func TestTakesDoneStopsBeforeTheLock(t *testing.T) {
	h := newLockHold(t)
	q := newQueue(t, admit.Config[string]{Finished: 1, NewID: h.newID})
	job := enqueue(t, q, "job")
	ctx, done := take(t, q, job.ID)
	h.hold(t, q)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		done(nil)
	}()
	within(t, ctx.Done(), "done did not stop the job's context while the queue's lock was held")
	cancelled := make(chan bool, 1)
	go func() { cancelled <- q.Cancel(job.ID) }()
	h.open()
	within(t, cancelled, "Cancel did not return once the gate opened")
	within(t, finished, "done did not return once the gate opened")
	if v := waitWithin(t, q, job.ID); v.State != admit.Done || v.Cause != 0 {
		t.Errorf("job ended %s cause %d, want done: done came before the Cancel", stateName(v.State), v.Cause)
	}
}

// TestTakesFirstDoneCounts pins done's claim: when a second done call runs
// while the first is still on its way to the queue's lock, the second
// returns at once and the job keeps the first call's error.
func TestTakesFirstDoneCounts(t *testing.T) {
	h := newLockHold(t)
	q := newQueue(t, admit.Config[string]{Finished: 1, NewID: h.newID})
	job := enqueue(t, q, "job")
	ctx, done := take(t, q, job.ID)
	h.hold(t, q)
	first := errors.New("first")
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		done(first)
	}()
	// The first call has claimed the job and stopped its context.
	within(t, ctx.Done(), "the first done call did not stop the job's context while the queue's lock was held")
	second := make(chan struct{})
	go func() {
		defer close(second)
		done(nil)
	}()
	within(t, second, "a second done call waited for the queue's lock")
	h.open()
	within(t, finished, "the first done call did not return once the gate opened")
	if v := waitWithin(t, q, job.ID); v.State != admit.Failed || !errors.Is(v.Err, first) {
		t.Errorf("job ended %s %v, want failed with the first done call's error", stateName(v.State), v.Err)
	}
}

// TestAnEndedJobHoldsNoContext pins that an ended job kept for Wait and
// Snapshot drops its context, so the values of Run's context are freed once
// Run has returned.
func TestAnEndedJobHoldsNoContext(t *testing.T) {
	q := newQueue(t, admit.Config[string]{Finished: 1, Run: func(context.Context, admit.ID, string) error { return nil }})
	v := enqueue(t, q, "job")
	held := runOnce(t, q, v.ID)
	runtime.GC()
	if held.Value() != nil {
		t.Error("a value of Run's context is still reachable through the ended job")
	}
	if _, _, finished := q.Snapshot(); len(finished) != 1 { // q stays live past the check
		t.Errorf("finished %d jobs, want 1", len(finished))
	}
}

type valueKey struct{}

// runOnce runs q under a context that carries a value until the job id
// ends, and answers a weak pointer to that value.
func runOnce(t *testing.T, q *admit.Queue[string], id admit.ID) weak.Pointer[[64]byte] {
	t.Helper()
	val := new([64]byte)
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), valueKey{}, val))
	ran := running(ctx, q)
	wait(t, q, id)
	cancel()
	if err := <-ran; err != nil {
		t.Fatal(err)
	}
	return weak.Make(val)
}
