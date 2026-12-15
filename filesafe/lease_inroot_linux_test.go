package filesafe

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"
)

// leaseRootForm is one root-relative lease entry point, so a refusal is
// pinned for each.
type leaseRootForm struct {
	take func(ctx context.Context, root *os.Root, name string) (*Lease, error)
	name string
}

var (
	acquireRootForm = leaseRootForm{name: "AcquireLeaseInRoot", take: AcquireLeaseInRoot}
	tryRootForm     = leaseRootForm{name: "TryLeaseInRoot", take: func(_ context.Context, r *os.Root, n string) (*Lease, error) {
		return TryLeaseInRoot(r, n)
	}}
	acquireSharedRootForm = leaseRootForm{name: "AcquireSharedLeaseInRoot", take: AcquireSharedLeaseInRoot}
	trySharedRootForm     = leaseRootForm{name: "TrySharedLeaseInRoot", take: func(_ context.Context, r *os.Root, n string) (*Lease, error) {
		return TrySharedLeaseInRoot(r, n)
	}}

	allLeaseRootForms    = []leaseRootForm{acquireRootForm, tryRootForm, acquireSharedRootForm, trySharedRootForm}
	sharedLeaseRootForms = []leaseRootForm{acquireSharedRootForm, trySharedRootForm}
)

func mustOpenRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot(%s): %v", dir, err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root
}

