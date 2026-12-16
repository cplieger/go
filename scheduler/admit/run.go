package admit

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Run is the queue's one worker: it runs each published job with
// Config.Run, one at a time in reservation order, under Config.Timeout. When
// ctx ends it shuts the queue down (docs/admit.md, "Running jobs with Run")
// and returns nil once the running body has returned and every view queued
// so far has gone to Moved; with a ctx that never ends it never returns. A
// queue with no Config.Run, or a second Run, is refused. A panic in a body
// or in Moved ends the running job, shuts the queue down and leaves through
// Run once those views are delivered.
func (q *Queue[J]) Run(ctx context.Context) error {
	if q.cfg.Run == nil {
		return errors.New("admit: Run on a queue with no Config.Run")
	}
	runDone := ctx.Done() // read once, outside the lock: Done may run caller code
	q.mu.Lock()
	if q.phase != unstarted {
		q.mu.Unlock()
		return errors.New("admit: Run called twice")
	}
	q.phase, q.runDone, q.watching = serving, runDone, true
	q.observeLocked() // the watcher delivers what this queues
	q.mu.Unlock()

	var caught any
	var watcher sync.WaitGroup
	watcher.Go(func() { caught = q.watch() })
	returned := false
	defer func() {
		if !returned {
			q.abandon()
		}
		q.mu.Lock()
		for q.watching && (len(q.notes) > 0 || q.draining) { // the delivery cutoff
			q.idle.Wait()
		}
		q.unwatch = true
		q.idle.Broadcast()
		q.mu.Unlock()
		watcher.Wait()
		if returned && caught != nil {
			panic(caught)
		}
	}()
	base := context.WithoutCancel(ctx)
	for e := q.next(base); e != nil; e = q.next(base) {
		q.serve(e)
	}
	returned = true
	return nil
}

// observeLocked applies shutdown once Run's context has ended. Every call
// runs it first under mu, so every call sees shutdown at one moment.
func (q *Queue[J]) observeLocked() {
	if q.phase != serving {
		return
	}
	select {
	case <-q.runDone:
		q.shutdownLocked()
	default:
	}
}

// shutdownLocked is the only code that applies shutdown: it refuses new
// jobs, stops the running job with CauseShutdown and ends every published
// queued job Cancelled with that cause, in run order. Reservations stay: a
// later Publish ends its job at once. It wakes the worker and the watcher.
func (q *Queue[J]) shutdownLocked() {
	if q.phase == stopped {
		return
	}
	q.phase = stopped
	close(q.shut)
	if e := q.active; e != nil {
		q.stopLocked(e, CauseShutdown)
	}
	kept := q.pending[:0]
	for _, e := range q.pending {
		if e.reserved() {
			kept = append(kept, e)
			continue
		}
		e.view.Cause = CauseShutdown
		q.endLocked(e, Cancelled, nil)
	}
	clear(q.pending[len(kept):])
	q.pending = kept
	q.signalLocked()
}

// signalLocked wakes Run's worker to read the run order again.
func (q *Queue[J]) signalLocked() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// next waits until the job at the head of the run order is published and
// starts it under base, or answers nil once the queue has stopped. Pick and
// start are one step, so no Cancel or shutdown falls between them.
func (q *Queue[J]) next(base context.Context) *entry[J] {
	for {
		q.mu.Lock()
		n := len(q.notes)
		q.observeLocked()
		if q.phase == stopped {
			q.releaseWorker(n)
			return nil
		}
		if len(q.pending) > 0 && !q.pending[0].reserved() {
			e := q.pending[0]
			q.startRunLocked(e, base)
			q.releaseWorker(n)
			return e
		}
		q.mu.Unlock()
		select {
		case <-q.wake:
		case <-q.runDone:
		}
	}
}

// startRunLocked starts e under its own context: base carries Run's values
// and never ends, so only the queue ends it, with one deadline fixed now
// that serves both the context and the outcome.
func (q *Queue[J]) startRunLocked(e *entry[J], base context.Context) {
	ctx, cancel := context.WithCancelCause(base)
	e.ctx, e.cancel = ctx, cancel
	q.startLocked(e)
	q.active = e
	if q.cfg.Timeout > 0 {
		e.deadline = e.view.StartedAt.Add(q.cfg.Timeout)
		var stopTimer context.CancelFunc
		e.ctx, stopTimer = context.WithDeadlineCause(ctx, e.deadline, ErrTimeout)
		e.cancel = func(cause error) {
			cancel(cause)
			stopTimer()
		}
	}
}

