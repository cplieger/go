package scheduler

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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
	// A later value below 1 wins too, as the clamp to 1.
	for _, last := range []int{1, 0} {
		t.Run(strconv.Itoa(last), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			e := NewExclusive(dir, WithLogger(silentLogger()), WithQueueCapacity(3), WithQueueCapacity(last))

			holder, ok, err := TryLock(filepath.Join(dir, ExclusiveLockName))
			if err != nil || !ok {
				t.Fatalf("seed TryLock = (ok=%v, err=%v), want (true, nil)", ok, err)
			}
			defer holder.Unlock()

			if out, rerr := e.Run(failIfRun(t)); rerr != nil || out != OutcomeQueued {
				t.Errorf("first busy Run = (%s, %v), want (queued, nil)", out, rerr)
			}
			if out, rerr := e.Run(failIfRun(t)); rerr != nil || out != OutcomeDiscarded {
				t.Errorf("second busy Run = (%s, %v), want (discarded, nil) (the later capacity must win)", out, rerr)
			}
		})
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

// closedGate returns a gate channel that is already closed.
func closedGate() <-chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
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
	e := NewExclusive(dir, WithLogger(logger), WithGate(closedGate()))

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
	gate := make(chan struct{})
	e := NewExclusive(dir, WithLogger(logger), WithGate(gate))
	requester := NewExclusive(dir, WithLogger(silentLogger()))

	runs := 0
	out, err := e.Run(func() error {
		runs++
		if qOut, qErr := requester.Run(failIfRun(t)); qErr != nil || qOut != OutcomeQueued {
			t.Errorf("mid-run Run = (%s, %v), want (queued, nil)", qOut, qErr)
		}
		close(gate) // shutdown lands during the pass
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
	// A count without its newline is a torn write, such as "1" left of "10\n".
	for _, raw := range []string{"banana\n", "1"} {
		t.Run(raw, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			logger, buf := captureLogger()
			if err := os.WriteFile(filepath.Join(dir, ExclusiveQueueName), []byte(raw), 0o644); err != nil {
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
		})
	}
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
// Run's error contract at the acquisition step: with the counter unusable the
// decision rests on the lock alone, so the job runs and the counter failure
// is reported beside it. A directory sits where the counter file belongs, so
// every counter transaction fails with EISDIR until the job clears it; the
// acquisition step is then the only step that failed, which makes the
// assertion falsifiable.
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

// TestExclusiveReportsPostRunQueueError pins the same contract for the final
// check after the job: a counter failure met there still reaches the caller,
// and the call ends without another run. The job blocks the counter path, so
// that check is the only step after the job that fails.
func TestExclusiveReportsPostRunQueueError(t *testing.T) {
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
		t.Error("Run err = nil, want the final check's counter failure reported")
	}
	if out != OutcomeRan || runs != 1 {
		t.Errorf("Run = (%s, %d runs), want (ran, 1 run)", out, runs)
	}
	l, ok, lerr := TryLock(filepath.Join(dir, ExclusiveLockName))
	if lerr != nil || !ok {
		t.Fatalf("TryLock after the failed check = (ok=%v, err=%v), want the lock released", ok, lerr)
	}
	l.Unlock()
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

// onLog is a log handler that calls f with each record, from inside the
// logging call.
type onLog struct {
	slog.Handler
	f func(slog.Record)
}

func (h onLog) Handle(_ context.Context, r slog.Record) error {
	h.f(r)
	return nil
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

func TestExclusivePanicReleasesLock(t *testing.T) {
	t.Parallel()
	queueOne := func(t *testing.T, dir string) {
		t.Helper()
		requester := NewExclusive(dir, WithLogger(silentLogger()))
		if out, err := requester.Run(failIfRun(t)); err != nil || out != OutcomeQueued {
			t.Errorf("mid-run request = (%s, %v), want (queued, nil)", out, err)
		}
	}
	t.Run("job", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		e := NewExclusive(dir, WithLogger(silentLogger()))
		v := recovered(func() {
			_, _ = e.Run(func() error { queueOne(t, dir); panic("job") })
		})
		if v != "job" {
			t.Errorf("recovered %v, want the job's panic", v)
		}
		wantFreeWith(t, dir, 1)
	})
	t.Run("job with nothing queued", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		e := NewExclusive(dir, WithLogger(silentLogger()))
		if v := recovered(func() { _, _ = e.Run(func() error { panic("job") }) }); v != "job" {
			t.Errorf("recovered %v, want the job's panic", v)
		}
		wantFreeWith(t, dir, 0)
	})
	t.Run("nil job", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ExclusiveQueueName), []byte("2\n"), 0o600); err != nil {
			t.Fatalf("seeding the counter: %v", err)
		}
		e := NewExclusive(dir, WithLogger(silentLogger()))
		if v, _ := recovered(func() { _, _ = e.Run(nil) }).(string); !strings.Contains(v, "nil job") {
			t.Errorf("recovered %q, want the nil-job panic", v)
		}
		wantFreeWith(t, dir, 2)
	})
	t.Run("log handler at the stale clear", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ExclusiveQueueName), []byte("2\n"), 0o600); err != nil {
			t.Fatalf("seeding the counter: %v", err)
		}
		panicOnWarn := onLog{silentLogger().Handler(), func(r slog.Record) {
			if r.Level >= slog.LevelWarn {
				panic("log")
			}
		}}
		e := NewExclusive(dir, WithLogger(slog.New(panicOnWarn)))
		if v := recovered(func() { _, _ = e.Run(failIfRun(t)) }); v != "log" {
			t.Errorf("recovered %v, want the handler's panic", v)
		}
		wantFreeWith(t, dir, 1)
	})
	t.Run("log handler at the rerun line", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		panicOnRerun := onLog{silentLogger().Handler(), func(r slog.Record) {
			if r.Message == "running queued cycle request" {
				panic("log")
			}
		}}
		e := NewExclusive(dir, WithLogger(slog.New(panicOnRerun)))
		runs := 0
		v := recovered(func() {
			_, _ = e.Run(func() error {
				runs++
				if runs == 1 {
					queueOne(t, dir)
				}
				return nil
			})
		})
		if v != "log" || runs != 1 {
			t.Errorf("recovered %v with %d runs, want the handler's panic with 1", v, runs)
		}
		wantFreeWith(t, dir, 1)
	})
}

