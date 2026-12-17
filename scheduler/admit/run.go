package admit

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Run is the queue's one worker: it runs each published job with
// Config.Run, one at a time in reservation order, under Config.Timeout. When
// ctx ends it shuts the queue down, and once the running body has returned
// it returns nil at the first look under the lock that finds no view queued
// and no delivery running; with a ctx that never ends it never returns. A
// queue with no Config.Run, or a second Run, is refused. A panic in a body or
// in a Moved that Run calls shuts the queue down and leaves through Run as a
// *PanicError at that same point (docs/admit.md, "Running jobs with Run").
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

	var watcher sync.WaitGroup
	watcher.Go(q.watch)
	worked := false
	defer func() {
		if !worked { // runtime.Goexit in a body, or in a Moved on the worker
			q.abandon()
			q.stopWatching(&watcher)
		}
	}()
	returned, v := q.work(context.WithoutCancel(ctx))
	worked = true
	if !returned {
		q.abandon()
	}
	c := q.stopWatching(&watcher)
	switch {
	case !returned:
		panic(panicError(v))
	case c.panicked:
		panic(panicError(c.value))
	}
	return nil
}

// PanicError is the value Run panics with after a body, or a Config.Moved
// that Run called, panicked. Its message is fixed, so the runtime's crash
// output renders no part of the recovered value, which can hold a job's
// payload. A caller that recovers reads that value with Value.
type PanicError struct {
	value *any // behind Value(), so no rendering of this struct carries it
}

// Value returns the value recover observed for the callback's panic: a
// *runtime.PanicNilError for a panic(nil) under the default setting, nil for
// one under GODEBUG=panicnil=1. The value is the app's own data and must not
// be logged.
func (e *PanicError) Value() any {
	if e.value == nil {
		return nil
	}
	return *e.value
}

// panicError is the *PanicError for a callback that panicked with v.
func panicError(v any) *PanicError { return &PanicError{value: &v} }

func (*PanicError) Error() string { return "admit: a callback panicked in Run" }

// caught is a panic that a delivery for Run recovered. panicked is set even
// when value is nil, as recover answers for a panic(nil) under
// GODEBUG=panicnil=1.
type caught struct {
	value    any
	panicked bool
}

// work runs published jobs until the queue stops. When a body, or a Moved
// the worker delivers, panics, it answers returned false and the value
// recover observed, so that panic is over before Run raises its own.
func (q *Queue[J]) work(base context.Context) (returned bool, v any) {
	defer func() {
		if !returned {
			v = recover()
		}
	}()
	for e, jctx := q.next(base); e != nil; e, jctx = q.next(base) {
		q.serve(jctx, e)
	}
	return true, nil
}

// stopWatching is Run's exit once its worker has stopped: at the first look
// under the lock that finds no view queued and no delivery running, it stops
// the watcher, waits for it and answers the first panic a delivery for Run
// caught. A watcher that left early, by runtime.Goexit in Moved, leaves the
// views still queued to Run's own goroutine, which delivers them the same way.
func (q *Queue[J]) stopWatching(watcher *sync.WaitGroup) caught {
	q.mu.Lock()
	for len(q.notes) > 0 || q.draining { // the delivery cutoff
		if !q.watching && !q.draining {
			q.draining = true
			q.deliverLocked(true, nil)
			continue
		}
		q.idle.Wait()
	}
	q.unwatch = true
	q.idle.Broadcast()
	first := q.first // no delivery for Run runs after the cutoff
	q.mu.Unlock()
	watcher.Wait()
	return first
}

// observeLocked applies shutdown once Run's context has ended. Each call
// that reads or changes jobs runs it first under mu, so they all see
// shutdown at one moment; a refused second Run or Take returns before it.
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
// never turns a timely end into a timeout. A panic out of the body goes on
// to work, and Run's abandon ends e.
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

// abandon runs when Run's worker leaves on a panic or by runtime.Goexit, so
// the queue never waits on a worker that is gone. It stops the running job
// before it applies shutdown, and ends it as its first stop decides, Failed
// with a fixed error when that is its own end. On a body panic, serve has
// already tried the job's own stop as it left the body; a Moved panic on the
// worker is judged here, so a Cancel or a shutdown seen while it unwound can
// come first. Then it shuts the queue down, and the watcher delivers the
// views that leaves.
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
func (q *Queue[J]) release(n int) { q.releaseAbort(n, nil) }

// releaseAbort is release with abort, which runs under mu when a Moved
// panic leaves this call's delivery, before the delivery claim is cleared,
// so a call that takes the claim next finds what abort queued.
func (q *Queue[J]) releaseAbort(n int, abort func()) {
	if len(q.notes) > n && !q.draining {
		q.draining = true
		q.deliverLocked(false, abort)
	}
	q.mu.Unlock()
}

// releaseWorker is release for the worker's own transitions. Once the queue
// has stopped, it hands their delivery to the watcher and only wakes it, so
// no Moved panic on the worker follows one the watcher caught. A body's own
// calls, such as Touch, deliver as any call does.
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
// panic and keeps the first in q.first; without, the panic leaves with mu
// released and the claim cleared, after abort, if set, runs under mu.
func (q *Queue[J]) deliverLocked(capture bool, abort func()) {
	clean := false
	defer func() {
		if !clean {
			q.mu.Lock()
			if abort != nil {
				abort()
			}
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
		c := q.moved(v, capture)
		q.mu.Lock()
		if c.panicked && !q.first.panicked {
			q.first = c
		}
	}
	q.draining = false
	q.idle.Broadcast()
	clean = true
}

// moved calls Moved with v. With capture it recovers a panic and answers
// it, judged by whether Moved returned, not by the value; without, a panic
// goes on.
func (q *Queue[J]) moved(v View[J], capture bool) (c caught) {
	if !capture {
		q.cfg.Moved(v)
		return caught{}
	}
	returned := false
	defer func() {
		if !returned {
			c = caught{value: recover(), panicked: true}
		}
	}()
	q.cfg.Moved(v)
	returned = true
	return caught{}
}

// watch waits for Run's context to end, or for the queue to shut down on a
// panic, and applies shutdown, so it happens even when nobody calls the
// queue. From then on it delivers for Run: every view left queued while no
// call delivers, such as after a Moved panic, whoever queued it, until Run
// stops it. It tries every view once and keeps the first panic it caught.
func (q *Queue[J]) watch() {
	defer func() { // also on runtime.Goexit in Moved, so Run delivers the rest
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
			q.deliverLocked(true, nil)
			continue
		}
		q.idle.Wait()
	}
	q.mu.Unlock()
}
