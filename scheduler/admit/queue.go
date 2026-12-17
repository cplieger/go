package admit

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"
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
)

// View is a job as it stood at one moment. It holds Job by assignment, so a
// payload that shares memory with the caller's, through a pointer, a slice or
// a map, shows its later contents and is the caller's to guard.
type View[J any] struct {
	// Err is why a Failed job failed: the error its done function received.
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
)

// Config sets up a [Queue]. Coalesce, Exempt and NewID run under the queue's
// lock: each must answer at once and never call the queue.
type Config[J any] struct {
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
	// Finished is how many ended jobs Wait keeps, newest kept; 0 keeps
	// none, so only a Wait that found the job before it ended gets its end.
	Finished int
}

// entry is one job the queue holds.
type entry[J any] struct {
	cancel  context.CancelFunc // a running job's context
	settled chan struct{}      // non-nil while reserved; closed when published or released
	done    chan struct{}      // made at Publish; closed when the job ends
	view    View[J]
}

// reserved reports whether e is a reservation not yet published.
func (e *entry[J]) reserved() bool { return e.settled != nil }

// ended reports whether e has reached a final state.
func (e *entry[J]) ended() bool { return e.view.State > Running }

// Queue holds the jobs. Its zero value is not usable: call [New].
type Queue[J any] struct {
	running  map[ID]*entry[J]
	pending  []*entry[J] // reserved and published queued jobs, oldest first
	finished []*entry[J] // oldest first
	start    string
	cfg      Config[J]
	seq      uint64
	mu       sync.Mutex
}

// New checks c and returns an empty queue. It starts no goroutine.
func New[J any](c Config[J]) (*Queue[J], error) {
	switch {
	case c.MaxQueued < 0:
		return nil, errors.New("admit: Config.MaxQueued is negative")
	case c.Finished < 0:
		return nil, errors.New("admit: Config.Finished is negative")
	}
	return &Queue[J]{
		cfg:     c,
		running: map[ID]*entry[J]{},
		start:   strconv.FormatInt(time.Now().UnixMilli(), 10),
	}, nil
}

