package admit

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// ID names one job. The default Config.NewID never repeats one within a
// queue, or across restarts and queues that start in distinct milliseconds;
// two queues started in the same millisecond can share ids.
type ID string

// State is where a job is in its life.
type State int

// The states a job goes through: Queued, then Running, then one of Done,
// Failed or Cancelled. A job cancelled while queued never runs.
const (
	Queued State = iota + 1
	Running
	Done
	Failed
	Cancelled
)

// Cause is who cancelled a job, zero when nobody did.
type Cause int

// The causes of a cancel.
const (
	// CauseCaller is a [Queue.Cancel].
	CauseCaller Cause = iota + 1
	// CauseShutdown is [Queue.Run]'s shutdown: the end of its context, or its
	// worker leaving on a panic or by runtime.Goexit.
	CauseShutdown
)

// View is a job as it stood at one moment. It holds Job by assignment, so a
// payload that shares memory with the caller's, through a pointer, a slice or
// a map, shows its later contents and is the caller's to guard.
type View[J any] struct {
	// Err is why a Failed job failed: the error its body returned or its
	// done function received, ErrTimeout, or a fixed error after Run's worker
	// left on a panic or by runtime.Goexit.
	Err       error
	QueuedAt  time.Time
	StartedAt time.Time
	EndedAt   time.Time
	Job       J
	ID        ID
	State     State
	Cause     Cause
}

// The queue's refusals.
var (
	// ErrQueueFull refuses a job past Config.MaxQueued.
	ErrQueueFull = errors.New("admit: queue is full")
	// ErrUnknownJob answers an id that is not in the state a call needs;
	// [Queue.Take] and [Queue.Wait] each name the states they accept.
	ErrUnknownJob = errors.New("admit: unknown job")
	// ErrShuttingDown refuses a job once the queue has stopped, as it does
	// when [Queue.Run]'s context ends or Run's worker leaves early.
	ErrShuttingDown = errors.New("admit: queue is shutting down")
	// ErrTimeout is the Err of a job whose deadline ended its context first.
	// It wraps context.DeadlineExceeded; a body's own error is kept as
	// returned.
	ErrTimeout = fmt.Errorf("admit: job outlived Config.Timeout: %w", context.DeadlineExceeded)
)

// errWorkerLeft is the Err of the job Run was serving when Run's worker left
// on a panic or by runtime.Goexit, in its body or in a Config.Moved it
// delivered, and the job's own end was its first stop.
var errWorkerLeft = errors.New("admit: Run's worker left on a panic or runtime.Goexit")

// Besides ErrTimeout, a running job's context can record these causes.
// Each wraps context.Canceled.
var (
	errCancelled = fmt.Errorf("admit: job cancelled: %w", context.Canceled)
	errShutdown  = fmt.Errorf("admit: queue shut down: %w", context.Canceled)
	// errEnded is the job's own end: its body returned or panicked, or its
	// done function ran.
	errEnded = fmt.Errorf("admit: job ended: %w", context.Canceled)
)

