package filesafe

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// leaseFuzzSeeds seeds a root-relative lease target with the name shapes the
// validator refuses, an entry, a nested entry whose parent exists, and names
// whose parent does not.
func leaseFuzzSeeds(f *testing.F) {
	for _, name := range []string{
		"app.lock", "", ".", "..", "/etc/passwd", "has\x00null",
		"sub/app.lock", "sub/../app.lock", "../escape",
		"tok3n-abc123/state.json", "missing/app.lock",
	} {
		f.Add(name)
	}
}

// leaseFuzzRoot is one iteration's root: a fresh temp dir holding one
// subdirectory, so a nested name is reachable without a lease creating it.
func leaseFuzzRoot(t *testing.T) (*os.Root, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot(%q) = %v", dir, err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root, dir
}

// leaseFuzzGate reports whether name is one the validator refuses, and fails
// unless err is that refusal verbatim with nothing of the host layout in it.
func leaseFuzzGate(t *testing.T, dir, name string, err error) bool {
	t.Helper()
	_, gate := validateRootEntry(name)
	if gate == nil {
		return false
	}
	switch {
	case err == nil:
		t.Fatalf("lease on %q = nil error, want the validator's %v", name, gate)
	case err.Error() != gate.Error():
		t.Fatalf("lease on %q = %q, want the validator's own %q", name, err, gate)
	case strings.Contains(err.Error(), dir):
		t.Fatalf("refusal of %q names the root's own path: %q", name, err)
	}
	return true
}

// plantLeaseLock creates a 0600 lock file at clean through root, the shape a
// shared lease requires, and reports whether the name could hold one.
func plantLeaseLock(t *testing.T, root *os.Root, clean string) bool {
	t.Helper()
	f, err := root.OpenFile(clean, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return false
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close(%q) = %v", clean, err)
	}
	// The umask applies to the create, and a lease refuses a mode wider than
	// 0600.
	if err := root.Chmod(clean, 0o600); err != nil {
		t.Fatalf("Chmod(%q) = %v", clean, err)
	}
	return true
}

// coversItsOwnName fails unless the lease's locked file is still the one its
// name reaches, and unless that file resolves inside the root's directory.
func coversItsOwnName(t *testing.T, dir, name, clean string, l *Lease) {
	t.Helper()
	ok, err := l.Covers()
	if err != nil || !ok {
		t.Fatalf("Covers() for %q = %v, %v; want true, nil", name, ok, err)
	}
	real, err := filepath.EvalSymlinks(filepath.Join(dir, clean))
	if err != nil {
		t.Fatalf("EvalSymlinks(%q) = %v", filepath.Join(dir, clean), err)
	}
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q) = %v", dir, err)
	}
	if !strings.HasPrefix(real, realDir) {
		t.Fatalf("the locked file escaped the root: %q not under %q", real, realDir)
	}
}

// releaseFreesTheName fails unless closing the lease leaves the name takeable
// again, which is what makes a lease a lease rather than a one-shot flag.
func releaseFreesTheName(t *testing.T, root *os.Root, name string, l *Lease) {
	t.Helper()
	if err := l.Close(); err != nil {
		t.Fatalf("Close() for %q = %v", name, err)
	}
	again, err := TryLeaseInRoot(root, name)
	if err != nil {
		t.Fatalf("TryLeaseInRoot(%q) after the release = %v, want nil", name, err)
	}
	if err := again.Close(); err != nil {
		t.Fatalf("Close() of the retaken lease on %q = %v", name, err)
	}
}

// exclusiveIsRefused fails unless an exclusive attempt on a name already
// leased is refused with ErrLeaseHeld.
func exclusiveIsRefused(t *testing.T, root *os.Root, name string) {
	t.Helper()
	if _, err := TryLeaseInRoot(root, name); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("TryLeaseInRoot(%q) on a leased name = %v, want ErrLeaseHeld", name, err)
	}
}

