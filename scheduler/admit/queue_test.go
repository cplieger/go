package admit_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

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
	held, _, _, _ := q.Reserve("held")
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
		v, _, _ := q.Enqueue("sync")
		take(t, q, v.ID)
		if got, joined, _ := q.Enqueue("sync"); joined || got.ID == v.ID {
			t.Errorf("Enqueue = %q joined %v, want a new job beside the running one", got.ID, joined)
		}
	})
	t.Run("toolbelt never joins a reserved job", func(t *testing.T) {
		q := newQueue(t, admit.Config[string]{Coalesce: toolbelt})
		held, _, _, _ := q.Reserve("reconcile")
		id, joined, wait, err := q.Reserve("reconcile")
		if err != nil || joined || wait != nil || id == held {
			t.Errorf("Reserve = %q joined %v wait %v %v, want a new reservation", id, joined, wait != nil, err)
		}
	})
	for _, end := range []string{"published", "released"} {
		t.Run("a reserved job answers a wait until "+end, func(t *testing.T) {
			q := newQueue(t, admit.Config[string]{Coalesce: executor})
			held, _, _, _ := q.Reserve("sync")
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
			<-wait
			id, joined, _, _ = q.Reserve("sync")
			if want := end == "published"; joined != want || (want && id != held) {
				t.Errorf("Reserve after %s = %q joined %v", end, id, joined)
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
				held, _, _, _ := q.Reserve("sync")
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
	held, _, _, _ := joining.Reserve("a")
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
	q := newQueue(t, admit.Config[string]{Finished: 4})
	run, _, _ := q.Enqueue("running")
	queued, _, _ := q.Enqueue("queued")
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
	done(nil) // a body that ignores its cancel still ends Cancelled
	if v, err := q.Wait(t.Context(), run.ID); err != nil || v.State != admit.Cancelled || v.Cause != admit.CauseCaller || v.Err != nil {
		t.Errorf("running job ended %s cause %d err %v (%v), want cancelled by the caller", stateName(v.State), v.Cause, v.Err, err)
	}
	if q.Cancel(run.ID) || q.Cancel("never") {
		t.Error("Cancel found an ended or unknown job")
	}
}

func TestTake(t *testing.T) {
	q := newQueue(t, admit.Config[string]{Finished: 3})
	a, _, _ := q.Enqueue("a")
	b, _, _ := q.Enqueue("b")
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
	if v, _ := q.Wait(t.Context(), a.ID); v.State != admit.Done || v.Err != nil || v.StartedAt.IsZero() || v.EndedAt.Before(v.StartedAt) {
		t.Errorf("a = %s %v started %v ended %v, want done once", stateName(v.State), v.Err, v.StartedAt, v.EndedAt)
	}
	if v, _ := q.Wait(t.Context(), b.ID); v.State != admit.Failed || !errors.Is(v.Err, own) {
		t.Errorf("b = %s %v, want failed with its error", stateName(v.State), v.Err)
	}
	if _, _, err := q.Take("never"); !errors.Is(err, admit.ErrUnknownJob) {
		t.Errorf("Take of an unknown id = %v, want ErrUnknownJob", err)
	}
}

func TestWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newQueue(t, admit.Config[string]{Finished: 1})
		a, _, _ := q.Enqueue("a")
		waited := make(chan admit.View[string], 1)
		go func() {
			got, _ := q.Wait(t.Context(), a.ID)
			waited <- got
		}()
		ended, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := q.Wait(ended, a.ID); !errors.Is(err, context.Canceled) {
			t.Errorf("Wait with a done ctx on a live job = %v, want context.Canceled", err)
		}
		_, done := take(t, q, a.ID)
		synctest.Wait()
		done(nil)
		if got := <-waited; got.State != admit.Done {
			t.Errorf("a waiter blocked before the end got %s, want done", stateName(got.State))
		}
		if v, err := q.Wait(ended, a.ID); err != nil || v.State != admit.Done {
			t.Errorf("Wait with a done ctx on an ended job = %s %v, want done", stateName(v.State), err)
		}
		b, _, _ := q.Enqueue("b")
		q.Cancel(b.ID)
		if _, err := q.Wait(t.Context(), a.ID); !errors.Is(err, admit.ErrUnknownJob) {
			t.Errorf("Wait on a job past Finished = %v, want ErrUnknownJob", err)
		}
		if _, err := q.Wait(t.Context(), "never"); !errors.Is(err, admit.ErrUnknownJob) {
			t.Errorf("Wait on an unknown id = %v, want ErrUnknownJob", err)
		}
	})
}

func TestWaitWithNoFinishedKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newQueue(t, admit.Config[string]{})
		v, _, _ := q.Enqueue("a")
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

func TestNewIDMustNotRepeatAHeldID(t *testing.T) {
	q := newQueue(t, admit.Config[string]{NewID: func() admit.ID { return "same" }})
	q.Reserve("a")
	defer func() {
		if recover() == nil {
			t.Error("a repeated id did not panic")
		}
	}()
	q.Reserve("b")
}

func TestIDs(t *testing.T) {
	q := newQueue(t, admit.Config[string]{})
	a, _, _ := q.Enqueue("a")
	b, _, _ := q.Enqueue("b")
	if a.ID == "" || a.ID == b.ID {
		t.Errorf("default ids %q and %q", a.ID, b.ID)
	}
	n := 0
	q = newQueue(t, admit.Config[string]{NewID: func() admit.ID { n++; return admit.ID("tj-" + string(rune('0'+n))) }})
	if v, _, _ := q.Enqueue("a"); v.ID != "tj-1" {
		t.Errorf("custom id %q, want tj-1", v.ID)
	}
}