// Config sets up a [Queue]. Coalesce, Exempt and NewID run under the queue's
// lock: each must answer at once and never call the queue.
type Config[J any] struct {
	// Run is the body [Queue.Run] calls for each job, one at a time, under a
	// context that ends at the job's first stop: Cancel, Run's shutdown,
	// Timeout, or the body's own return or panic. nil for a caller that
	// starts jobs with Take.
	Run func(ctx context.Context, id ID, j J) error
	// Moved gets a published job's view at each change of state and at each
	// Touch, outside the queue's lock, one view at a time in the order of the
	// changes (docs/admit.md, "Watching jobs"). It may call the queue, but
	// never Enqueue or Reserve, which can make it wait on another job's
	// reservation, and never Run; it never waits for a job or for Run.
	Moved func(v View[J])
	// Coalesce says whether an arriving job joins a queued one, which
	// reserved says is not yet published. It is never asked about a running
	// job. nil joins nothing.
	Coalesce func(queued J, reserved bool, arriving J) bool
	// Exempt marks a job MaxQueued neither counts nor refuses. nil exempts
	// none.
	Exempt func(j J) bool
	// NewID names each reserved job. It must never repeat an id over the
	// queue's life, since a late Cancel, Take or Wait with an old id would
	// act on the new job; an id the queue still holds panics. nil answers
	// the queue's start time in milliseconds and a counter, as
	// "1765843200000-7": unique within one queue, and across restarts and
	// queues that start in distinct milliseconds. An app that holds several
	// queues and needs ids unique across them passes its own NewID.
	NewID func() ID
	// MaxQueued caps the queued jobs, reserved ones included; 0 sets no cap,
	// for a caller that bounds its queue itself.
	MaxQueued int
	// Finished is how many ended jobs Wait and Snapshot keep, newest kept; 0
	// keeps none, so only a Wait that found the job before it ended gets its
	// end.
	Finished int
	// Timeout sets a deadline for each job Run starts, counted from its
	// StartedAt. The first stop to end the job's context wins, even if that
	// stop checked the clock before the deadline and reached the context after
	// it; a stop that checks the clock at or after the deadline never ends the
	// context itself. When the deadline wins, the context ends with
	// context.DeadlineExceeded and the cause ErrTimeout, and the job ends
	// Failed with ErrTimeout, after the body returns or panics if it started.
	// 0 sets none.
	Timeout time.Duration
}

// entry is one job the queue holds.
type entry[J any] struct {
	halt    *halt         // a running job's stop record; set when it starts
	settled chan struct{} // non-nil while reserved; closed when published or released
	done    chan struct{} // made at Publish; closed when the job ends
	view    View[J]
}

// reserved reports whether e is a reservation not yet published.
func (e *entry[J]) reserved() bool { return e.settled != nil }

// ended reports whether e has reached a final state.
func (e *entry[J]) ended() bool { return e.view.State > Running }

// halt is a running job's stop record. The job's context is the record: it
// keeps the first stop to end it, under the context's own lock, and its
// cause names that stop for good. The first stop to end the job's context
// wins, even if that stop checked the clock before the deadline and reached
// the context after it; a stop that checks the clock at or after the
// deadline never ends the context itself. The context's Err and Cause,
// Cancel's effect and the job's end all follow that one stop.
type halt struct {
	deadline time.Time               // zero with no Timeout
	done     <-chan struct{}         // the job context's Done
	cause    func() error            // the job context's Cause
	cancel   context.CancelCauseFunc // ends the job context and releases its timer
}

// newHalt creates the job's context and stop record. A nonzero deadline
// sets ErrTimeout as the deadline cause.
func newHalt(base context.Context, deadline time.Time) (context.Context, *halt) {
	ctx, cancel := context.WithCancelCause(base)
	h := &halt{deadline: deadline, cancel: cancel}
	if !deadline.IsZero() {
		var stopTimer context.CancelFunc
		ctx, stopTimer = context.WithDeadlineCause(ctx, deadline, ErrTimeout)
		h.cancel = func(cause error) {
			cancel(cause)
			stopTimer()
		}
	}
	h.done = ctx.Done()
	h.cause = func() error { return context.Cause(ctx) }
	return ctx, h
}

// stopped reports whether a stop has ended the job's context. At or after
// the deadline it waits for the context to end, by the deadline's own timer,
// due by then or within the scheduling delay its setup met, or by a stop
// already on its way, and returns true whichever stop ended it.
func (h *halt) stopped() bool {
	select {
	case <-h.done:
		return true
	default:
	}
	if h.deadline.IsZero() || time.Now().Before(h.deadline) {
		return false
	}
	<-h.done
	return true
}

// stop answers false when stopped reports true. Otherwise it submits cause
// to the job's context and reports whether the context recorded that cause,
// as another stop may reach it first. It takes no queue lock. Callers make one
// call per cause at a time, since two at once could both answer true.
func (h *halt) stop(cause error) bool {
	if h.stopped() {
		return false
	}
	h.cancel(cause)
	return h.cause() == cause
}

