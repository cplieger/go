package scheduler

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// captureLogger returns a logger writing slog text lines into the returned
// buffer, for asserting the pinned Exclusive log contract.
func captureLogger() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewTextHandler(&buf, nil)), &buf
}

// assertLogged fails the test unless the buffer contains a log record with
// exactly the pinned message text (slog's text handler quotes multi-word
// messages, so the assertion pins the full msg attribute).
func assertLogged(t *testing.T, buf *bytes.Buffer, msg string) {
	t.Helper()
	want := "msg=" + quoteMsg(msg)
	if !strings.Contains(buf.String(), want) {
		t.Errorf("log = %q, want it to contain %s", buf.String(), want)
	}
}

// assertNotLogged fails the test if the buffer contains the pinned message.
func assertNotLogged(t *testing.T, buf *bytes.Buffer, msg string) {
	t.Helper()
	if strings.Contains(buf.String(), "msg="+quoteMsg(msg)) {
		t.Errorf("log = %q, must not contain message %q", buf.String(), msg)
	}
}

// assertAttr fails the test unless the buffer carries the attribute key with
// exactly value. slog's text handler separates attributes with spaces and ends
// each record with a newline, so pinning the terminator is what makes the
// match exact: a bare "attempt=1" substring would also accept a rendered
// attempt=15.
func assertAttr(t *testing.T, buf *bytes.Buffer, key, value string) {
	t.Helper()
	out, pair := buf.String(), key+"="+value
	if !strings.Contains(out, pair+" ") && !strings.Contains(out, pair+"\n") {
		t.Errorf("log = %q, want the attribute %s", out, pair)
	}
}

// quoteMsg quotes a message the way slog's text handler renders multi-word
// values, so assertions pin the exact contract text.
func quoteMsg(msg string) string {
	return fmt.Sprintf("%q", msg)
}

func TestExclusiveRunFree(t *testing.T) {
	t.Parallel()
	logger, buf := captureLogger()
	e := NewExclusive(t.TempDir(), WithLogger(logger))

	runs := 0
	out, err := e.Run(func() error {
		runs++
		return nil
	})
	if err != nil {
		t.Fatalf("Run err = %v, want nil", err)
	}
	if out != OutcomeRan {
		t.Errorf("Run outcome = %s, want ran", out)
	}
	if runs != 1 {
		t.Errorf("job ran %d times, want 1", runs)
	}
	if buf.Len() != 0 {
		t.Errorf("uncontended Run logged %q, want no output", buf.String())
	}
}

// TestExclusiveRunMissingDirOmitsPath pins the returned error's contract: a
// directory that cannot hold the lock file fails Run with an *Error that
// names the lock file and no path, its cause reduced to the errno.
func TestExclusiveRunMissingDirOmitsPath(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "run", "secrets", "tok3n-abc123", "cycle")
	out, err := NewExclusive(dir).Run(func() error { return nil })
	if err == nil {
		t.Fatal("Run under a missing directory err = nil, want an error")
	}
	if out != OutcomeNone {
		t.Errorf("Run outcome = %s, want none", out)
	}
	wantDerivedError(t, err, ExclusiveLockName, syscall.ENOENT, fs.ErrNotExist)
}

// TestExclusivePendingQueueErrorOmitsPath pins the same contract on the queue
// file: a queue file that cannot be opened fails Pending with an *Error that
// names the queue file and no path. A folder at the file's name refuses the
// open for root too.
func TestExclusivePendingQueueErrorOmitsPath(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "tok3n-abc123")
	if err := os.MkdirAll(filepath.Join(dir, ExclusiveQueueName), 0o700); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if _, err := NewExclusive(dir).Pending(); err == nil {
		t.Fatal("Pending with a folder at the queue file err = nil, want an error")
	} else {
		wantDerivedError(t, err, ExclusiveQueueName, syscall.EISDIR)
	}
}

func TestExclusiveRunJobErrorPassthrough(t *testing.T) {
	t.Parallel()
	const marker = "tok3n-abc123"
	jobErr := errors.New("cycle failed: " + marker)
	logger, buf := captureLogger()
	e := NewExclusive(t.TempDir(), WithLogger(logger))

	out, err := e.Run(func() error { return jobErr })
	if !errors.Is(err, jobErr) {
		t.Errorf("Run err = %v, want the job's own error", err)
	}
	if out != OutcomeRan {
		t.Errorf("Run outcome = %s, want ran (the job did run, and failed)", out)
	}
	// The callback's error is returned to the caller that supplied the
	// callback and to nobody else: a value inside it must not reach the log.
	if strings.Contains(buf.String(), marker) {
		t.Errorf("log = %q, must not render %q from the callback's own error", buf.String(), marker)
	}
}

