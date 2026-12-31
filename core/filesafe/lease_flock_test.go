package filesafe

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// leaseForm is one lease entry point, so a refusal is pinned for each.
type leaseForm struct {
	take func(ctx context.Context, path string) (*Lease, error)
	name string
}

var (
	acquireForm       = leaseForm{name: "AcquireLease", take: AcquireLease}
	tryForm           = leaseForm{name: "TryLease", take: func(_ context.Context, p string) (*Lease, error) { return TryLease(p) }}
	acquireSharedForm = leaseForm{name: "AcquireSharedLease", take: AcquireSharedLease}
	trySharedForm     = leaseForm{name: "TrySharedLease", take: func(_ context.Context, p string) (*Lease, error) { return TrySharedLease(p) }}

	allLeaseForms       = []leaseForm{acquireForm, tryForm, acquireSharedForm, trySharedForm}
	exclusiveLeaseForms = []leaseForm{acquireForm, tryForm}
	sharedLeaseForms    = []leaseForm{acquireSharedForm, trySharedForm}
	blockingLeaseForms  = []leaseForm{acquireForm, acquireSharedForm}
	singleTryLeaseForms = []leaseForm{tryForm, trySharedForm}
)

// newLockFile makes an owner-only lock file for the shared forms, which never
// create one, and returns its path.
func newLockFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "app.lock")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("seed lock file: %v", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatalf("chmod lock file: %v", err)
	}
	return path
}

func mustTryLease(t *testing.T, path string) *Lease {
	t.Helper()
	l, err := TryLease(path)
	if err != nil {
		t.Fatalf("TryLease(%s) = %v, want a lease", path, err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func mustTrySharedLease(t *testing.T, path string) *Lease {
	t.Helper()
	l, err := TrySharedLease(path)
	if err != nil {
		t.Fatalf("TrySharedLease(%s) = %v, want a lease", path, err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

// pause waits d, or until the test ends.
func pause(t *testing.T, d time.Duration) {
	t.Helper()
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-t.Context().Done():
	}
}

// stubLeaseLockedHook sets leaseLockedHook to fn, restoring it on test end.
// Callers must not use t.Parallel: package state.
func stubLeaseLockedHook(t *testing.T, fn func(path string)) {
	t.Helper()
	orig := leaseLockedHook
	t.Cleanup(func() { leaseLockedHook = orig })
	leaseLockedHook = fn
}

// replaceOnce returns a leaseLockedHook that removes the lock file and makes
// a new one at its path the first time it runs, so the locked file is no
// longer the one at the path.
func replaceOnce(t *testing.T) func(path string) {
	t.Helper()
	var once sync.Once
	return func(path string) {
		once.Do(func() {
			if err := os.Remove(path); err != nil {
				t.Errorf("remove lock file: %v", err)
			}
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Errorf("recreate lock file: %v", err)
			}
		})
	}
}

const (
	leaseHelperEnv     = "FILESAFE_LEASE_HELPER"
	leaseModeEnv       = "FILESAFE_LEASE_MODE"
	leaseFileName      = "app.lock"
	leaseExitHeld      = 3
	leaseHelperTimeout = 10 * time.Second
)

// TestLeaseHelperProcess is the child half of the two-process lease tests,
// leasing leaseFileName in its working directory. Modes "hold" and
// "hold-shared" take the lease, print "held" and keep it until stdin reaches
// EOF; "try" and "try-shared" exit 0 when they got the lease, leaseExitHeld
// on ErrLeaseHeld and 1 otherwise. The path is not passed in the environment
// because gosec's taint analysis would then flag every open in the package.
func TestLeaseHelperProcess(t *testing.T) {
	if os.Getenv(leaseHelperEnv) != "1" {
		t.Skip("helper process for the two-process lease tests")
	}
	wd, err := os.Getwd()
	if err != nil {
		fmt.Println("error:", err)
		os.Exit(1)
	}
	path := filepath.Join(wd, leaseFileName)
	switch mode := os.Getenv(leaseModeEnv); mode {
	case "hold", "hold-shared":
		ctx, cancel := context.WithTimeout(context.Background(), leaseHelperTimeout)
		defer cancel()
		acquire := AcquireLease
		if mode == "hold-shared" {
			acquire = AcquireSharedLease
		}
		l, err := acquire(ctx, path)
		if err != nil {
			fmt.Println("error:", err)
			os.Exit(1)
		}
		fmt.Println("held")
		_, _ = io.Copy(io.Discard, os.Stdin)
		_ = l.Close()
		os.Exit(0)
	case "try", "try-shared":
		try := TryLease
		if mode == "try-shared" {
			try = TrySharedLease
		}
		l, err := try(path)
		switch {
		case err == nil:
			_ = l.Close()
			os.Exit(0)
		case errors.Is(err, ErrLeaseHeld):
			os.Exit(leaseExitHeld)
		default:
			fmt.Println("error:", err)
			os.Exit(1)
		}
	default:
		fmt.Println("unknown mode", mode)
		os.Exit(1)
	}
}

func leaseHelperCmd(t *testing.T, path, mode string) *exec.Cmd {
	t.Helper()
	if filepath.Base(path) != leaseFileName {
		t.Fatalf("helper lock path %s, want one named %s", path, leaseFileName)
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestLeaseHelperProcess$") // #nosec G204 -- re-executes this test binary
	cmd.Dir = filepath.Dir(path)
	cmd.Env = append(os.Environ(),
		leaseHelperEnv+"=1", leaseModeEnv+"="+mode,
		"GORACE="+strings.TrimSpace(os.Getenv("GORACE")+" atexit_sleep_ms=0"))
	return cmd
}

// syncBuffer is a bytes.Buffer safe for exec's copy goroutine and a reader.
type syncBuffer struct {
	buf bytes.Buffer
	mu  sync.Mutex
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// leaseHolder is a child process holding a lease until release.
type leaseHolder struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
}

// startLeaseHolder starts a child in mode "hold" or "hold-shared" and
// returns once it reports the lease held.
func startLeaseHolder(t *testing.T, path, mode string) *leaseHolder {
	t.Helper()
	cmd := leaseHelperCmd(t, path, mode)
	out := &syncBuffer{}
	cmd.Stdout, cmd.Stderr = out, out
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting helper: %v", err)
	}
	h := &leaseHolder{cmd: cmd, stdin: stdin}
	t.Cleanup(func() { _ = h.release() })

	deadline := time.Now().Add(leaseHelperTimeout)
	for !strings.Contains(out.String(), "held\n") {
		if strings.Contains(out.String(), "error:") || time.Now().After(deadline) {
			t.Fatalf("helper never held the lease; output %q", out.String())
		}
		pause(t, 5*time.Millisecond)
	}
	return h
}

// release closes the child's stdin and waits for it to exit.
func (h *leaseHolder) release() error {
	_ = h.stdin.Close()
	return h.cmd.Wait()
}

// runLeaseTry runs a child in mode "try" or "try-shared" and returns its
// exit code.
func runLeaseTry(t *testing.T, path, mode string) int {
	t.Helper()
	cmd := leaseHelperCmd(t, path, mode)
	out, err := cmd.CombinedOutput()
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		if exitErr.ExitCode() != leaseExitHeld {
			t.Logf("helper output: %q", out)
		}
		return exitErr.ExitCode()
	}
	if err != nil {
		t.Fatalf("running helper: %v (output %q)", err, out)
	}
	return 0
}

func TestLease_ExcludesAnotherProcess(t *testing.T) {
	t.Run("a child's lease refuses this process", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "app.lock")
		child := startLeaseHolder(t, path, "hold")

		if l, err := TryLease(path); !errors.Is(err, ErrLeaseHeld) {
			closeIfLease(l)
			t.Errorf("TryLease while a child holds it = %v, want ErrLeaseHeld", err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		l, err := AcquireLease(ctx, path)
		if !errors.Is(err, ErrLeaseHeld) || !errors.Is(err, context.DeadlineExceeded) {
			closeIfLease(l)
			t.Errorf("AcquireLease(200ms) while a child holds it = %v, want ErrLeaseHeld and DeadlineExceeded", err)
		}

		if err := child.release(); err != nil {
			t.Fatalf("helper exit: %v", err)
		}
		ctx, cancel = context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		l, err = AcquireLease(ctx, path)
		if err != nil {
			t.Fatalf("AcquireLease after the child released = %v, want a lease", err)
		}
		_ = l.Close()
	})

	t.Run("this process's lease refuses a child", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "app.lock")
		l := mustTryLease(t, path)
		if code := runLeaseTry(t, path, "try"); code != leaseExitHeld {
			t.Errorf("child TryLease while this process holds it exited %d, want %d (ErrLeaseHeld)", code, leaseExitHeld)
		}
		if code := runLeaseTry(t, path, "try-shared"); code != leaseExitHeld {
			t.Errorf("child TrySharedLease while this process holds it exited %d, want %d (ErrLeaseHeld)", code, leaseExitHeld)
		}
		if err := l.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if code := runLeaseTry(t, path, "try"); code != 0 {
			t.Errorf("child TryLease after Close exited %d, want 0", code)
		}
	})

	t.Run("a killed child's lease is released", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "app.lock")
		child := startLeaseHolder(t, path, "hold")
		if err := child.cmd.Process.Kill(); err != nil {
			t.Fatalf("kill helper: %v", err)
		}
		_ = child.cmd.Wait()
		l := mustTryLease(t, path)
		_ = l.Close()
	})
}