// phase is where a queue is in Run's life.
type phase int

const (
	unstarted phase = iota // no Run yet
	serving                // Run's context has not been seen to end
	stopped                // shutdown applied
)

// Queue holds the jobs. Its zero value is not usable: call [New].
type Queue[J any] struct {
	running  map[ID]*entry[J]
	active   *entry[J]       // the job Run serves
	first    *PanicError     // the first Moved panic a watcher caught
	runDone  <-chan struct{} // Run's ctx.Done(), read once by Run
	shut     chan struct{}   // closed at shutdown
	wake     chan struct{}   // tells Run's worker the run order changed
	pending  []*entry[J]     // reserved and published queued jobs, oldest first
	finished []*entry[J]     // oldest first
	notes    []View[J]       // views Moved has yet to get, oldest first
	idle     sync.Cond       // over mu: delivery went idle, or Run stops its watcher
	start    string
	cfg      Config[J]
	seq      uint64
	mu       sync.Mutex
	phase    phase
	draining bool // a call is delivering notes
	unwatch  bool // Run tells its watcher to stop
}

// New checks c and returns an empty queue. It starts no goroutine.
func New[J any](c Config[J]) (*Queue[J], error) {
	switch {
	case c.MaxQueued < 0:
		return nil, errors.New("admit: Config.MaxQueued is negative")
	case c.Finished < 0:
		return nil, errors.New("admit: Config.Finished is negative")
	case c.Timeout < 0:
		return nil, errors.New("admit: Config.Timeout is negative")
	}
	q := &Queue[J]{
		cfg:     c,
		running: map[ID]*entry[J]{},
		shut:    make(chan struct{}),
		wake:    make(chan struct{}, 1),
		start:   strconv.FormatInt(time.Now().UnixMilli(), 10),
	}
	q.idle.L = &q.mu
	return q, nil
}

// Reserve reserves j. The reservation counts toward MaxQueued unless Exempt
// marks it, and Coalesce can join a later job to it, but Take, Wait and
// Cancel do not see it until Publish. When j joins a published queued job,
// Reserve answers that job's id with joined true and reserves nothing. When
// it joins a reserved one, it answers that id with joined false and wait,
// closed once that job is published or released; reserving nothing, the
// caller then asks again. It refuses with ErrQueueFull, and with
// ErrShuttingDown once the queue has shut down.
func (q *Queue[J]) Reserve(j J) (id ID, joined bool, wait <-chan struct{}, err error) {
	q.mu.Lock()
	defer q.release(len(q.notes))
	q.observeLocked()
	e, joinedQueued, err := q.reserveLocked(j)
	switch {
	case err != nil:
		return "", false, nil, err
	case !joinedQueued:
		return e.view.ID, false, nil, nil
	case e.reserved():
		return e.view.ID, false, e.settled, nil
	}
	return e.view.ID, true, nil, nil
}

// reserveLocked answers the queued job j joins with joined true, or j's new
// reservation. Coalesce, Exempt and NewID are the caller's code, and Run's
// context can end while they run, so it looks again after them and that
// last look decides.
func (q *Queue[J]) reserveLocked(j J) (e *entry[J], joined bool, err error) {
	if q.phase == stopped {
		return nil, false, ErrShuttingDown
	}
	var id ID
	if q.cfg.Coalesce != nil {
		for _, p := range q.pending {
			if q.cfg.Coalesce(p.view.Job, p.reserved(), j) {
				e = p
				break
			}
		}
	}
	if e == nil {
		if q.fullLocked(j) {
			err = ErrQueueFull
		} else {
			id = q.newIDLocked()
		}
	}
	q.observeLocked()
	switch {
	case q.phase == stopped:
		return nil, false, ErrShuttingDown
	case e != nil:
		return e, true, nil
	case err != nil:
		return nil, false, err
	case q.cfg.NewID != nil && q.holdsLocked(id):
		panic("admit: Config.NewID answered an id the queue still holds")
	}
	e = &entry[J]{
		view:    View[J]{ID: id, Job: j, State: Queued, QueuedAt: time.Now()},
		settled: make(chan struct{}),
	}
	q.pending = append(q.pending, e)
	return e, false, nil
}

