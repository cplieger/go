package admit

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

// Run is the queue's one worker. It runs each published job with
// Config.Run, one at a time in reservation order, so a job waits behind a
// reservation made before it, each under Config.Timeout. When ctx ends it
// refuses new jobs with ErrShuttingDown, cancels the running job with
// CauseShutdown and ends the queued ones Cancelled with that cause. It
// returns nil once the running job's body has returned and every view queued
// so far has gone to Moved. A queue with no Config.Run, or a second Run, is
// refused. A panic in the body or in Moved ends the running job, stops the
// queue and leaves through Run.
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
	q.phase, q.runCtx, q.runDone = serving, ctx, runDone
	q.observeLocked() // views it queues go out at flush
	q.mu.Unlock()

	stop := make(chan struct{})
	var caught any
	var watcher sync.WaitGroup
	watcher.Go(func() { caught = q.watch(stop) })
	returned := false
	defer func() {
		if !returned {
			q.abandon(false)
		}
		q.mu.Lock()
		q.unwatch = true
		q.idle.Broadcast()
		q.mu.Unlock()
		close(stop)
		watcher.Wait()
		if returned && caught != nil {
			panic(caught)
		}
	}()
	for e := q.next(); e != nil; e = q.next() {
		q.serve(e)
	}
	q.flush()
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
// queued job Cancelled with that cause. Reservations stay: a later Publish
// ends its job at once. It wakes the worker.
func (q *Queue[J]) shutdownLocked() {
	if q.phase == stopped {
		return
	}
	q.phase = stopped
	close(q.shut)
	if e := q.active; e != nil {
		q.stopLocked(e, CauseShutdown)
	}
	for _, e := range slices.Clone(q.pending) {
		if !e.reserved() {
			q.removePendingLocked(e)
			e.view.Cause = CauseShutdown
			q.endLocked(e, Cancelled, nil)
		}
	}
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
// starts it, or answers nil once the queue has stopped. Pick and start are
// one step, so no Cancel or shutdown falls between them.
func (q *Queue[J]) next() *entry[J] {
	for {
		q.mu.Lock()
		n := len(q.notes)
		q.observeLocked()
		if q.phase == stopped {
			q.release(n)
			return nil
		}
		if len(q.pending) > 0 && !q.pending[0].reserved() {
			e := q.pending[0]
			q.startRunLocked(e)
			q.release(n)
			return e
		}
		q.release(n)
		select {
		case <-q.wake:
		case <-q.runDone:
		}
	}
}

// startRunLocked starts e under its own context: Run's values, ended only by
// the queue, with one deadline fixed now that serves both the context and
// the outcome.
func (q *Queue[J]) startRunLocked(e *entry[J]) {
	ctx, cancel := context.WithCancelCause(context.WithoutCancel(q.runCtx))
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
// body is the start commitment: a cause or an expiry seen then skips the
// body. A panic out of the body takes abandon's path, and the panic goes on.
func (q *Queue[J]) serve(e *entry[J]) {
	q.mu.Lock()
	n := len(q.notes)
	q.observeLocked()
	if e.view.Cause != 0 || e.expired(time.Now()) {
		q.finishLocked(e, nil)
		q.release(n)
		return
	}
	q.mu.Unlock()
	returned := false
	defer func() {
		if !returned {
			q.abandon(true)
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
	q.release(n)
}

// abandon runs when Run unwinds on a panic, so the queue never waits on a
// worker that is gone: it ends the running job (Cancelled once a cause is
// recorded, else Failed) and stops the queue. After a body panic it tries
// delivery once, each view at most once, and the body's panic wins over any
// Moved panic; after a Moved panic it delivers nothing.
func (q *Queue[J]) abandon(afterBody bool) {
	at := time.Now()
	q.mu.Lock()
	n := len(q.notes)
	q.observeLocked()
	if e := q.active; e != nil {
		if e.returned.IsZero() {
			e.returned = at
		}
		q.finishLocked(e, errRunPanicked)
	}
	q.shutdownLocked()
	if afterBody && len(q.notes) > n && !q.draining {
		q.draining = true
		q.deliverLocked(true)
	}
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
		q.notes = slices.Delete(q.notes, 0, 1)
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

// watch waits for Run's context to end and applies shutdown, so shutdown
// happens even when nobody calls the queue. It then delivers the views left
// queued while no call delivers them, such as after a Moved panic, whoever
// queued them, until Run stops it. It answers the first Moved panic it
// caught; it tries every view once.
func (q *Queue[J]) watch(stop <-chan struct{}) (caught any) {
	select {
	case <-q.runDone:
	case <-stop:
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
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
	return caught
}

// flush returns once no view is queued and no call delivers one, delivering
// them itself when no call does. This last look is the delivery cutoff.
func (q *Queue[J]) flush() {
	q.mu.Lock()
	for len(q.notes) > 0 || q.draining {
		if q.draining {
			q.idle.Wait()
			continue
		}
		q.draining = true
		q.deliverLocked(false)
	}
	q.mu.Unlock()
}