// serve runs e's body and ends e. Its last look under the lock before the
// body is the start commitment: a cause, or a deadline the clock has
// reached, even with its timer still pending, skips the body. A cancel can still land after it, before
// the body's first step. A panic out of the body takes abandon's path, and
// the panic goes on.
func (q *Queue[J]) serve(e *entry[J]) {
	q.mu.Lock()
	n := len(q.notes)
	q.observeLocked()
	if e.view.Cause != 0 || e.timedOut() {
		q.finishLocked(e, nil)
		q.releaseWorker(n)
		return
	}
	q.mu.Unlock()
	returned := false
	defer func() {
		if !returned {
			q.stampPanic(e)
			q.abandon()
		}
	}()
	err := q.cfg.Run(e.ctx, e.view.ID, e.view.Job)
	at := time.Now() // before the lock: contention never turns a timely end into a timeout
	returned = true
	q.mu.Lock()
	n = len(q.notes)
	e.returned = at
	q.observeLocked() // a shutdown that raced the body's end records its cause first
	q.finishLocked(e, err)
	q.releaseWorker(n)
}

// stampPanic records when e's body panicked, which classifies its timeout.
func (q *Queue[J]) stampPanic(e *entry[J]) {
	at := time.Now()
	q.mu.Lock()
	e.returned = at
	q.mu.Unlock()
}

// abandon runs when Run unwinds on a panic, so the queue never waits on a
// worker that is gone: it ends the running job (Cancelled once a cause is
// recorded, else Failed) and shuts the queue down. The watcher delivers the
// views that leaves; Run's own panic wins over any it catches.
func (q *Queue[J]) abandon() {
	q.mu.Lock()
	q.observeLocked()
	if e := q.active; e != nil {
		q.finishLocked(e, errRunPanicked)
	}
	q.shutdownLocked()
	q.idle.Broadcast()
	q.mu.Unlock()
}

// noteLocked queues e's view for Moved.
func (q *Queue[J]) noteLocked(e *entry[J]) {
	if q.cfg.Moved != nil {
		q.notes = append(q.notes, e.view)
	}
}

// release unlocks mu. A call that queued views since it locked (the queue
// held n then) and finds no delivery running delivers every queued view, its
// own and those other calls queue meanwhile. A call that queued none unlocks
// plainly, so a Moved panic never unwinds it.
func (q *Queue[J]) release(n int) {
	if len(q.notes) > n && !q.draining {
		q.draining = true
		q.deliverLocked(false)
	}
	q.mu.Unlock()
}

// releaseWorker is release for Run's own goroutine. Once the queue has
// stopped, the watcher alone delivers for Run, so a Moved panic it catches
// is never replaced by one on the worker: the worker only wakes it.
func (q *Queue[J]) releaseWorker(n int) {
	if q.phase == stopped {
		q.idle.Broadcast()
		q.mu.Unlock()
		return
	}
	q.release(n)
}

// deliverLocked hands queued views to Moved one at a time, outside mu, until
// none is left; the caller has claimed delivery. It returns with mu held and
// the claim cleared. Each view is taken off before Moved runs, so a view
// Moved panics on is tried once. With capture it keeps going past a Moved
// panic and answers the first; without, the panic leaves with mu released
// and the claim cleared.
func (q *Queue[J]) deliverLocked(capture bool) (caught any) {
	clean := false
	defer func() {
		if !clean {
			q.mu.Lock()
			q.draining = false
			q.idle.Broadcast()
			q.mu.Unlock()
		}
	}()
	for len(q.notes) > 0 {
		v := q.notes[0]
		q.notes[0] = View[J]{}
		q.notes = q.notes[1:]
		if len(q.notes) == 0 {
			q.notes = nil
		}
		q.mu.Unlock()
		if r := q.moved(v, capture); caught == nil {
			caught = r
		}
		q.mu.Lock()
	}
	q.draining = false
	q.idle.Broadcast()
	clean = true
	return caught
}

// moved calls Moved with v; with capture it answers a panic instead.
func (q *Queue[J]) moved(v View[J], capture bool) (caught any) {
	if capture {
		defer func() { caught = recover() }()
	}
	q.cfg.Moved(v)
	return nil
}

// watch waits for Run's context to end, or for the queue to shut down on a
// panic, and applies shutdown, so it happens even when nobody calls the
// queue. From then on it delivers for Run: every view left queued while no
// call delivers, such as after a Moved panic, whoever queued it, until Run
// stops it. It tries every view once and answers the first panic it caught.
func (q *Queue[J]) watch() (caught any) {
	defer func() { // also on runtime.Goexit in Moved, so Run's wait ends
		q.mu.Lock()
		q.watching = false
		q.idle.Broadcast()
		q.mu.Unlock()
	}()
	select {
	case <-q.runDone:
	case <-q.shut:
	}
	q.mu.Lock()
	q.observeLocked()
	for !q.unwatch {
		if len(q.notes) > 0 && !q.draining {
			q.draining = true
			if r := q.deliverLocked(true); caught == nil {
				caught = r
			}
			continue
		}
		q.idle.Wait()
	}
	q.mu.Unlock()
	return caught
}
