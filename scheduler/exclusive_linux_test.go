package scheduler

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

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