func TestExclusiveRunQueuesWhileBusy(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	logger, buf := captureLogger()
	e := NewExclusive(dir, WithLogger(logger))

	holder, ok, err := TryLock(filepath.Join(dir, ExclusiveLockName))
	if err != nil || !ok {
		t.Fatalf("seed TryLock = (ok=%v, err=%v), want (true, nil)", ok, err)
	}

	runs := 0
	out, err := e.Run(func() error { runs++; return nil })
	if err != nil {
		t.Fatalf("busy Run err = %v, want nil", err)
	}
	if out != OutcomeQueued {
		t.Errorf("busy Run outcome = %s, want queued", out)
	}
	if runs != 0 {
		t.Errorf("job ran %d times while queued, want 0", runs)
	}
	assertLogged(t, buf, "cycle lock busy; queued rerun request")
	// The line reports the queue depth INCLUDING this request, so a requester
	// reading the log knows a run is owed to it.
	assertAttr(t, buf, "pending", "1")

	if pending, perr := e.Pending(); perr != nil || pending != 1 {
		t.Errorf("Pending = (%d, %v), want (1, nil)", pending, perr)
	}
	holder.Unlock()

	// The holder above was a bare lock, not an Exclusive runner, so the queued
	// request is orphaned demand: the next acquisition clears it (the run
	// about to start satisfies it) with the stale-marker warning, and runs
	// exactly once.
	buf.Reset()
	out, err = e.Run(func() error { runs++; return nil })
	if err != nil {
		t.Fatalf("post-release Run err = %v, want nil", err)
	}
	if out != OutcomeRan {
		t.Errorf("post-release Run outcome = %s, want ran (clear, not rerun)", out)
	}
	if runs != 1 {
		t.Errorf("job ran %d times, want exactly 1 (cleared marker must not rerun)", runs)
	}
	assertLogged(t, buf, "stale queued-run marker cleared at startup")
	if pending, perr := e.Pending(); perr != nil || pending != 0 {
		t.Errorf("Pending after clear = (%d, %v), want (0, nil)", pending, perr)
	}
}

func TestExclusiveDiscardAtCapacity(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	logger, buf := captureLogger()
	e := NewExclusive(dir, WithLogger(logger))

	holder, ok, err := TryLock(filepath.Join(dir, ExclusiveLockName))
	if err != nil || !ok {
		t.Fatalf("seed TryLock = (ok=%v, err=%v), want (true, nil)", ok, err)
	}
	defer holder.Unlock()

	if out, rerr := e.Run(failIfRun(t)); rerr != nil || out != OutcomeQueued {
		t.Fatalf("first busy Run = (%s, %v), want (queued, nil)", out, rerr)
	}
	out, rerr := e.Run(failIfRun(t))
	if rerr != nil || out != OutcomeDiscarded {
		t.Fatalf("second busy Run = (%s, %v), want (discarded, nil)", out, rerr)
	}
	assertLogged(t, buf, "cycle lock busy; rerun already queued; discarding request")

	if pending, perr := e.Pending(); perr != nil || pending != 1 {
		t.Errorf("Pending = (%d, %v), want (1, nil) (discard must not grow the queue)", pending, perr)
	}
}

// failIfRun returns a job that fails the test if executed.
func failIfRun(t *testing.T) func() error {
	t.Helper()
	return func() error {
		t.Error("job ran, want it not to run")
		return nil
	}
}

