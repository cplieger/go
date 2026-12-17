package scheduler

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
// gate before it lets the runner in.
func TestExclusiveGateClosedDuringTheCounterWait(t *testing.T) {
	t.Parallel()
	t.Run("acquisition", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		counter := seedCounter(t, dir, "1\n")
		gate := make(chan struct{})
		e := NewExclusive(dir, WithLogger(silentLogger()), WithGate(gate))
		release := lockCounter(t, counter)
		res := goRun(func() (Outcome, error) { return e.Run(failIfRun(t)) })
		awaitCounterWaiter(t, counter)
		close(gate)
		release()
		if r := waitRun(t, res); r.err != nil || r.out != OutcomeGated {
			t.Errorf("Run = (%s, %v), want (gated, nil)", r.out, r.err)
		}
		if pending, err := e.Pending(); err != nil || pending != 1 {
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
		observed := make(chan struct{})
		var runs atomic.Int32
		res := goRun(func() (Outcome, error) {
			return e.Run(func() error {
				if runs.Add(1) > 1 {
					return nil
				}
				if qOut, qErr := requester.Run(failIfRun(t)); qErr != nil || qOut != OutcomeQueued {
					t.Errorf("mid-run request = (%s, %v), want (queued, nil)", qOut, qErr)
				}
				release := lockCounter(t, counter)
				go func() {
					defer close(observed)
					awaitCounterWaiter(t, counter)
					close(gate)
					release()
				}()
				return nil
			})
		})
		if r := waitRun(t, res); r.err != nil || r.out != OutcomeRan || runs.Load() != 1 {
			t.Errorf("Run = (%s, %v) with %d runs, want (ran, nil) with 1", r.out, r.err, runs.Load())
		}
		select {
		case <-observed:
		case <-time.After(15 * time.Second):
			t.Fatal("the counter's waiter was never observed")
		}
		if pending, err := e.Pending(); err != nil || pending != 1 {
			t.Errorf("Pending = (%d, %v), want (1, nil)", pending, err)
		}
	})
}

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
// descriptor of the test's own, and returns the function that releases it;
// the test's cleanup releases it too. It reports a failure without ending
// the test, since a job calls it off the test's goroutine.
func lockCounter(t *testing.T, path string) (release func()) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Errorf("opening the counter: %v", err)
		return func() {}
	}
	release = func() { _ = f.Close() }
	t.Cleanup(release)
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Errorf("locking the counter: %v", err)
	}
	return release
}

// awaitCounterWaiter returns once /proc/locks lists this process blocked on
// the counter file's flock, matched by its process id, device and inode, so
// the caller knows a runner waits for it.
func awaitCounterWaiter(t *testing.T, path string) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Errorf("stat of the counter: %v", err)
		return
	}
	st := fi.Sys().(*syscall.Stat_t)
	dev := st.Dev
	major, minor := dev>>8&0xfff|dev>>32&^0xfff, dev&0xff|dev>>12&^0xff
	key := fmt.Sprintf(" %d %02x:%02x:%d ", os.Getpid(), major, minor, st.Ino)
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		locks, err := os.ReadFile("/proc/locks")
		if err != nil {
			t.Errorf("reading /proc/locks: %v", err)
			return
		}
		for line := range strings.Lines(string(locks)) {
			if strings.Contains(line, "-> FLOCK") && strings.Contains(line, key) {
				return
			}
		}
	}
	t.Error("no runner blocked on the counter's lock within 10s")
}