// TestExclusiveClosedGateStillQueuesBehindARun pins that the gate decides
// what starts, not what queues: with the gate closed during a run, the same
// instance queues a request, discards one past the capacity and skips a
// tick, and the queued request outlives the holder.
func TestExclusiveClosedGateStillQueuesBehindARun(t *testing.T) {
	t.Parallel()
	gate := make(chan struct{})
	e := NewExclusive(t.TempDir(), WithLogger(silentLogger()), WithGate(gate))
	out, err := e.Run(func() error {
		close(gate)
		if got, err := e.Run(failIfRun(t)); err != nil || got != OutcomeQueued {
			t.Errorf("Run with the gate closed = (%s, %v), want (queued, nil)", got, err)
		}
		if got, err := e.Run(failIfRun(t)); err != nil || got != OutcomeDiscarded {
			t.Errorf("Run past the capacity = (%s, %v), want (discarded, nil)", got, err)
		}
		if got, err := e.RunOrSkip(failIfRun(t)); err != nil || got != OutcomeSkipped {
			t.Errorf("RunOrSkip with the gate closed = (%s, %v), want (skipped, nil)", got, err)
		}
		return nil
	})
	if err != nil || out != OutcomeRan {
		t.Errorf("Run = (%s, %v), want (ran, nil)", out, err)
	}
	if pending, err := e.Pending(); err != nil || pending != 1 {
		t.Errorf("Pending = (%d, %v), want (1, nil)", pending, err)
	}
}

func TestExclusiveCounterFailureBesideSkipAndGate(t *testing.T) {
	t.Parallel()
	blocked := func(t *testing.T) string {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, ExclusiveQueueName), 0o750); err != nil {
			t.Fatalf("blocking the counter path: %v", err)
		}
		return dir
	}
	t.Run("busy skip", func(t *testing.T) {
		t.Parallel()
		dir := blocked(t)
		holder, ok, err := TryLock(filepath.Join(dir, ExclusiveLockName))
		if err != nil || !ok {
			t.Fatalf("seed TryLock = (ok=%v, err=%v), want (true, nil)", ok, err)
		}
		defer holder.Unlock()
		e := NewExclusive(dir, WithLogger(silentLogger()))
		out, err := e.RunOrSkip(failIfRun(t))
		if err == nil || out != OutcomeSkipped {
			t.Errorf("RunOrSkip = (%s, %v), want skipped with the counter's error", out, err)
		}
		if _, bare := err.(*Error); err != nil && !bare {
			t.Errorf("RunOrSkip error is a %T, want the counter's *Error itself", err)
		}
	})
	t.Run("closed gate", func(t *testing.T) {
		t.Parallel()
		dir := blocked(t)
		e := NewExclusive(dir, WithLogger(silentLogger()), WithGate(closedGate()))
		if out, err := e.Run(failIfRun(t)); err == nil || out != OutcomeGated {
			t.Errorf("Run = (%s, %v), want gated with the counter's error", out, err)
		}
		l, ok, err := TryLock(filepath.Join(dir, ExclusiveLockName))
		if err != nil || !ok {
			t.Fatalf("TryLock after the gated call = (ok=%v, err=%v), want the lock released", ok, err)
		}
		l.Unlock()
	})
}

