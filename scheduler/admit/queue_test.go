package admit_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/scheduler/v3/admit"
)

func stateName(s admit.State) string {
	switch s {
	case admit.Queued:
		return "queued"
	case admit.Running:
		return "running"
	case admit.Done:
		return "done"
	case admit.Failed:
		return "failed"
	case admit.Cancelled:
		return "cancelled"
	}
	return "none"
}

func newQueue(t *testing.T, c admit.Config[string]) *admit.Queue[string] {
	t.Helper()
	q, err := admit.New(c)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return q
}

// enqueue enqueues the new job j, failing the test on a refusal or a join.
func enqueue(t *testing.T, q *admit.Queue[string], j string) admit.View[string] {
	t.Helper()
	v, joined, err := q.Enqueue(j)
	if err != nil || joined || v.ID == "" {
		t.Fatalf("Enqueue(%s) = %q joined %v %v, want a new job", j, v.ID, joined, err)
	}
	return v
}

// reserve reserves the new job j, failing the test on a refusal or a join.
func reserve(t *testing.T, q *admit.Queue[string], j string) admit.ID {
	t.Helper()
	id, joined, wait, err := q.Reserve(j)
	if err != nil || joined || wait != nil || id == "" {
		t.Fatalf("Reserve(%s) = %q joined %v wait %v %v, want a new reservation", j, id, joined, wait != nil, err)
	}
	return id
}

// take takes the published job id, failing the test when Take refuses it.
func take(t *testing.T, q *admit.Queue[string], id admit.ID) (context.Context, func(error)) {
	t.Helper()
	ctx, done, err := q.Take(id)
	if err != nil {
		t.Fatalf("Take(%s): %v", id, err)
	}
	return ctx, done
}

func TestNewRefusesABadConfig(t *testing.T) {
	for name, c := range map[string]admit.Config[string]{
		"negative MaxQueued": {MaxQueued: -1},
		"negative Finished":  {Finished: -1},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := admit.New(c); err == nil {
				t.Error("New answered no error")
			}
		})
	}
}

func TestAReservationIsUnseenUntilPublished(t *testing.T) {
	q := newQueue(t, admit.Config[string]{Finished: 1})
	held, joined, wait, err := q.Reserve("held")
	if err != nil || joined || wait != nil || held == "" {
		t.Fatalf("Reserve = %q joined %v wait %v %v, want a new reservation", held, joined, wait != nil, err)
	}
	if _, _, err := q.Take(held); !errors.Is(err, admit.ErrUnknownJob) {
		t.Errorf("Take of a reservation = %v, want ErrUnknownJob", err)
	}
	if _, err := q.Wait(t.Context(), held); !errors.Is(err, admit.ErrUnknownJob) {
		t.Errorf("Wait on a reservation = %v, want ErrUnknownJob", err)
	}
	if q.Cancel(held) {
		t.Error("Cancel found a reservation")
	}
	v := q.Publish(held)
	if v.ID != held || v.Job != "held" || v.State != admit.Queued || v.QueuedAt.IsZero() {
		t.Errorf("Publish = %+v, want the queued job", v)
	}
	if again := q.Publish(held); again.ID != "" {
		t.Errorf("a second Publish = %+v, want the zero View", again)
	}
	_, done := take(t, q, held)
	done(nil)
	if got, err := q.Wait(t.Context(), held); err != nil || got.State != admit.Done {
		t.Errorf("Wait = %s %v, want done", stateName(got.State), err)
	}
}

func TestReleaseDropsAReservationWithoutTrace(t *testing.T) {
	q := newQueue(t, admit.Config[string]{MaxQueued: 1, Finished: 1})
	held := reserve(t, q, "held")
	q.Release(held)
	if v := q.Publish(held); v.ID != "" {
		t.Errorf("Publish after Release = %+v, want the zero View", v)
	}
	if _, err := q.Wait(t.Context(), held); !errors.Is(err, admit.ErrUnknownJob) {
		t.Errorf("Wait after Release = %v, want ErrUnknownJob", err)
	}
	v, _, err := q.Enqueue("next")
	if err != nil {
		t.Fatalf("Enqueue after Release = %v, want the freed place", err)
	}
	q.Release(v.ID) // a published job is not a reservation
	if !q.Cancel(v.ID) {
		t.Error("Release dropped a published job")
	}
}