// fullLocked reports whether MaxQueued refuses j.
func (q *Queue[J]) fullLocked(j J) bool {
	if q.cfg.MaxQueued == 0 || q.exempt(j) {
		return false
	}
	n := 0
	for _, p := range q.pending {
		if !q.exempt(p.view.Job) {
			n++
		}
	}
	return n >= q.cfg.MaxQueued
}

func (q *Queue[J]) exempt(j J) bool { return q.cfg.Exempt != nil && q.cfg.Exempt(j) }

// newIDLocked answers the next id. Only a Config.NewID can answer one the
// queue holds, which reserveLocked refuses: the default counter repeats
// only after 2^64 ids.
func (q *Queue[J]) newIDLocked() ID {
	if q.cfg.NewID == nil {
		q.seq++
		return ID(q.start + "-" + strconv.FormatUint(q.seq, 10))
	}
	return q.cfg.NewID()
}

// Publish makes the reserved job id runnable and answers its view. An id that
// is not reserved answers the zero View. Once the queue has shut down, the
// job ends Cancelled with CauseShutdown, as a queued job does at shutdown.
func (q *Queue[J]) Publish(id ID) View[J] {
	q.mu.Lock()
	defer q.release(len(q.notes))
	q.observeLocked()
	e := q.reservedLocked(id)
	if e == nil {
		return View[J]{}
	}
	q.publishLocked(e)
	return e.view
}

// publishLocked makes the reserved e runnable, or ends it at once after
// shutdown.
func (q *Queue[J]) publishLocked(e *entry[J]) {
	close(e.settled)
	e.settled = nil
	e.done = make(chan struct{})
	if q.phase == stopped {
		q.removePendingLocked(e)
		e.view.Cause = CauseShutdown
		q.endLocked(e, Cancelled, nil)
		return
	}
	q.noteLocked(e)
	q.signalLocked()
}

// Release drops the reserved job id without trace. Any other id is a no-op.
func (q *Queue[J]) Release(id ID) {
	q.mu.Lock()
	defer q.release(len(q.notes))
	q.observeLocked()
	if e := q.reservedLocked(id); e != nil {
		q.removePendingLocked(e)
		close(e.settled)
		e.settled = nil
		q.signalLocked()
	}
}

// Enqueue is Reserve then Publish. A job that joins a published one answers
// that job's view with joined true. One that joins a reserved job waits for
// it to be published or released, or for shutdown, and asks again.
func (q *Queue[J]) Enqueue(j J) (v View[J], joined bool, err error) {
	for {
		v, joined, wait, err := q.enqueueOnce(j)
		if wait == nil {
			return v, joined, err
		}
		select {
		case <-wait:
		case <-q.shut:
		}
	}
}

// enqueueOnce is one Enqueue attempt; wait is set when j joined a reserved
// job.
func (q *Queue[J]) enqueueOnce(j J) (v View[J], joined bool, wait <-chan struct{}, err error) {
	q.mu.Lock()
	defer q.release(len(q.notes))
	q.observeLocked()
	e, joinedQueued, err := q.reserveLocked(j)
	switch {
	case err != nil:
		return View[J]{}, false, nil, err
	case joinedQueued && e.reserved():
		return View[J]{}, false, e.settled, nil
	case joinedQueued:
		return e.view, true, nil, nil
	}
	q.publishLocked(e)
	return e.view, false, nil, nil
}