func mustTryLeaseInRoot(t *testing.T, root *os.Root, name string) *Lease {
	t.Helper()
	l, err := TryLeaseInRoot(root, name)
	if err != nil {
		t.Fatalf("TryLeaseInRoot(%s) = %v, want a lease", name, err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func mustAcquireLeaseInRoot(t *testing.T, root *os.Root, name string) *Lease {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	l, err := AcquireLeaseInRoot(ctx, root, name)
	if err != nil {
		t.Fatalf("AcquireLeaseInRoot(%s) = %v, want a lease", name, err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func seedLockFile(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("seed lock file: %v", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatalf("chmod lock file: %v", err)
	}
}

func TestLeaseInRoot_AncestorSwapKeepsTheOpenedDirectorysLockFile(t *testing.T) {
	base := t.TempDir()
	for _, name := range []string{"a", "b"} {
		if err := os.Mkdir(filepath.Join(base, name), 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", name, err)
		}
		seedLockFile(t, filepath.Join(base, name, "app.lock"))
	}
	live := filepath.Join(base, "live")
	if err := os.Symlink("a", live); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	root := mustOpenRoot(t, live)
	if err := os.Remove(live); err != nil {
		t.Fatalf("remove the ancestor symlink: %v", err)
	}
	if err := os.Symlink("b", live); err != nil {
		t.Fatalf("repoint the ancestor symlink: %v", err)
	}

	// Reported, not fatal: a failed acquisition must still let the two
	// properties below fail on their own messages.
	l, leaseErr := TryLeaseInRoot(root, "app.lock")
	if leaseErr != nil {
		t.Errorf("TryLeaseInRoot(app.lock) = %v, want the lease on the opened directory's lock file", leaseErr)
	} else {
		defer func() { _ = l.Close() }()
	}
	if other, err := TryLease(filepath.Join(base, "a", "app.lock")); !errors.Is(err, ErrLeaseHeld) {
		closeIfLease(other)
		t.Errorf("TryLease(a/app.lock) = %v, want ErrLeaseHeld: the lease holds the lock file the root was opened at", err)
	}
	free, err := TryLease(filepath.Join(base, "b", "app.lock"))
	if err != nil {
		t.Errorf("TryLease(b/app.lock) = %v, want a lease: the swapped-in directory was never locked", err)
	}
	closeIfLease(free)
	if leaseErr == nil {
		if ok, err := l.Covers(); !ok || err != nil {
			t.Errorf("Covers after the ancestor swap = (%v, %v), want (true, nil)", ok, err)
		}
	}
}

func TestLeaseInRoot_Covers(t *testing.T) {
	t.Run("in place", func(t *testing.T) {
		root := mustOpenRoot(t, t.TempDir())
		l := mustTryLeaseInRoot(t, root, "app.lock")
		if ok, err := l.Covers(); !ok || err != nil {
			t.Errorf("Covers = (%v, %v), want (true, nil)", ok, err)
		}
	})
	t.Run("removed", func(t *testing.T) {
		dir := t.TempDir()
		root := mustOpenRoot(t, dir)
		l := mustTryLeaseInRoot(t, root, "app.lock")
		if err := os.Remove(filepath.Join(dir, "app.lock")); err != nil {
			t.Fatalf("remove: %v", err)
		}
		if ok, err := l.Covers(); ok || err != nil {
			t.Errorf("Covers = (%v, %v), want (false, nil)", ok, err)
		}
	})
	t.Run("removed and made again", func(t *testing.T) {
		dir := t.TempDir()
		root := mustOpenRoot(t, dir)
		l := mustTryLeaseInRoot(t, root, "app.lock")
		if err := os.Remove(filepath.Join(dir, "app.lock")); err != nil {
			t.Fatalf("remove: %v", err)
		}
		seedLockFile(t, filepath.Join(dir, "app.lock"))
		if ok, err := l.Covers(); ok || err != nil {
			t.Errorf("Covers = (%v, %v), want (false, nil)", ok, err)
		}
	})
	t.Run("after the caller closed the root", func(t *testing.T) {
		root, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatalf("OpenRoot: %v", err)
		}
		l := mustTryLeaseInRoot(t, root, "app.lock")
		if err := root.Close(); err != nil {
			t.Fatalf("close the root: %v", err)
		}
		ok, err := l.Covers()
		if ok || !errors.Is(err, fs.ErrClosed) {
			t.Errorf("Covers = (%v, %v), want (false, fs.ErrClosed): the verdict is read through the root", ok, err)
		}
	})
}

func TestTryLeaseInRoot_ExcludesASecondLeaseOnOneRoot(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	root := mustOpenRoot(t, dir)
	first := mustTryLeaseInRoot(t, root, "sub/app.lock")

	created := filepath.Join(dir, "sub", "app.lock")
	fi, err := os.Lstat(created)
	if err != nil {
		t.Fatalf("Lstat the created lock file: %v", err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Errorf("created lock file mode = %#o, want 0600", got)
	}
	if l, err := TryLeaseInRoot(root, "sub/app.lock"); !errors.Is(err, ErrLeaseHeld) {
		closeIfLease(l)
		t.Fatalf("second TryLeaseInRoot on one root = %v, want ErrLeaseHeld", err)
	}
	if l, err := TryLease(created); !errors.Is(err, ErrLeaseHeld) {
		closeIfLease(l)
		t.Errorf("TryLease on the same lock file = %v, want ErrLeaseHeld", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	mustTryLeaseInRoot(t, root, "sub/app.lock")
}

func TestSharedLeaseInRoot_TwoHoldersAndAnExclusiveRefused(t *testing.T) {
	dir := t.TempDir()
	seedLockFile(t, filepath.Join(dir, "app.lock"))
	root := mustOpenRoot(t, dir)

	for _, form := range sharedLeaseRootForms {
		l, err := form.take(t.Context(), root, "app.lock")
		if err != nil {
			t.Fatalf("%s = %v, want a shared lease beside the others", form.name, err)
		}
		t.Cleanup(func() { _ = l.Close() })
	}
	if l, err := TryLeaseInRoot(root, "app.lock"); !errors.Is(err, ErrLeaseHeld) {
		closeIfLease(l)
		t.Errorf("TryLeaseInRoot beside two shared holders = %v, want ErrLeaseHeld", err)
	}
}

func TestSharedLeaseInRoot_MissingFileIsNotExist(t *testing.T) {
	for _, form := range sharedLeaseRootForms {
		t.Run(form.name, func(t *testing.T) {
			dir := t.TempDir()
			root := mustOpenRoot(t, dir)
			if l, err := form.take(t.Context(), root, "app.lock"); !errors.Is(err, fs.ErrNotExist) {
				closeIfLease(l)
				t.Errorf("err = %v, want fs.ErrNotExist", err)
			}
			if _, err := os.Lstat(filepath.Join(dir, "app.lock")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("Lstat(lock file) = %v, want fs.ErrNotExist: a shared lease creates nothing", err)
			}
		})
	}
}

func TestLeaseInRoot_RejectsBadArguments(t *testing.T) {
	cases := []struct {
		want error
		name string
		arg  string
	}{
		{name: "empty", arg: "", want: ErrEmptyPath},
		{name: "absolute", arg: "/tmp/app.lock", want: ErrUnsafePath},
		{name: "null byte", arg: "app\x00.lock", want: ErrUnsafePath},
		{name: "the root itself", arg: ".", want: ErrUnsafePath},
		{name: "a parent", arg: "sub/..", want: ErrUnsafePath},
	}
	for _, form := range allLeaseRootForms {
		t.Run(form.name, func(t *testing.T) {
			root := mustOpenRoot(t, t.TempDir())
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					if l, err := form.take(t.Context(), root, tc.arg); !errors.Is(err, tc.want) {
						closeIfLease(l)
						t.Errorf("err = %v, want %v", err, tc.want)
					}
				})
			}
			t.Run("nil root", func(t *testing.T) {
				if l, err := form.take(t.Context(), nil, "app.lock"); !errors.Is(err, ErrUnsafePath) {
					closeIfLease(l)
					t.Errorf("err = %v, want ErrUnsafePath", err)
				}
			})
		})
	}
}

func TestLeaseInRoot_RefusesTheWrongLockFile(t *testing.T) {
	for _, form := range allLeaseRootForms {
		t.Run(form.name, func(t *testing.T) {
			t.Run("a symlink to a regular file", func(t *testing.T) {
				dir := t.TempDir()
				seedLockFile(t, filepath.Join(dir, "real.lock"))
				if err := os.Symlink("real.lock", filepath.Join(dir, "app.lock")); err != nil {
					t.Fatalf("symlink: %v", err)
				}
				root := mustOpenRoot(t, dir)
				if l, err := form.take(t.Context(), root, "app.lock"); !errors.Is(err, ErrSymlinkTarget) {
					closeIfLease(l)
					t.Errorf("err = %v, want ErrSymlinkTarget", err)
				}
				l := mustTryLease(t, filepath.Join(dir, "real.lock"))
				_ = l.Close()
			})
			t.Run("a dangling symlink", func(t *testing.T) {
				dir := t.TempDir()
				if err := os.Symlink("missing.lock", filepath.Join(dir, "app.lock")); err != nil {
					t.Fatalf("symlink: %v", err)
				}
				root := mustOpenRoot(t, dir)
				if l, err := form.take(t.Context(), root, "app.lock"); !errors.Is(err, ErrSymlinkTarget) {
					closeIfLease(l)
					t.Errorf("err = %v, want ErrSymlinkTarget", err)
				}
				if _, err := os.Lstat(filepath.Join(dir, "missing.lock")); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("Lstat(link target) = %v, want fs.ErrNotExist: nothing created through the link", err)
				}
			})
			t.Run("a directory", func(t *testing.T) {
				dir := t.TempDir()
				if err := os.Mkdir(filepath.Join(dir, "app.lock"), 0o700); err != nil {
					t.Fatalf("mkdir: %v", err)
				}
				root := mustOpenRoot(t, dir)
				l, err := form.take(t.Context(), root, "app.lock")
				if !errors.Is(err, ErrNotRegular) {
					closeIfLease(l)
					t.Fatalf("err = %v, want ErrNotRegular", err)
				}
				nr, ok := errors.AsType[*NotRegularError](err)
				if !ok || !nr.Mode.IsDir() {
					t.Errorf("errors.As *NotRegularError = %v (ok %v), want a directory mode", nr, ok)
				}
			})
			t.Run("a wide mode is leased", func(t *testing.T) {
				dir := t.TempDir()
				path := filepath.Join(dir, "app.lock")
				seedLockFile(t, path)
				if err := os.Chmod(path, 0o644); err != nil {
					t.Fatalf("chmod: %v", err)
				}
				root := mustOpenRoot(t, dir)
				l, err := form.take(t.Context(), root, "app.lock")
				if err != nil {
					t.Fatalf("err = %v, want a lease: the lock file is data", err)
				}
				_ = l.Close()
			})
		})
	}
}

// stubLeaseOpenHook sets leaseOpenHook to fn, restoring it on test end.
// Callers must not use t.Parallel: package state.
func stubLeaseOpenHook(t *testing.T, fn func(base string)) {
	t.Helper()
	orig := leaseOpenHook
	t.Cleanup(func() { leaseOpenHook = orig })
	leaseOpenHook = fn
}

// TestLeaseInRoot_CreateThroughASwappedAncestorStaysInTheOpenedDirectory pins
// the create path of the ancestor-swap guard: with no lock file present, the
// lease creates and locks one in the directory the root was opened at, and an
// ancestor repointed after the root was opened touches neither that directory
// nor the one it now points at, leaving no temp behind.
func TestLeaseInRoot_CreateThroughASwappedAncestorStaysInTheOpenedDirectory(t *testing.T) {
	base := t.TempDir()
	for _, name := range []string{"a", "b"} {
		if err := os.Mkdir(filepath.Join(base, name), 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", name, err)
		}
	}
	live := filepath.Join(base, "live")
	if err := os.Symlink("a", live); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	root := mustOpenRoot(t, live)
	if err := os.Remove(live); err != nil {
		t.Fatalf("remove the ancestor symlink: %v", err)
	}
	if err := os.Symlink("b", live); err != nil {
		t.Fatalf("repoint the ancestor symlink: %v", err)
	}

	// Reported, not fatal: a failed acquisition must still let the two
	// properties below fail on their own messages.
	l, leaseErr := TryLeaseInRoot(root, "app.lock")
	if leaseErr != nil {
		t.Errorf("TryLeaseInRoot(app.lock) = %v, want the lease on a created lock file", leaseErr)
	} else {
		defer func() { _ = l.Close() }()
		if ok, err := l.Covers(); !ok || err != nil {
			t.Errorf("Covers = (%v, %v), want (true, nil)", ok, err)
		}
	}
	if other, err := TryLease(filepath.Join(base, "a", "app.lock")); !errors.Is(err, ErrLeaseHeld) {
		closeIfLease(other)
		t.Errorf("TryLease(a/app.lock) = %v, want ErrLeaseHeld: the lease created and holds it in the opened directory", err)
	}
	if _, err := os.Lstat(filepath.Join(base, "b", "app.lock")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Lstat(b/app.lock) = %v, want fs.ErrNotExist: the swapped-in directory was never touched", err)
	}
	assertNoTempLeak(t, filepath.Join(base, "a"))
	assertNoTempLeak(t, filepath.Join(base, "b"))
}

// TestLeaseInRoot_FinalSymlinkSwappedInBeforeTheOpenIsRefusedByTheKernel is
// astra's high: the name is a regular file at the pre-open lstat and becomes a
// symlink before the open. The open names base on the pinned parent's
// descriptor with O_NOFOLLOW, so the kernel refuses the link; no descriptor on
// its target is ever held and nothing is flocked, whatever the target is and
// whether or not the target is another name for the very file the lstat saw.
func TestLeaseInRoot_FinalSymlinkSwappedInBeforeTheOpenIsRefusedByTheKernel(t *testing.T) {
	cases := []struct {
		plant func(t *testing.T, dir string) string
		name  string
	}{
		{
			name: "a symlink to a file another holder locked",
			plant: func(t *testing.T, dir string) string {
				target := filepath.Join(dir, "other.lock")
				seedLockFile(t, target)
				mustTryLease(t, target)
				return target
			},
		},
		{
			name: "a symlink to a file with a wider mode",
			plant: func(t *testing.T, dir string) string {
				target := filepath.Join(dir, "other.lock")
				seedLockFile(t, target)
				if err := os.Chmod(target, 0o644); err != nil {
					t.Fatalf("chmod the target: %v", err)
				}
				return target
			},
		},
		{
			name: "a symlink to another name for the file the lstat saw",
			plant: func(t *testing.T, dir string) string {
				alias := filepath.Join(dir, "alias.lock")
				if err := os.Link(filepath.Join(dir, "app.lock"), alias); err != nil {
					t.Fatalf("hard link the lock file: %v", err)
				}
				return alias
			},
		},
		{
			name: "a symlink to a FIFO",
			plant: func(t *testing.T, dir string) string {
				target := filepath.Join(dir, "other.lock")
				if err := MkfifoForTest(target); err != nil {
					t.Skipf("mkfifo: %v", err)
				}
				return target
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			appPath := filepath.Join(dir, "app.lock")
			seedLockFile(t, appPath)
			target := tc.plant(t, dir)
			root := mustOpenRoot(t, dir)
			stubLeaseOpenHook(t, once(func() {
				if err := os.Remove(appPath); err != nil {
					t.Errorf("remove app.lock: %v", err)
				}
				if err := os.Symlink(filepath.Base(target), appPath); err != nil {
					t.Errorf("point app.lock at the target: %v", err)
				}
			}))
			flocked := false
			stubLeaseLockedHook(t, func(string) { flocked = true })

			if l, err := TryLeaseInRoot(root, "app.lock"); !errors.Is(err, ErrSymlinkTarget) {
				closeIfLease(l)
				t.Errorf("err = %v, want ErrSymlinkTarget: the kernel refused the link at the name", err)
			}
			if flocked {
				t.Error("the attempt flocked the symlink's target")
			}
		})
	}
}

// TestLeaseInRoot_SymlinkToTheSameInodeLeavesItUnlocked is the second half of
// the alias case: the inode the lstat saw keeps no lock from the refused
// attempt, which an identity check after the open cannot establish, because it
// cannot tell that inode apart from the one it meant to open.
func TestLeaseInRoot_SymlinkToTheSameInodeLeavesItUnlocked(t *testing.T) {
	dir := t.TempDir()
	appPath := filepath.Join(dir, "app.lock")
	seedLockFile(t, appPath)
	alias := filepath.Join(dir, "alias.lock")
	if err := os.Link(appPath, alias); err != nil {
		t.Fatalf("hard link the lock file: %v", err)
	}
	root := mustOpenRoot(t, dir)
	stubLeaseOpenHook(t, once(func() {
		if err := os.Remove(appPath); err != nil {
			t.Errorf("remove app.lock: %v", err)
		}
		if err := os.Symlink("alias.lock", appPath); err != nil {
			t.Errorf("point app.lock at the alias: %v", err)
		}
	}))

	l, err := TryLeaseInRoot(root, "app.lock")
	if !errors.Is(err, ErrSymlinkTarget) {
		t.Errorf("TryLeaseInRoot = %v, want ErrSymlinkTarget", err)
	}
	// The probe runs whatever the class was, and before the refused attempt's
	// descriptor is closed: an attempt that answered ErrSymlinkTarget while
	// keeping the lock is the defect this test exists for.
	free, probeErr := TryLease(alias)
	if probeErr != nil {
		t.Errorf("TryLease(alias.lock) = %v, want a lease: the refused attempt never locked that inode", probeErr)
	} else {
		_ = free.Close()
	}
	closeIfLease(l)
}

// TestSharedLeaseInRoot_LinkAppearingWhileAbsentStaysNotExist is the shared
// arm of astra's high: nothing is at the name when the attempt reads it, and a
// symlink to a locked file appears there before anything is opened. The shared
// forms create nothing and open nothing in that case, so the answer is the
// missing lock file they were asked for, the target is never flocked, and
// another holder's lease on it is never reported as this name's.
func TestSharedLeaseInRoot_LinkAppearingWhileAbsentStaysNotExist(t *testing.T) {
	cases := []struct {
		name string
		held bool
	}{
		{name: "a target another holder locked", held: true},
		{name: "a free target", held: false},
	}
	for _, form := range sharedLeaseRootForms {
		t.Run(form.name, func(t *testing.T) {
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					dir := t.TempDir()
					target := filepath.Join(dir, "data.lock")
					seedLockFile(t, target)
					if tc.held {
						mustTryLease(t, target)
					}
					root := mustOpenRoot(t, dir)
					stubLeaseOpenHook(t, once(func() {
						if err := os.Symlink("data.lock", filepath.Join(dir, "app.lock")); err != nil {
							t.Errorf("point app.lock at the target: %v", err)
						}
					}))
					flocked := false
					stubLeaseLockedHook(t, func(string) { flocked = true })

					l, err := form.take(t.Context(), root, "app.lock")
					if !errors.Is(err, fs.ErrNotExist) {
						closeIfLease(l)
						t.Errorf("err = %v, want fs.ErrNotExist, never ErrLeaseHeld or ErrSymlinkTarget about app.lock", err)
					}
					if flocked {
						t.Error("the attempt flocked the symlink's target, which is not the lock file it was asked for")
					}
					if !tc.held {
						free, lerr := TryLease(target)
						if lerr != nil {
							t.Errorf("TryLease(data.lock) = %v, want a lease: the attempt opened nothing", lerr)
						}
						closeIfLease(free)
					}
				})
			}
		})
	}
}

// TestLeaseInRoot_ParentSwappedAfterThePinIsRaced is astra's nested-coverage
// high. The attempt pins sub, creates its lock file there and locks it, and
// sub is then replaced by another directory: the lock no longer covers the
// name the caller asked for, which another caller can lock in the new
// directory. The attempt reports ErrRaced and releases its descriptor rather
// than returning a lease whose Covers is already false.
func TestLeaseInRoot_ParentSwappedAfterThePinIsRaced(t *testing.T) {
	dir := t.TempDir()
	pinned, swappedIn := filepath.Join(dir, "sub.moved"), filepath.Join(dir, "sub")
	if err := os.Mkdir(swappedIn, 0o700); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}
	root := mustOpenRoot(t, dir)
	stubLeaseOpenHook(t, once(func() {
		if err := os.Rename(swappedIn, pinned); err != nil {
			t.Errorf("move the pinned parent aside: %v", err)
		}
		if err := os.Mkdir(swappedIn, 0o700); err != nil {
			t.Errorf("replace the pinned parent: %v", err)
		}
	}))

	if l, err := TryLeaseInRoot(root, "sub/app.lock"); !errors.Is(err, ErrRaced) {
		closeIfLease(l)
		t.Errorf("TryLeaseInRoot with the parent swapped after the pin = %v, want ErrRaced", err)
	}
	assertNoTempLeak(t, pinned)
	assertNoTempLeak(t, swappedIn)
	if _, err := os.Lstat(filepath.Join(swappedIn, "app.lock")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Lstat(the swapped-in sub/app.lock) = %v, want fs.ErrNotExist: the attempt never resolved sub again", err)
	}
	created := filepath.Join(pinned, "app.lock")
	if _, err := os.Lstat(created); err != nil {
		t.Fatalf("Lstat(%s) = %v, want the lock file: creation ran through the directory the attempt pinned", created, err)
	}
	free, err := TryLease(created)
	if err != nil {
		t.Fatalf("TryLease(the pinned directory's lock file) = %v, want a lease: the refused attempt released its descriptor", err)
	}
	_ = free.Close()
}