func TestReserveJoinsByTheCallersRule(t *testing.T) {
	toolbelt := func(queued string, reserved bool, arriving string) bool {
		return !reserved && queued == arriving
	}
	executor := func(queued string, _ bool, arriving string) bool { return queued == arriving }

	t.Run("a published job is joined", func(t *testing.T) {
		q := newQueue(t, admit.Config[string]{Coalesce: toolbelt})
		v, _, err := q.Enqueue("reconcile")
		if err != nil {
			t.Fatal(err)
		}
		id, joined, wait, err := q.Reserve("reconcile")
		if err != nil || !joined || wait != nil || id != v.ID {
			t.Errorf("Reserve = %q joined %v wait %v %v, want %q joined", id, joined, wait != nil, err, v.ID)
		}
		if got, joined, _ := q.Enqueue("reconcile"); !joined || got.ID != v.ID {
			t.Errorf("Enqueue = %q joined %v, want %q joined", got.ID, joined, v.ID)
		}
	})
	t.Run("a running job is never joined", func(t *testing.T) {
		q := newQueue(t, admit.Config[string]{Coalesce: executor})
		v := enqueue(t, q, "sync")
		take(t, q, v.ID)
		if got, joined, err := q.Enqueue("sync"); err != nil || joined || got.ID == "" || got.ID == v.ID {
			t.Errorf("Enqueue = %q joined %v %v, want a new job beside the running one", got.ID, joined, err)
		}
	})
	t.Run("toolbelt never joins a reserved job", func(t *testing.T) {
		q := newQueue(t, admit.Config[string]{Coalesce: toolbelt})
		held := reserve(t, q, "reconcile")
		id, joined, wait, err := q.Reserve("reconcile")
		if err != nil || joined || wait != nil || id == held {
			t.Errorf("Reserve = %q joined %v wait %v %v, want a new reservation", id, joined, wait != nil, err)
		}
	})
	for _, end := range []string{"published", "released"} {
		t.Run("a reserved job answers a wait until "+end, func(t *testing.T) {
			q := newQueue(t, admit.Config[string]{Coalesce: executor})
			held := reserve(t, q, "sync")
			id, joined, wait, err := q.Reserve("sync")
			if err != nil || joined || wait == nil || id != held {
				t.Fatalf("Reserve = %q joined %v wait %v %v, want %q and a wait", id, joined, wait != nil, err, held)
			}
			select {
			case <-wait:
				t.Fatal("wait closed before the reservation settled")
			default:
			}
			if end == "published" {
				q.Publish(held)
			} else {
				q.Release(held)
			}
			select {
			case <-wait:
			default:
				t.Fatalf("wait still open after the reservation was %s", end)
			}
			id, joined, _, err = q.Reserve("sync")
			switch {
			case err != nil:
				t.Errorf("Reserve after %s: %v", end, err)
			case end == "published" && (!joined || id != held):
				t.Errorf("Reserve after publish = %q joined %v, want %q joined", id, joined, held)
			case end == "released" && (joined || id == "" || id == held):
				t.Errorf("Reserve after release = %q joined %v, want a new reservation", id, joined)
			}
		})
	}
}

