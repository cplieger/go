package scheduler

import (
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
)

// Names of the two files Exclusive maintains inside its directory, exported
// for observability tooling, such as
// ReadHolder(filepath.Join(dir, ExclusiveLockName)).
const (
	// ExclusiveLockName is the flock(2) file serializing cycle runs.
	ExclusiveLockName = "cycle.lock"
	// ExclusiveQueueName is the counter file holding the number of queued
	// rerun requests.
	ExclusiveQueueName = "cycle.queued"
)

// Outcome reports what an Exclusive.Run or RunOrSkip call did with the
// request. Read the error first. OutcomeRan and OutcomeRanQueued mean the
// job was called, and their error can join job errors with counter file
// errors. An error beside OutcomeSkipped or OutcomeGated comes from the
// counter file, and OutcomeNone always comes with an error. OutcomeQueued
// and OutcomeDiscarded come with a nil error. Inspect an error with
// errors.As and errors.Is, since it can be a join.
type Outcome int

const (
	// OutcomeNone is the zero value: the call ran no job and confirmed no
	// recorded request. It comes only with an error.
	OutcomeNone Outcome = iota
	// OutcomeRan means this call took the cycle lock and ran the job.
	OutcomeRan
	// OutcomeRanQueued means this call ran the job and then executed at least
	// one queued rerun request on top of it.
	OutcomeRanQueued
	// OutcomeQueued means the cycle lock was busy and the request is recorded
	// in the counter file; docs/coordination.md says how a holder serves it.
	OutcomeQueued
	// OutcomeDiscarded means the cycle lock was busy and the queue was full,
	// so nothing was recorded: the requests already queued ask for a run that
	// starts after this one arrived.
	OutcomeDiscarded
	// OutcomeSkipped means the cycle lock was busy and the call was
	// RunOrSkip: nothing was queued.
	OutcomeSkipped
	// OutcomeGated means the call took the cycle lock with the gate (WithGate)
	// closed: nothing ran and no request was added.
	OutcomeGated
)

// Compile-time assertion: Outcome implements fmt.Stringer.
var _ fmt.Stringer = OutcomeNone

// String returns the lowercase outcome name for logging.
func (o Outcome) String() string {
	switch o {
	case OutcomeNone:
		return "none"
	case OutcomeRan:
		return "ran"
	case OutcomeRanQueued:
		return "ran-queued"
	case OutcomeQueued:
		return "queued"
	case OutcomeDiscarded:
		return "discarded"
	case OutcomeSkipped:
		return "skipped"
	case OutcomeGated:
		return "gated"
	default:
		return "unknown"
	}
}

// maxCoalescedReruns caps the queued reruns one holder executes per
// acquisition, so a steady stream of triggers cannot keep one holder running
// forever.
const maxCoalescedReruns = 8

// ExclusiveOption configures NewExclusive.
type ExclusiveOption func(*Exclusive)

// WithQueueCapacity sets how many rerun requests the queue can hold. The
// default and minimum is 1, the single-slot model where one queued request
// stands for every busy call before its rerun starts. A holder takes one
// request per rerun. The last option wins.
func WithQueueCapacity(n int) ExclusiveOption {
	return func(e *Exclusive) { e.capacity = max(n, 1) }
}

// WithGate makes done a one-way stop signal, typically the shutdown
// context's Done channel: close it to stop later starts, never send on it,
// and a nil channel never closes. Each start reads it once, as the start is
// decided, inside the counter file's transaction (docs/coordination.md
// covers a failed counter file). A closed gate turns an initial start into
// OutcomeGated. A holder that finds it closed keeps its run's outcome and
// leaves queued demand queued. A close does not cancel a decided start.
func WithGate(done <-chan struct{}) ExclusiveOption {
	return func(e *Exclusive) { e.gate = done }
}

// Exclusive runs at most one job at a time among the callers that share its
// directory. A runner holds an flock(2) on dir/cycle.lock for the whole job,
// so the kernel releases it if the holder dies. A busy call returns without
// waiting, and Run and RunOrSkip say what it records. Both files are
// created on first use and never deleted, since unlinking a locked file would
// let a concurrent opener lock another inode. Place dir where untrusted local
// users cannot write (see TryLock).
type Exclusive struct {
	logger   *slog.Logger
	gate     <-chan struct{}
	dir      string
	capacity int
}