// TestLeaseInRoot_ParentSwappedAfterTheTempIsRaced moves the swap to the
// window between the temp's creation and the link, where only the pinned
// handle decides where the lock file lands: the entry the replacement
// directory already holds at that name is left alone, and neither directory
// keeps a temp.
func TestLeaseInRoot_ParentSwappedAfterTheTempIsRaced(t *testing.T) {
	dir := t.TempDir()
	pinned, swappedIn := filepath.Join(dir, "sub.moved"), filepath.Join(dir, "sub")
	replacement := filepath.Join(dir, "other")
	for _, d := range []string{swappedIn, replacement} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	foreign := filepath.Join(replacement, "app.lock")
	if err := os.WriteFile(foreign, []byte("another writer's file"), 0o600); err != nil {
		t.Fatalf("seed the replacement's entry: %v", err)
	}
	root := mustOpenRoot(t, dir)
	wrapEnforceMode(t, func() {
		if err := os.Rename(swappedIn, pinned); err != nil {
			t.Errorf("move the pinned parent aside: %v", err)
		}
		if err := os.Rename(replacement, swappedIn); err != nil {
			t.Errorf("replace the pinned parent: %v", err)
		}
	})

	if l, err := TryLeaseInRoot(root, "sub/app.lock"); !errors.Is(err, ErrRaced) {
		closeIfLease(l)
		t.Errorf("TryLeaseInRoot with the parent swapped after the temp = %v, want ErrRaced", err)
	}
	assertNoTempLeak(t, pinned)
	assertNoTempLeak(t, swappedIn)
	got, err := os.ReadFile(filepath.Join(swappedIn, "app.lock"))
	if err != nil || string(got) != "another writer's file" {
		t.Errorf("the replacement's app.lock = (%q, %v), want it untouched", got, err)
	}
	if _, err := os.Lstat(filepath.Join(pinned, "app.lock")); err != nil {
		t.Errorf("Lstat(the pinned directory's app.lock) = %v, want the lock file the attempt linked", err)
	}
}