func closeIfLease(l *Lease) {
	if l != nil {
		_ = l.Close()
	}
}

func TestLease_SecondLeaseInOneProcessWaits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.lock")
	mustTryLease(t, path)
	if l, err := TryLease(path); !errors.Is(err, ErrLeaseHeld) {
		closeIfLease(l)
		t.Errorf("second TryLease in one process = %v, want ErrLeaseHeld", err)
	}
	if l, err := TrySharedLease(path); !errors.Is(err, ErrLeaseHeld) {
		closeIfLease(l)
		t.Errorf("TrySharedLease beside this process's exclusive lease = %v, want ErrLeaseHeld", err)
	}
}

func TestAcquireLease_ContextCancelWhileWaiting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.lock")
	mustTryLease(t, path)
	for _, form := range blockingLeaseForms {
		t.Run(form.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			stop := time.AfterFunc(120*time.Millisecond, cancel)
			defer stop.Stop()
			start := time.Now()
			l, err := form.take(ctx, path)
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Errorf("returned %v after the start, want soon after the 120ms cancel", elapsed)
			}
			if !errors.Is(err, ErrLeaseHeld) || !errors.Is(err, context.Canceled) {
				closeIfLease(l)
				t.Errorf("err = %v, want ErrLeaseHeld and context.Canceled", err)
			}
		})
	}
}

// A waiter tries again every 50 ms (docs/leases.md), on the bubble's clock, so
// its attempts fall at 0, 50, 100 and 150 ms, and a holder's Close just after
// the one at 100 ms is seen at 150 ms: a 100 ms or 200 ms poll would first
// see it at 200 ms. No wall-clock bound a loaded runner can miss. Serial:
// leaseLeafOpenHook is package state.
func TestAcquireLease_SeesAReleaseWithinOnePoll(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.lock")
	synctest.Test(t, func(t *testing.T) {
		holder, err := TryLease(path)
		if err != nil {
			t.Fatalf("TryLease: %v", err)
		}
		start := time.Now()
		var mu sync.Mutex
		var attempts []time.Duration
		orig := leaseLeafOpenHook
		t.Cleanup(func() { leaseLeafOpenHook = orig })
		leaseLeafOpenHook = func(string) {
			mu.Lock()
			attempts = append(attempts, time.Since(start))
			mu.Unlock()
		}
		type result struct {
			at  time.Time
			err error
		}
		got := make(chan result, 1)
		go func() {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			l, err := AcquireLease(ctx, path)
			at := time.Now()
			closeIfLease(l)
			got <- result{at: at, err: err}
		}()
		time.Sleep(110 * time.Millisecond)
		select {
		case r := <-got:
			t.Fatalf("waiting AcquireLease returned %v before the holder's Close", r.err)
		default:
		}
		if err := holder.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		closed := time.Now()
		r := <-got
		if r.err != nil {
			t.Fatalf("waiting AcquireLease = %v, want a lease", r.err)
		}
		mu.Lock()
		defer mu.Unlock()
		want := []time.Duration{0, 50 * time.Millisecond, 100 * time.Millisecond, 150 * time.Millisecond}
		if fmt.Sprint(attempts) != fmt.Sprint(want) {
			t.Errorf("attempts at %v, want %v", attempts, want)
		}
		if d := r.at.Sub(closed); d != 40*time.Millisecond {
			t.Errorf("waiter returned %v after the holder's Close, want 40ms: the attempt at 150 ms", d)
		}
	})
}