// NewExclusive returns an Exclusive coordinating runs through lock and queue
// files inside dir (which must exist). Options: WithLogger, WithQueueCapacity,
// WithGate; a nil option is skipped.
func NewExclusive(dir string, opts ...ExclusiveOption) *Exclusive {
	e := &Exclusive{dir: dir, capacity: 1}
	for _, opt := range opts {
		if opt != nil {
			opt(e)
		}
	}
	return e
}

// WithLogger sets the logger an Exclusive reports to. A nil logger, like
// none, means slog.Default at the time of each line.
func WithLogger(l *slog.Logger) ExclusiveOption {
	return func(e *Exclusive) { e.logger = l }
}

func (e *Exclusive) gateOpen() bool {
	select {
	case <-e.gate:
		return false
	default:
		return true
	}
}

// queueCapacity keeps the minimum of 1 for a zero Exclusive, which no option
// has set.
func (e *Exclusive) queueCapacity() int {
	return max(e.capacity, 1)
}

func (e *Exclusive) log() *slog.Logger {
	if e.logger != nil {
		return e.logger
	}
	return slog.Default()
}

func (e *Exclusive) lockPath() string  { return filepath.Join(e.dir, ExclusiveLockName) }
func (e *Exclusive) queuePath() string { return filepath.Join(e.dir, ExclusiveQueueName) }

// tryLock reduces a failure's cause to the errno, since the path is this
// package's, not the caller's.
func (e *Exclusive) tryLock() (*Lock, bool, error) {
	lock, ok, err := TryLock(e.lockPath())
	return lock, ok, derivedFault(err, ExclusiveLockName)
}

// Run calls job under the cycle lock in queue mode, for a demand-driven
// caller whose request must be met by a run that starts after it arrived.
// When the lock is busy, it records a rerun request unless the queue is full.
// Outcome says how to read the result, and docs/coordination.md how a holder
// serves recorded requests and what a counter file failure or a panic
// leaves. A nil job panics before any file is touched.
func (e *Exclusive) Run(job func() error) (Outcome, error) {
	return e.run(job, true)
}

// RunOrSkip calls job under the cycle lock in skip mode, for a time-driven
// caller such as a RunLoop tick, where the next tick brings freshness. When
// the lock is busy, it logs a warning and records nothing. Otherwise it
// behaves like Run.
func (e *Exclusive) RunOrSkip(job func() error) (Outcome, error) {
	return e.run(job, false)
}

// Pending reports the number of currently queued rerun requests. It is
// observability-only: the value can change the moment it is read.
func (e *Exclusive) Pending() (int, error) {
	return e.mutateQueue(func(n int) int { return n })
}

func (e *Exclusive) run(job func() error, queue bool) (out Outcome, err error) {
	if job == nil {
		panic("scheduler: Exclusive run with a nil job")
	}
	h := &holding{}
	defer func() {
		if serr := e.settle(h); serr != nil {
			err = errors.Join(err, serr)
		}
	}()
	var cleared int
	cleared, out, err = e.acquire(h, queue)
	if h.lock == nil {
		return out, err
	}
	out, runErr := e.runHolding(h, cleared, job)
	return out, errors.Join(err, runErr)
}

// entry carries acquire's decision out of the counter transaction, so no
// line is logged while the counter file is locked.
type entry struct {
	lockErr error
	out     Outcome
	count   int // the counter the decision read; -1 without one
	decided bool
}

// acquire decides inside a counter transaction, the one next orders against.
// The counter write can fail after decide has decided, which d.decided tells
// apart from a failure before the callback, when decide runs on the lock
// alone. cleared is the count a successful clear removed.
func (e *Exclusive) acquire(h *holding, queue bool) (cleared int, out Outcome, err error) {
	var d entry
	_, err = e.mutateQueue(func(n int) int { return e.decide(h, &d, queue, n) })
	if !d.decided {
		e.decide(h, &d, queue, -1)
	}
	switch {
	case d.lockErr != nil:
		return 0, OutcomeNone, errors.Join(err, d.lockErr)
	case h.lock != nil && err != nil:
		return 0, OutcomeRan, err
	case h.lock != nil:
		return d.count, OutcomeRan, nil
	case d.out == OutcomeQueued && err != nil:
		return 0, OutcomeNone, err
	}
	switch d.out {
	case OutcomeQueued:
		e.log().Info("cycle lock busy; queued rerun request",
			"pending", d.count+1, "capacity", e.queueCapacity())
	case OutcomeDiscarded:
		e.log().Info("cycle lock busy; rerun already queued; discarding request",
			"pending", d.count, "capacity", e.queueCapacity())
	case OutcomeSkipped:
		e.log().Warn("cycle lock busy; skipping tick")
	case OutcomeGated:
		e.log().Info("cycle gate closed; skipping run")
	}
	return 0, d.out, err
}