// TestLeaseInRoot_InnerParentSwapDuringCreationIsRaced swaps the lock file's
// parent directory for another while that parent is being pinned, so the
// SameFile confirmation in the pin refuses the attempt. The creation then lands
// nowhere rather than in a directory the attempt never inspected.
func TestLeaseInRoot_InnerParentSwapDuringCreationIsRaced(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}
	root := mustOpenRoot(t, dir)
	withPinOpenHook(t, once(func() {
		if err := os.Rename(filepath.Join(dir, "sub"), filepath.Join(dir, "sub.moved")); err != nil {
			t.Errorf("move the inner parent: %v", err)
		}
		if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
			t.Errorf("replace the inner parent: %v", err)
		}
	}))

	if l, err := TryLeaseInRoot(root, "sub/app.lock"); !errors.Is(err, ErrRaced) {
		closeIfLease(l)
		t.Fatalf("TryLeaseInRoot with the inner parent swapped = %v, want ErrRaced", err)
	}
	for _, name := range []string{"sub", "sub.moved"} {
		if _, err := os.Lstat(filepath.Join(dir, name, "app.lock")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Lstat(%s/app.lock) = %v, want fs.ErrNotExist: the creation landed nowhere", name, err)
		}
	}
}

// TestLeaseInRoot_PostFlockReplacementIsRaced replaces the locked file through
// the root between the flock and the re-check, and asserts the rejected
// descriptor releases its lock: the renamed-away inode it held is lockable
// again once the attempt closes it.
func TestLeaseInRoot_PostFlockReplacementIsRaced(t *testing.T) {
	dir := t.TempDir()
	seedLockFile(t, filepath.Join(dir, "app.lock"))
	root := mustOpenRoot(t, dir)

	appPath := filepath.Join(dir, "app.lock")
	movedPath := filepath.Join(dir, "moved.lock")
	stubLeaseLockedHook(t, once(func() {
		if err := os.Rename(appPath, movedPath); err != nil {
			t.Errorf("move the locked inode aside: %v", err)
		}
		seedLockFile(t, appPath)
	}))

	if l, err := TryLeaseInRoot(root, "app.lock"); !errors.Is(err, ErrRaced) {
		closeIfLease(l)
		t.Fatalf("TryLeaseInRoot after a post-flock replacement = %v, want ErrRaced", err)
	}
	// The rejected descriptor flocked the inode now at moved.lock. If takeLease
	// released it on rejection, that inode is lockable again.
	regained, err := TryLease(movedPath)
	if err != nil {
		t.Fatalf("TryLease(moved.lock) = %v, want a lease: the rejected descriptor did not release its lock", err)
	}
	_ = regained.Close()
}

