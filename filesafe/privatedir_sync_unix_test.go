//go:build !windows

package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

var errInjectedSync = errors.New("injected parent sync failure")

// failFirstFsyncDir makes the first parent sync fail with errInjectedSync
// and runs the real sync after that. Returns the number of syncs asked for.
func failFirstFsyncDir(t *testing.T) func() int {
	t.Helper()
	orig := syncDirFile
	t.Cleanup(func() { syncDirFile = orig })
	calls := 0
	syncDirFile = func(d *os.File) error {
		calls++
		if calls == 1 {
			return errInjectedSync
		}
		return orig(d)
	}
	return func() int { return calls }
}

func TestEnsurePrivateDir_SyncsTheParentOfADirectoryItCreates(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "priv")
	synced := stubSyncDirFile(t, nil)

	res, err := EnsurePrivateDir(dir)
	if err != nil {
		t.Fatalf("EnsurePrivateDir = %v, want nil", err)
	}
	if !res.Created {
		t.Errorf("Created = false, want true")
	}
	if !sameDirs(t, synced(), parent) {
		t.Errorf("synced %d dirs, want %s alone", len(synced()), parent)
	}
}

func TestEnsurePrivateDir_SyncsTheParentOfADirectoryItFinds(t *testing.T) {
	t.Run("already private", func(t *testing.T) {
		parent := t.TempDir()
		dir := filepath.Join(parent, "priv")
		mkdirExact(t, dir, 0o700)
		synced := stubSyncDirFile(t, nil)

		res, err := EnsurePrivateDir(dir)
		if err != nil {
			t.Fatalf("EnsurePrivateDir = %v, want nil", err)
		}
		if res.Created {
			t.Errorf("Created = true, want false")
		}
		if !sameDirs(t, synced(), parent) {
			t.Errorf("synced %d dirs, want %s alone", len(synced()), parent)
		}
	})
	t.Run("repaired under WithRepairOwnedDir", func(t *testing.T) {
		parent := t.TempDir()
		dir := filepath.Join(parent, "priv")
		mkdirExact(t, dir, 0o750)
		synced := stubSyncDirFile(t, nil)

		res, err := EnsurePrivateDir(dir, WithRepairOwnedDir(true))
		if err != nil {
			t.Fatalf("EnsurePrivateDir = %v, want nil", err)
		}
		if !res.Repaired {
			t.Errorf("Repaired = false, want true")
		}
		if !sameDirs(t, synced(), parent) {
			t.Errorf("synced %d dirs, want %s alone", len(synced()), parent)
		}
	})
}

func TestEnsurePrivateDir_FailedSyncAfterCreateLeavesTheDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "priv")
	stubSyncDirFile(t, errInjectedSync)

	res, err := EnsurePrivateDir(dir)
	if !errors.Is(err, ErrParentNotSynced) {
		t.Errorf("err = %v, want ErrParentNotSynced", err)
	}
	if !errors.Is(err, errInjectedSync) {
		t.Errorf("err = %v, want it to wrap the sync failure", err)
	}
	if res != (PrivateDirResult{}) {
		t.Errorf("result = %+v, want the zero result", res)
	}
	fi, lerr := os.Lstat(dir)
	if lerr != nil {
		t.Fatalf("Lstat(dir) = %v, want the created directory left in place", lerr)
	}
	if !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Errorf("dir mode = %v, want a directory at 0700", fi.Mode())
	}
}