// TestExclusiveReleasesBeforeItsDeferralLine pins the release handshake: a
// holder that defers queued demand at a closed gate has freed the cycle lock
// before it logs the deferral, so a request sent from that line takes the
// lock and runs instead of meeting a lock about to be released.
func TestExclusiveReleasesBeforeItsDeferralLine(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	requester := NewExclusive(dir, WithLogger(silentLogger()))
	sent := false
	logger := slog.New(onLog{silentLogger().Handler(), func(r slog.Record) {
		if sent || r.Message != "cycle gate closed; deferring queued demand" {
			return
		}
		sent = true
		type result struct {
			err error
			out Outcome
		}
		res := make(chan result, 1)
		go func() {
			out, err := requester.Run(func() error { return nil })
			res <- result{err: err, out: out}
		}()
		select {
		case r := <-res:
			if r.err != nil || r.out != OutcomeRan {
				t.Errorf("request from the deferral line = (%s, %v), want (ran, nil); the lock was still held", r.out, r.err)
			}
		case <-time.After(5 * time.Second):
			t.Error("request from the deferral line did not return: the line was logged under the counter lock")
		}
	}})
	gate := make(chan struct{})
	e := NewExclusive(dir, WithLogger(logger), WithGate(gate))
	out, err := e.Run(func() error {
		if qOut, qErr := requester.Run(failIfRun(t)); qErr != nil || qOut != OutcomeQueued {
			t.Errorf("mid-run request = (%s, %v), want (queued, nil)", qOut, qErr)
		}
		close(gate)
		return nil
	})
	if err != nil || out != OutcomeRan || !sent {
		t.Errorf("Run = (%s, %v), deferral logged %v; want (ran, nil), true", out, err, sent)
	}
}

// TestExclusiveGateClosedDuringTheCounterWait pins that each start reads the
// gate after any wait for the counter file, both at acquisition and at a
// rerun, so a shutdown that begins while a runner waits for the counter
// still stops that start. The test holds the counter's lock itself, waits
// until the kernel lists this process blocked on that file, and closes the
// gate before it lets the runner in. Only the subtest goroutine calls t;
// the runner's goroutines hand their results back.
func TestExclusiveGateClosedDuringTheCounterWait(t *testing.T) {
	t.Parallel()
	t.Run("acquisition", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		counter := seedCounter(t, dir, "1\n")
		gate := make(chan struct{})
		e := NewExclusive(dir, WithLogger(silentLogger()), WithGate(gate))
		fixture := lockCounter(t, counter)
		res := goRun(func() (Outcome, error) { return e.Run(errIfRun) })
		awaitCounterWaiter(t, fixture)
		close(gate)
		_ = fixture.Close()
		if r := waitRun(t, res); r.err != nil || r.out != OutcomeGated {
			t.Errorf("Run = (%s, %v), want (gated, nil)", r.out, r.err)
		}
		if pending, err := pendingWithin(t, e); err != nil || pending != 1 {
			t.Errorf("Pending = (%d, %v), want (1, nil)", pending, err)
		}
	})
	t.Run("rerun", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		counter := seedCounter(t, dir, "0\n")
		gate := make(chan struct{})
		e := NewExclusive(dir, WithLogger(silentLogger()), WithGate(gate))
		requester := NewExclusive(dir, WithLogger(silentLogger()))
		queued := make(chan runResult, 1)
		proceed := make(chan struct{})
		letGo := sync.OnceFunc(func() { close(proceed) })
		defer letGo()
		var runs atomic.Int32
		res := goRun(func() (Outcome, error) {
			return e.Run(func() error {
				if runs.Add(1) > 1 {
					return nil
				}
				out, err := requester.Run(errIfRun)
				queued <- runResult{err: err, out: out}
				<-proceed
				return nil
			})
		})
		if q := waitRun(t, queued); q.err != nil || q.out != OutcomeQueued {
			t.Fatalf("mid-run request = (%s, %v), want (queued, nil)", q.out, q.err)
		}
		fixture := lockCounter(t, counter)
		letGo()
		awaitCounterWaiter(t, fixture)
		close(gate)
		_ = fixture.Close()
		if r := waitRun(t, res); r.err != nil || r.out != OutcomeRan || runs.Load() != 1 {
			t.Errorf("Run = (%s, %v) with %d runs, want (ran, nil) with 1", r.out, r.err, runs.Load())
		}
		if pending, err := pendingWithin(t, e); err != nil || pending != 1 {
			t.Errorf("Pending = (%d, %v), want (1, nil)", pending, err)
		}
	})
}