func TestExclusiveConsumeLoop(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	logger, buf := captureLogger()
	e := NewExclusive(dir, WithLogger(logger))
	requester := NewExclusive(dir, WithLogger(logger))

	runs := 0
	out, err := e.Run(func() error {
		runs++
		if runs == 1 {
			// A request arriving mid-run queues (capacity 1) and is executed
			// by this runner's consume loop right after the current run.
			qOut, qErr := requester.Run(failIfRun(t))
			if qErr != nil || qOut != OutcomeQueued {
				t.Errorf("mid-run Run = (%s, %v), want (queued, nil)", qOut, qErr)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Run err = %v, want nil", err)
	}
	if out != OutcomeRanQueued {
		t.Errorf("Run outcome = %s, want ran-queued", out)
	}
	if runs != 2 {
		t.Errorf("job ran %d times, want 2 (initial + one queued rerun)", runs)
	}
	assertLogged(t, buf, "running queued cycle request")
	assertAttr(t, buf, "attempt", "1")
	if pending, perr := e.Pending(); perr != nil || pending != 0 {
		t.Errorf("Pending after drain = (%d, %v), want (0, nil)", pending, perr)
	}
}

func TestExclusiveQueueCapacity(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	e := NewExclusive(dir, WithLogger(silentLogger()), WithQueueCapacity(3))
	requester := NewExclusive(dir, WithLogger(silentLogger()), WithQueueCapacity(3))

	runs := 0
	out, err := e.Run(func() error {
		runs++
		if runs == 1 {
			// Two mid-run requests both fit in the capacity-3 queue and each
			// gets its own rerun.
			for i := range 2 {
				qOut, qErr := requester.Run(failIfRun(t))
				if qErr != nil || qOut != OutcomeQueued {
					t.Errorf("mid-run request %d = (%s, %v), want (queued, nil)", i, qOut, qErr)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Run err = %v, want nil", err)
	}
	if out != OutcomeRanQueued {
		t.Errorf("Run outcome = %s, want ran-queued", out)
	}
	if runs != 3 {
		t.Errorf("job ran %d times, want 3 (initial + two queued reruns)", runs)
	}
}

func TestExclusiveQueueCapacityDiscardBound(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	e := NewExclusive(dir, WithLogger(silentLogger()), WithQueueCapacity(2))

	holder, ok, err := TryLock(filepath.Join(dir, ExclusiveLockName))
	if err != nil || !ok {
		t.Fatalf("seed TryLock = (ok=%v, err=%v), want (true, nil)", ok, err)
	}
	defer holder.Unlock()

	wantOutcomes := []Outcome{OutcomeQueued, OutcomeQueued, OutcomeDiscarded, OutcomeDiscarded}
	for i, want := range wantOutcomes {
		out, rerr := e.Run(failIfRun(t))
		if rerr != nil || out != want {
			t.Errorf("busy Run %d = (%s, %v), want (%s, nil)", i, out, rerr, want)
		}
	}
	if pending, perr := e.Pending(); perr != nil || pending != 2 {
		t.Errorf("Pending = (%d, %v), want (2, nil)", pending, perr)
	}
}

func TestExclusiveCapacityBelowOneClampsToOne(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	e := NewExclusive(dir, WithLogger(silentLogger()), WithQueueCapacity(0))

	holder, ok, err := TryLock(filepath.Join(dir, ExclusiveLockName))
	if err != nil || !ok {
		t.Fatalf("seed TryLock = (ok=%v, err=%v), want (true, nil)", ok, err)
	}
	defer holder.Unlock()

	if out, rerr := e.Run(failIfRun(t)); rerr != nil || out != OutcomeQueued {
		t.Errorf("first busy Run = (%s, %v), want (queued, nil) (capacity clamps to 1)", out, rerr)
	}
	if out, rerr := e.Run(failIfRun(t)); rerr != nil || out != OutcomeDiscarded {
		t.Errorf("second busy Run = (%s, %v), want (discarded, nil)", out, rerr)
	}
}

// TestExclusiveZeroValueQueuesLikeConstructed pins the zero-value contract on
// the method path: an Exclusive whose capacity was never set (built as a
// composite literal rather than through NewExclusive) queues exactly like
// NewExclusive's single-slot default — one request queues, the next discards —
// instead of silently discarding everything against a capacity of 0. Only
// dir and logger are populated; they locate the files and silence the test,
// while capacity stays the zero value under test.
func TestExclusiveZeroValueQueuesLikeConstructed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	e := &Exclusive{dir: dir, logger: silentLogger()}

	holder, ok, err := TryLock(filepath.Join(dir, ExclusiveLockName))
	if err != nil || !ok {
		t.Fatalf("seed TryLock = (ok=%v, err=%v), want (true, nil)", ok, err)
	}
	defer holder.Unlock()

	if out, rerr := e.Run(failIfRun(t)); rerr != nil || out != OutcomeQueued {
		t.Errorf("first busy Run = (%s, %v), want (queued, nil) (zero capacity must default to 1)", out, rerr)
	}
	if out, rerr := e.Run(failIfRun(t)); rerr != nil || out != OutcomeDiscarded {
		t.Errorf("second busy Run = (%s, %v), want (discarded, nil)", out, rerr)
	}
	if pending, perr := e.Pending(); perr != nil || pending != 1 {
		t.Errorf("Pending = (%d, %v), want (1, nil)", pending, perr)
	}
}

// TestExclusiveQueueCapacityIsLastWins pins the shared option convention on
// WithQueueCapacity: repeated applications resolve to the last value, so a
// composition root narrowing a wider default really gets the narrow queue.
func TestExclusiveQueueCapacityIsLastWins(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	e := NewExclusive(dir, WithLogger(silentLogger()), WithQueueCapacity(3), WithQueueCapacity(1))

	holder, ok, err := TryLock(filepath.Join(dir, ExclusiveLockName))
	if err != nil || !ok {
		t.Fatalf("seed TryLock = (ok=%v, err=%v), want (true, nil)", ok, err)
	}
	defer holder.Unlock()

	if out, rerr := e.Run(failIfRun(t)); rerr != nil || out != OutcomeQueued {
		t.Errorf("first busy Run = (%s, %v), want (queued, nil)", out, rerr)
	}
	if out, rerr := e.Run(failIfRun(t)); rerr != nil || out != OutcomeDiscarded {
		t.Errorf("second busy Run = (%s, %v), want (discarded, nil) (the later capacity of 1 must win)", out, rerr)
	}
}

func TestExclusiveRunOrSkipBusy(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	logger, buf := captureLogger()
	e := NewExclusive(dir, WithLogger(logger))

	holder, ok, err := TryLock(filepath.Join(dir, ExclusiveLockName))
	if err != nil || !ok {
		t.Fatalf("seed TryLock = (ok=%v, err=%v), want (true, nil)", ok, err)
	}
	defer holder.Unlock()

	out, err := e.RunOrSkip(failIfRun(t))
	if err != nil {
		t.Fatalf("busy RunOrSkip err = %v, want nil", err)
	}
	if out != OutcomeSkipped {
		t.Errorf("busy RunOrSkip outcome = %s, want skipped", out)
	}
	assertLogged(t, buf, "cycle lock busy; skipping tick")

	// Skip mode never queues: the tick is dropped, not recorded.
	if pending, perr := e.Pending(); perr != nil || pending != 0 {
		t.Errorf("Pending after skip = (%d, %v), want (0, nil)", pending, perr)
	}
}

func TestExclusiveRunOrSkipFree(t *testing.T) {
	t.Parallel()
	e := NewExclusive(t.TempDir(), WithLogger(silentLogger()))
	runs := 0
	out, err := e.RunOrSkip(func() error { runs++; return nil })
	if err != nil || out != OutcomeRan || runs != 1 {
		t.Errorf("free RunOrSkip = (%s, %v) with %d runs, want (ran, nil) with 1", out, err, runs)
	}
}

// TestExclusiveRunOrSkipMissingDirOmitsPath pins the lock failure of skip
// mode: the error names the lock file, keeps the errno and drops the path.
func TestExclusiveRunOrSkipMissingDirOmitsPath(t *testing.T) {
	t.Parallel()
	e := NewExclusive(filepath.Join(t.TempDir(), "tok3n-abc123", "gone"), WithLogger(silentLogger()))
	out, err := e.RunOrSkip(failIfRun(t))
	if err == nil {
		t.Fatalf("RunOrSkip in a missing directory = (%s, nil), want an error", out)
	}
	wantDerivedError(t, err, ExclusiveLockName, syscall.ENOENT, fs.ErrNotExist)
}

func TestExclusiveRunOrSkipDrainsQueue(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	logger, buf := captureLogger()
	e := NewExclusive(dir, WithLogger(logger))
	requester := NewExclusive(dir, WithLogger(logger))

	runs := 0
	out, err := e.RunOrSkip(func() error {
		runs++
		if runs == 1 {
			if qOut, qErr := requester.Run(failIfRun(t)); qErr != nil || qOut != OutcomeQueued {
				t.Errorf("mid-tick Run = (%s, %v), want (queued, nil)", qOut, qErr)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("RunOrSkip err = %v, want nil", err)
	}
	if out != OutcomeRanQueued {
		t.Errorf("RunOrSkip outcome = %s, want ran-queued (ticks execute queued demand too)", out)
	}
	if runs != 2 {
		t.Errorf("job ran %d times, want 2", runs)
	}
	assertLogged(t, buf, "running queued cycle request")
}

func TestExclusiveGateClosedSkipsRun(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	logger, buf := captureLogger()
	// Seed a queued request: the gated call must not consume it (the run it
	// is owed never starts) and must not clear it as stale.
	if err := os.WriteFile(filepath.Join(dir, ExclusiveQueueName), []byte("1\n"), 0o644); err != nil {
		t.Fatalf("seeding queue counter: %v", err)
	}
	e := NewExclusive(dir, WithLogger(logger), WithGate(func() bool { return false }))

	out, err := e.Run(failIfRun(t))
	if err != nil {
		t.Fatalf("gated Run err = %v, want nil", err)
	}
	if out != OutcomeGated {
		t.Errorf("gated Run outcome = %s, want gated", out)
	}
	assertLogged(t, buf, "cycle gate closed; skipping run")
	assertNotLogged(t, buf, "stale queued-run marker cleared at startup")
	if pending, perr := e.Pending(); perr != nil || pending != 1 {
		t.Errorf("Pending after gated run = (%d, %v), want (1, nil)", pending, perr)
	}

	// RunOrSkip honours the gate identically, and the lock is released (a
	// follow-up ungated runner acquires it and clears the seeded demand).
	if out, serr := e.RunOrSkip(failIfRun(t)); serr != nil || out != OutcomeGated {
		t.Errorf("gated RunOrSkip = (%s, %v), want (gated, nil)", out, serr)
	}
	open := NewExclusive(dir, WithLogger(silentLogger()))
	runs := 0
	if out, rerr := open.Run(func() error { runs++; return nil }); rerr != nil || out != OutcomeRan || runs != 1 {
		t.Errorf("ungated Run after gated calls = (%s, %v) with %d runs, want (ran, nil) with 1", out, rerr, runs)
	}
}

func TestExclusiveGateClosureDefersQueuedDemand(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	logger, buf := captureLogger()
	var gateOpen atomic.Bool
	gateOpen.Store(true)
	e := NewExclusive(dir, WithLogger(logger), WithGate(gateOpen.Load))
	requester := NewExclusive(dir, WithLogger(silentLogger()))

	runs := 0
	out, err := e.Run(func() error {
		runs++
		if qOut, qErr := requester.Run(failIfRun(t)); qErr != nil || qOut != OutcomeQueued {
			t.Errorf("mid-run Run = (%s, %v), want (queued, nil)", qOut, qErr)
		}
		gateOpen.Store(false) // shutdown lands during the pass
		return nil
	})
	if err != nil {
		t.Fatalf("Run err = %v, want nil", err)
	}
	if out != OutcomeRan {
		t.Errorf("Run outcome = %s, want ran (the queued rerun must not execute)", out)
	}
	if runs != 1 {
		t.Errorf("job ran %d times, want 1 (gate closed before the rerun)", runs)
	}
	assertLogged(t, buf, "cycle gate closed; deferring queued demand")
	if pending, perr := e.Pending(); perr != nil || pending != 1 {
		t.Errorf("Pending = (%d, %v), want (1, nil) (deferred demand must survive)", pending, perr)
	}
}

func TestExclusiveRerunCapDefersDemand(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	logger, buf := captureLogger()
	e := NewExclusive(dir, WithLogger(logger))
	requester := NewExclusive(dir, WithLogger(logger))

	// The job re-queues demand on every run (a relentless trigger source):
	// without the cap the holder would rerun forever. It must execute the
	// initial run plus exactly maxCoalescedReruns reruns, then retire with the
	// residual request deferred in the counter file.
	runs := 0
	out, err := e.Run(func() error {
		runs++
		if runs <= 1+maxCoalescedReruns {
			if qOut, qErr := requester.Run(failIfRun(t)); qErr != nil || qOut != OutcomeQueued {
				t.Errorf("mid-run request at run %d = (%s, %v), want (queued, nil)", runs, qOut, qErr)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Run err = %v, want nil", err)
	}
	if out != OutcomeRanQueued {
		t.Errorf("Run outcome = %s, want ran-queued", out)
	}
	if want := 1 + maxCoalescedReruns; runs != want {
		t.Errorf("job ran %d times, want %d (initial + capped reruns)", runs, want)
	}
	assertLogged(t, buf, "rerun cap reached; deferring queued demand")
	if pending, perr := e.Pending(); perr != nil || pending != 1 {
		t.Errorf("Pending after cap = (%d, %v), want (1, nil) (deferred demand must survive)", pending, perr)
	}

	// The deferred demand is satisfied by the next acquisition: it clears the
	// counter (the run about to start covers it) and runs exactly once.
	buf.Reset()
	postRuns := 0
	out, err = e.Run(func() error { postRuns++; return nil })
	if err != nil {
		t.Fatalf("post-cap Run err = %v, want nil", err)
	}
	if out != OutcomeRan || postRuns != 1 {
		t.Errorf("post-cap Run = (%s, %d runs), want (ran, 1)", out, postRuns)
	}
	assertLogged(t, buf, "stale queued-run marker cleared at startup")
	if pending, perr := e.Pending(); perr != nil || pending != 0 {
		t.Errorf("Pending after post-cap run = (%d, %v), want (0, nil)", pending, perr)
	}
}

func TestExclusiveGarbageCounterParsesAsZero(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	logger, buf := captureLogger()
	if err := os.WriteFile(filepath.Join(dir, ExclusiveQueueName), []byte("banana\n"), 0o644); err != nil {
		t.Fatalf("seeding garbage counter: %v", err)
	}

	e := NewExclusive(dir, WithLogger(logger))
	runs := 0
	out, err := e.Run(func() error { runs++; return nil })
	if err != nil || out != OutcomeRan || runs != 1 {
		t.Errorf("Run over garbage counter = (%s, %v) with %d runs, want (ran, nil) with 1", out, err, runs)
	}
	// Garbage parses as zero pending, so no stale-marker warning fires.
	assertNotLogged(t, buf, "stale queued-run marker cleared at startup")
}

func TestExclusiveJobErrorsJoinedAcrossReruns(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	e := NewExclusive(dir, WithLogger(silentLogger()))
	requester := NewExclusive(dir, WithLogger(silentLogger()))

	firstErr := errors.New("initial cycle failed")
	rerunErr := errors.New("queued rerun failed")
	runs := 0
	out, err := e.Run(func() error {
		runs++
		if runs == 1 {
			if qOut, qErr := requester.Run(failIfRun(t)); qErr != nil || qOut != OutcomeQueued {
				t.Errorf("mid-run Run = (%s, %v), want (queued, nil)", qOut, qErr)
			}
			return firstErr
		}
		return rerunErr
	})
	if out != OutcomeRanQueued {
		t.Errorf("Run outcome = %s, want ran-queued", out)
	}
	if !errors.Is(err, firstErr) || !errors.Is(err, rerunErr) {
		t.Errorf("Run err = %v, want both the initial and the rerun error joined", err)
	}
}

func TestExclusiveInfraError(t *testing.T) {
	t.Parallel()
	// A directory that does not exist makes the lock file uncreatable.
	e := NewExclusive(filepath.Join(t.TempDir(), "missing-dir"), WithLogger(silentLogger()))

	out, err := e.Run(failIfRun(t))
	if err == nil {
		t.Error("Run on an uncreatable dir err = nil, want an error")
	}
	if out != OutcomeNone {
		t.Errorf("Run outcome = %s, want none (nothing ran, nothing queued)", out)
	}

	out, err = e.RunOrSkip(failIfRun(t))
	if err == nil {
		t.Error("RunOrSkip on an uncreatable dir err = nil, want an error")
	}
	if out != OutcomeNone {
		t.Errorf("RunOrSkip outcome = %s, want none", out)
	}
}

// TestExclusiveReportsAcquisitionQueueError pins the counter-failure half of
// Run's error contract at the acquisition step: the lock was won, so the job
// runs, and the queue infrastructure failure is reported alongside it instead
// of being swallowed into a clean return.
//
// The fixture puts a directory where the counter file belongs, so every
// counter transaction fails with EISDIR, and the job clears it again. The
// acquisition step is then the only step that failed, which is what makes the
// assertion falsifiable: a later failure would keep the error non-nil on its
// own.
func TestExclusiveReportsAcquisitionQueueError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	blocked := filepath.Join(dir, ExclusiveQueueName)
	if err := os.Mkdir(blocked, 0o750); err != nil {
		t.Fatalf("blocking the counter path: %v", err)
	}
	e := NewExclusive(dir, WithLogger(silentLogger()))

	runs := 0
	out, err := e.Run(func() error {
		runs++
		if rmErr := os.Remove(blocked); rmErr != nil {
			t.Errorf("unblocking the counter path: %v", rmErr)
		}
		return nil
	})
	if err == nil {
		t.Error("Run err = nil, want the acquisition step's counter failure reported")
	}
	if out != OutcomeRan {
		t.Errorf("Run outcome = %s, want ran (the job did run)", out)
	}
	if runs != 1 {
		t.Errorf("job ran %d times, want 1", runs)
	}
}

// TestExclusiveReportsPostRunQueueError pins the same contract for the
// post-release re-check: a counter failure discovered only after the job
// finished still reaches the caller. Each of the first maxCoalescedReruns
// runs queues a rerun, so the holder spends its budget, and the last run
// blocks the counter path. Past the budget no claim touches the counter, so
// the re-check is the only step that reads it after the job blocked the path.
func TestExclusiveReportsPostRunQueueError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	counter := filepath.Join(dir, ExclusiveQueueName)
	e := NewExclusive(dir, WithLogger(silentLogger()))
	requester := NewExclusive(dir, WithLogger(silentLogger()))

	runs := 0
	out, err := e.Run(func() error {
		runs++
		if runs <= maxCoalescedReruns {
			if qOut, qErr := requester.Run(failIfRun(t)); qErr != nil || qOut != OutcomeQueued {
				t.Errorf("mid-run request at run %d = (%s, %v), want (queued, nil)", runs, qOut, qErr)
			}
			return nil
		}
		if rmErr := os.Remove(counter); rmErr != nil {
			t.Errorf("removing the counter file: %v", rmErr)
		}
		if mkErr := os.Mkdir(counter, 0o750); mkErr != nil {
			t.Errorf("blocking the counter path: %v", mkErr)
		}
		return nil
	})
	if err == nil {
		t.Error("Run err = nil, want the post-release re-check's counter failure reported")
	}
	if out != OutcomeRanQueued {
		t.Errorf("Run outcome = %s, want ran-queued", out)
	}
	if want := 1 + maxCoalescedReruns; runs != want {
		t.Errorf("job ran %d times, want %d (initial + capped reruns)", runs, want)
	}
}

// TestExclusiveRerunCounterFailureEndsStretch pins the rerun step's failure
// rule: a counter failure after a run ends the held stretch instead of
// starting the job again, and the failure reaches the caller.
func TestExclusiveRerunCounterFailureEndsStretch(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	counter := filepath.Join(dir, ExclusiveQueueName)
	e := NewExclusive(dir, WithLogger(silentLogger()))

	runs := 0
	out, err := e.Run(func() error {
		runs++
		if rmErr := os.Remove(counter); rmErr != nil {
			t.Errorf("removing the counter file: %v", rmErr)
		}
		if mkErr := os.Mkdir(counter, 0o750); mkErr != nil {
			t.Errorf("blocking the counter path: %v", mkErr)
		}
		return nil
	})
	if err == nil {
		t.Error("Run err = nil, want the rerun step's counter failure reported")
	}
	if out != OutcomeRan || runs != 1 {
		t.Errorf("Run = (%s, %d runs), want (ran, 1 run)", out, runs)
	}
}

// TestExclusiveNilLoggerUsesDefault pins the nil-logger fallback. It swaps
// slog.Default() globally, so it must NOT call t.Parallel().
func TestExclusiveNilLoggerUsesDefault(t *testing.T) {
	var buf bytes.Buffer
	// SetDefault also points the log package at the installed handler and SKIPS
	// that redirect for slog's own default handler, so restoring slog alone
	// leaves log writing into buf; slog goes back first, because reinstalling a
	// non-default handler re-runs the redirect.
	prev, prevWriter, prevFlags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() {
		slog.SetDefault(prev)
		log.SetOutput(prevWriter)
		log.SetFlags(prevFlags)
	})

	dir := t.TempDir()
	holder, ok, err := TryLock(filepath.Join(dir, ExclusiveLockName))
	if err != nil || !ok {
		t.Fatalf("seed TryLock = (ok=%v, err=%v), want (true, nil)", ok, err)
	}
	defer holder.Unlock()

	e := NewExclusive(dir)
	if out, serr := e.RunOrSkip(failIfRun(t)); serr != nil || out != OutcomeSkipped {
		t.Fatalf("RunOrSkip = (%s, %v), want (skipped, nil)", out, serr)
	}
	assertLogged(t, &buf, "cycle lock busy; skipping tick")
}

func TestExclusiveNoOverlapHammer(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	var inFlight, overlaps, executions atomic.Int32
	job := func() error {
		if inFlight.Add(1) != 1 {
			overlaps.Add(1)
		}
		executions.Add(1)
		time.Sleep(200 * time.Microsecond)
		inFlight.Add(-1)
		return nil
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			e := NewExclusive(dir, WithLogger(silentLogger()), WithQueueCapacity(2))
			for range 25 {
				if _, err := e.Run(job); err != nil {
					t.Errorf("hammer Run err = %v, want nil", err)
				}
			}
		})
	}
	wg.Wait()

	if got := overlaps.Load(); got != 0 {
		t.Errorf("observed %d overlapping executions, want 0 (mutual exclusion)", got)
	}
	if got := executions.Load(); got < 1 {
		t.Errorf("executions = %d, want at least 1", got)
	}
	// Queued demand is consumed by reruns and handoffs up to each holder's
	// rerun cap; a holder retiring at the cap may defer residue, which the
	// next acquisition clears (the run that starts then satisfies it). One
	// final run therefore leaves the counter at zero.
	e := NewExclusive(dir, WithLogger(silentLogger()))
	if _, err := e.Run(func() error { return nil }); err != nil {
		t.Fatalf("final drain Run err = %v, want nil", err)
	}
	if pending, err := e.Pending(); err != nil || pending != 0 {
		t.Errorf("Pending after drain = (%d, %v), want (0, nil)", pending, err)
	}
}

// TestExclusiveCrashHelper is the child half of the crash-release test: it
// acquires the cycle lock, prints HELD, and sleeps until killed. It only runs
// when re-executed by TestExclusiveCrashReleasesLock with the env marker set.
func TestExclusiveCrashHelper(t *testing.T) {
	if os.Getenv("SCHEDULER_EXCLUSIVE_CRASH_HELPER") != "1" {
		t.Skip("helper process for TestExclusiveCrashReleasesLock")
	}
	lock, ok, err := TryLock(filepath.Join(os.Getenv("SCHEDULER_EXCLUSIVE_CRASH_DIR"), ExclusiveLockName))
	if err != nil || !ok {
		fmt.Println("ACQUIRE-FAILED")
		return
	}
	defer lock.Unlock() // never reached: the parent SIGKILLs this process
	fmt.Println("HELD")
	time.Sleep(time.Minute)
}

func TestExclusiveCrashReleasesLock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	// Re-exec this test binary as a lock-holding child, then SIGKILL it: the
	// kernel must release the flock with the process, so a crashed run can
	// never wedge the scheduler (no stale-lock cleanup logic exists by design).
	cmd := exec.Command(os.Args[0], "-test.run=^TestExclusiveCrashHelper$", "-test.v") // #nosec G204 -- re-executes this test binary
	cmd.Env = append(os.Environ(),
		"SCHEDULER_EXCLUSIVE_CRASH_HELPER=1",
		"SCHEDULER_EXCLUSIVE_CRASH_DIR="+dir,
		childGORACE())
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting helper: %v", err)
	}

	held := false
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		if strings.Contains(scanner.Text(), "HELD") {
			held = true
			break
		}
		if strings.Contains(scanner.Text(), "ACQUIRE-FAILED") {
			break
		}
	}
	if !held {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatal("helper never reported holding the lock")
	}

	if _, ok, terr := TryLock(filepath.Join(dir, ExclusiveLockName)); terr != nil || ok {
		t.Errorf("TryLock while helper holds = (ok=%v, err=%v), want (false, nil)", ok, terr)
	}

	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("killing helper: %v", err)
	}
	_ = cmd.Wait()

	lock, ok, err := TryLock(filepath.Join(dir, ExclusiveLockName))
	if err != nil || !ok {
		t.Fatalf("TryLock after helper death = (ok=%v, err=%v), want (true, nil) (flock must die with the process)", ok, err)
	}
	lock.Unlock()
}

func TestOutcomeString(t *testing.T) {
	t.Parallel()
	cases := map[Outcome]string{
		OutcomeNone:      "none",
		OutcomeRan:       "ran",
		OutcomeRanQueued: "ran-queued",
		OutcomeQueued:    "queued",
		OutcomeDiscarded: "discarded",
		OutcomeSkipped:   "skipped",
		OutcomeGated:     "gated",
		Outcome(99):      "unknown",
	}
	for outcome, want := range cases {
		if got := outcome.String(); got != want {
			t.Errorf("Outcome(%d).String() = %q, want %q", int(outcome), got, want)
		}
	}
}

// recovered runs f and answers the value it panicked with, nil if none.
func recovered(f func()) (v any) {
	defer func() { v = recover() }()
	f()
	return nil
}

// TestExclusivePanicReleasesLock pins the unwind: a panic in the job or in
// the gate releases the cycle lock before it reaches the caller, so the next
// run is not refused, and every request not yet run stays queued.
func TestExclusivePanicReleasesLock(t *testing.T) {
	t.Parallel()
	t.Run("job", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		e := NewExclusive(dir, WithLogger(silentLogger()))
		requester := NewExclusive(dir, WithLogger(silentLogger()))
		v := recovered(func() {
			_, _ = e.Run(func() error {
				if out, err := requester.Run(failIfRun(t)); err != nil || out != OutcomeQueued {
					t.Errorf("mid-run request = (%s, %v), want (queued, nil)", out, err)
				}
				panic("job")
			})
		})
		if v != "job" {
			t.Errorf("recovered %v, want the job's panic", v)
		}
		wantFreeWith(t, dir, 1)
	})
	t.Run("gate", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ExclusiveQueueName), []byte("1\n"), 0o644); err != nil {
			t.Fatalf("seeding queue counter: %v", err)
		}
		e := NewExclusive(dir, WithLogger(silentLogger()), WithGate(func() bool { panic("gate") }))
		v := recovered(func() { _, _ = e.Run(failIfRun(t)) })
		if v != "gate" {
			t.Errorf("recovered %v, want the gate's panic", v)
		}
		wantFreeWith(t, dir, 1)
	})
}