func TestAcquireLease_DoneContextOpensNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	t.Run("AcquireLease", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "app.lock")
		if l, err := AcquireLease(ctx, path); !errors.Is(err, context.Canceled) {
			closeIfLease(l)
			t.Errorf("AcquireLease(done ctx) = %v, want context.Canceled", err)
		}
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Lstat(lock file) = %v, want fs.ErrNotExist: a done ctx creates nothing", err)
		}
	})
	t.Run("AcquireSharedLease", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "app.lock")
		if l, err := AcquireSharedLease(ctx, path); !errors.Is(err, context.Canceled) || errors.Is(err, fs.ErrNotExist) {
			closeIfLease(l)
			t.Errorf("AcquireSharedLease(done ctx, missing file) = %v, want context.Canceled before any open", err)
		}
	})
}

func TestAcquireLease_RefusesADirectory(t *testing.T) {
	for _, form := range allLeaseForms {
		t.Run(form.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "app.lock")
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatalf("mkdir: %v", err)
			}
			l, err := form.take(t.Context(), path)
			if !errors.Is(err, ErrNotRegular) {
				closeIfLease(l)
				t.Fatalf("err = %v, want ErrNotRegular", err)
			}
			nr, ok := errors.AsType[*NotRegularError](err)
			if !ok || !nr.Mode.IsDir() {
				t.Errorf("errors.As *NotRegularError = %v (ok %v), want a directory mode", nr, ok)
			}
		})
	}
}

func TestAcquireLease_RefusesASymlink(t *testing.T) {
	for _, form := range allLeaseForms {
		t.Run(form.name, func(t *testing.T) {
			t.Run("to a regular file", func(t *testing.T) {
				target := newLockFile(t)
				path := filepath.Join(t.TempDir(), "app.lock")
				if err := os.Symlink(target, path); err != nil {
					t.Fatalf("symlink: %v", err)
				}
				l, err := form.take(t.Context(), path)
				closeIfLease(l)
				if !errors.Is(err, ErrSymlinkTarget) {
					t.Errorf("err = %v, want ErrSymlinkTarget", err)
				}
				if name, ok := FailedName(err); !ok || name != path {
					t.Errorf("FailedName = (%q, %v), want (%q, true)", name, ok, path)
				}
				pe, ok := errors.AsType[*fs.PathError](err)
				// The refusal is the kernel's, so the native chain a caller
				// could already match stays reachable: the open's own
				// *fs.PathError and the errno the kernel picks for a
				// no-follow open.
				if want := noFollowErrno(t, path); !errors.Is(err, want) {
					t.Errorf("err = %v, want it to match the no-follow open's %v", err, want)
				}
				if !ok || pe.Path != path {
					t.Errorf("errors.As *fs.PathError = %v (ok %v), want one naming %s", pe, ok, path)
				}
				free := mustTryLease(t, target)
				_ = free.Close()
			})
			t.Run("dangling", func(t *testing.T) {
				dir := t.TempDir()
				target := filepath.Join(dir, "missing")
				path := filepath.Join(dir, "app.lock")
				if err := os.Symlink(target, path); err != nil {
					t.Fatalf("symlink: %v", err)
				}
				if l, err := form.take(t.Context(), path); !errors.Is(err, ErrSymlinkTarget) {
					closeIfLease(l)
					t.Errorf("err = %v, want ErrSymlinkTarget", err)
				}
				if _, err := os.Lstat(target); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("Lstat(link target) = %v, want fs.ErrNotExist: nothing created through the link", err)
				}
			})
		})
	}
}

func TestAcquireLease_RefusesAFIFO(t *testing.T) {
	for _, form := range allLeaseForms {
		t.Run(form.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "app.lock")
			if err := MkfifoForTest(path); err != nil {
				t.Fatalf("mkfifo: %v", err)
			}
			l, err := form.take(t.Context(), path)
			if !errors.Is(err, ErrNotRegular) {
				closeIfLease(l)
				t.Errorf("err = %v, want ErrNotRegular", err)
			}
		})
	}
}

// The lock file is data: a wider mode is the operator's call, so every form
// takes the lease and leaves the mode as it found it.
func TestAcquireLease_TakesTheLeaseOnAWideMode(t *testing.T) {
	for _, mode := range []os.FileMode{0o644, 0o640, 0o604} {
		for _, form := range allLeaseForms {
			t.Run(fmt.Sprintf("%s/%#o", form.name, mode), func(t *testing.T) {
				path := newLockFile(t)
				if err := os.Chmod(path, mode); err != nil {
					t.Fatalf("chmod: %v", err)
				}
				l, err := form.take(t.Context(), path)
				if err != nil {
					t.Fatalf("err = %v, want a lease", err)
				}
				if err := l.Close(); err != nil {
					t.Fatalf("Close: %v", err)
				}
				fi, err := os.Lstat(path)
				if err != nil {
					t.Fatalf("Lstat: %v", err)
				}
				if got := fi.Mode().Perm(); got != mode {
					t.Errorf("mode after the lease = %#o, want %#o unchanged", got, mode)
				}
			})
		}
	}
}

