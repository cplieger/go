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
// queue with no Config.Run, or a second Run, is refused. A panic in a body,
// or in a Moved that Run's worker calls, ends the running job, shuts the
// queue down and leaves through Run once those views are delivered; a Moved
// panic Run's watcher catches leaves through Run once the worker stops.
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
	for e, jctx := q.next(base); e != nil; e, jctx = q.next(base) {
		q.serve(jctx, e)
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
// jobs, stops the running job, recording CauseShutdown when that stop is
// its first, and ends every published queued job Cancelled with that
// cause, in run order. Reservations stay: a later Publish ends its job at
// once. It wakes the worker and the watcher.
func (q *Queue[J]) shutdownLocked() {
	if q.phase == stopped {
		return
	}
	q.phase = stopped
	close(q.shut)
	if e := q.active; e != nil && e.halt.stop(errShutdown) {
		e.view.Cause = CauseShutdown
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
// starts it under base, answering it and its context, or answers nil once
// the queue has stopped. Pick and start are one step, so no Cancel or
// shutdown falls between them.
func (q *Queue[J]) next(base context.Context) (*entry[J], context.Context) {
	for {
		q.mu.Lock()
		n := len(q.notes)
		q.observeLocked()
		if q.phase == stopped {
			q.releaseWorker(n)
			return nil, nil
		}
		if len(q.pending) > 0 && !q.pending[0].reserved() {
			e := q.pending[0]
			ctx := q.startRunLocked(base, e)
			q.releaseWorker(n)
			return e, ctx
		}
		q.mu.Unlock()
		select {
		case <-q.wake:
		case <-q.runDone:
		}
	}
}

// startRunLocked starts e and answers its context: base carries Run's
// values and never ends, so only e's stops end it, and its one deadline is
// fixed now.
func (q *Queue[J]) startRunLocked(base context.Context, e *entry[J]) context.Context {
	q.startLocked(e)
	var deadline time.Time
	if q.cfg.Timeout > 0 {
		deadline = e.view.StartedAt.Add(q.cfg.Timeout)
	}
	ctx, h := newHalt(base, deadline)
	e.halt = h
	q.active = e
	return ctx
}

// serve runs e's body under ctx and ends e. Its last look under the lock
// before the body is the start commitment: a stop that has reached e by
// then, its deadline included, skips the body. A stop just after it reaches
// the body through ctx. When the body returns or panics, the worker tries
// e's own stop before it takes the queue's lock, so waiting on that lock
// never turns a timely end into a timeout. A panic out of the body takes
// abandon's path, and the panic goes on.
func (q *Queue[J]) serve(ctx context.Context, e *entry[J]) {
	q.mu.Lock()
	n := len(q.notes)
	q.observeLocked()
	h := e.halt // finishLocked drops e.halt; the worker alone finishes e
	if h.stopped() {
		q.finishLocked(e, nil)
		q.releaseWorker(n)
		return
	}
	q.mu.Unlock()
	returned := false
	defer func() {
		if !returned {
			h.stop(errEnded)
			q.abandon()
		}
	}()
	err := q.cfg.Run(ctx, e.view.ID, e.view.Job)
	returned = true
	h.stop(errEnded)
	q.mu.Lock()
	n = len(q.notes)
	q.observeLocked()
	q.finishLocked(e, err)
	q.releaseWorker(n)
}

// abandon runs when Run unwinds on a panic, so the queue never waits on a
// worker that is gone. It stops the running job before it applies shutdown,
// and ends it as its first stop decides, Failed with a fixed error when
// that is its own end. On a body panic, serve has already tried the job's
// own stop as it left the body; a Moved panic on the worker is judged here,
// so a Cancel or a shutdown seen while it unwound can come first. Then it
// shuts the queue down. The watcher delivers the views that leaves; Run's
// own panic wins over any it catches.
func (q *Queue[J]) abandon() {
	q.mu.Lock()
	if e := q.active; e != nil {
		e.halt.stop(errEnded)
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