// wantFreeWith fails the test unless dir's counter holds pending requests
// and the cycle lock is free: a fresh runner acquires it and runs once.
func wantFreeWith(t *testing.T, dir string, pending int) {
	t.Helper()
	open := NewExclusive(dir, WithLogger(silentLogger()))
	if got, err := open.Pending(); err != nil || got != pending {
		t.Errorf("Pending after the panic = (%d, %v), want (%d, nil)", got, err, pending)
	}
	runs := 0
	if out, err := open.Run(func() error { runs++; return nil }); err != nil || out != OutcomeRan || runs != 1 {
		t.Errorf("Run after the panic = (%s, %v) with %d runs, want (ran, nil) with 1", out, err, runs)
	}
}

// TestExclusiveGateClosedDuringCounterWait pins the order of a start
// decision: the gate is consulted after the counter step, which can wait on
// another process, so a gate that closes while the runner waits for the
// counter file still stops the run, and the request stays queued.
func TestExclusiveGateClosedDuringCounterWait(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	counter := filepath.Join(dir, ExclusiveQueueName)
	if err := os.WriteFile(counter, []byte("1\n"), 0o644); err != nil {
		t.Fatalf("seeding queue counter: %v", err)
	}
	var open atomic.Bool
	open.Store(true)
	e := NewExclusive(dir, WithLogger(silentLogger()), WithGate(open.Load))

	holding, release := make(chan struct{}), make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseOnce)
	held := make(chan error, 1)
	go func() {
		_, err := NewSlotFile(counter).Mutate(func(cur []byte) []byte {
			close(holding)
			<-release
			return cur
		})
		held <- err
	}()
	<-holding

	type result struct {
		err error
		out Outcome
	}
	done := make(chan result, 1)
	go func() {
		out, err := e.Run(failIfRun(t))
		done <- result{err: err, out: out}
	}()
	// The runner holds the cycle lock once its holder line is written; its
	// counter step then waits on the transaction held above.
	lockPath := filepath.Join(dir, ExclusiveLockName)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		if _, known := ReadHolder(lockPath); known {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the runner never took the cycle lock")
		}
	}
	open.Store(false)
	releaseOnce()
	if err := <-held; err != nil {
		t.Fatalf("holding the counter: %v", err)
	}
	if r := <-done; r.err != nil || r.out != OutcomeGated {
		t.Errorf("Run = (%s, %v), want (gated, nil)", r.out, r.err)
	}
	if pending, err := e.Pending(); err != nil || pending != 1 {
		t.Errorf("Pending = (%d, %v), want (1, nil) (the refused start gives its request back)", pending, err)
	}
}