// A second caller can find the directory, sync the parent and return nil
// while the creator's own sync is failing; the creator must not take the
// directory away from it.
func TestEnsurePrivateDir_FailedSyncAfterCreateKeepsAConcurrentFindersDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "priv")
	orig := syncDirFile
	t.Cleanup(func() { syncDirFile = orig })
	var finderErr error
	calls := 0
	syncDirFile = func(d *os.File) error {
		calls++
		if calls > 1 {
			return orig(d)
		}
		_, finderErr = EnsurePrivateDir(dir)
		return errInjectedSync
	}

	_, creatorErr := EnsurePrivateDir(dir)
	if !errors.Is(creatorErr, ErrParentNotSynced) {
		t.Errorf("creator err = %v, want ErrParentNotSynced", creatorErr)
	}
	if finderErr != nil {
		t.Errorf("finder err = %v, want nil", finderErr)
	}
	if _, err := os.Lstat(dir); err != nil {
		t.Errorf("Lstat(dir) = %v, want the directory the finder was promised", err)
	}
}

func TestEnsurePrivateDir_FailedSyncAfterFindRemovesNothing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "priv")
	mkdirExact(t, dir, 0o700)
	file := filepath.Join(dir, "kept")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	stubSyncDirFile(t, errInjectedSync)

	res, err := EnsurePrivateDir(dir)
	if !errors.Is(err, ErrParentNotSynced) {
		t.Errorf("err = %v, want ErrParentNotSynced", err)
	}
	if !errors.Is(err, errInjectedSync) {
		t.Errorf("err = %v, want it to wrap the sync failure", err)
	}
	if res != (PrivateDirResult{}) {
		t.Errorf("result = %+v, want the zero result", res)
	}
	if _, serr := os.Stat(file); serr != nil {
		t.Errorf("Stat(file in found dir) = %v, want it left in place", serr)
	}
	if got := permOf(t, dir); got != 0o700 {
		t.Errorf("mode of found dir = %#o, want 0700 unchanged", got)
	}
}

// A parent the effective uid can traverse but not read fails EnsureDataDir's
// sync open on every call, so a retry cannot cure it and it is not
// ErrParentNotSynced. The same errno from the fsync itself, once the open
// succeeded, is: both absolute ensures judge by the phase that failed, never
// by the errno. EnsurePrivateDir opens its parent before anything else
// (TestEnsurePrivateDir_AnUnreadableParentRefusesBeforeTheCreate).
func TestEnsureDirs_UnreadableParentIsFatalAndAFailedFsyncIsNot(t *testing.T) {
	ensures := []struct {
		name     string
		ensure   func(dir string) error
		syncOpen bool
	}{
		{"EnsurePrivateDir", func(dir string) error { _, err := EnsurePrivateDir(dir); return err }, false},
		{"EnsureDataDir", func(dir string) error { _, err := EnsureDataDir(dir); return err }, true},
	}
	setups := []struct {
		name  string
		setup func(t *testing.T, dir string)
	}{
		{name: "created", setup: func(*testing.T, string) {}},
		{name: "found", setup: func(t *testing.T, dir string) { mkdirExact(t, dir, 0o700) }},
	}
	for _, e := range ensures {
		for _, tc := range setups {
			t.Run(e.name+", "+tc.name+", open", func(t *testing.T) {
				if !e.syncOpen {
					t.Skip("the parent is opened once, before the create")
				}
				dir := filepath.Join(t.TempDir(), "priv")
				tc.setup(t, dir)
				orig := openSyncParent
				t.Cleanup(func() { openSyncParent = orig })
				openSyncParent = func(parent string) (*os.File, error) {
					return nil, &fs.PathError{Op: "open", Path: parent, Err: syscall.EACCES}
				}

				err := e.ensure(dir)
				if !errors.Is(err, syscall.EACCES) || errors.Is(err, ErrParentNotSynced) {
					t.Errorf("err = %v, want EACCES and not ErrParentNotSynced, which promises a retry", err)
				}
				if _, lerr := os.Lstat(dir); lerr != nil {
					t.Errorf("Lstat(dir) = %v, want the directory left in place", lerr)
				}
			})
			for _, errno := range []syscall.Errno{syscall.EACCES, syscall.EPERM} {
				t.Run(e.name+", "+tc.name+", fsync "+errno.Error(), func(t *testing.T) {
					dir := filepath.Join(t.TempDir(), "priv")
					tc.setup(t, dir)
					stubSyncDirFile(t, &fs.PathError{Op: "sync", Path: filepath.Dir(dir), Err: errno})

					err := e.ensure(dir)
					if !errors.Is(err, ErrParentNotSynced) || !errors.Is(err, errno) {
						t.Errorf("err = %v, want ErrParentNotSynced holding %v", err, errno)
					}
					if name, ok := FailedName(err); !ok || name != filepath.Dir(dir) {
						t.Errorf("FailedName = (%q, %t), want (%q, true)", name, ok, filepath.Dir(dir))
					}
				})
			}
		}
	}
}