func TestAcquireLease_LeasesACreatedLockFileWhoseModeWasNotStored(t *testing.T) {
	for _, form := range exclusiveLeaseForms {
		t.Run(form.name, func(t *testing.T) {
			asked := stubEnforceMode(t)
			dir := t.TempDir()
			path := filepath.Join(dir, "app.lock")
			l, err := form.take(t.Context(), path)
			if err != nil {
				t.Fatalf("err = %v, want a lease", err)
			}
			if err := l.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			if got := asked(); len(got) != 1 || got[0] != lockFileMode {
				t.Errorf("modes asked = %v, want one request for %#o", got, lockFileMode)
			}
			if _, err := os.Lstat(path); err != nil {
				t.Errorf("Lstat(lock file) = %v, want it in place", err)
			}
			assertNoTempLeak(t, dir)
		})
	}
}

// EPERM on the chmod of the created lock file is a filesystem refusing the
// mode, which is leased like a mode not stored.
func TestAcquireLease_LeasesACreatedLockFileWhoseChmodGotEPERM(t *testing.T) {
	for _, form := range exclusiveLeaseForms {
		t.Run(form.name, func(t *testing.T) {
			stubChmodErrno(t, syscall.EPERM)
			dir := t.TempDir()
			l, err := form.take(t.Context(), filepath.Join(dir, "app.lock"))
			if err != nil {
				t.Fatalf("err = %v, want a lease", err)
			}
			if err := l.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			assertNoTempLeak(t, dir)
		})
	}
}

func TestAcquireLease_RefusesAnotherChmodFailure(t *testing.T) {
	for _, form := range exclusiveLeaseForms {
		t.Run(form.name, func(t *testing.T) {
			stubChmodErrno(t, syscall.EIO)
			dir := t.TempDir()
			l, err := form.take(t.Context(), filepath.Join(dir, "app.lock"))
			if !errors.Is(err, syscall.EIO) {
				if l != nil {
					_ = l.Close()
				}
				t.Fatalf("err = %v, want EIO", err)
			}
			assertNoTempLeak(t, dir)
		})
	}
}

func TestAcquireLease_RefusesAForeignOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to chown the lock file to another uid")
	}
	for _, form := range allLeaseForms {
		t.Run(form.name, func(t *testing.T) {
			path := newLockFile(t)
			if err := os.Chown(path, 65534, 65534); err != nil {
				t.Fatalf("chown: %v", err)
			}
			if l, err := form.take(t.Context(), path); !errors.Is(err, ErrNotOwned) {
				closeIfLease(l)
				t.Errorf("err = %v, want ErrNotOwned", err)
			}
		})
	}
}

// A server that runs under another account and holds the lease is told as both, so that
// nobody starts beside it on a warning about the owner.
func TestTryLease_heldByAnotherAccount(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to chown the lock file to another uid")
	}
	for _, form := range allLeaseForms {
		t.Run(form.name, func(t *testing.T) {
			path := newLockFile(t)
			mustTryLease(t, path)
			if err := os.Chown(path, 65534, 65534); err != nil {
				t.Fatalf("chown: %v", err)
			}
			l, err := form.take(t.Context(), path)
			closeIfLease(l)
			if _, ok := errors.AsType[*NotOwnedError](err); !ok || !errors.Is(err, ErrLeaseHeld) || !errors.Is(err, ErrNotOwned) {
				t.Errorf("err = %v, want ErrLeaseHeld and a *NotOwnedError", err)
			}
		})
	}
}

// The directory above moves to another one while the owner is judged. The holder of the file
// that was opened says nothing about the file now at the name.
func TestTryLease_heldByAnotherAccountUnderAnotherName(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to chown the lock file to another uid")
	}
	base := t.TempDir()
	path := filepath.Join(base, "dir", "app.lock")
	for _, dir := range []string{"dir", "other"} {
		name := filepath.Join(base, dir, "app.lock")
		if err := errors.Join(os.Mkdir(filepath.Dir(name), 0o700), os.WriteFile(name, nil, 0o600), os.Chown(name, 65534, 65534)); err != nil {
			t.Fatal(err)
		}
	}
	held, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	orig := leaseOpenedHook
	t.Cleanup(func() { leaseOpenedHook = orig })
	leaseOpenedHook = func(string) {
		if err := errors.Join(os.Rename(filepath.Join(base, "dir"), filepath.Join(base, "away")), os.Rename(filepath.Join(base, "other"), filepath.Join(base, "dir"))); err != nil {
			t.Error(err)
		}
	}
	l, err := TryLease(path)
	closeIfLease(l)
	if !errors.Is(err, ErrNotOwned) || errors.Is(err, ErrLeaseHeld) {
		t.Errorf("err = %v, want ErrNotOwned alone", err)
	}
}

// Linux's SMB client answers EACCES for a lock that somebody holds, where flock(2) has
// EWOULDBLOCK. Elsewhere EACCES is a refusal, such as a security module's.
func TestTryLease_whatAFilesystemAnswersForAHeldLock(t *testing.T) {
	answer := func(t *testing.T, magic uint32, magicErr error, errs ...error) {
		t.Helper()
		origFlock, origMagic := flock, fsMagicFn
		t.Cleanup(func() { flock, fsMagicFn = origFlock, origMagic })
		fsMagicFn = func(int) (uint32, error) { return magic, magicErr }
		flock = func(fd, how int) error {
			if len(errs) == 0 {
				return origFlock(fd, how)
			}
			err := errs[0]
			errs = errs[1:]
			return err
		}
	}
	const ext4Magic = 0xef53
	for _, tc := range []struct {
		name     string
		magicErr error
		answered error
		magic    uint32
		held     bool
	}{
		{name: "EACCES on SMB 1", magic: cifsMagic, answered: syscall.EACCES, held: true},
		{name: "EACCES on SMB 2 and 3", magic: smb2Magic, answered: syscall.EACCES, held: true},
		{name: "EACCES on FUSE", magic: fuseMagic, answered: syscall.EACCES, held: true},
		{name: "EACCES on a filesystem without a type", answered: syscall.EACCES, held: true},
		{name: "EACCES on ext4", magic: ext4Magic, answered: syscall.EACCES},
		{name: "EACCES on a filesystem that cannot be told", magicErr: syscall.EIO, answered: syscall.EACCES, held: true},
		{name: "another error on SMB", magic: smb2Magic, answered: syscall.ENOLCK},
		{name: "EWOULDBLOCK on ext4", magic: ext4Magic, answered: syscall.EWOULDBLOCK, held: true},
	} {
		for _, form := range singleTryLeaseForms {
			t.Run(tc.name+", "+form.name, func(t *testing.T) {
				answer(t, tc.magic, tc.magicErr, tc.answered)
				l, err := form.take(t.Context(), newLockFile(t))
				closeIfLease(l)
				if err == nil || errors.Is(err, ErrLeaseHeld) != tc.held || !tc.held && !errors.Is(err, tc.answered) {
					t.Errorf("err = %v, want held %t, or else %v", err, tc.held, tc.answered)
				}
			})
		}
	}
	for _, form := range blockingLeaseForms {
		t.Run("the wait goes on over SMB, "+form.name, func(t *testing.T) {
			answer(t, smb2Magic, nil, syscall.EACCES, syscall.EACCES)
			l, err := form.take(t.Context(), newLockFile(t))
			if err != nil {
				t.Fatalf("err = %v, want the lease once it is free", err)
			}
			closeIfLease(l)
		})
	}
}

