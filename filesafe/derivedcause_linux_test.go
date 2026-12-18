package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A WithMode staging temp another uid owns, as a mount that maps its
// creator to a shared uid leaves it, is refused before anything is changed
// on it. The O_PATH descriptor allows the fstat and nothing else.
func TestEnforcePrivateTemp_RefusesAnotherOwnersTemp(t *testing.T) {
	t.Parallel()
	path, owner := "/proc/version", int64(0)
	if os.Geteuid() == 0 {
		path, owner = filepath.Join(t.TempDir(), "theirs"), 4242
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(path, int(owner), int(owner)); err != nil {
			t.Skipf("chown: %v", err)
		}
	}
	f, err := os.OpenFile(path, oPath, 0)
	if err != nil {
		t.Skipf("O_PATH open of %s: %v", path, err)
	}
	t.Cleanup(func() { _ = f.Close() })
	_, err = enforcePrivateTemp(f, "key")
	no, ok := errors.AsType[*NotOwnedError](err)
	if !ok || no.Owner != owner || no.ExpectedUID != uidOf(os.Geteuid()) || no.Name() != "key" {
		t.Errorf("enforcePrivateTemp(owned by %d) = %v, want a *NotOwnedError of key expecting the euid", owner, err)
	}
}

// A found leaf whose readable open is refused is judged against the
// uid WithOwner asked for, so a folder the effective uid owns, where another
// was asked, is ErrNotOwned beside the permission error.
// Serial: openatLeaf is package state.
func TestEnsurePrivateDirInRoot_ADeniedFoundLeafIsJudgedAgainstWithOwner(t *testing.T) {
	root, dir := openPrivateTestRoot(t)
	mkdirExact(t, filepath.Join(dir, "d"), 0o700)
	orig := openatLeaf
	t.Cleanup(func() { openatLeaf = orig })
	openatLeaf = func(dirfd int, path string, flags int, mode uint32) (int, error) {
		if path == "d" && flags&oPath == 0 && flags&syscall.O_DIRECTORY != 0 {
			return -1, syscall.EACCES
		}
		return orig(dirfd, path, flags, mode)
	}
	euid := os.Geteuid()
	_, err := EnsurePrivateDirInRoot(root, "d", WithOwner(DirOwner{UID: euid + 1, GID: os.Getegid()}))
	if !errors.Is(err, fs.ErrPermission) {
		t.Errorf("EnsurePrivateDirInRoot(denied open) = %v, want fs.ErrPermission", err)
	}
	no, ok := errors.AsType[*NotOwnedError](err)
	if !ok || no.Owner != uidOf(euid) || no.ExpectedUID != uidOf(euid+1) {
		t.Errorf("EnsurePrivateDirInRoot(denied open) = %v, want a *NotOwnedError of owner %d expecting %d", err, euid, euid+1)
	}
}

// A lease inside a root on a nested name opens the lock file by its base
// name on the parent's descriptor, a spelling this package derived, so a
// refusal there reaches no path error.
func TestTryLeaseInRoot_ANestedRefusalReachesNoPath(t *testing.T) {
	t.Parallel()
	root, dir := openTestRoot(t)
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("other", filepath.Join(dir, "sub", "app.lock")); err != nil {
		t.Fatal(err)
	}
	l, err := TryLeaseInRoot(root, "sub/app.lock")
	if err == nil {
		_ = l.Close()
		t.Fatal("TryLeaseInRoot(a link at the name) = a lease, want ErrSymlinkTarget")
	}
	if !errors.Is(err, ErrSymlinkTarget) {
		t.Errorf("TryLeaseInRoot(a link at the name) = %v, want ErrSymlinkTarget", err)
	}
	if name, ok := FailedName(err); !ok || name != "sub/app.lock" {
		t.Errorf("FailedName = (%q, %v), want (sub/app.lock, true)", name, ok)
	}
	assertNoPathCause(t, "TryLeaseInRoot(a link at the name)", err)
}

// A leaf this call created whose readable open is refused, and which another
// uid owns by then, is no longer the one it made: ErrRaced beside
// ErrNotOwned and the permission error. Root only (it chowns the created leaf).
// Serial: openatLeaf and privateDirCreatedHook are package state.
func TestEnsurePrivateDirInRoot_ADeniedCreatedLeafOfAnotherOwnerIsRaced(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("chowning the created leaf needs root")
	}
	root, dir := openPrivateTestRoot(t)
	probe := filepath.Join(dir, "chown-probe")
	if err := os.Mkdir(probe, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(probe, 4242, 4242); err != nil {
		t.Skipf("this root cannot give uid 4242 a directory: %v", err)
	}
	origHook, origOpen := privateDirCreatedHook, openatLeaf
	t.Cleanup(func() { privateDirCreatedHook, openatLeaf = origHook, origOpen })
	privateDirCreatedHook = func(string) {
		if err := os.Chown(filepath.Join(dir, "d"), 4242, 4242); err != nil {
			t.Errorf("chown the created leaf: %v", err)
		}
	}
	openatLeaf = func(dirfd int, path string, flags int, mode uint32) (int, error) {
		if path == "d" && flags&oPath == 0 && flags&syscall.O_DIRECTORY != 0 {
			return -1, syscall.EACCES
		}
		return origOpen(dirfd, path, flags, mode)
	}
	_, err := EnsurePrivateDirInRoot(root, "d")
	if !errors.Is(err, ErrRaced) || !errors.Is(err, ErrNotOwned) || !errors.Is(err, fs.ErrPermission) {
		t.Errorf("EnsurePrivateDirInRoot(created leaf chowned away, open denied) = %v, want ErrRaced, ErrNotOwned and fs.ErrPermission", err)
	}
	if no, ok := errors.AsType[*NotOwnedError](err); !ok || no.Owner != 4242 || no.ExpectedUID != 0 {
		t.Errorf("EnsurePrivateDirInRoot(created leaf chowned away) = %v, want a *NotOwnedError of owner 4242 expecting 0", err)
	}
}

// A read that fails after the open and the stat keeps its errno and reaches
// no path: the descriptor's name is this package's join of root.Name() and
// name. Reading /proc/self/mem at offset 0, which no mapping covers, answers
// EIO.
func TestReadBoundedInRoot_AFailedReadReachesNoPath(t *testing.T) {
	t.Parallel()
	root, err := os.OpenRoot("/proc/self")
	if err != nil {
		t.Skipf("open /proc/self: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	f, _, err := OpenRegularInRoot(root, "mem")
	if err != nil {
		t.Skipf("open /proc/self/mem: %v", err)
	}
	_ = f.Close()
	_, err = ReadBoundedInRoot(t.Context(), root, "mem", 1)
	if !errors.Is(err, syscall.EIO) {
		t.Fatalf("ReadBoundedInRoot(/proc/self, mem) = %v, want EIO", err)
	}
	assertNoPathCause(t, "ReadBoundedInRoot(/proc/self, mem)", err)
}