// Cancel ends the queued job id Cancelled with CauseCaller, or stops the
// running one, and reports whether it found either; a reserved or ended job
// answers false. A running job's first stop wins: its Timeout, Run's
// shutdown, a Cancel, or its own end (its body returning or panicking, or
// its done function). When this Cancel is first, it records CauseCaller and
// ends the job's context, and the job ends Cancelled whatever its body or
// done function returns. When another stop came first, this Cancel cannot
// replace it, though the call may itself apply Run's shutdown.
func (q *Queue[J]) Cancel(id ID) bool {
	q.mu.Lock()
	defer q.release(len(q.notes))
	q.observeLocked()
	if e, ok := q.running[id]; ok {
		if e.halt.stop(errCancelled) {
			e.view.Cause = CauseCaller
		}
		return true
	}
	e := q.publishedLocked(id)
	if e == nil {
		return false
	}
	q.removePendingLocked(e)
	e.view.Cause = CauseCaller
	q.endLocked(e, Cancelled, nil)
	q.signalLocked()
	return true
}

// Wait blocks until the job id ends and answers its last view. When ctx ends
// first, it answers ctx.Err() unless the job has ended by the time it looks
// again, so a job that had already ended answers its view even with a done
// ctx. An id never published, or ended and no longer kept, is ErrUnknownJob.
func (q *Queue[J]) Wait(ctx context.Context, id ID) (View[J], error) {
	q.mu.Lock()
	n := len(q.notes)
	q.observeLocked()
	e := q.findLocked(id)
	q.release(n)
	if e == nil {
		return View[J]{}, ErrUnknownJob
	}
	select {
	case <-e.done:
	case <-ctx.Done():
		select {
		case <-e.done:
		default:
			if q.cfg.Run == nil || !q.endedNow(e) {
				return View[J]{}, ctx.Err()
			}
		}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return e.view, nil // e has ended: nothing changes it now
}

// endedNow is Wait's last check for e's end once its ctx has ended, on a
// queue with Config.Run: it observes shutdown, if Run serves the queue, and
// reports whether e has ended, so a shutdown that ends e wins over a ctx
// that ended first.
func (q *Queue[J]) endedNow(e *entry[J]) bool {
	q.mu.Lock()
	n := len(q.notes)
	q.observeLocked()
	ended := e.ended()
	q.release(n)
	return ended
}

// Take marks the published queued job id running, for a caller that orders
// the queue itself, and hands over its context; the caller must call done
// once the job's work ends. Only done's first call counts: Cancelled if a
// Cancel came first, else Failed on a non-nil err, else Done. When a Moved
// panic leaves Take's delivery, Take ends the job as its first stop decides
// and hands over no done. Take calls nothing of the caller's but Moved, so
// with no Moved it may run under the caller's own lock. An unknown id is
// ErrUnknownJob. A queue with Config.Run refuses Take.
func (q *Queue[J]) Take(id ID) (ctx context.Context, done func(err error), err error) {
	if q.cfg.Run != nil {
		return nil, nil, errors.New("admit: Take on a queue with Config.Run")
	}
	ctx, h := newHalt(context.Background(), time.Time{})
	q.mu.Lock()
	n := len(q.notes)
	e := q.publishedLocked(id)
	if e == nil {
		q.mu.Unlock()
		h.cancel(nil)
		return nil, nil, ErrUnknownJob
	}
	e.halt = h
	q.startLocked(e)
	q.releaseAbort(n, func() { // a Moved panic while Take delivered: no caller holds done
		h.stop(errEnded)
		q.finishLocked(e, errTakePanicked)
	})
	var claimed atomic.Bool
	return ctx, func(err error) {
		if !claimed.CompareAndSwap(false, true) {
			return
		}
		h.stop(errEnded)
		q.mu.Lock()
		defer q.release(len(q.notes))
		q.finishLocked(e, err)
	}, nil
}

// errTakePanicked is the Err of a job whose Take ended on a Moved panic, so
// no caller holds its done function.
var errTakePanicked = errors.New("admit: Config.Moved panicked in Take")

// startLocked marks the published queued e running. Its caller sets e.halt
// in the same critical section.
func (q *Queue[J]) startLocked(e *entry[J]) {
	q.removePendingLocked(e)
	e.view.State = Running
	e.view.StartedAt = time.Now()
	q.running[e.view.ID] = e
	q.noteLocked(e)
}

// finishLocked ends the running e, whose context a stop has already ended,
// as that first stop decides: Failed with ErrTimeout for the deadline,
// Cancelled for a Cancel or Run's shutdown, which recorded the Cause, and
// for the job's own end Failed with err when it is non-nil, else Done. It
// runs once per job.
func (q *Queue[J]) finishLocked(e *entry[J], err error) {
	switch e.halt.cause() {
	case ErrTimeout:
		q.endLocked(e, Failed, ErrTimeout)
	case errCancelled, errShutdown:
		q.endLocked(e, Cancelled, nil)
	default:
		if err != nil {
			q.endLocked(e, Failed, err)
		} else {
			q.endLocked(e, Done, nil)
		}
	}
	e.halt.cancel(nil) // releases the context; a stop has already ended it
	e.halt = nil       // an ended job kept for Wait or Snapshot holds no context
	if q.active == e {
		q.active = nil
	}
}

// endLocked ends e in state, keeps it among the last Config.Finished ended
// jobs, if any are kept, wakes its waiters and queues its view for Moved.
func (q *Queue[J]) endLocked(e *entry[J], state State, err error) {
	e.view.State = state
	e.view.Err = err
	e.view.EndedAt = time.Now()
	delete(q.running, e.view.ID)
	if q.cfg.Finished > 0 {
		if len(q.finished) == q.cfg.Finished {
			q.finished[0] = nil
			q.finished = q.finished[1:]
		}
		q.finished = append(q.finished, e)
	}
	close(e.done)
	q.noteLocked(e)
}

// Touch re-sends the view of the queued or running job id through Moved, in
// order with its changes, for a caller that changed the job's payload. An
// ended job, a reservation or an unknown id is a no-op.
func (q *Queue[J]) Touch(id ID) {
	q.mu.Lock()
	defer q.release(len(q.notes))
	q.observeLocked()
	if e := q.running[id]; e != nil {
		q.noteLocked(e)
	} else if e := q.publishedLocked(id); e != nil {
		q.noteLocked(e)
	}
}

// Snapshot answers the job Run is running, or when none runs the oldest
// published queued job; every published queued job in run order; and the
// ended jobs kept, newest first. A Take caller that holds several running
// jobs keeps its own view of them.
func (q *Queue[J]) Snapshot() (active *View[J], queued, finished []View[J]) {
	q.mu.Lock()
	defer q.release(len(q.notes))
	q.observeLocked()
	for _, e := range q.pending {
		if !e.reserved() {
			queued = append(queued, e.view)
		}
	}
	switch {
	case q.active != nil:
		v := q.active.view
		active = &v
	case len(queued) > 0:
		v := queued[0]
		active = &v
	}
	for _, e := range slices.Backward(q.finished) {
		finished = append(finished, e.view)
	}
	return active, queued, finished
}

// reservedLocked answers the reserved job id, or nil.
func (q *Queue[J]) reservedLocked(id ID) *entry[J] {
	for _, e := range q.pending {
		if e.view.ID == id && e.reserved() {
			return e
		}
	}
	return nil
}

// publishedLocked answers the published queued job id, or nil.
func (q *Queue[J]) publishedLocked(id ID) *entry[J] {
	for _, e := range q.pending {
		if e.view.ID == id && !e.reserved() {
			return e
		}
	}
	return nil
}

// findLocked answers the published job id, queued, running or ended and
// kept, or nil.
func (q *Queue[J]) findLocked(id ID) *entry[J] {
	if e := q.running[id]; e != nil {
		return e
	}
	if e := q.publishedLocked(id); e != nil {
		return e
	}
	for _, e := range q.finished {
		if e.view.ID == id {
			return e
		}
	}
	return nil
}

// holdsLocked reports whether id names a job the queue holds in any state.
func (q *Queue[J]) holdsLocked(id ID) bool {
	return q.reservedLocked(id) != nil || q.findLocked(id) != nil
}

func (q *Queue[J]) removePendingLocked(e *entry[J]) {
	if i := slices.Index(q.pending, e); i >= 0 {
		q.pending = slices.Delete(q.pending, i, i+1)
	}
}