// A child that is just being started holds a copy of the descriptor until its exec.
func TestLease_CloseGivesTheLockBackAtOnce(t *testing.T) {
	path := newLockFile(t)
	l := mustTryLease(t, path)
	copied, err := syscall.Dup(int(l.f.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Close(copied) }()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := TryLease(path)
	if err != nil {
		t.Fatalf("TryLease after Close = %v, want the lease", err)
	}
	closeIfLease(next)
}

func TestAcquireLease_CreatesTheLockFileAt0600AndLeavesIt(t *testing.T) {
	for _, form := range exclusiveLeaseForms {
		t.Run(form.name, func(t *testing.T) {
			withUmask(t, 0)
			path := filepath.Join(t.TempDir(), "app.lock")
			l, err := form.take(t.Context(), path)
			if err != nil {
				t.Fatalf("err = %v, want a lease", err)
			}
			fi, err := os.Lstat(path)
			if err != nil {
				t.Fatalf("Lstat(lock file): %v", err)
			}
			if !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
				t.Errorf("lock file mode = %v, want a regular file at 0600", fi.Mode())
			}
			if err := l.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			if _, err := os.Lstat(path); err != nil {
				t.Errorf("Lstat(lock file) after Close = %v, want it left in place", err)
			}
		})
	}
}

// wrapEnforceMode runs before ahead of the real enforceMode, restoring it on
// test end. Callers must not use t.Parallel: package state.
func wrapEnforceMode(t *testing.T, before func()) {
	t.Helper()
	orig := enforceMode
	t.Cleanup(func() { enforceMode = orig })
	enforceMode = func(f *os.File, want os.FileMode, name string) (os.FileMode, error) {
		before()
		return orig(f, want, name)
	}
}

func TestAcquireLease_SetsTheModeBeforeTheLockFileAppears(t *testing.T) {
	for _, form := range exclusiveLeaseForms {
		t.Run(form.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "app.lock")
			wrapEnforceMode(t, func() {
				if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("Lstat(lock file) while its mode is set = %v, want fs.ErrNotExist", err)
				}
			})
			l, err := form.take(t.Context(), path)
			if err != nil {
				t.Fatalf("err = %v, want a lease", err)
			}
			defer func() { _ = l.Close() }()
			if ok, err := l.Covers(); !ok || err != nil {
				t.Errorf("Covers = (%v, %v), want (true, nil)", ok, err)
			}
			assertNoTempLeak(t, dir)
		})
	}
}

func TestAcquireLease_LockFileMadeByARacingCreatorIsTheOneLocked(t *testing.T) {
	for _, form := range exclusiveLeaseForms {
		t.Run(form.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "app.lock")
			var racer os.FileInfo
			wrapEnforceMode(t, func() {
				f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
				if err != nil {
					t.Errorf("racing creator: %v", err)
					return
				}
				racer, err = f.Stat()
				if err != nil {
					t.Errorf("racing creator stat: %v", err)
				}
				_ = f.Close()
			})
			l, err := form.take(t.Context(), path)
			if err != nil {
				t.Fatalf("err = %v, want a lease on the racer's lock file", err)
			}
			defer func() { _ = l.Close() }()
			held, err := l.f.Stat()
			if err != nil {
				t.Fatalf("stat held file: %v", err)
			}
			if racer == nil || !os.SameFile(held, racer) {
				t.Errorf("held lock file is not the one the racer created")
			}
			assertNoTempLeak(t, dir)
		})
	}
}

func TestAcquireLease_RejectsBadPaths(t *testing.T) {
	cases := []struct {
		want error
		name string
		path string
	}{
		{name: "empty", path: "", want: ErrEmptyPath},
		{name: "relative", path: "app.lock", want: ErrUnsafePath},
		{name: "the root directory", path: "/", want: ErrNotRegular},
		{name: "null byte", path: "/tmp/app\x00.lock", want: ErrUnsafePath},
	}
	for _, form := range allLeaseForms {
		t.Run(form.name, func(t *testing.T) {
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					if l, err := form.take(t.Context(), tc.path); !errors.Is(err, tc.want) {
						closeIfLease(l)
						t.Errorf("err = %v, want %v", err, tc.want)
					}
				})
			}
			t.Run("symlink loop in an ancestor", func(t *testing.T) {
				loop := filepath.Join(t.TempDir(), "loop")
				if err := os.Symlink(loop, loop); err != nil {
					t.Fatalf("make a self-referential symlink: %v", err)
				}
				l, err := form.take(t.Context(), filepath.Join(loop, "app.lock"))
				if !errors.Is(err, ErrSymlinkTarget) || !errors.Is(err, syscall.ELOOP) {
					closeIfLease(l)
					t.Errorf("err = %v, want ErrSymlinkTarget wrapping ELOOP", err)
				}
			})
			t.Run("missing parent", func(t *testing.T) {
				parent := filepath.Join(t.TempDir(), "missing")
				if l, err := form.take(t.Context(), filepath.Join(parent, "app.lock")); !errors.Is(err, fs.ErrNotExist) {
					closeIfLease(l)
					t.Errorf("err = %v, want fs.ErrNotExist", err)
				}
				if _, err := os.Lstat(parent); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("Lstat(parent) = %v, want fs.ErrNotExist: a lease creates no directory", err)
				}
			})
		})
	}
}