// Reserve reserves j. The reservation counts toward MaxQueued unless Exempt
// marks it, and Coalesce can join a later job to it, but Take, Wait and
// Cancel do not see it until Publish. When j joins a published queued job,
// Reserve answers that job's id with joined true and reserves nothing. When
// it joins a reserved one, it answers that id with joined false and wait,
// closed once that job is published or released; reserving nothing, the
// caller then asks again. It refuses with ErrQueueFull.
func (q *Queue[J]) Reserve(j J) (id ID, joined bool, wait <-chan struct{}, err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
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
// reservation.
func (q *Queue[J]) reserveLocked(j J) (e *entry[J], joined bool, err error) {
	if q.cfg.Coalesce != nil {
		for _, p := range q.pending {
			if q.cfg.Coalesce(p.view.Job, p.reserved(), j) {
				return p, true, nil
			}
		}
	}
	if q.fullLocked(j) {
		return nil, false, ErrQueueFull
	}
	e = &entry[J]{
		view:    View[J]{ID: q.newIDLocked(), Job: j, State: Queued, QueuedAt: time.Now()},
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
// queue holds: the default counter repeats only after 2^64 ids.
func (q *Queue[J]) newIDLocked() ID {
	if q.cfg.NewID == nil {
		q.seq++
		return ID(q.start + "-" + strconv.FormatUint(q.seq, 10))
	}
	id := q.cfg.NewID()
	if q.holdsLocked(id) {
		panic("admit: Config.NewID answered an id the queue still holds")
	}
	return id
}

// Publish makes the reserved job id runnable and answers its view. An id that
// is not reserved answers the zero View.
func (q *Queue[J]) Publish(id ID) View[J] {
	q.mu.Lock()
	defer q.mu.Unlock()
	e := q.reservedLocked(id)
	if e == nil {
		return View[J]{}
	}
	q.publishLocked(e)
	return e.view
}

func (q *Queue[J]) publishLocked(e *entry[J]) {
	close(e.settled)
	e.settled = nil
	e.done = make(chan struct{})
}

// Release drops the reserved job id without trace. Any other id is a no-op.
func (q *Queue[J]) Release(id ID) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if e := q.reservedLocked(id); e != nil {
		q.removePendingLocked(e)
		close(e.settled)
		e.settled = nil
	}
}

// Enqueue is Reserve then Publish. A job that joins a published one answers
// that job's view with joined true. One that joins a reserved job waits for
// it to be published or released and asks again.
func (q *Queue[J]) Enqueue(j J) (v View[J], joined bool, err error) {
	for {
		v, joined, wait, err := q.enqueueOnce(j)
		if wait == nil {
			return v, joined, err
		}
		<-wait
	}
}

// enqueueOnce is one Enqueue attempt; wait is set when j joined a reserved
// job.
func (q *Queue[J]) enqueueOnce(j J) (v View[J], joined bool, wait <-chan struct{}, err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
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

// Cancel drops the queued job id, or cancels the running one's context after
// recording CauseCaller, and reports whether it found one. A reserved or ended
// job answers false. A running job ends Cancelled whatever its done function
// receives.
func (q *Queue[J]) Cancel(id ID) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if e, ok := q.running[id]; ok {
		if e.view.Cause == 0 {
			e.view.Cause = CauseCaller
		}
		e.cancel()
		return true
	}
	e := q.publishedLocked(id)
	if e == nil {
		return false
	}
	q.removePendingLocked(e)
	e.view.Cause = CauseCaller
	q.endLocked(e, Cancelled, nil)
	return true
}

// Wait blocks until the job id ends and answers its last view. When ctx ends
// first, it answers ctx.Err() unless the job has ended by the time it looks
// again, so a job that had already ended answers its view even with a done
// ctx. An id never published, or ended and no longer kept, is ErrUnknownJob.
func (q *Queue[J]) Wait(ctx context.Context, id ID) (View[J], error) {
	q.mu.Lock()
	e := q.findLocked(id)
	q.mu.Unlock()
	if e == nil {
		return View[J]{}, ErrUnknownJob
	}
	select {
	case <-e.done:
	case <-ctx.Done():
		select {
		case <-e.done:
		default:
			return View[J]{}, ctx.Err()
		}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return e.view, nil // e has ended: nothing changes it now
}

// Take marks the published queued job id running, for a caller that orders
// the queue itself, and hands over its context. done ends the job: Cancelled
// when a Cancel came first, whatever err is, else Failed on a non-nil err,
// else Done; a later call does nothing. It takes only the queue's own lock
// and calls nothing of the caller's, so a caller may call it while it holds
// a lock of its own. An id that is not a published queued job is
// ErrUnknownJob.
func (q *Queue[J]) Take(id ID) (ctx context.Context, done func(err error), err error) {
	ctx, cancel := context.WithCancel(context.Background())
	q.mu.Lock()
	defer q.mu.Unlock()
	e := q.publishedLocked(id)
	if e == nil {
		cancel()
		return nil, nil, ErrUnknownJob
	}
	e.cancel = cancel
	q.removePendingLocked(e)
	e.view.State = Running
	e.view.StartedAt = time.Now()
	q.running[id] = e
	return ctx, func(err error) {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.finishLocked(e, err)
	}, nil
}

// finishLocked ends the running e once: Cancelled once a cause is recorded,
// Failed on err, else Done, and ends its context.
func (q *Queue[J]) finishLocked(e *entry[J], err error) {
	if e.ended() {
		return
	}
	switch {
	case e.view.Cause != 0:
		q.endLocked(e, Cancelled, nil)
	case err != nil:
		q.endLocked(e, Failed, err)
	default:
		q.endLocked(e, Done, nil)
	}
	e.cancel()
	e.cancel = nil
}

// endLocked ends e in state, keeps it among the last Config.Finished ended
// jobs, if any are kept, and wakes its waiters.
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