// TestAcquireLeaseInRoot_ContextEndWhileReplacedIsRaced is the waiting-form
// mirror: while the lock file keeps being replaced nobody holds the lease, so a
// bounded context ends the wait with ErrRaced wrapping its own error, not
// ErrLeaseHeld.
func TestAcquireLeaseInRoot_ContextEndWhileReplacedIsRaced(t *testing.T) {
	dir := t.TempDir()
	seedLockFile(t, filepath.Join(dir, "app.lock"))
	root := mustOpenRoot(t, dir)

	appPath := filepath.Join(dir, "app.lock")
	stubLeaseLockedHook(t, func(string) {
		if err := os.Remove(appPath); err != nil {
			t.Errorf("remove lock file: %v", err)
		}
		seedLockFile(t, appPath)
	})

	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	l, err := AcquireLeaseInRoot(ctx, root, "app.lock")
	if !errors.Is(err, ErrRaced) || !errors.Is(err, context.DeadlineExceeded) {
		closeIfLease(l)
		t.Fatalf("AcquireLeaseInRoot = %v, want ErrRaced and context.DeadlineExceeded", err)
	}
}

// TestAcquireLeaseInRoot_RetriesAReplacedLockFile is the waiting-form retry: a
// single replacement is retried, and the lease lands on the file now at the
// name.
func TestAcquireLeaseInRoot_RetriesAReplacedLockFile(t *testing.T) {
	dir := t.TempDir()
	seedLockFile(t, filepath.Join(dir, "app.lock"))
	root := mustOpenRoot(t, dir)

	appPath := filepath.Join(dir, "app.lock")
	stubLeaseLockedHook(t, once(func() {
		if err := os.Remove(appPath); err != nil {
			t.Errorf("remove lock file: %v", err)
		}
		seedLockFile(t, appPath)
	}))

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	l, err := AcquireLeaseInRoot(ctx, root, "app.lock")
	if err != nil {
		t.Fatalf("AcquireLeaseInRoot = %v, want a lease on the new file", err)
	}
	defer func() { _ = l.Close() }()
	if ok, err := l.Covers(); !ok || err != nil {
		t.Errorf("Covers = (%v, %v), want (true, nil)", ok, err)
	}
}

// stubLeaseOpenedHook sets leaseOpenedHook to fn, restoring it on test end.
// Callers must not use t.Parallel: package state.
func stubLeaseOpenedHook(t *testing.T, fn func(base string)) {
	t.Helper()
	orig := leaseOpenedHook
	t.Cleanup(func() { leaseOpenedHook = orig })
	leaseOpenedHook = fn
}

// TestTryLeaseInRoot_ContentionOnAFileNoLongerAtTheNameIsRaced is astra's
// contention finding: the attempt opens the lock file, another holder has it,
// and the name is given to a free file before the flock is tried. The holder
// of the file the attempt opened is not the holder of the lock file the caller
// named, so the answer is ErrRaced, which a retry cures, rather than
// ErrLeaseHeld about a name nobody holds.
func TestTryLeaseInRoot_ContentionOnAFileNoLongerAtTheNameIsRaced(t *testing.T) {
	dir := t.TempDir()
	appPath := filepath.Join(dir, "app.lock")
	seedLockFile(t, appPath)
	mustTryLease(t, appPath)

	root := mustOpenRoot(t, dir)
	stubLeaseOpenedHook(t, once(func() {
		free := filepath.Join(dir, "free.lock")
		seedLockFile(t, free)
		if err := os.Rename(free, appPath); err != nil {
			t.Errorf("give the name to a free file: %v", err)
		}
	}))

	l, err := TryLeaseInRoot(root, "app.lock")
	if !errors.Is(err, ErrRaced) {
		closeIfLease(l)
		t.Errorf("TryLeaseInRoot = %v, want ErrRaced: the busy file is no longer the one at the name", err)
	}
	if errors.Is(err, ErrLeaseHeld) {
		t.Errorf("err = %v, want no ErrLeaseHeld: nobody holds the file now at the name", err)
	}
}

// TestTryLeaseInRoot_ContentionOnAnotherNameForTheSameInodeIsHeld is the other
// side of that check: a second name for the locked inode is the same lock, so
// contention is reported, not a race.
func TestTryLeaseInRoot_ContentionOnAnotherNameForTheSameInodeIsHeld(t *testing.T) {
	dir := t.TempDir()
	appPath := filepath.Join(dir, "app.lock")
	seedLockFile(t, appPath)
	mustTryLease(t, appPath)

	root := mustOpenRoot(t, dir)
	stubLeaseOpenedHook(t, once(func() {
		alias := filepath.Join(dir, "alias.lock")
		if err := os.Link(appPath, alias); err != nil {
			t.Errorf("hard link the lock file: %v", err)
		}
		// Unlinked first: rename(2) of a link onto another name for the same
		// inode is a successful no-op, which would leave the entry unchanged
		// and test nothing but stable contention.
		if err := os.Remove(appPath); err != nil {
			t.Errorf("unlink the original name: %v", err)
		}
		if err := os.Rename(alias, appPath); err != nil {
			t.Errorf("replace the name with its own alias: %v", err)
		}
	}))

	l, err := TryLeaseInRoot(root, "app.lock")
	if !errors.Is(err, ErrLeaseHeld) {
		closeIfLease(l)
		t.Fatalf("TryLeaseInRoot = %v, want ErrLeaseHeld: the name still reaches the locked inode", err)
	}
}

// TestLeaseInRoot_LockFileVanishingBeforeTheOpenIsRaced is astra's
// vanished-winner case and its sibling interval. A bare ENOENT would stop a
// waiting form, so a file the attempt found and then lost is ErrRaced, which
// still matches fs.ErrNotExist for a caller that only wants to know the file
// is gone.
func TestLeaseInRoot_LockFileVanishingBeforeTheOpenIsRaced(t *testing.T) {
	t.Run("after a lost create race", func(t *testing.T) {
		dir := t.TempDir()
		appPath := filepath.Join(dir, "app.lock")
		root := mustOpenRoot(t, dir)
		wrapEnforceMode(t, func() {
			if _, err := os.Lstat(appPath); errors.Is(err, fs.ErrNotExist) {
				seedLockFile(t, appPath)
			}
		})
		stubLeaseOpenHook(t, func(string) {
			if _, err := os.Lstat(appPath); err == nil {
				if rmErr := os.Remove(appPath); rmErr != nil {
					t.Errorf("remove the race winner: %v", rmErr)
				}
			}
		})

		l, err := TryLeaseInRoot(root, "app.lock")
		if !errors.Is(err, ErrRaced) || !errors.Is(err, fs.ErrNotExist) {
			closeIfLease(l)
			t.Fatalf("TryLeaseInRoot = %v, want ErrRaced and fs.ErrNotExist", err)
		}
	})

	t.Run("after the pre-open check found a file", func(t *testing.T) {
		dir := t.TempDir()
		appPath := filepath.Join(dir, "app.lock")
		seedLockFile(t, appPath)
		root := mustOpenRoot(t, dir)
		stubLeaseOpenHook(t, once(func() {
			if err := os.Remove(appPath); err != nil {
				t.Errorf("remove the lock file: %v", err)
			}
		}))

		l, err := TryLeaseInRoot(root, "app.lock")
		if !errors.Is(err, ErrRaced) || !errors.Is(err, fs.ErrNotExist) {
			closeIfLease(l)
			t.Fatalf("TryLeaseInRoot = %v, want ErrRaced and fs.ErrNotExist", err)
		}
	})
}