func TestLease_CloseReleases(t *testing.T) {
	for _, form := range allLeaseForms {
		t.Run(form.name, func(t *testing.T) {
			path := newLockFile(t)
			l, err := form.take(t.Context(), path)
			if err != nil {
				t.Fatalf("err = %v, want a lease", err)
			}
			if err := l.Close(); err != nil {
				t.Fatalf("Close = %v", err)
			}
			mustTryLease(t, path)
			if err := l.Close(); !errors.Is(err, fs.ErrClosed) {
				t.Errorf("second Close = %v, want fs.ErrClosed", err)
			}
		})
	}
}

func TestLease_Covers(t *testing.T) {
	t.Run("in place", func(t *testing.T) {
		l := mustTryLease(t, filepath.Join(t.TempDir(), "app.lock"))
		if ok, err := l.Covers(); !ok || err != nil {
			t.Errorf("Covers = (%v, %v), want (true, nil)", ok, err)
		}
	})
	t.Run("removed", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "app.lock")
		l := mustTryLease(t, path)
		if err := os.Remove(path); err != nil {
			t.Fatalf("remove: %v", err)
		}
		if ok, err := l.Covers(); ok || err != nil {
			t.Errorf("Covers = (%v, %v), want (false, nil)", ok, err)
		}
	})
	t.Run("removed and made again", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "app.lock")
		l := mustTryLease(t, path)
		if err := os.Remove(path); err != nil {
			t.Fatalf("remove: %v", err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatalf("recreate: %v", err)
		}
		if ok, err := l.Covers(); ok || err != nil {
			t.Errorf("Covers = (%v, %v), want (false, nil)", ok, err)
		}
	})
}

func TestTryLease_ReplacedLockFileIsRaced(t *testing.T) {
	for _, form := range singleTryLeaseForms {
		t.Run(form.name, func(t *testing.T) {
			path := newLockFile(t)
			stubLeaseLockedHook(t, replaceOnce(t))
			if l, err := form.take(t.Context(), path); !errors.Is(err, ErrRaced) {
				closeIfLease(l)
				t.Errorf("err = %v, want ErrRaced", err)
			}
		})
	}
}

// TestOpenRefusal_EntryGoneAfterARefusedOpenIsRaced pins the identity-first
// rule where the re-read finds nothing: the file the kernel's refusal is
// about has left the name, so the answer is a race a waiting form retries,
// not a verdict about a file the caller never named.
func TestOpenRefusal_EntryGoneAfterARefusedOpenIsRaced(t *testing.T) {
	path := newLockFile(t)
	before, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat the lock file: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove the lock file: %v", err)
	}

	a, closeDir, err := resolveLeaseAttempt(leaseTarget{name: path})
	if err != nil {
		t.Fatalf("resolve the attempt: %v", err)
	}
	defer closeDir()
	refusal := &fs.PathError{Op: "openat", Path: a.base, Err: syscall.EACCES}
	got := a.openRefusal(refusal, before)
	if !errors.Is(got, ErrRaced) {
		t.Errorf("openRefusal(refused, entry gone) = %v, want ErrRaced", got)
	}
	if !errors.Is(got, syscall.EACCES) {
		t.Errorf("openRefusal(refused, entry gone) = %v, want the kernel's refusal in the chain", got)
	}
	if name, ok := FailedName(got); !ok || name != path {
		t.Errorf("FailedName = %q (ok %v), want %q on the race", name, ok, path)
	}
}

// TestOpenRefusal_UnreadableNameKeepsTheRefusalUnclassed is the other arm: a
// re-read that fails for any other reason, here the attempt's directory
// closed under it, establishes no race, so the kernel's refusal is named and
// returned as it stands.
func TestOpenRefusal_UnreadableNameKeepsTheRefusalUnclassed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.lock")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("seed the lock file: %v", err)
	}
	before, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat the lock file: %v", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	_ = root.Close()

	a := leaseAttempt{dir: root, base: "app.lock", name: path, whole: true}
	refusal := &fs.PathError{Op: "openat", Path: a.base, Err: syscall.EACCES}
	got := a.openRefusal(refusal, before)
	if errors.Is(got, ErrRaced) {
		t.Errorf("openRefusal(refused, unreadable name) = %v, want no race verdict", got)
	}
	if !errors.Is(got, syscall.EACCES) {
		t.Errorf("openRefusal(refused, unreadable name) = %v, want the kernel's refusal returned", got)
	}
	if name, ok := FailedName(got); !ok || name != path {
		t.Errorf("FailedName = %q (ok %v), want %q on the refusal", name, ok, path)
	}
}

