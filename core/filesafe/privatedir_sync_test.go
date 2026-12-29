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

func TestOpenPrivateDir_SyncsTheParentOfADirectoryItCreates(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "priv")
	synced := stubSyncDirFile(t, nil)

	if _, err := judged(OpenPrivateDir(dir)); err != nil {
		t.Fatalf("OpenPrivateDir = %v, want nil", err)
	}
	if !sameDirs(t, synced(), parent) {
		t.Errorf("synced %d dirs, want %s alone", len(synced()), parent)
	}
}

func TestOpenPrivateDir_SyncsTheParentOfADirectoryItFinds(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "priv")
	mkdirExact(t, dir, 0o700)
	synced := stubSyncDirFile(t, nil)

	if _, err := judged(OpenPrivateDir(dir)); err != nil {
		t.Fatalf("OpenPrivateDir = %v, want nil", err)
	}
	if !sameDirs(t, synced(), parent) {
		t.Errorf("synced %d dirs, want %s alone", len(synced()), parent)
	}
}

func TestOpenPrivateDir_FailedSyncAfterCreateLeavesTheDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "priv")
	stubSyncDirFile(t, errInjectedSync)

	held, reach, err := OpenPrivateDir(dir)
	if !errors.Is(err, ErrParentNotSynced) {
		t.Errorf("err = %v, want ErrParentNotSynced", err)
	}
	if !errors.Is(err, errInjectedSync) {
		t.Errorf("err = %v, want it to wrap the sync failure", err)
	}
	if held != nil || reach != nil {
		t.Errorf("OpenPrivateDir = (%v, %v), want neither beside an error", held, reach)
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
func TestOpenPrivateDir_FailedSyncAfterCreateKeepsAConcurrentFindersDirectory(t *testing.T) {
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
		_, finderErr = judged(OpenPrivateDir(dir))
		return errInjectedSync
	}

	_, creatorErr := judged(OpenPrivateDir(dir))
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

func TestOpenPrivateDir_FailedSyncAfterFindRemovesNothing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "priv")
	mkdirExact(t, dir, 0o700)
	file := filepath.Join(dir, "kept")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	stubSyncDirFile(t, errInjectedSync)

	held, reach, err := OpenPrivateDir(dir)
	if !errors.Is(err, ErrParentNotSynced) {
		t.Errorf("err = %v, want ErrParentNotSynced", err)
	}
	if !errors.Is(err, errInjectedSync) {
		t.Errorf("err = %v, want it to wrap the sync failure", err)
	}
	if held != nil || reach != nil {
		t.Errorf("OpenPrivateDir = (%v, %v), want neither beside an error", held, reach)
	}
	if _, serr := os.Stat(file); serr != nil {
		t.Errorf("Stat(file in found dir) = %v, want it left in place", serr)
	}
	if got := permOf(t, dir); got != 0o700 {
		t.Errorf("mode of found dir = %#o, want 0700 unchanged", got)
	}
}

// A failed fsync of the parent, once its open succeeded, is
// ErrParentNotSynced whatever its errno, created or found: both absolute
// forms judge by the phase that failed, never by the errno. Both open the
// parent before anything else (TestOpenDirs_AnUnreadableParentRefusesBeforeTheCreate).
func TestOpenDirs_AFailedFsyncIsNotSynced(t *testing.T) {
	ensures := []struct {
		name   string
		ensure func(dir string) error
	}{
		{"OpenPrivateDir", func(dir string) error { _, err := judged(OpenPrivateDir(dir)); return err }},
		{"OpenDataDir", func(dir string) error { _, err := judged(OpenDataDir(dir)); return err }},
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

func TestOpenPrivateDir_RetryAfterAFailedSyncSucceeds(t *testing.T) {
	t.Run("after a create", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "priv")
		calls := failFirstFsyncDir(t)

		if _, err := judged(OpenPrivateDir(dir)); !errors.Is(err, ErrParentNotSynced) {
			t.Fatalf("first OpenPrivateDir = %v, want ErrParentNotSynced", err)
		}
		if _, err := judged(OpenPrivateDir(dir)); err != nil {
			t.Fatalf("retry OpenPrivateDir = %v, want nil", err)
		}
		if got := calls(); got != 2 {
			t.Errorf("parent syncs = %d, want 2", got)
		}
	})
	t.Run("after a find", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "priv")
		mkdirExact(t, dir, 0o700)
		calls := failFirstFsyncDir(t)

		if _, err := judged(OpenPrivateDir(dir)); !errors.Is(err, ErrParentNotSynced) {
			t.Fatalf("first OpenPrivateDir = %v, want ErrParentNotSynced", err)
		}
		if _, err := judged(OpenPrivateDir(dir)); err != nil {
			t.Fatalf("retry OpenPrivateDir = %v, want nil", err)
		}
		if got := calls(); got != 2 {
			t.Errorf("parent syncs = %d, want 2", got)
		}
	})
}

func TestOpenPrivateDir_RefusalsDoNotSync(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "priv")
	if err := os.WriteFile(dir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	synced := stubSyncDirFile(t, nil)

	if _, err := judged(OpenPrivateDir(dir)); !errors.Is(err, ErrNotDirectory) {
		t.Fatalf("OpenPrivateDir = %v, want ErrNotDirectory", err)
	}
	if got := synced(); len(got) != 0 {
		t.Errorf("synced %d dirs, want none", len(got))
	}
}

// Both absolute forms open their parent once, readable, before they create
// anything, so a parent the effective uid can traverse but not read is
// refused first and leaves nothing behind.
func TestOpenDirs_AnUnreadableParentRefusesBeforeTheCreate(t *testing.T) {
	t.Parallel()
	for name, ensure := range map[string]func(dir string) error{
		"OpenPrivateDir": func(dir string) error { _, err := judged(OpenPrivateDir(dir)); return err },
		"OpenDataDir":    func(dir string) error { _, err := judged(OpenDataDir(dir)); return err },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			parent := filepath.Join(t.TempDir(), "p")
			mkdirExact(t, parent, 0o300)
			t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })
			if f, err := os.Open(parent); err == nil {
				_ = f.Close()
				t.Skip("this uid or filesystem reads a 0300 directory")
			}
			dir := filepath.Join(parent, "priv")
			err := ensure(dir)
			if !errors.Is(err, fs.ErrPermission) || errors.Is(err, ErrParentNotSynced) {
				t.Fatalf("%s() = %v, want fs.ErrPermission and not ErrParentNotSynced", name, err)
			}
			if got, ok := FailedName(err); !ok || got != dir {
				t.Errorf("FailedName = (%q, %t), want (%q, true)", got, ok, dir)
			}
			if _, lerr := os.Lstat(dir); !errors.Is(lerr, fs.ErrNotExist) {
				t.Errorf("Lstat(dir) = %v, want nothing created", lerr)
			}
		})
	}
}