func TestEnqueueBehindAReservedJobAsksAgainWhenItSettles(t *testing.T) {
	executor := func(queued string, _ bool, arriving string) bool { return queued == arriving }
	for _, end := range []string{"published", "released"} {
		t.Run(end, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				q := newQueue(t, admit.Config[string]{Coalesce: executor})
				held := reserve(t, q, "sync")
				type answer struct {
					v      admit.View[string]
					joined bool
					err    error
				}
				got := make(chan answer, 1)
				go func() {
					v, joined, err := q.Enqueue("sync")
					got <- answer{v, joined, err}
				}()
				synctest.Wait()
				select {
				case a := <-got:
					t.Fatalf("Enqueue returned %+v before the reservation settled", a)
				default:
				}
				if end == "published" {
					q.Publish(held)
				} else {
					q.Release(held)
				}
				a := <-got
				switch {
				case a.err != nil:
					t.Errorf("Enqueue: %v", a.err)
				case end == "published" && (!a.joined || a.v.ID != held):
					t.Errorf("Enqueue = %q joined %v, want %q joined", a.v.ID, a.joined, held)
				case end == "released" && (a.joined || a.v.ID == held || a.v.State != admit.Queued):
					t.Errorf("Enqueue = %q %s joined %v, want a new queued job", a.v.ID, stateName(a.v.State), a.joined)
				}
			})
		})
	}
}

func TestMaxQueuedCountsReservationsAndSkipsExemptJobs(t *testing.T) {
	q := newQueue(t, admit.Config[string]{MaxQueued: 2, Exempt: func(j string) bool { return j == "reconcile" }})
	if _, _, _, err := q.Reserve("a"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := q.Enqueue("reconcile"); err != nil {
		t.Fatal(err)
	}
	b, _, err := q.Enqueue("b")
	if err != nil {
		t.Fatalf("second counted job: %v", err)
	}
	if _, _, err := q.Enqueue("c"); !errors.Is(err, admit.ErrQueueFull) {
		t.Errorf("third counted job: %v, want ErrQueueFull", err)
	}
	if _, _, err := q.Enqueue("reconcile"); err != nil {
		t.Errorf("exempt job on a full queue: %v", err)
	}
	take(t, q, b.ID)
	if _, _, err := q.Enqueue("c"); err != nil {
		t.Errorf("a job after one was taken = %v, want room: a running job is not queued", err)
	}
	joining := newQueue(t, admit.Config[string]{MaxQueued: 1, Coalesce: func(queued string, _ bool, arriving string) bool { return queued == arriving }})
	held := reserve(t, joining, "a")
	if id, _, wait, err := joining.Reserve("a"); err != nil || wait == nil || id != held {
		t.Errorf("a join at capacity = %q wait %v %v, want the held job", id, wait != nil, err)
	}
	if _, _, _, err := joining.Reserve("b"); !errors.Is(err, admit.ErrQueueFull) {
		t.Fatalf("a new job at capacity = %v, want ErrQueueFull", err)
	}
	joining.Release(held)
	if _, _, _, err := joining.Reserve("b"); err != nil {
		t.Errorf("a new job after the release = %v, want room", err)
	}
}

func TestCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newQueue(t, admit.Config[string]{Finished: 4})
		run := enqueue(t, q, "running")
		queued := enqueue(t, q, "queued")
		ctx, done := take(t, q, run.ID)
		if !q.Cancel(queued.ID) || !q.Cancel(run.ID) {
			t.Fatal("Cancel did not find a queued or running job")
		}
		if ctx.Err() == nil {
			t.Error("the running job's context did not end at Cancel")
		}
		if v, err := q.Wait(t.Context(), queued.ID); err != nil || v.State != admit.Cancelled || v.Cause != admit.CauseCaller {
			t.Errorf("queued job ended %s cause %d (%v), want cancelled by the caller", stateName(v.State), v.Cause, err)
		}
		if _, _, err := q.Take(queued.ID); !errors.Is(err, admit.ErrUnknownJob) {
			t.Errorf("Take of a cancelled job = %v, want ErrUnknownJob", err)
		}
		if !q.Cancel(run.ID) {
			t.Error("a second Cancel of a job still running did not find it")
		}
		waited := make(chan admit.View[string], 1)
		go func() {
			v, _ := q.Wait(t.Context(), run.ID)
			waited <- v
		}()
		synctest.Wait()
		select {
		case v := <-waited:
			t.Fatalf("Wait returned %s before done ended the cancelled job", stateName(v.State))
		default:
		}
		done(errors.New("stopped on cancel")) // the body's own error does not survive the cancel
		if v := <-waited; v.State != admit.Cancelled || v.Cause != admit.CauseCaller || v.Err != nil {
			t.Errorf("running job ended %s cause %d err %v, want cancelled by the caller with no error", stateName(v.State), v.Cause, v.Err)
		}
		if q.Cancel(run.ID) || q.Cancel("never") {
			t.Error("Cancel found an ended or unknown job")
		}
	})
}

