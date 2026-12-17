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

// WithGate installs a gate that closes when done is closed, typically the
// shutdown context's Done channel; close done, never send on it, and a nil
// channel never closes. Each start reads it once as the start is decided:
// after any wait for the counter file and inside its lock, or, for an
// initial run whose counter file fails before the decision, under the cycle
// lock alone. A closed gate skips an initial run (OutcomeGated, adding no
// request) and defers queued demand; a start already decided goes ahead.
// Requests still queue meanwhile.
func WithGate(done <-chan struct{}) ExclusiveOption {
	return func(e *Exclusive) { e.gate = done }
}

// Exclusive runs at most one cycle at a time across processes. A runner
// holds an flock(2) on dir/cycle.lock for the whole job, so the kernel
// releases it if the holder dies. A caller finding it busy queues a rerun
// request in dir/cycle.queued while there is room, discards it when the
// queue is full, or skips in RunOrSkip, and returns without waiting for the
// job. Both files are created on first use and never deleted, since
// unlinking a locked file would let a concurrent opener lock another inode.
// Place dir where untrusted local users cannot write (see TryLock).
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

// Run executes job under the cycle lock, queueing the request when a run is
// already in flight — queue mode, for a demand-driven caller whose request must
// be met by a run that starts after it arrived. The error joins the job's own
// across reruns with any lock or counter failure. Requests queued behind the
// run get a rerun each, up to the rerun cap; earlier ones share the first run.
// A panic in job or a log handler releases the lock and propagates, and the
// demand not yet run stays queued while the counter file works. A nil job
// panics before any file is touched.
func (e *Exclusive) Run(job func() error) (Outcome, error) {
	return e.run(job, true)
}

// RunOrSkip executes job under the cycle lock, skipping when a run is already in
// flight — skip mode, for a time-driven caller such as a RunLoop tick, where the
// next tick provides freshness and queueing would only pile onto the process
// already doing the work. A skipped tick logs a warning (the job is overrunning
// its interval) and returns OutcomeSkipped, with the counter file's error when
// that file failed. Otherwise it behaves exactly like Run, queued reruns and
// panics included.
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
// refuses: queued in queue mode while there is room, discarded when the
// queue is full, skipped in skip mode. It decides inside a counter
// transaction, which a holder also takes for its last check and its release
// (see next). Taking the lock clears the counter; cleared is what the run
// about to start covers. Without a usable counter the decision rests on the
// lock alone: a run can start, a request cannot be recorded.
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

// settle releases a lock run still holds. After a decided start whose job
// was not called (a log handler's panic, a failed rerun decrement) it first
// tries to leave a request queued in the transaction that releases, as next
// does, so the next run covers that demand. It answers that transaction's
// error; a failed restore can leave the demand unrecorded.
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

// next ends a run inside one counter transaction: with a request queued, an
// open gate and rerun budget left it takes the request (h.owed), and
// otherwise it releases the cycle lock. A requester probes the lock and
// records in its own transaction (see acquire), so when both succeed each
// request lands before this check or probes the lock after the release.
// Demand left at a closed gate or at the budget is logged once and waits for
// the next run. A counter failure ends the run; settle then tries to restore
// a request already taken, and a failed restore can leave it unrecorded.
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

// mutateQueue applies fn to the queued-request counter inside one SlotFile
// transaction and returns the count fn saw. Requests and holders probe and
// release the cycle lock inside fn, so when both transactions succeed a
// request and a holder's last check cannot miss each other. Torn or garbage
// content (a crash mid-write) parses as zero, which self-heals: the worst
// case is dropped rerun demand that the next scheduled run satisfies.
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
