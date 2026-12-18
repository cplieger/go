package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// M9: a WithMode staging temp another uid owns, as a mount that maps its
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

// M14: a found leaf whose readable open is refused is judged against the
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