func TestTake(t *testing.T) {
	q := newQueue(t, admit.Config[string]{Finished: 3})
	a := enqueue(t, q, "a")
	b := enqueue(t, q, "b")
	ctxA, doneA := take(t, q, a.ID)
	ctxB, doneB := take(t, q, b.ID) // a Take caller may hold several running jobs
	if _, _, err := q.Take(a.ID); !errors.Is(err, admit.ErrUnknownJob) {
		t.Errorf("a second Take = %v, want ErrUnknownJob", err)
	}
	if ctxA.Err() != nil || ctxB.Err() != nil {
		t.Fatalf("a taken job's context ended early: %v %v", ctxA.Err(), ctxB.Err())
	}
	doneA(nil)
	doneA(errors.New("second call"))
	if ctxA.Err() == nil {
		t.Error("done left the job's context open")
	}
	own := errors.New("own failure")
	doneB(own)
	if v, err := q.Wait(t.Context(), a.ID); err != nil || v.State != admit.Done || v.Err != nil || v.StartedAt.IsZero() || v.EndedAt.Before(v.StartedAt) {
		t.Errorf("a = %s %v (Wait %v) started %v ended %v, want done once", stateName(v.State), v.Err, err, v.StartedAt, v.EndedAt)
	}
	if v, err := q.Wait(t.Context(), b.ID); err != nil || v.State != admit.Failed || !errors.Is(v.Err, own) {
		t.Errorf("b = %s %v (Wait %v), want failed with its error", stateName(v.State), v.Err, err)
	}
	if _, _, err := q.Take("never"); !errors.Is(err, admit.ErrUnknownJob) {
		t.Errorf("Take of an unknown id = %v, want ErrUnknownJob", err)
	}
}

func TestWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newQueue(t, admit.Config[string]{Finished: 2})
		a := enqueue(t, q, "a")
		b := enqueue(t, q, "b")
		c := enqueue(t, q, "c")
		waited := make(chan admit.View[string], 1)
		go func() {
			got, _ := q.Wait(t.Context(), a.ID)
			waited <- got
		}()
		ctx, cancel := context.WithCancel(t.Context())
		gaveUp := make(chan error, 1)
		go func() {
			_, err := q.Wait(ctx, a.ID)
			gaveUp <- err
		}()
		synctest.Wait()
		cancel() // a waiter parked on a live job leaves when its ctx ends
		if err := <-gaveUp; !errors.Is(err, context.Canceled) {
			t.Errorf("Wait whose ctx ended while the job was live = %v, want context.Canceled", err)
		}
		_, doneA := take(t, q, a.ID)
		_, doneB := take(t, q, b.ID)
		doneB(nil) // b ends before a: retention follows the end order
		doneA(nil)
		if got := <-waited; got.State != admit.Done || got.ID != a.ID {
			t.Errorf("a waiter blocked before the end got %s %s, want a done", got.ID, stateName(got.State))
		}
		if v, err := q.Wait(ctx, a.ID); err != nil || v.State != admit.Done {
			t.Errorf("Wait with a done ctx on an ended job = %s %v, want done", stateName(v.State), err)
		}
		q.Cancel(c.ID) // a third end evicts the oldest end, b
		if _, err := q.Wait(t.Context(), b.ID); !errors.Is(err, admit.ErrUnknownJob) {
			t.Errorf("Wait on the oldest end past Finished = %v, want ErrUnknownJob", err)
		}
		for _, id := range []admit.ID{a.ID, c.ID} {
			if _, err := q.Wait(t.Context(), id); err != nil {
				t.Errorf("Wait on %s, among the last two ends = %v, want its view", id, err)
			}
		}
		if _, err := q.Wait(t.Context(), "never"); !errors.Is(err, admit.ErrUnknownJob) {
			t.Errorf("Wait on an unknown id = %v, want ErrUnknownJob", err)
		}
	})
}

func TestWaitWithNoFinishedKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newQueue(t, admit.Config[string]{})
		v := enqueue(t, q, "a")
		waited := make(chan admit.View[string], 1)
		go func() {
			got, _ := q.Wait(t.Context(), v.ID)
			waited <- got
		}()
		synctest.Wait()
		q.Cancel(v.ID)
		if got := <-waited; got.State != admit.Cancelled {
			t.Errorf("a waiter blocked before the end got %s, want cancelled", stateName(got.State))
		}
		if _, err := q.Wait(t.Context(), v.ID); !errors.Is(err, admit.ErrUnknownJob) {
			t.Errorf("Wait after the end with Finished 0 = %v, want ErrUnknownJob", err)
		}
	})
}

// reservePanics reports whether reserve panicked.
func reservePanics(reserve func()) (panicked bool) {
	defer func() { panicked = recover() != nil }()
	reserve()
	return false
}

func TestNewIDMustNotRepeatAHeldID(t *testing.T) {
	next := admit.ID("")
	q := newQueue(t, admit.Config[string]{Finished: 1, NewID: func() admit.ID { return next }})
	held := map[string]admit.ID{}
	for _, state := range []string{"reserved", "queued", "running", "ended"} {
		next = admit.ID(state)
		switch state {
		case "reserved":
			reserve(t, q, state)
		case "queued":
			enqueue(t, q, state)
		case "running":
			enqueue(t, q, state)
			take(t, q, next)
		case "ended":
			enqueue(t, q, state)
			_, done := take(t, q, next)
			done(nil)
		}
		held[state] = next
	}
	for state, id := range held {
		next = id
		if !reservePanics(func() { q.Reserve("again") }) {
			t.Errorf("Reserve with the id of a %s job did not panic", state)
		}
		if !reservePanics(func() { q.Enqueue("again") }) {
			t.Errorf("Enqueue with the id of a %s job did not panic", state)
		}
	}
	next = "fresh" // the queue still answers after the panics, holding nothing new
	if v, _, err := q.Enqueue("fresh"); err != nil || v.ID != "fresh" {
		t.Errorf("Enqueue after the panics = %q %v, want the fresh job", v.ID, err)
	}
	if !q.Cancel(held["queued"]) {
		t.Error("the queued job was lost to a refused id")
	}
}

func TestIDs(t *testing.T) {
	q := newQueue(t, admit.Config[string]{})
	if a, b := enqueue(t, q, "a"), enqueue(t, q, "b"); a.ID == b.ID {
		t.Errorf("default ids %q and %q, want two distinct ids", a.ID, b.ID)
	}
	n := 0
	q = newQueue(t, admit.Config[string]{NewID: func() admit.ID { n++; return admit.ID("tj-" + string(rune('0'+n))) }})
	if v := enqueue(t, q, "a"); v.ID != "tj-1" {
		t.Errorf("custom id %q, want tj-1", v.ID)
	}
}

func TestDefaultIDsDifferAcrossQueuesStartedInDistinctMilliseconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first := newQueue(t, admit.Config[string]{})
		time.Sleep(time.Millisecond)
		second := newQueue(t, admit.Config[string]{})
		if a, b := enqueue(t, first, "a"), enqueue(t, second, "a"); a.ID == b.ID {
			t.Errorf("queues a millisecond apart answered the same first id %q", a.ID)
		}
	})
}