// errIfRun is a job that must not run; a call that ran it answers the error.
func errIfRun() error { return errors.New("job ran, want it not to run") }

// runResult is what an Exclusive call returned.
type runResult struct {
	err error
	out Outcome
}

// goRun starts call on a goroutine of its own and returns where its result
// lands.
func goRun(call func() (Outcome, error)) <-chan runResult {
	res := make(chan runResult, 1)
	go func() {
		out, err := call()
		res <- runResult{err: err, out: out}
	}()
	return res
}

// waitRun returns the result goRun delivers, failing the test if none
// arrives within 10 seconds.
func waitRun(t *testing.T, res <-chan runResult) runResult {
	t.Helper()
	select {
	case r := <-res:
		return r
	case <-time.After(10 * time.Second):
		t.Fatal("the Exclusive call did not return within 10s")
		return runResult{}
	}
}

// pendingWithin answers e.Pending, failing the test if it does not return
// within 10 seconds, as when a regression keeps the counter's lock held.
func pendingWithin(t *testing.T, e *Exclusive) (int, error) {
	t.Helper()
	type pending struct {
		err error
		n   int
	}
	res := make(chan pending, 1)
	go func() {
		n, err := e.Pending()
		res <- pending{err: err, n: n}
	}()
	select {
	case p := <-res:
		return p.n, p.err
	case <-time.After(10 * time.Second):
		t.Fatal("Pending did not return within 10s")
		return 0, nil
	}
}

// seedCounter writes the queue counter in dir with content and returns its
// path.
func seedCounter(t *testing.T, dir, content string) string {
	t.Helper()
	p := filepath.Join(dir, ExclusiveQueueName)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("seeding the counter: %v", err)
	}
	return p
}

// lockCounter takes the counter file's flock, without waiting, from a
// descriptor of the test's own and returns it; closing it releases the
// lock, and the test's cleanup closes it too.
func lockCounter(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("opening the counter: %v", err)
	}
	t.Cleanup(func() { _ = f.Close() })
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("locking the counter: %v", err)
	}
	return f
}

// awaitCounterWaiter returns once /proc/locks lists this process blocked on
// the flock that fixture holds, and ends the test when it cannot. The file's
// device and inode come from the lock line the kernel prints in fixture's own
// fdinfo, since stat's device differs from that number on some filesystems,
// such as btrfs.
func awaitCounterWaiter(t *testing.T, fixture *os.File) {
	t.Helper()
	file, err := flockFileID(fixture)
	if err != nil {
		t.Fatalf("reading the fixture's flock: %v", err)
	}
	key := fmt.Sprintf(" %d %s ", os.Getpid(), file)
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		locks, err := os.ReadFile("/proc/locks")
		if err != nil {
			t.Fatalf("reading /proc/locks: %v", err)
		}
		for line := range strings.Lines(string(locks)) {
			if strings.Contains(line, "-> FLOCK") && strings.Contains(line, key) {
				return
			}
		}
	}
	t.Fatal("no runner blocked on the counter's lock within 10s")
}

// flockFileID answers the major:minor:inode field of the flock f holds, as
// the kernel prints it in f's fdinfo.
func flockFileID(f *os.File) (string, error) {
	info, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", f.Fd()))
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(string(info)) {
		if fields := strings.Fields(line); len(fields) > 6 && fields[0] == "lock:" && fields[2] == "FLOCK" {
			return fields[6], nil
		}
	}
	return "", errors.New("no FLOCK line in fdinfo")
}
