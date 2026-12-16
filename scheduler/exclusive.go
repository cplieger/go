package scheduler

import (
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
)

// Names of the two files Exclusive maintains inside its directory. They are
// exported so a consumer can point observability tooling at them — for example
// ReadHolder(filepath.Join(dir, ExclusiveLockName)) to report how long the
// current cycle has been running.
const (
	// ExclusiveLockName is the flock(2) file serializing cycle runs.
	ExclusiveLockName = "cycle.lock"
	// ExclusiveQueueName is the counter file holding the number of queued
	// rerun requests.
	ExclusiveQueueName = "cycle.queued"
)

// Outcome reports what an Exclusive.Run or RunOrSkip call did with the
// request. It stays meaningful alongside a non-nil error: check the error
// first, then the outcome — OutcomeRan with an error means the job ran, and
// the error joins its failures with any lock or counter failure met around
// it; OutcomeNone with an error means an infrastructure failure prevented the
// request from running or queueing at all; OutcomeSkipped or OutcomeGated
// with an error means the counter file failed and nothing ran.
type Outcome int

const (
	// OutcomeNone is the zero value: the request produced neither a run nor a
	// queue entry. It is returned only with an infrastructure error (the lock
	// or queue file could not be used).
	OutcomeNone Outcome = iota
	// OutcomeRan means this call acquired the cycle lock and ran the job.
	OutcomeRan
	// OutcomeRanQueued means this call ran the job and then executed at least
	// one queued rerun request on top of it.
	OutcomeRanQueued
	// OutcomeQueued means a cycle was already in flight, so this request was
	// queued; the active runner executes it when the current run finishes (or,
	// if that runner retires at its rerun cap or a closed gate, the next run
	// to acquire the lock satisfies it).
	OutcomeQueued
	// OutcomeDiscarded means a cycle was in flight and the rerun queue was
	// already full; the request was dropped because the queued rerun(s)
	// already guarantee a run starts after this request arrived.
	OutcomeDiscarded
	// OutcomeSkipped means a cycle was in flight and the caller chose skip
	// mode (RunOrSkip): the tick was dropped without queueing.
	OutcomeSkipped
	// OutcomeGated means the run gate (WithGate) was closed when the runner
	// was about to start the job: nothing ran, and the queue counter was left
	// untouched.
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
// per acquisition before retiring, so a relentless trigger source cannot pin
// a single holder rerunning indefinitely. Demand still pending at the cap
// stays recorded in the counter file and is satisfied by the next run to
// acquire the lock.
const maxCoalescedReruns = 8

// ExclusiveOption configures NewExclusive.
type ExclusiveOption func(*Exclusive)

// WithQueueCapacity sets how many rerun requests may queue while a cycle is
// running (the default is 1, the single-slot coalescing model: one queued
// rerun satisfies all demand that arrived before it starts). Each queued
// request is consumed by exactly one rerun, so a capacity of n allows up to n
// back-to-back reruns to accumulate. A value below 1 is treated as 1, and the
// last option wins.
func WithQueueCapacity(n int) ExclusiveOption {
	return func(e *Exclusive) { e.capacity = max(n, 1) }
}

// WithGate installs a gate read once as each start is decided: on
// acquisition and before each queued rerun. It runs inside the counter
// file's lock, so it must return at once and must not use the directory's
// files through any Exclusive or SlotFile, which would deadlock. False skips
// an initial run (OutcomeGated, adding no request) and defers queued demand;
// a start already decided goes ahead. Wire it to the shutdown signal,
// typically the shutdown context's Err. Requests still queue while it is
// closed: the gate decides what runs, not what queues.
func WithGate(gate func() bool) ExclusiveOption {
	return func(e *Exclusive) { e.gate = gate }
}

// Exclusive coordinates cycle runs across processes so at most one runs at a
// time, queueing pending rerun requests rather than blocking waiters. A runner
// holds an flock(2) on dir/cycle.lock for the whole job, so the kernel releases
// it if the holder dies and there is no stale-lock state; a requester finding it
// busy records demand in dir/cycle.queued and exits. Both files are created on
// first use and never deleted — unlinking a locked file would let a concurrent
// opener land on a different inode and break mutual exclusion. Place dir where
// untrusted local users cannot write, per TryLock's symlink caveat.
type Exclusive struct {
	logger   *slog.Logger
	gate     func() bool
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

// gateOpen reports whether a run may start; a nil gate is always open.
func (e *Exclusive) gateOpen() bool {
	return e.gate == nil || e.gate()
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

// Run executes job under the cycle lock, queueing the request when a run is
// already in flight — queue mode, for a demand-driven caller whose request must
// be met by a run that starts after it arrived. Queued and Discarded are
// success for the requester (log and exit 0). The error joins the job's own
// across reruns with any lock or counter failure. Every queued request is owed
// a run, succeed or fail, up to the rerun cap. A panic in job or the gate
// releases the cycle lock and propagates; requests not yet run stay queued.
func (e *Exclusive) Run(job func() error) (Outcome, error) {
	return e.run(job, true)
}

// RunOrSkip executes job under the cycle lock, skipping when a run is already in
// flight — skip mode, for a time-driven caller such as a RunLoop tick, where the
// next tick provides freshness and queueing would only pile onto the process
// already doing the work. A skipped tick logs a warning (the job is overrunning
// its interval) and returns OutcomeSkipped. When the lock is free it behaves
// exactly like Run's acquired path, queued reruns and panics included.
func (e *Exclusive) RunOrSkip(job func() error) (Outcome, error) {
	return e.run(job, false)
}

// Pending reports the number of currently queued rerun requests. It is
// observability-only: the value can change the moment it is read.
func (e *Exclusive) Pending() (int, error) {
	return e.mutateQueue(func(n int) int { return n })
}

// run is Run in queue mode and RunOrSkip otherwise: acquire, then the held
// runs.
func (e *Exclusive) run(job func() error, queue bool) (Outcome, error) {
	lock, cleared, out, err := e.acquire(queue)
	if lock == nil {
		return out, err
	}
	out, runErr := e.runHolding(lock, cleared, job)
	return out, errors.Join(err, runErr)
}

// entry is acquire's decision, made inside the counter transaction and acted
// on after it, so no line is logged while the counter file is locked.
type entry struct {
	lock    *Lock
	lockErr error
	out     Outcome
	count   int // the counter the decision read; -1 without one
	decided bool
}

// acquire takes the cycle lock, or settles a request the busy lock refuses:
// queued in queue mode while there is room, discarded when the queue is
// full, skipped in skip mode. It decides inside a counter transaction, which
// a holder also takes for its last check and its release (see next). Taking
// the lock clears the counter; cleared is what the run about to start covers.
// Without a usable counter the decision rests on the lock alone: a run can
// start, a request cannot be recorded. A nil lock comes with its Outcome.
func (e *Exclusive) acquire(queue bool) (lock *Lock, cleared int, out Outcome, err error) {
	var d entry
	_, err = e.mutateQueue(func(n int) int { return e.decide(&d, queue, n) })
	if !d.decided {
		e.decide(&d, queue, -1)
	}
	switch {
	case d.lockErr != nil:
		return nil, 0, OutcomeNone, errors.Join(err, d.lockErr)
	case d.lock != nil && err != nil:
		return d.lock, 0, OutcomeRan, err
	case d.lock != nil:
		return d.lock, d.count, OutcomeRan, nil
	case d.out == OutcomeQueued && err != nil:
		return nil, 0, OutcomeNone, err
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
	return nil, 0, d.out, err
}

// decide is acquire's decision on counter n, or on the lock alone when n is
// negative, and answers the counter to store. A lock it takes is released
// again unless the run goes ahead, also when the gate panics.
func (e *Exclusive) decide(d *entry, queue bool, n int) int {
	d.decided, d.count = true, n
	l, ok, err := e.tryLock()
	switch {
	case err != nil:
		d.lockErr = err
	case ok:
		defer func() {
			if d.lock == nil {
				l.Unlock()
			}
		}()
		if !e.gateOpen() {
			d.out = OutcomeGated
			return n
		}
		d.lock = l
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

// holding is the cycle lock a runner holds, released once.
type holding struct{ lock *Lock }

func (h *holding) release() {
	if h.lock != nil {
		h.lock.Unlock()
		h.lock = nil
	}
}

// runHolding runs job under lock, then one queued rerun at a time while the
// gate is open and the rerun budget lasts, each taken in the transaction that
// would otherwise release the lock (see next). It releases the lock, also
// when the job, the gate or a log handler panics. Errors are joined; the
// Outcome reflects what actually ran.
func (e *Exclusive) runHolding(lock *Lock, cleared int, job func() error) (Outcome, error) {
	h := &holding{lock: lock}
	defer h.release()
	if cleared > 0 {
		e.log().Warn("stale queued-run marker cleared at startup", "pending", cleared)
	}
	outcome := OutcomeRan
	var errs []error
	for attempt := 1; ; attempt++ {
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

// next ends a run inside one counter transaction: with a request queued, an
// open gate and rerun budget left it takes the request, and otherwise it
// releases the cycle lock. A requester checks the lock and records its
// request inside the same transaction (see acquire), so it either lands
// before this check or finds the lock free. Demand left at a closed gate or
// at the budget is logged once and waits for the next run. A gate panic
// also releases the lock inside the transaction. A counter failure ends the
// call, and runHolding releases the lock.
func (e *Exclusive) next(h *holding, mayRerun bool) (again bool, err error) {
	var deferred int
	var gated bool
	_, err = e.mutateQueue(func(n int) int {
		defer func() {
			if !again {
				h.release()
			}
		}()
		switch {
		case n == 0:
		case !mayRerun:
			deferred = n
		case !e.gateOpen():
			deferred, gated = n, true
		default:
			again = true
			return n - 1
		}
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
	return again, nil
}

// mutateQueue applies fn to the queued-request counter and returns the count
// fn saw. The counter rides SlotFile's flock'd read-modify-write transaction,
// so a blocking lock keeps requesters effectively non-blocking (the critical
// section is a lock probe, the gate and one short write) while making the
// counter race-free across processes. Torn or garbage content (a crash mid-write) parses as zero,
// which self-heals: the worst case is dropped rerun demand that the next
// scheduled run satisfies.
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

// parseCount interprets the queue counter's content: a count and its
// newline, as mutateQueue writes it. Anything else (empty file, torn write,
// garbage) reads as zero.
func parseCount(raw string) int {
	digits, whole := strings.CutSuffix(raw, "\n")
	n, err := strconv.Atoi(digits)
	if !whole || err != nil || n < 0 {
		return 0
	}
	return n
}