// TestLeaseInRoot_TypedRefusalsCarryTheNameTheCallerPassed pins the exported
// contract of the typed errors: Name is the name as the caller supplied it,
// cleaned, so a nested lock file is not reported as its last element.
func TestLeaseInRoot_TypedRefusalsCarryTheNameTheCallerPassed(t *testing.T) {
	t.Run("another owner", func(t *testing.T) {
		if os.Geteuid() != 0 {
			t.Skip("needs root to chown the lock file to another uid")
		}
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "tenant"), 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		path := filepath.Join(dir, "tenant", "app.lock")
		seedLockFile(t, path)
		if err := os.Chown(path, nobodyUID, nobodyUID); err != nil {
			t.Fatalf("chown: %v", err)
		}
		root := mustOpenRoot(t, dir)
		l, err := TryLeaseInRoot(root, "tenant/app.lock")
		closeIfLease(l)
		no, ok := errors.AsType[*NotOwnedError](err)
		if !ok {
			t.Fatalf("err = %v, want a *NotOwnedError", err)
		}
		if want := filepath.Join("tenant", "app.lock"); no.Name() != want {
			t.Errorf("NotOwnedError.Name = %q, want %q", no.Name(), want)
		}
	})

	t.Run("a directory", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "tenant", "app.lock"), 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		root := mustOpenRoot(t, dir)
		l, err := TryLeaseInRoot(root, "tenant/app.lock")
		closeIfLease(l)
		nr, ok := errors.AsType[*NotRegularError](err)
		if !ok {
			t.Fatalf("err = %v, want a *NotRegularError", err)
		}
		if want := filepath.Join("tenant", "app.lock"); nr.Name() != want {
			t.Errorf("NotRegularError.Name = %q, want %q", nr.Name(), want)
		}
	})
}

// countLeaseLeafOpens counts every attempt to open the lock file's own name,
// whether or not it succeeds, restoring the hook on test end. Callers must not
// use t.Parallel: package state.
func countLeaseLeafOpens(t *testing.T) func() int {
	t.Helper()
	orig := leaseLeafOpenHook
	t.Cleanup(func() { leaseLeafOpenHook = orig })
	var mu sync.Mutex
	opens := 0
	leaseLeafOpenHook = func(string) {
		mu.Lock()
		opens++
		mu.Unlock()
	}
	return func() int {
		mu.Lock()
		defer mu.Unlock()
		return opens
	}
}

// countLeaseFlockAttempts counts every attempt to flock an open lock file,
// restoring the hook on test end. Callers must not use t.Parallel: package
// state.
func countLeaseFlockAttempts(t *testing.T) func() int {
	t.Helper()
	orig := leaseOpenedHook
	t.Cleanup(func() { leaseOpenedHook = orig })
	var mu sync.Mutex
	locks := 0
	leaseOpenedHook = func(string) {
		mu.Lock()
		locks++
		mu.Unlock()
	}
	return func() int {
		mu.Lock()
		defer mu.Unlock()
		return locks
	}
}

// TestSharedLeaseInRoot_MissingLockFileOpensNoLeaf counts what a shared miss
// does rather than what it returns: the forms that never create must open no
// leaf and attempt no lock, so a link appearing at the name while they decide
// cannot be locked in the lock file's place, and no other holder's lease is
// reported as this name's.
func TestSharedLeaseInRoot_MissingLockFileOpensNoLeaf(t *testing.T) {
	dir := t.TempDir()
	root := mustOpenRoot(t, dir)
	opens := countLeaseLeafOpens(t)
	flocks := countLeaseFlockAttempts(t)

	l, err := TrySharedLeaseInRoot(root, "app.lock")
	closeIfLease(l)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("TrySharedLeaseInRoot(missing) = %v, want fs.ErrNotExist", err)
	}
	if errors.Is(err, ErrLeaseHeld) {
		t.Errorf("err = %v, want no ErrLeaseHeld: no holder was consulted", err)
	}
	if errors.Is(err, ErrSymlinkTarget) {
		t.Errorf("err = %v, want no ErrSymlinkTarget: nothing was at the name", err)
	}
	if n := opens(); n != 0 {
		t.Errorf("leaf opens = %d, want 0", n)
	}
	if n := flocks(); n != 0 {
		t.Errorf("flock attempts = %d, want 0", n)
	}
}

// TestLeaseInRoot_RegularFileSubstitutedInTheOpenWindowIsRaced pins the order
// of the post-open checks: a regular file moved onto the name is not the file
// the attempt inspected, so the answer is the race a retry cures and not a
// lease on a file the caller never named.
func TestLeaseInRoot_RegularFileSubstitutedInTheOpenWindowIsRaced(t *testing.T) {
	dir := t.TempDir()
	appPath := filepath.Join(dir, "app.lock")
	seedLockFile(t, appPath)
	other := filepath.Join(dir, "other.lock")
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatalf("seed the replacement: %v", err)
	}
	root := mustOpenRoot(t, dir)
	stubLeaseOpenHook(t, once(func() {
		if err := os.Rename(other, appPath); err != nil {
			t.Errorf("substitute a regular file at the name: %v", err)
		}
	}))

	l, err := TryLeaseInRoot(root, "app.lock")
	closeIfLease(l)
	if !errors.Is(err, ErrRaced) {
		t.Errorf("TryLeaseInRoot = %v, want ErrRaced", err)
	}
}

// TestLeaseInRoot_FifoSubstitutedInTheOpenWindowDoesNotHang is the residual
// the pre-open type check cannot cover: a special file moved onto the name
// after that check is opened. O_NONBLOCK is why a FIFO with no writer cannot
// stall the call, and the identity check is why the answer is a race.
func TestLeaseInRoot_FifoSubstitutedInTheOpenWindowDoesNotHang(t *testing.T) {
	dir := t.TempDir()
	appPath := filepath.Join(dir, "app.lock")
	seedLockFile(t, appPath)
	fifo := filepath.Join(dir, "staged.fifo")
	if err := MkfifoForTest(fifo); err != nil {
		t.Skipf("mkfifo is unavailable here: %v", err)
	}
	root := mustOpenRoot(t, dir)
	flocks := countLeaseFlockAttempts(t)
	stubLeaseOpenHook(t, once(func() {
		if err := os.Rename(fifo, appPath); err != nil {
			t.Errorf("substitute a FIFO at the name: %v", err)
		}
	}))

	l, err := TryLeaseInRoot(root, "app.lock")
	closeIfLease(l)
	if !errors.Is(err, ErrRaced) {
		t.Errorf("TryLeaseInRoot over a substituted FIFO = %v, want ErrRaced", err)
	}
	if n := flocks(); n != 0 {
		t.Errorf("flock attempts = %d, want 0: the FIFO was refused before any lock", n)
	}
}