func TestEnsurePrivateDir_RetryAfterAFailedSyncSucceeds(t *testing.T) {
	t.Run("after a create", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "priv")
		calls := failFirstFsyncDir(t)

		if _, err := EnsurePrivateDir(dir); !errors.Is(err, ErrParentNotSynced) {
			t.Fatalf("first EnsurePrivateDir = %v, want ErrParentNotSynced", err)
		}
		res, err := EnsurePrivateDir(dir)
		if err != nil {
			t.Fatalf("retry EnsurePrivateDir = %v, want nil", err)
		}
		if res.Created {
			t.Errorf("retry Created = true, want false: the failed call left the directory")
		}
		if got := calls(); got != 2 {
			t.Errorf("parent syncs = %d, want 2", got)
		}
	})
	t.Run("after a find", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "priv")
		mkdirExact(t, dir, 0o700)
		calls := failFirstFsyncDir(t)

		if _, err := EnsurePrivateDir(dir); !errors.Is(err, ErrParentNotSynced) {
			t.Fatalf("first EnsurePrivateDir = %v, want ErrParentNotSynced", err)
		}
		res, err := EnsurePrivateDir(dir)
		if err != nil {
			t.Fatalf("retry EnsurePrivateDir = %v, want nil", err)
		}
		if res.Created {
			t.Errorf("retry Created = true, want false")
		}
		if got := calls(); got != 2 {
			t.Errorf("parent syncs = %d, want 2", got)
		}
	})
}

func TestEnsurePrivateDir_RefusalsDoNotSync(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "priv")
	if err := os.WriteFile(dir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	synced := stubSyncDirFile(t, nil)

	if _, err := EnsurePrivateDir(dir); !errors.Is(err, ErrNotDirectory) {
		t.Fatalf("EnsurePrivateDir = %v, want ErrNotDirectory", err)
	}
	if got := synced(); len(got) != 0 {
		t.Errorf("synced %d dirs, want none", len(got))
	}
}

// EnsurePrivateDir opens its parent once, readable, before it creates
// anything, so a parent the effective uid can traverse but not read is
// refused first and leaves nothing behind, found or created.
func TestEnsurePrivateDir_AnUnreadableParentRefusesBeforeTheCreate(t *testing.T) {
	t.Parallel()
	parent := filepath.Join(t.TempDir(), "p")
	mkdirExact(t, parent, 0o300)
	t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })
	if f, err := os.Open(parent); err == nil {
		_ = f.Close()
		t.Skip("this uid or filesystem reads a 0300 directory")
	}
	dir := filepath.Join(parent, "priv")
	_, err := EnsurePrivateDir(dir)
	if !errors.Is(err, fs.ErrPermission) || errors.Is(err, ErrParentNotSynced) {
		t.Fatalf("EnsurePrivateDir() = %v, want fs.ErrPermission and not ErrParentNotSynced", err)
	}
	if name, ok := FailedName(err); !ok || name != dir {
		t.Errorf("FailedName = (%q, %t), want (%q, true)", name, ok, dir)
	}
	if _, lerr := os.Lstat(dir); !errors.Is(lerr, fs.ErrNotExist) {
		t.Errorf("Lstat(dir) = %v, want nothing created", lerr)
	}
}
