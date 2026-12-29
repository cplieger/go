package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Reach holds the lease's lock over its whole sample: the lock is held at the
// list read, and a Close started there waits on that lock until Reach returns.
func TestLease_ReachAndCloseDoNotOverlap(t *testing.T) {
	l, err := TryLease(filepath.Join(t.TempDir(), "app.lock"))
	if err != nil {
		t.Fatalf("TryLease = %v, want nil", err)
	}
	closed := make(chan error, 1)
	sampled := false
	fakeXattrs(t, func(int, string, []byte) (int, error) {
		if sampled {
			return 0, syscall.ENODATA
		}
		sampled = true
		if l.mu.TryLock() {
			l.mu.Unlock()
			t.Error("Reach read the list without holding the lease's lock")
		}
		go func() { closed <- l.Close() }()
		if err := awaitCloseParked(closed); err != nil {
			t.Error(err)
		}
		return 0, syscall.ENODATA
	})
	if _, err := l.Reach(); err != nil {
		t.Fatalf("Reach = %v, want nil", err)
	}
	if !sampled {
		t.Fatal("Reach read no access-control list")
	}
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close = %v, want nil", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not return after Reach")
	}
}

// awaitCloseParked polls the goroutine dump until a (*Lease).Close is parked
// on a mutex. A Close that returns first is put back on closed and reported.
func awaitCloseParked(closed chan error) error {
	buf := make([]byte, 1<<20)
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		select {
		case err := <-closed:
			closed <- err
			return errors.New("Close returned inside Reach's sample")
		default:
		}
		for g := range strings.SplitSeq(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
			if strings.Contains(g, "[sync.Mutex.Lock") && strings.Contains(g, "filesafe.(*Lease).Close") {
				return nil
			}
		}
	}
	return errors.New("Close neither returned nor waited on the lease's lock within 10s")
}

// Reach reads the list again at each call: a list change alone, with the
// mode unchanged, shows in the next report.
func TestLease_ReachReadsTheListAtEachCall(t *testing.T) {
	l, err := TryLease(filepath.Join(t.TempDir(), "app.lock"))
	if err != nil {
		t.Fatalf("TryLease = %v, want nil", err)
	}
	defer func() { _ = l.Close() }()
	lists := map[string][]byte{}
	fakeXattrs(t, serveMany(lists))
	got, err := l.Reach()
	if err != nil {
		t.Fatalf("Reach = %v, want nil", err)
	}
	assertReach(t, got, nil)
	lists[xattrNFS4XDR] = buildNFS4List(zfsOwnerFull, strangerRW, zfsGroupTrivial, zfsEveryoneTrivial)
	if got, err = l.Reach(); err != nil {
		t.Fatalf("Reach after the list change = %v, want nil", err)
	}
	assertReach(t, got, &Reach{Kind: ReachFile, Principals: PrincipalNamedUser})
}

func TestLease_ReachIsReadAtEachCall(t *testing.T) {
	withoutLists(t)
	path := filepath.Join(t.TempDir(), "app.lock")
	l, err := TryLease(path)
	if err != nil {
		t.Fatalf("TryLease = %v, want nil", err)
	}
	defer func() { _ = l.Close() }()
	got, err := l.Reach()
	if err != nil {
		t.Fatalf("Reach = %v, want nil", err)
	}
	assertReach(t, got, nil)
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err = l.Reach(); err != nil {
		t.Fatalf("Reach after chmod = %v, want nil", err)
	}
	assertReach(t, got, &Reach{Kind: ReachFile, Principals: PrincipalGroupBits | PrincipalOtherBits})
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err = l.Reach(); err != nil {
		t.Fatalf("Reach after the fix = %v, want nil", err)
	}
	assertReach(t, got, nil)
}

func TestLease_ReachAfterClose(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.lock")
	l, err := TryLease(path)
	if err != nil {
		t.Fatalf("TryLease = %v, want nil", err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	reach, err := l.Reach()
	if !errors.Is(err, fs.ErrClosed) || reach != nil {
		t.Fatalf("Reach after Close = %v, %v, want nil, fs.ErrClosed", reach, err)
	}
	if strings.Contains(err.Error(), filepath.Dir(path)) {
		t.Errorf("Error() = %q, want no path", err)
	}
	if got, ok := FailedName(err); !ok || got != path {
		t.Errorf("FailedName = %q, %v, want %q, true", got, ok, path)
	}
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		t.Errorf("errors.As reached a path error naming %q, want a path-free cause", pe.Path)
	}
}

// Reach reads the locked file, not its name: with the lock file moved aside
// and another file at its name, Covers is false and Reach reports the held
// file's mode.
func TestLease_ReachReadsTheHeldFileNotTheName(t *testing.T) {
	withoutLists(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "app.lock")
	l, err := TryLease(path)
	if err != nil {
		t.Fatalf("TryLease = %v, want nil", err)
	}
	defer func() { _ = l.Close() }()
	aside := filepath.Join(dir, "aside.lock")
	if err := os.Rename(path, aside); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if covers, err := l.Covers(); err != nil || covers {
		t.Fatalf("Covers = %v, %v, want false, nil", covers, err)
	}
	if err := os.Chmod(aside, 0o640); err != nil {
		t.Fatal(err)
	}
	got, err := l.Reach()
	if err != nil {
		t.Fatalf("Reach = %v, want nil", err)
	}
	assertReach(t, got, &Reach{Kind: ReachFile, Principals: PrincipalGroupBits})
}

func TestLease_ReachRefusesAnOwnerChange(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("chown to another user needs root")
	}
	path := filepath.Join(t.TempDir(), "app.lock")
	l, err := TryLease(path)
	if err != nil {
		t.Fatalf("TryLease = %v, want nil", err)
	}
	defer func() { _ = l.Close() }()
	if err := os.Chown(path, int(strangerUID), int(strangerUID)); err != nil {
		t.Fatal(err)
	}
	if reach, err := l.Reach(); !errors.Is(err, ErrNotOwned) || reach != nil {
		t.Errorf("Reach after chown = %v, %v, want nil, ErrNotOwned", reach, err)
	}
}
