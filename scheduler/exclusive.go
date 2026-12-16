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
// first, then the outcome — OutcomeRan with an error means the job ran and
// failed, OutcomeNone with an error means an infrastructure failure prevented
// the request from running or queueing at all, and OutcomeQueued with an
// error means the request WAS recorded but the post-enqueue re-probe failed
// (the queued demand still stands; a current or next runner consumes it).
type Outcome int

const (
	// OutcomeNone is the zero value: the request produced neither a run nor a
	// queue entry. It is returned only with an infrastructure error (the lock
	// or queue file could not be used).
	OutcomeNone Outcome = iota
	// OutcomeRan means this call acquired the cycle lock and ran the job.
	OutcomeRan
	// OutcomeRanQueued means this call ran at least one queued rerun request:
	// on top of its own run, or after its re-probe found its own request
	// already run.
	OutcomeRanQueued
	// OutcomeQueued means a cycle was already in flight, so this request was
	// queued; the active runner executes it when the current run finishes (or,
	// if that runner retires at its rerun cap, the next run to acquire the
	// lock satisfies it). It is also the answer of a Run that wins the lock on
	// its re-probe and finds that the runner which just released it has
	// already run its request.
	OutcomeQueued
	// OutcomeDiscarded means a cycle was in flight and the rerun queue was
	// already full; the request was dropped because the queued rerun(s)
	// already guarantee a run starts after this request arrived.
	OutcomeDiscarded
	// OutcomeSkipped means a cycle was in flight and the caller chose skip
	// mode (RunOrSkip): the tick was dropped without queueing.
	OutcomeSkipped
	// OutcomeGated means the run gate (WithGate) was closed when the runner
	// was about to start the job: nothing ran, and the queue keeps the demand
	// it held (a request this call had already queued on the re-probe path
	// stays queued; the next run satisfies it).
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
// per acquisition (across its consume loops and post-release handoffs) before
// retiring, so a relentless trigger source cannot pin a single holder
// re-acquiring and rerunning indefinitely. Demand still pending at the cap
// stays recorded in the counter file and is satisfied by the next run to
// acquire the lock.
const maxCoalescedReruns = 8

// ExclusiveOption configures NewExclusive.
type ExclusiveOption func(*Exclusive)

// WithQueueCapacity sets how many rerun requests may queue while a cycle is
// running (the default is 1, the single-slot coalescing model: one queued
// rerun satisfies all demand that arrived before it starts). Each queued
// request is consumed by exactly one rerun, so a capacity of n allows up to n
// back-to-back reruns to accumulate. A value below 1 is treated as 1.
func WithQueueCapacity(n int) ExclusiveOption {
	return func(e *Exclusive) {
		if n >= 1 {
			e.capacity = n
		}
	}
}

// WithGate installs a pre-run gate consulted every time the runner is about
// to START the job: on acquisition, before each queued rerun, and before each
// post-release handoff. It is consulted after the counter step that comes
// before each start, which can wait on another process, so a gate that
// closes during that wait still stops the start, and the request the step
// took stays queued. A false return stops runs from starting — an initial
// run is skipped (OutcomeGated) and queued demand is deferred to the next run
// — while the in-flight run is never interrupted. Wire it to the composition
// root's shutdown signal (typically the shutdown context's Err) so a
// stop request is never followed by a fresh run. Requests are still recorded
// while the gate is closed: the gate decides what runs, not what queues.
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
// be satisfied by a run that starts after it arrived. Each Outcome constant
// documents when it is returned; Queued and Discarded are success for the
// requesting process, so log-and-exit-0 is the intended behavior. The error is
// the job's own, joined across reruns, or the infrastructure error that stopped
// the request being recorded. A failed run does not stop queued demand: every
// queued request is owed a run, succeed or fail, bounded by the rerun cap. A
// panic in job or the gate releases the cycle lock and then propagates; every
// request not yet run stays queued for the next run.
func (e *Exclusive) Run(job func() error) (Outcome, error) {
	lock, ok, err := e.tryLock()
	if err != nil {
		return OutcomeNone, err
	}
	if ok {
		return e.runHolding(lock, startFresh, job)
	}

	before, err := e.mutateQueue(func(n int) int {
		if n >= e.queueCapacity() {
			return n
		}
		return n + 1
	})
	if err != nil {
		return OutcomeNone, err
	}
	if before >= e.queueCapacity() {
		e.log().Info("cycle lock busy; rerun already queued; discarding request",
			"pending", before, "capacity", e.queueCapacity())
		return OutcomeDiscarded, nil
	}

	// Re-probe: the runner may have finished between the failed TryLock and
	// the enqueue, in which case nobody is left to consume the request until
	// the next tick. Taking the lock now turns this requester into the runner
	// serving its own demand; a busy lock means an active runner whose
	// end-of-job consume loop (or post-release re-check) picks the request up.
	relock, ok, err := e.tryLock()
	if err != nil {
		return OutcomeQueued, err
	}
	if !ok {
		e.log().Info("cycle lock busy; queued rerun request",
			"pending", before+1, "capacity", e.queueCapacity())
		return OutcomeQueued, nil
	}
	return e.runHolding(relock, startReprobe, job)
}

// RunOrSkip executes job under the cycle lock, skipping when a run is already in
// flight — skip mode, for a time-driven caller such as a RunLoop tick, where the
// next tick provides freshness and queueing would only pile onto the process
// already doing the work. A skipped tick logs a warning (the job is overrunning
// its interval) and returns OutcomeSkipped. When the lock is free it behaves
// exactly like Run's acquired path, queued reruns and panics included.
func (e *Exclusive) RunOrSkip(job func() error) (Outcome, error) {
	lock, ok, err := e.tryLock()
	if err != nil {
		return OutcomeNone, err
	}
	if !ok {
		e.log().Warn("cycle lock busy; skipping tick")
		return OutcomeSkipped, nil
	}
	return e.runHolding(lock, startFresh, job)
}

// Pending reports the number of currently queued rerun requests. It is
// observability-only: the value can change the moment it is read.
func (e *Exclusive) Pending() (int, error) {
	return e.mutateQueue(func(n int) int { return n })
}

// startKind names the counter step that comes before a start of the job,
// which depends on how the holder came to start it.
type startKind int

const (
	// startFresh: the lock was free on first probe. Any pre-existing queued
	// count is demand orphaned by a crash or a lost post-release race, which the
	// run about to start satisfies, so it is cleared with a warning.
	startFresh startKind = iota
	// startReprobe: the requester enqueued, then won the lock on the re-probe.
	// It takes one entry silently: the run about to start IS that request. An
	// empty counter means the runner that released the lock already ran it.
	startReprobe
	// startHandoff: the runner released, noticed a request that slipped in
	// behind its final consume check, and re-acquired. Consumed as a live rerun.
	startHandoff
	// startRerun: the holder takes the next queued request after a run in the
	// same held stretch.
	startRerun
)

// runHolding drives the holder side: held stretches (see holdCycle), each
// followed by the post-release re-check that closes the
// enqueue-after-final-check race. lock must be held; runHolding releases it.
// A shared rerun budget spans the whole call, so an exhausted budget retires
// the holder rather than re-acquiring, deferring the remaining demand to the
// next run. Errors are joined; the Outcome reflects what actually ran.
func (e *Exclusive) runHolding(lock *Lock, kind startKind, job func() error) (Outcome, error) {
	var errs []error
	st := &runState{budget: maxCoalescedReruns}
	for {
		gated, holdErr := e.holdCycle(lock, kind, job, st)
		if holdErr != nil {
			errs = append(errs, holdErr)
		}
		if gated && st.runs == 0 {
			e.log().Info("cycle gate closed; skipping run")
			return OutcomeGated, errors.Join(errs...)
		}

		relock, again, reErr := e.reacquireForPending(st)
		if reErr != nil {
			errs = append(errs, reErr)
		}
		if !again {
			break
		}
		lock, kind = relock, startHandoff
	}
	return st.outcome(), errors.Join(errs...)
}

// runState carries one Run/RunOrSkip call's holder-side accounting: the
// remaining rerun budget and the starts of the job.
type runState struct {
	budget int
	runs   int
}

// attempt is the 1-based ordinal of the queued rerun that was just charged
// against the budget, for log attribution, and 0 before any.
func (st *runState) attempt() int { return maxCoalescedReruns - st.budget }

// outcome answers what the call's starts add up to. A call with no start
// re-probed onto a request the previous runner had already run.
func (st *runState) outcome() Outcome {
	switch {
	case st.attempt() > 0:
		return OutcomeRanQueued
	case st.runs > 0:
		return OutcomeRan
	default:
		return OutcomeQueued
	}
}

// reacquireForPending is runHolding's post-release re-check: a request
// enqueued between the consume loop's last empty read and the Unlock would
// otherwise sit until the next tick, so if demand is pending and the lock is
// still free, the holder takes it back for a handoff stretch. A busy lock
// means another runner owns the demand now. Two conditions retire the
// holder instead, deferring the demand — it stays in the counter file and the
// next run to take the lock satisfies it — each logged exactly once, here:
// the gate closed, or the rerun budget ran out.
func (e *Exclusive) reacquireForPending(st *runState) (relock *Lock, again bool, err error) {
	pending, err := e.Pending()
	if err != nil || pending == 0 {
		return nil, false, err
	}
	switch {
	case !e.gateOpen():
		e.log().Info("cycle gate closed; deferring queued demand",
			"pending", pending)
	case st.budget <= 0:
		e.log().Warn("rerun cap reached; deferring queued demand",
			"pending", pending, "cap", maxCoalescedReruns)
	default:
		l, ok, lockErr := e.tryLock()
		if lockErr != nil {
			return nil, false, lockErr
		}
		if !ok {
			return nil, false, nil
		}
		return l, true, nil
	}
	return nil, false, nil
}

// holdCycle performs one held stretch and releases lock, also when the job
// or the gate panics. It starts the job as kind, then once per queued
// rerun, for as long as claim lets each start. gated reports that the gate
// refused the stretch's last start.
func (e *Exclusive) holdCycle(lock *Lock, kind startKind, job func() error, st *runState) (gated bool, err error) {
	defer lock.Unlock()
	var errs []error
	for ; ; kind = startRerun {
		start, closed, claimErr := e.claim(kind, st)
		if claimErr != nil {
			errs = append(errs, claimErr)
		}
		if !start {
			return closed, errors.Join(errs...)
		}
		if jobErr := job(); jobErr != nil {
			errs = append(errs, jobErr)
		}
	}
}

// claim runs the counter step for a start of kind, then decides whether the
// job starts. The step can wait on another process for the counter file, so
// the gate is consulted only after it; a gate that refuses or panics gives
// back what the step took. A re-probe, handoff or rerun that finds the
// counter empty starts nothing, since no demand is left, and a handoff or
// rerun past the budget does not touch the counter. A failed step is
// returned and takes nothing: a fresh, re-probe or handoff start still goes
// ahead, since its lock was won for demand, and a rerun ends the stretch.
func (e *Exclusive) claim(kind startKind, st *runState) (start, gated bool, err error) {
	queued := kind == startHandoff || kind == startRerun
	if queued && st.budget <= 0 {
		return false, false, nil
	}
	var took int
	if kind == startFresh {
		took, err = e.mutateQueue(func(int) int { return 0 })
	} else {
		took, err = e.mutateQueue(func(n int) int { return max(n-1, 0) })
		took = min(took, 1)
	}
	switch {
	case err != nil && kind == startRerun:
		return false, false, err
	case err != nil:
		took = 0 // the step may have left the counter as it was
	case kind != startFresh && took == 0:
		return false, false, nil
	}
	defer func() {
		if !start {
			err = errors.Join(err, e.giveBack(took))
		}
	}()
	if !e.gateOpen() {
		return false, true, err
	}
	switch {
	case queued:
		st.budget--
		e.log().Info("running queued cycle request", "attempt", st.attempt())
	case kind == startFresh && took > 0:
		e.log().Warn("stale queued-run marker cleared at startup",
			"pending", took)
	}
	st.runs++
	return true, false, err
}

// giveBack returns n requests that a refused start took to the counter,
// without raising it past the queue capacity.
func (e *Exclusive) giveBack(n int) error {
	if n == 0 {
		return nil
	}
	_, err := e.mutateQueue(func(cur int) int {
		return max(cur, min(cur+n, e.queueCapacity()))
	})
	return err
}

// mutateQueue applies fn to the queued-request counter and returns the count
// fn saw. The counter rides SlotFile's flock'd read-modify-write transaction,
// so a blocking lock keeps requesters effectively non-blocking (the critical
// section is one short line) while making the counter race-free across
// processes. Torn or garbage content (a crash mid-write) parses as zero,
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

// parseCount interprets the queue counter's content, treating anything
// unreadable (empty file, torn write, garbage) as zero.
func parseCount(raw string) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < 0 {
		return 0
	}
	return n
}