func FuzzTryLeaseInRoot(f *testing.F) {
	leaseFuzzSeeds(f)

	f.Fuzz(func(t *testing.T, name string) {
		root, dir := leaseFuzzRoot(t)

		l, err := TryLeaseInRoot(root, name)
		if leaseFuzzGate(t, dir, name, err) || err != nil {
			return // a refusal's own class is pinned by the unit suite
		}
		clean, _ := validateRootEntry(name)
		coversItsOwnName(t, dir, name, clean, l)
		if _, err := TryLeaseInRoot(root, name); !errors.Is(err, ErrLeaseHeld) {
			t.Fatalf("a second TryLeaseInRoot(%q) while held = %v, want ErrLeaseHeld", name, err)
		}
		releaseFreesTheName(t, root, name, l)
	})
}

func FuzzAcquireLeaseInRoot(f *testing.F) {
	leaseFuzzSeeds(f)

	f.Fuzz(func(t *testing.T, name string) {
		root, dir := leaseFuzzRoot(t)
		clean, _ := validateRootEntry(name)

		// A context already done stops the call before it touches the name,
		// which is what makes a lease safe to take under a deadline.
		_, pre := root.Lstat(clean)
		done, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := AcquireLeaseInRoot(done, root, name)
		if leaseFuzzGate(t, dir, name, err) {
			return
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("AcquireLeaseInRoot(%q) on a done context = %v, want context.Canceled", name, err)
		}
		if _, post := root.Lstat(clean); (pre == nil) != (post == nil) {
			t.Fatalf("the refused attempt on %q changed the name: %v, was %v", name, post, pre)
		}

		l, err := AcquireLeaseInRoot(t.Context(), root, name)
		if err != nil {
			return
		}
		coversItsOwnName(t, dir, name, clean, l)
		exclusiveIsRefused(t, root, name)
		releaseFreesTheName(t, root, name, l)
	})
}

func FuzzTrySharedLeaseInRoot(f *testing.F) {
	leaseFuzzSeeds(f)

	f.Fuzz(func(t *testing.T, name string) {
		root, dir := leaseFuzzRoot(t)

		l, err := TrySharedLeaseInRoot(root, name)
		if leaseFuzzGate(t, dir, name, err) {
			return
		}
		clean, _ := validateRootEntry(name)
		if _, lErr := root.Lstat(clean); errors.Is(lErr, fs.ErrNotExist) {
			// A shared lease never creates the lock file, so it can never lock
			// a file it made at a name an attacker also reaches.
			if !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("TrySharedLeaseInRoot(%q) with no lock file = %v, want fs.ErrNotExist", name, err)
			}
			if _, postErr := root.Lstat(clean); !errors.Is(postErr, fs.ErrNotExist) {
				t.Fatalf("the refused shared lease on %q created %v", name, postErr)
			}
		}
		if err != nil {
			if !plantLeaseLock(t, root, clean) {
				return
			}
			if l, err = TrySharedLeaseInRoot(root, name); err != nil {
				return
			}
		}
		coversItsOwnName(t, dir, name, clean, l)
		second, err := TrySharedLeaseInRoot(root, name)
		if err != nil {
			t.Fatalf("a second shared lease on %q = %v, want nil", name, err)
		}
		exclusiveIsRefused(t, root, name)
		if err := second.Close(); err != nil {
			t.Fatalf("Close() of the second shared lease on %q = %v", name, err)
		}
		if err := l.Close(); err != nil {
			t.Fatalf("Close() for %q = %v", name, err)
		}
	})
}

func FuzzAcquireSharedLeaseInRoot(f *testing.F) {
	leaseFuzzSeeds(f)

	f.Fuzz(func(t *testing.T, name string) {
		root, dir := leaseFuzzRoot(t)
		clean, _ := validateRootEntry(name)

		done, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := AcquireSharedLeaseInRoot(done, root, name)
		if leaseFuzzGate(t, dir, name, err) {
			return
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("AcquireSharedLeaseInRoot(%q) on a done context = %v, want context.Canceled", name, err)
		}

		if !plantLeaseLock(t, root, clean) {
			return
		}
		l, err := AcquireSharedLeaseInRoot(t.Context(), root, name)
		if err != nil {
			return
		}
		coversItsOwnName(t, dir, name, clean, l)
		exclusiveIsRefused(t, root, name)
		if err := l.Close(); err != nil {
			t.Fatalf("Close() for %q = %v", name, err)
		}
	})
}