// TestOpenRefusal_ARefusalNoRegularFileGivesIsRaced pins openRefusal's
// classes where the name holds the very regular file the attempt read: a
// refusal that file's open cannot give means the open met another object,
// gone again. A link's errnos and os.Root's own refusal are a link refusal
// that is also ErrRaced, the other structural errnos ErrRaced; an access
// refusal is the file's own, returned as it stands.
func TestOpenRefusal_ARefusalNoRegularFileGivesIsRaced(t *testing.T) {
	escapeRoot, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, escape := escapeRoot.OpenFile("..", os.O_RDONLY, 0)
	_ = escapeRoot.Close()
	escapePE, ok := escape.(*fs.PathError) //nolint:errorlint // os.Root's own error, unwrapped
	if !ok || !rootOwnRefusal(escape) {
		t.Fatalf("os.Root's refusal of \"..\" = %v, want an errno-free *fs.PathError", escape)
	}
	type row struct {
		name           string
		refusal, cause error
		symlink, raced bool
	}
	openErr := func(errno syscall.Errno) error { return &fs.PathError{Op: "openat", Path: "app.lock", Err: errno} }
	rows := []row{
		{"a directory opened for writing", openErr(syscall.EISDIR), syscall.EISDIR, false, true},
		{"a link through a non-directory", openErr(syscall.ENOTDIR), syscall.ENOTDIR, false, true},
		{"a device with no driver", openErr(syscall.ENXIO), syscall.ENXIO, false, true},
		{"a link's ELOOP", openErr(syscall.ELOOP), syscall.ELOOP, true, true},
		{"a link's EMLINK", openErr(syscall.EMLINK), syscall.EMLINK, true, true},
		{"EINVAL", openErr(syscall.EINVAL), syscall.EINVAL, false, false},
		{"os.Root's own refusal", escape, escapePE.Err, true, true},
		{"an access refusal", openErr(syscall.EACCES), syscall.EACCES, false, false},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			path := newLockFile(t)
			before, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			a, closeDir, err := resolveLeaseAttempt(leaseTarget{name: path})
			if err != nil {
				t.Fatalf("resolve the attempt: %v", err)
			}
			defer closeDir()
			got := a.openRefusal(tc.refusal, before)
			if errors.Is(got, ErrSymlinkTarget) != tc.symlink || errors.Is(got, ErrRaced) != tc.raced {
				t.Errorf("openRefusal(%v, the file back) = %v, want ErrSymlinkTarget %t, ErrRaced %t", tc.refusal, got, tc.symlink, tc.raced)
			}
			if !errors.Is(got, tc.cause) {
				t.Errorf("openRefusal(%v) = %v, want the open's refusal in the chain", tc.refusal, got)
			}
			if name, ok := FailedName(got); !ok || name != path {
				t.Errorf("FailedName = %q (ok %v), want %q", name, ok, path)
			}
		})
	}
}

func TestAcquireLease_RetriesAReplacedLockFile(t *testing.T) {
	for _, form := range blockingLeaseForms {
		t.Run(form.name, func(t *testing.T) {
			path := newLockFile(t)
			stubLeaseLockedHook(t, replaceOnce(t))
			l, err := form.take(t.Context(), path)
			if err != nil {
				t.Fatalf("err = %v, want a lease on the new lock file", err)
			}
			defer func() { _ = l.Close() }()
			if ok, err := l.Covers(); !ok || err != nil {
				t.Errorf("Covers = (%v, %v), want (true, nil)", ok, err)
			}
		})
	}
}

// Nobody holds the lease while its lock file keeps being replaced, so a
// waiter whose context ends reports the race, not a holder.
func TestAcquireLease_ContextEndWhileTheLockFileKeepsBeingReplacedIsRaced(t *testing.T) {
	for _, form := range blockingLeaseForms {
		t.Run(form.name, func(t *testing.T) {
			path := newLockFile(t)
			stubLeaseLockedHook(t, func(path string) {
				if err := os.Remove(path); err != nil {
					t.Errorf("remove lock file: %v", err)
				}
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Errorf("recreate lock file: %v", err)
				}
			})
			ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
			defer cancel()
			l, err := form.take(ctx, path)
			if !errors.Is(err, ErrRaced) || !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("err = %v, want ErrRaced and context.DeadlineExceeded", err)
			}
			if errors.Is(err, ErrLeaseHeld) {
				t.Errorf("err = %v, want it not to match ErrLeaseHeld: nobody held the lease", err)
			}
			closeIfLease(l)
		})
	}
}

// A tick that fired before ctx ended must not start one more attempt, which
// could return a lease after ctx is done. The hook ends ctx during the first
// attempt and holds it past one poll, so a tick is pending when the wait
// selects.
func TestAcquireLease_NoAttemptStartsOnceContextIsDone(t *testing.T) {
	for _, form := range blockingLeaseForms {
		t.Run(form.name, func(t *testing.T) {
			for range 20 {
				path := newLockFile(t)
				ctx, cancel := context.WithCancel(t.Context())
				var attempts int
				replace := replaceOnce(t)
				stubLeaseLockedHook(t, func(path string) {
					attempts++
					replace(path)
					cancel()
					pause(t, leasePollInterval+10*time.Millisecond)
				})
				l, err := form.take(ctx, path)
				if attempts != 1 {
					t.Errorf("attempts = %d, want 1: none starts once ctx is done", attempts)
				}
				if !errors.Is(err, ErrRaced) || !errors.Is(err, context.Canceled) {
					t.Errorf("err = %v, want ErrRaced and context.Canceled", err)
				}
				closeIfLease(l)
				cancel()
			}
		})
	}
}