// TestExclusiveClaim pins each start kind's counter step and decision.
func TestExclusiveClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		counter string
		kind    startKind
		budget  int
		after   int
		closed  bool
		start   bool
	}{
		{name: "fresh clears stale demand", kind: startFresh, counter: "1\n", budget: 8, start: true},
		{name: "fresh on an empty counter", kind: startFresh, budget: 8, start: true},
		{name: "reprobe takes its request", kind: startReprobe, counter: "1\n", budget: 8, start: true},
		{name: "reprobe onto a served request", kind: startReprobe, budget: 8},
		{name: "handoff takes one request", kind: startHandoff, counter: "1\n", budget: 8, start: true},
		{name: "handoff onto an empty counter", kind: startHandoff, budget: 8},
		{name: "rerun takes one request", kind: startRerun, counter: "2\n", budget: 8, after: 1, start: true},
		{name: "rerun past the budget", kind: startRerun, counter: "1\n", after: 1},
		{name: "gate refuses fresh", kind: startFresh, counter: "1\n", budget: 8, after: 1, closed: true},
		{name: "gate refuses reprobe", kind: startReprobe, counter: "1\n", budget: 8, after: 1, closed: true},
		{name: "gate refuses handoff", kind: startHandoff, counter: "1\n", budget: 8, after: 1, closed: true},
		{name: "gate refuses rerun", kind: startRerun, counter: "2\n", budget: 8, after: 2, closed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, ExclusiveQueueName), []byte(tc.counter), 0o644); err != nil {
				t.Fatalf("seeding queue counter: %v", err)
			}
			// A capacity above the counter shows that a refused start gives
			// back only what it took.
			e := NewExclusive(dir, WithLogger(silentLogger()), WithQueueCapacity(3),
				WithGate(func() bool { return !tc.closed }))
			st := &runState{budget: tc.budget}
			start, gated, err := e.claim(tc.kind, st)
			if err != nil || start != tc.start || gated != tc.closed {
				t.Errorf("claim = (start %v, gated %v, %v), want (start %v, gated %v, nil)", start, gated, err, tc.start, tc.closed)
			}
			if pending, perr := e.Pending(); perr != nil || pending != tc.after {
				t.Errorf("Pending after claim = (%d, %v), want (%d, nil)", pending, perr, tc.after)
			}
			wantRuns, wantBudget := 0, tc.budget
			if start {
				wantRuns = 1
				if tc.kind == startHandoff || tc.kind == startRerun {
					wantBudget--
				}
			}
			if st.runs != wantRuns || st.budget != wantBudget {
				t.Errorf("state after claim = (runs %d, budget %d), want (%d, %d)", st.runs, st.budget, wantRuns, wantBudget)
			}
		})
	}
}

// TestExclusiveReprobeOntoServedRequest pins the re-probe half of the queue
// contract: a requester that wins the lock on its re-probe but finds the
// counter empty, because the runner that released the lock already ran its
// request, answers OutcomeQueued, runs nothing and releases the lock.
func TestExclusiveReprobeOntoServedRequest(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	e := NewExclusive(dir, WithLogger(silentLogger()))
	lock, ok, err := e.tryLock()
	if err != nil || !ok {
		t.Fatalf("tryLock = (%v, %v), want (true, nil)", ok, err)
	}
	if out, err := e.runHolding(lock, startReprobe, failIfRun(t)); err != nil || out != OutcomeQueued {
		t.Errorf("runHolding = (%s, %v), want (queued, nil)", out, err)
	}
	wantFreeWith(t, dir, 0)
}
