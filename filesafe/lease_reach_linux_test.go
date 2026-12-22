package filesafe

import (
	"errors"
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
