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
// for observability tooling: ReadHolder(filepath.Join(dir, ExclusiveLockName))
// reports when the current holder took the cycle lock.
const (
	// ExclusiveLockName is the flock(2) file serializing cycle runs.
	ExclusiveLockName = "cycle.lock"
	// ExclusiveQueueName is the counter file holding the number of queued
	// rerun requests.
	ExclusiveQueueName = "cycle.queued"
)

// Outcome reports what an Exclusive.Run or RunOrSkip call did with the
// request. Read the error first. With an error, OutcomeRan and
// OutcomeRanQueued mean the job ran, and the error can join its failures with
// lock and counter file failures, so match it with errors.As and errors.Is;
// every other outcome means nothing ran, and OutcomeNone that nothing was
// queued either. docs/coordination.md says what a counter file failure
// leaves behind.
type Outcome int

const (
	// OutcomeNone is the zero value: the request produced neither a run nor a
	// queue entry. It comes only with an error, from the lock file or, for a
	// Run that found the lock busy, from the counter file.
	OutcomeNone Outcome = iota
	// OutcomeRan means this call took the cycle lock and ran the job.
	OutcomeRan
	// OutcomeRanQueued means this call ran the job and then executed at least
	// one queued rerun request on top of it.
	OutcomeRanQueued
	// OutcomeQueued means the cycle lock was busy and the request is recorded
	// in the counter file; docs/coordination.md says when it runs.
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

// maxCoalescedReruns caps how many queued rerun requests one holder executes
// per acquisition, so a relentless trigger source cannot pin one holder
// rerunning forever. Demand left at the cap stays in the counter file for the
// next call that takes the lock.
const maxCoalescedReruns = 8

// ExclusiveOption configures NewExclusive.
type ExclusiveOption func(*Exclusive)

// WithQueueCapacity sets how many rerun requests may queue while a cycle is
// running (the default is 1, the single-slot coalescing model: one queued
// request covers every busy call that arrives before its rerun starts). A
// holder takes one request per rerun, so a capacity of n allows up to n
// reruns to accumulate. A value below 1 is treated as 1, and the last option
// wins.
func WithQueueCapacity(n int) ExclusiveOption {
	return func(e *Exclusive) { e.capacity = max(n, 1) }
}

// WithGate installs a gate that closes when done is closed, typically the
// shutdown context's Done channel: close done, never send on it, and a nil
// channel never closes. Each start reads the gate once, as it is decided,
// inside the counter file's transaction (docs/coordination.md covers a
// failed counter file). A closed gate turns a start into OutcomeGated and
// leaves a holder's queued demand queued. A close after a start is decided
// does not cancel that start, and a closed gate stays closed.
func WithGate(done <-chan struct{}) ExclusiveOption {
	return func(e *Exclusive) { e.gate = done }
}

// Exclusive runs at most one cycle at a time across processes. A runner
// holds an flock(2) on dir/cycle.lock for the whole job, so the kernel
// releases it if the holder dies. A call that finds the lock busy returns
// without waiting: Run records a rerun request in dir/cycle.queued unless the
// queue is full, and RunOrSkip skips (Outcome says which). Both files are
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

// gateOpen reports whether a run may start: false once the gate's channel
// is closed, and always true for a nil gate.
func (e *Exclusive) gateOpen() bool {
	select {
	case <-e.gate:
		return false
	default:
		return true
	}
}

// queueCapacity resolves the effective rerun-queue capacity at call time: the
// configured value, or the single-slot default of 1 when unset, so a
// zero-value Exclusive queues exactly like one from NewExclusive.
func (e *Exclusive) queueCapacity() int {
	return max(e.capacity, 1)
}

// log resolves the logger lazily so a nil-constructed Exclusive follows the
// process default at call time (matching the library's other slog fallbacks).
func (e *Exclusive) log() *slog.Logger {
	if e.logger != nil {
		return e.logger
	}
	return slog.Default()
}

func (e *Exclusive) lockPath() string  { return filepath.Join(e.dir, ExclusiveLockName) }
func (e *Exclusive) queuePath() string { return filepath.Join(e.dir, ExclusiveQueueName) }

// tryLock is TryLock on the cycle lock. A failure's Op names the lock file
// and its cause is reduced to the errno, since the file's path is this
// package's, not the caller's.
func (e *Exclusive) tryLock() (*Lock, bool, error) {
	lock, ok, err := TryLock(e.lockPath())
	return lock, ok, derivedFault(err, ExclusiveLockName)
}

// Run calls job under the cycle lock in queue mode, for a demand-driven
// caller whose request must be met by a run that starts after it arrived.
// When the lock is busy, Run records a rerun request and returns, and the
// holder runs one rerun per request it takes, up to its cap. Outcome says how
// to read the result; docs/coordination.md says when a recorded request runs
// and what a counter file failure or a panic leaves. A nil job panics before
// any file is touched.
func (e *Exclusive) Run(job func() error) (Outcome, error) {
	return e.run(job, true)
}

// RunOrSkip calls job under the cycle lock in skip mode, for a time-driven
// caller such as a RunLoop tick, where the next tick brings freshness and
// queueing would pile onto the run in flight. When the lock is busy it logs a
// warning and returns OutcomeSkipped. Otherwise it behaves like Run.
func (e *Exclusive) RunOrSkip(job func() error) (Outcome, error) {
	return e.run(job, false)
}

// Pending reports the number of currently queued rerun requests. It is
// observability-only: the value can change the moment it is read.
func (e *Exclusive) Pending() (int, error) {
	return e.mutateQueue(func(n int) int { return n })
}

// run is Run in queue mode and RunOrSkip otherwise: acquire, then the held
// runs. The holding is settled on every return and unwind.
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

// entry is acquire's decision, made inside the counter transaction (or on
// the lock alone when that fails first) and acted on after it, so no line is
// logged while the counter file is locked.
type entry struct {
	lockErr error
	out     Outcome
	count   int // the counter the decision read; -1 without one
	decided bool
}

// acquire takes the cycle lock into h, or settles a request the busy lock
// refuses, by one decision inside a counter transaction (next says why the
// transaction matters). When that transaction fails before deciding, decide
// runs on the lock alone. A write can fail after the decision: a taken lock
// still runs, and a request decided as queued reports OutcomeNone. Taking the
// lock clears the counter; cleared is what the run about to start covers.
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

// decide is acquire's decision on counter n, or on the lock alone when n is
// negative, and answers the counter to store. A lock it takes goes straight
// into h, and one taken at a closed gate is released again.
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
// decided start whose job has not been called yet; next also answers it as
// its decision to rerun.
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
// first stores max(n, 1) in the transaction that releases the lock, keeping
// at least one request queued without adding to recorded demand. It answers
// that transaction's error; when it fails, the deferred release still frees
// the lock and the request can be lost.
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

// runHolding calls job under the held lock, then one queued rerun each time
// next takes a request. Errors are joined; the Outcome reflects what
// actually ran.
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
// otherwise it releases the cycle lock. A requester probes the lock and
// records in its own transaction (acquire), so when both succeed, a request
// recorded while the lock is held is seen by a later check, and one after the
// releasing check finds the lock free. A failed transaction ends the run, and
// settle releases the lock and restores a request already taken.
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

// mutateQueue applies fn to the queued-request counter, as parseCount reads
// it, inside one SlotFile transaction, writes the count fn returns when it
// changed, and returns the count fn saw. fn does not run when the file cannot
// be opened, locked or read; an error after fn ran is a failed write.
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

// parseCount reads the counter's content: a count and its newline, as
// mutateQueue writes it. Anything else (an empty file, a torn write, garbage)
// reads as zero, so a crash or a failed write mid-update can drop queued
// requests but never adds one.
func parseCount(raw string) int {
	digits, whole := strings.CutSuffix(raw, "\n")
	n, err := strconv.Atoi(digits)
	if !whole || err != nil || n < 0 {
		return 0
	}
	return n
}