// decide decides on counter n, or on the lock alone when n is negative, and
// answers the counter to store. A lock it takes goes into h before the
// fallible counter write, so settle can release it; one taken at a closed
// gate is released at once.
func (e *Exclusive) decide(h *holding, d *entry, queue bool, n int) int {
	d.decided, d.count = true, n
	l, ok, err := e.tryLock()
	switch {
	case err != nil:
		d.lockErr = err
	case ok && !e.gateOpen():
		l.Unlock()
		d.out = OutcomeGated
	case ok:
		h.lock, h.owed = l, true
		return 0
	case !queue:
		d.out = OutcomeSkipped
	case n < 0:
		// No counter to record the request in: OutcomeNone.
	case n >= e.queueCapacity():
		d.out = OutcomeDiscarded
	default:
		d.out = OutcomeQueued
		return n + 1
	}
	return n
}

// holding is the cycle lock a runner holds, released once. owed marks a
// decided start whose job has not been called yet.
type holding struct {
	lock *Lock
	owed bool
}

func (h *holding) release() {
	if h.lock != nil {
		h.lock.Unlock()
		h.lock = nil
	}
}

// settle releases a lock run still holds. When a decided start's job was
// never called (h.owed: a log handler's panic, a failed rerun decrement), it
// releases the lock inside a counter callback that stores max(n, 1), so the
// restore is ordered against request probes and keeps demand already
// recorded. The deferred release covers a failure before the callback, and
// settle answers the transaction's error.
func (e *Exclusive) settle(h *holding) error {
	defer h.release()
	if !h.owed {
		return nil
	}
	_, err := e.mutateQueue(func(n int) int {
		h.release()
		return max(n, 1)
	})
	return err
}

func (e *Exclusive) runHolding(h *holding, cleared int, job func() error) (Outcome, error) {
	if cleared > 0 {
		e.log().Warn("stale queued-run marker cleared at startup", "pending", cleared)
	}
	outcome := OutcomeRan
	var errs []error
	for attempt := 1; ; attempt++ {
		h.owed = false
		if err := job(); err != nil {
			errs = append(errs, err)
		}
		again, err := e.next(h, attempt <= maxCoalescedReruns)
		if err != nil {
			errs = append(errs, err)
		}
		if !again {
			return outcome, errors.Join(errs...)
		}
		outcome = OutcomeRanQueued
		e.log().Info("running queued cycle request", "attempt", attempt)
	}
}

// next ends each run inside one counter transaction: with a request queued,
// an open gate and rerun budget left it takes the request (h.owed), and
// otherwise it releases the cycle lock. Request probes take the same counter
// lock, so each runs before a check or after this holder's release. A failed
// transaction ends the run; settle releases the lock and restores a request
// already taken.
func (e *Exclusive) next(h *holding, mayRerun bool) (bool, error) {
	var deferred int
	var gated bool
	_, err := e.mutateQueue(func(n int) int {
		switch {
		case n == 0:
		case !mayRerun:
			deferred = n
		case !e.gateOpen():
			deferred, gated = n, true
		default:
			h.owed = true
			return n - 1
		}
		h.release()
		return n
	})
	if err != nil {
		return false, err
	}
	switch {
	case gated:
		e.log().Info("cycle gate closed; deferring queued demand",
			"pending", deferred)
	case deferred > 0:
		e.log().Warn("rerun cap reached; deferring queued demand",
			"pending", deferred, "cap", maxCoalescedReruns)
	}
	return h.owed, nil
}

// mutateQueue applies fn to the counter inside one SlotFile transaction and
// returns the count fn saw. An unchanged count keeps the stored bytes, so
// Pending leaves the file as it found it.
func (e *Exclusive) mutateQueue(fn func(int) int) (before int, err error) {
	raw, err := NewSlotFile(e.queuePath()).Mutate(func(cur []byte) []byte {
		n := parseCount(string(cur))
		after := fn(n)
		if after == n {
			return cur
		}
		return []byte(strconv.Itoa(after) + "\n")
	})
	return parseCount(string(raw)), derivedFault(err, ExclusiveQueueName)
}

// parseCount accepts a nonnegative integer strconv.Atoi parses, followed by
// one newline. Anything else, an incomplete counter write included, reads as
// zero.
func parseCount(raw string) int {
	digits, whole := strings.CutSuffix(raw, "\n")
	n, err := strconv.Atoi(digits)
	if !whole || err != nil || n < 0 {
		return 0
	}
	return n
}