// TestTryLeaseInRoot_NestedBusyLockBehindASwappedParentIsRaced is the nested
// half of the contention check. The attempt locks sub's lock file, another
// holder has it, and sub is then replaced by a directory holding a free lock
// file. Reporting contention here would attribute a holder to a file the
// caller's name no longer reaches, so the busy branch runs the same coverage
// check success does.
func TestTryLeaseInRoot_NestedBusyLockBehindASwappedParentIsRaced(t *testing.T) {
	dir := t.TempDir()
	sub, repl := filepath.Join(dir, "sub"), filepath.Join(dir, "repl")
	for _, d := range []string{sub, repl} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}
	held := filepath.Join(sub, "app.lock")
	seedLockFile(t, held)
	seedLockFile(t, filepath.Join(repl, "app.lock"))
	mustTryLease(t, held)
	root := mustOpenRoot(t, dir)
	stubLeaseOpenedHook(t, once(func() {
		if err := os.Rename(sub, filepath.Join(dir, "sub.moved")); err != nil {
			t.Errorf("move the pinned directory aside: %v", err)
		}
		if err := os.Rename(repl, sub); err != nil {
			t.Errorf("give the name to another directory: %v", err)
		}
	}))

	l, err := TryLeaseInRoot(root, "sub/app.lock")
	closeIfLease(l)
	if !errors.Is(err, ErrRaced) {
		t.Errorf("TryLeaseInRoot = %v, want ErrRaced: the locked file is no longer the one the name reaches", err)
	}
	if errors.Is(err, ErrLeaseHeld) {
		t.Errorf("err = %v, want no ErrLeaseHeld: nobody holds the lock file the name now reaches", err)
	}
}

// TestAcquireLeaseInRoot_RetriesANestedParentSwap is the waiting form of that
// case: the race is retried rather than ending the wait. Which file the retry
// lands on is TestAcquireLeaseInRoot_NestedParentSwapLandsOnTheFileTheNameReaches.
func TestAcquireLeaseInRoot_RetriesANestedParentSwap(t *testing.T) {
	dir := t.TempDir()
	sub, repl := filepath.Join(dir, "sub"), filepath.Join(dir, "repl")
	for _, d := range []string{sub, repl} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}
	seedLockFile(t, filepath.Join(sub, "app.lock"))
	replLock := filepath.Join(repl, "app.lock")
	seedLockFile(t, replLock)
	mustTryLease(t, filepath.Join(sub, "app.lock"))
	root := mustOpenRoot(t, dir)
	stubLeaseOpenedHook(t, once(func() {
		if err := os.Rename(sub, filepath.Join(dir, "sub.moved")); err != nil {
			t.Errorf("move the pinned directory aside: %v", err)
		}
		if err := os.Rename(repl, sub); err != nil {
			t.Errorf("give the name to another directory: %v", err)
		}
	}))

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	l, err := AcquireLeaseInRoot(ctx, root, "sub/app.lock")
	if err != nil {
		t.Fatalf("AcquireLeaseInRoot = %v, want the lease on the replacement's lock file", err)
	}
	_ = l.Close()
}

// TestAcquireLeaseInRoot_NestedParentSwapLandsOnTheFileTheNameReaches is which
// file that retry ends on. Nobody holds the lock file, so the first attempt
// flocks the file in the directory moved aside and the coverage check is the
// only thing that can refuse it; the lease the wait returns must hold the file
// the caller's name reaches, not the one the pinned parent still holds.
func TestAcquireLeaseInRoot_NestedParentSwapLandsOnTheFileTheNameReaches(t *testing.T) {
	dir := t.TempDir()
	sub, repl := filepath.Join(dir, "sub"), filepath.Join(dir, "repl")
	for _, d := range []string{sub, repl} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}
	seedLockFile(t, filepath.Join(sub, "app.lock"))
	seedLockFile(t, filepath.Join(repl, "app.lock"))
	root := mustOpenRoot(t, dir)
	stubLeaseOpenedHook(t, once(func() {
		if err := os.Rename(sub, filepath.Join(dir, "sub.moved")); err != nil {
			t.Errorf("move the pinned directory aside: %v", err)
		}
		if err := os.Rename(repl, sub); err != nil {
			t.Errorf("give the name to another directory: %v", err)
		}
	}))

	l := mustAcquireLeaseInRoot(t, root, "sub/app.lock")
	held, err := l.f.Stat()
	if err != nil {
		t.Fatalf("Stat the held descriptor: %v", err)
	}
	at, err := os.Lstat(filepath.Join(sub, "app.lock"))
	if err != nil {
		t.Fatalf("Lstat the replacement's lock file: %v", err)
	}
	if !os.SameFile(held, at) {
		t.Error("the lease holds a file other than the one now at sub/app.lock")
	}
}

// TestLeaseInRoot_PinnedParentReplacedByAFileIsRaced is the known-replacement
// case a waiter must not stop on. The parent is pinned, its lock file is
// locked, and the parent is then replaced by a regular file, so the final
// lookup through the caller's own root answers ENOTDIR.
func TestLeaseInRoot_PinnedParentReplacedByAFileIsRaced(t *testing.T) {
	setup := func(t *testing.T) (*os.Root, string, string) {
		t.Helper()
		dir := t.TempDir()
		sub := filepath.Join(dir, "sub")
		if err := os.Mkdir(sub, 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		seedLockFile(t, filepath.Join(sub, "app.lock"))
		return mustOpenRoot(t, dir), dir, sub
	}
	replace := func(t *testing.T, dir, sub string) {
		t.Helper()
		if err := os.Rename(sub, filepath.Join(dir, "sub.moved")); err != nil {
			t.Errorf("move the pinned directory aside: %v", err)
		}
		if err := os.WriteFile(sub, nil, 0o600); err != nil {
			t.Errorf("put a regular file in its place: %v", err)
		}
	}

	t.Run("the single attempt reports the race with its cause", func(t *testing.T) {
		root, dir, sub := setup(t)
		stubLeaseLockedHook(t, once(func() { replace(t, dir, sub) }))

		l, err := TryLeaseInRoot(root, "sub/app.lock")
		closeIfLease(l)
		if !errors.Is(err, ErrRaced) {
			t.Errorf("TryLeaseInRoot = %v, want ErrRaced", err)
		}
		if !errors.Is(err, syscall.ENOTDIR) {
			t.Errorf("err = %v, want the ENOTDIR cause kept in the chain", err)
		}
	})

	t.Run("the waiting form retries instead of stopping", func(t *testing.T) {
		root, dir, sub := setup(t)
		stubLeaseLockedHook(t, once(func() { replace(t, dir, sub) }))

		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		l, err := AcquireLeaseInRoot(ctx, root, "sub/app.lock")
		closeIfLease(l)
		// The retry's own pin meets the regular file and refuses it by name,
		// which only a first attempt classified as retryable can reach.
		if !errors.Is(err, ErrNotDirectory) {
			t.Errorf("AcquireLeaseInRoot = %v, want ErrNotDirectory from the retry's pin", err)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v, want the pin's refusal rather than an exhausted wait", err)
		}
	})
}

// TestLeaseInRoot_PinnedParentReplacedByASymlinkLoopIsRaced is the second
// replacement a waiter must not stop on: the pinned parent becomes a
// self-referential symlink, so the final lookup through the caller's own root
// answers ELOOP instead of reaching the file this attempt locked.
func TestLeaseInRoot_PinnedParentReplacedByASymlinkLoopIsRaced(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	seedLockFile(t, filepath.Join(sub, "app.lock"))
	root := mustOpenRoot(t, dir)
	stubLeaseLockedHook(t, once(func() {
		if err := os.Rename(sub, filepath.Join(dir, "sub.moved")); err != nil {
			t.Errorf("move the pinned directory aside: %v", err)
		}
		if err := os.Symlink("sub", sub); err != nil {
			t.Errorf("put a symlink loop in its place: %v", err)
		}
	}))

	l, err := TryLeaseInRoot(root, "sub/app.lock")
	closeIfLease(l)
	if !errors.Is(err, ErrRaced) {
		t.Errorf("TryLeaseInRoot = %v, want ErrRaced: an ancestor loop is a replacement a retry can cure", err)
	}
	if !errors.Is(err, syscall.ELOOP) {
		t.Errorf("err = %v, want the ELOOP cause kept in the chain", err)
	}
}

// TestLeaseInRoot_CreateWinnerVanishingAfterTheRestatIsRaced closes the last
// interval of the lost-create race: the winner's file is found by the restat
// and removed before the reopen that follows it.
func TestLeaseInRoot_CreateWinnerVanishingAfterTheRestatIsRaced(t *testing.T) {
	dir := t.TempDir()
	appPath := filepath.Join(dir, "app.lock")
	root := mustOpenRoot(t, dir)
	wrapEnforceMode(t, func() {
		if _, err := os.Lstat(appPath); errors.Is(err, fs.ErrNotExist) {
			seedLockFile(t, appPath)
		}
	})
	stubLeaseLeafOpenHook(t, once(func() {
		if err := os.Remove(appPath); err != nil {
			t.Errorf("remove the race winner after its restat: %v", err)
		}
	}))

	l, err := TryLeaseInRoot(root, "app.lock")
	closeIfLease(l)
	if !errors.Is(err, ErrRaced) || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("TryLeaseInRoot = %v, want ErrRaced and fs.ErrNotExist", err)
	}
}