func TestSharedLease_RefusedWhileExclusiveHeld(t *testing.T) {
	path := newLockFile(t)
	mustTryLease(t, path)
	if l, err := TrySharedLease(path); !errors.Is(err, ErrLeaseHeld) {
		closeIfLease(l)
		t.Errorf("TrySharedLease = %v, want ErrLeaseHeld", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if l, err := AcquireSharedLease(ctx, path); !errors.Is(err, ErrLeaseHeld) || !errors.Is(err, context.DeadlineExceeded) {
		closeIfLease(l)
		t.Errorf("AcquireSharedLease(200ms) = %v, want ErrLeaseHeld and DeadlineExceeded", err)
	}
}

func TestSharedLease_TwoHoldersTogether(t *testing.T) {
	t.Run("in one process", func(t *testing.T) {
		path := newLockFile(t)
		mustTrySharedLease(t, path)
		mustTrySharedLease(t, path)
		if l, err := TryLease(path); !errors.Is(err, ErrLeaseHeld) {
			closeIfLease(l)
			t.Errorf("TryLease beside two shared holders = %v, want ErrLeaseHeld", err)
		}
	})
	t.Run("across two processes", func(t *testing.T) {
		path := newLockFile(t)
		startLeaseHolder(t, path, "hold-shared")
		l := mustTrySharedLease(t, path)
		if code := runLeaseTry(t, path, "try"); code != leaseExitHeld {
			t.Errorf("child TryLease beside two shared holders exited %d, want %d (ErrLeaseHeld)", code, leaseExitHeld)
		}
		_ = l.Close()
		if code := runLeaseTry(t, path, "try-shared"); code != 0 {
			t.Errorf("child TrySharedLease beside a shared holder exited %d, want 0", code)
		}
	})
}

func TestAcquireLease_WaitsOnSharedHolders(t *testing.T) {
	path := newLockFile(t)
	first, err := TrySharedLease(path)
	if err != nil {
		t.Fatalf("TrySharedLease: %v", err)
	}
	second, err := TrySharedLease(path)
	if err != nil {
		t.Fatalf("TrySharedLease: %v", err)
	}
	got := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		l, err := AcquireLease(ctx, path)
		closeIfLease(l)
		got <- err
	}()

	pause(t, 150*time.Millisecond)
	_ = first.Close()
	pause(t, 150*time.Millisecond)
	select {
	case err := <-got:
		t.Fatalf("AcquireLease returned %v while a shared holder remained, want it waiting", err)
	default:
	}
	_ = second.Close()
	if err := <-got; err != nil {
		t.Errorf("AcquireLease after the last shared Close = %v, want a lease", err)
	}
}

func TestSharedLease_MissingFileIsNotExist(t *testing.T) {
	for _, form := range sharedLeaseForms {
		t.Run(form.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "app.lock")
			if l, err := form.take(t.Context(), path); !errors.Is(err, fs.ErrNotExist) {
				closeIfLease(l)
				t.Errorf("err = %v, want fs.ErrNotExist", err)
			}
			if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("Lstat(lock file) = %v, want fs.ErrNotExist: a shared lease creates nothing", err)
			}
		})
	}
}

// A writer of an ancestor that redirects the lock file's directory while an
// absolute-path lease creates its lock file moves no step: the temp is linked
// in, and removed from, the directory the attempt opened, and the lease then
// finds its name reaching another file and takes the lock there on a retry.
// Serial: enforceMode is package state.
func TestAcquireLease_AnAncestorRedirectedDuringTheCreateMovesNoStep(t *testing.T) {
	dir := t.TempDir()
	parent := filepath.Join(dir, "p")
	mkdirStat(t, parent)
	mkdirStat(t, filepath.Join(dir, "other"))
	stubModeProof(t, redirectOnce(t, parent, "other"))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	l, err := AcquireLease(ctx, filepath.Join(parent, "app.lock"))
	if err != nil {
		t.Fatalf("AcquireLease() = %v, want a lease", err)
	}
	defer func() { _ = l.Close() }()
	if covers, err := l.Covers(); err != nil || !covers {
		t.Errorf("Covers() = (%t, %v), want (true, nil)", covers, err)
	}
	assertLockEntryOnly(t, parent+".moved")
}

// The single-attempt form of the create redirect: TryLease is ErrRaced, the
// lock file it published is in the directory it opened, and the directory the
// redirect leads to gets nothing. Serial: enforceMode is package state.
func TestTryLease_AnAncestorRedirectedDuringTheCreateIsRacedAndMovesNoStep(t *testing.T) {
	dir := t.TempDir()
	parent, other := filepath.Join(dir, "p"), filepath.Join(dir, "other")
	mkdirStat(t, parent)
	mkdirStat(t, other)
	stubModeProof(t, redirectOnce(t, parent, "other"))

	l, err := TryLease(filepath.Join(parent, "app.lock"))
	if l != nil {
		_ = l.Close()
	}
	if !errors.Is(err, ErrRaced) {
		t.Fatalf("TryLease() = %v, want ErrRaced", err)
	}
	assertLockEntryOnly(t, parent+".moved")
	if entries, err := os.ReadDir(other); err != nil || len(entries) != 0 {
		t.Errorf("the directory the redirect leads to holds %v (%v), want nothing", entries, err)
	}
}

// assertLockEntryOnly fails unless dir holds exactly one entry, the regular
// app.lock the attempt published there.
func assertLockEntryOnly(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "app.lock" || !entries[0].Type().IsRegular() {
		t.Errorf("%s holds %v, want exactly the regular app.lock the attempt published", dir, entries)
	}
}

// A writer of an ancestor that redirects the lock file's directory between
// the attempt's lstat and its open of an existing lock file gets the attempt
// no lock on the file the redirect leads to, nor any open of it: the open
// goes through the directory the attempt opened, and the final check finds
// the caller's name moved, so TryLease is ErrRaced and that file stays free.
// Serial: leaseOpenHook is package state.
func TestTryLease_AnAncestorRedirectedBeforeTheOpenIsRaced(t *testing.T) {
	dir := t.TempDir()
	parent, other := filepath.Join(dir, "p"), filepath.Join(dir, "other")
	mkdirStat(t, parent)
	mkdirStat(t, other)
	for _, d := range []string{parent, other} {
		if err := os.WriteFile(filepath.Join(d, "app.lock"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	opened := watchOpens(t, filepath.Join(other, "app.lock"))
	redirect := redirectOnce(t, parent, "other")
	orig, origOpened := leaseOpenHook, leaseOpenedHook
	t.Cleanup(func() { leaseOpenHook, leaseOpenedHook = orig, origOpened })
	leaseOpenHook = func(string) { redirect() }
	confirmed := false
	leaseOpenedHook = func(string) { confirmed = true }

	l, err := TryLease(filepath.Join(parent, "app.lock"))
	if l != nil {
		_ = l.Close()
	}
	if !errors.Is(err, ErrRaced) {
		t.Fatalf("TryLease() = %v, want ErrRaced", err)
	}
	if opened() {
		t.Error("the lock file the redirect leads to was opened")
	}
	if !confirmed {
		t.Error("the opened lock file failed the compare with the look: it was not the one in the opened directory")
	}
	leaseOpenHook = orig
	theirs, err := TryLease(filepath.Join(other, "app.lock"))
	if err != nil {
		t.Fatalf("TryLease(the redirect target) = %v, want it free", err)
	}
	_ = theirs.Close()
}