// stubLeaseLeafOpenHook sets leaseLeafOpenHook to fn, restoring it on test
// end. Callers must not use t.Parallel: package state.
func stubLeaseLeafOpenHook(t *testing.T, fn func(base string)) {
	t.Helper()
	orig := leaseLeafOpenHook
	t.Cleanup(func() { leaseLeafOpenHook = orig })
	leaseLeafOpenHook = fn
}

// TestLeaseInRoot_RawLeafFailuresCarryTheWholeName pins the diagnostic on the
// failures this package does not classify: a nested lock file that is missing,
// or one whose open the filesystem refuses, must still report the name the
// caller passed rather than the single element the kernel saw.
func TestLeaseInRoot_RawLeafFailuresCarryTheWholeName(t *testing.T) {
	nested := filepath.Join("sub", "app.lock")

	t.Run("a missing nested lock file", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		root := mustOpenRoot(t, dir)

		l, err := TrySharedLeaseInRoot(root, nested)
		closeIfLease(l)
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("TrySharedLeaseInRoot = %v, want fs.ErrNotExist", err)
		}
		name, found := FailedName(err)
		if !found || name != nested {
			t.Errorf("FailedName = (%q, %v), want (%q, true)", name, found, nested)
		}
	})

	t.Run("a nested lock file the filesystem will not open", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root bypasses the file's own mode, so no open is refused here")
		}
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		path := filepath.Join(dir, nested)
		seedLockFile(t, path)
		if err := os.Chmod(path, 0); err != nil {
			t.Fatalf("make the lock file unopenable: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
		root := mustOpenRoot(t, dir)

		l, err := TryLeaseInRoot(root, nested)
		closeIfLease(l)
		if !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("TryLeaseInRoot = %v, want fs.ErrPermission", err)
		}
		name, found := FailedName(err)
		if !found || name != nested {
			t.Errorf("FailedName = (%q, %v), want (%q, true)", name, found, nested)
		}
	})
}

// TestAcquireLeaseInRoot_RetriesALinkThatReplacedTheLockFile is the bounded
// retry a terminal verdict would deny. The regular file the attempt read is
// replaced by a symlink before the open, so the kernel refuses it: a link the
// caller pointed at the name is terminal, but one that replaced a regular file
// is evidence of a race, so the waiting form retries and lands on the file
// restored at the name.
func TestAcquireLeaseInRoot_RetriesALinkThatReplacedTheLockFile(t *testing.T) {
	dir := t.TempDir()
	appPath := filepath.Join(dir, "app.lock")
	seedLockFile(t, appPath)
	seedLockFile(t, filepath.Join(dir, "target.lock"))
	root := mustOpenRoot(t, dir)
	attempt := 0
	stubLeaseOpenHook(t, func(string) {
		attempt++
		switch attempt {
		case 1:
			if err := os.Remove(appPath); err != nil {
				t.Errorf("remove the lock file: %v", err)
			}
			if err := os.Symlink("target.lock", appPath); err != nil {
				t.Errorf("point the name at another file: %v", err)
			}
		case 2:
			if err := os.Remove(appPath); err != nil {
				t.Errorf("remove the link: %v", err)
			}
			seedLockFile(t, appPath)
		}
	})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	l, err := AcquireLeaseInRoot(ctx, root, "app.lock")
	if err != nil {
		t.Fatalf("AcquireLeaseInRoot = %v, want the lease on the restored lock file", err)
	}
	_ = l.Close()
}

// TestAcquireLeaseInRoot_ALinkOverTheLockFileIsRefusedNotResolved is what makes
// that retry happen: the kernel refuses the link, and no later check could.
// The link points at another name for the very file the attempt read, and the
// hook puts a regular entry for that file back at the name before the flock,
// so an open that resolved the link would satisfy the identity, type, mode and
// coverage checks alike and the attempt count is the only thing left that
// tells refusal from resolution.
func TestAcquireLeaseInRoot_ALinkOverTheLockFileIsRefusedNotResolved(t *testing.T) {
	dir := t.TempDir()
	appPath := filepath.Join(dir, "app.lock")
	seedLockFile(t, appPath)
	alias := filepath.Join(dir, "alias.lock")
	if err := os.Link(appPath, alias); err != nil {
		t.Fatalf("hard link the lock file: %v", err)
	}
	root := mustOpenRoot(t, dir)
	attempts := 0
	stubLeaseOpenHook(t, func(string) {
		attempts++
		switch attempts {
		case 1:
			if err := os.Remove(appPath); err != nil {
				t.Errorf("remove the lock file: %v", err)
			}
			if err := os.Symlink(filepath.Base(alias), appPath); err != nil {
				t.Errorf("point the name at the alias: %v", err)
			}
		case 2:
			if err := os.Remove(appPath); err != nil {
				t.Errorf("remove the link: %v", err)
			}
			if err := os.Link(alias, appPath); err != nil {
				t.Errorf("restore the lock file at the name: %v", err)
			}
		}
	})
	stubLeaseOpenedHook(t, once(func() {
		if err := os.Remove(appPath); err != nil {
			t.Errorf("remove what the open left at the name: %v", err)
		}
		if err := os.Link(alias, appPath); err != nil {
			t.Errorf("restore the lock file at the name: %v", err)
		}
	}))

	mustAcquireLeaseInRoot(t, root, "app.lock")
	if attempts < 2 {
		t.Errorf("attempts = %d, want at least 2: the refusal was not retried", attempts)
	}
}
