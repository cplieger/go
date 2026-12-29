package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A file swapped in after the entry matched the created directory stays:
// the removal takes a directory only, for a private directory and for a
// WithMkdirMode level. Serial: enforceMode and removeCreatedHook are package
// state.
func TestRollback_AFileSwappedInAfterTheMatchStays(t *testing.T) {
	forms := map[string]func(t *testing.T, dir string) error{
		"OpenPrivateDir": func(_ *testing.T, dir string) error {
			_, err := judged(OpenPrivateDir(filepath.Join(dir, "keys")))
			return err
		},
		"WriteFile WithMkdirMode": func(t *testing.T, dir string) error {
			_, err := WriteFile(t.Context(), filepath.Join(dir, "keys", "f.txt"), []byte("x"), WithMkdirMode(0o750))
			return err
		},
	}
	for name, call := range forms {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "keys")
			stubRefusedCreate(t, func() {})
			orig := removeCreatedHook
			t.Cleanup(func() { removeCreatedHook = orig })
			removeCreatedHook = func() {
				if err := os.Remove(path); err != nil {
					t.Fatalf("remove the created directory: %v", err)
				}
				if err := os.WriteFile(path, []byte("theirs"), 0o600); err != nil {
					t.Fatalf("plant a file at the name: %v", err)
				}
			}
			err := call(t, dir)
			if !errors.Is(err, syscall.EIO) || !errors.Is(err, syscall.ENOTDIR) {
				t.Fatalf("%s() = %v, want EIO joined with ENOTDIR", name, err)
			}
			if got, readErr := os.ReadFile(path); readErr != nil || string(got) != "theirs" {
				t.Fatalf("the swapped-in file = %q, %v; want it kept", got, readErr)
			}
		})
	}
}

// stubRefusedCreate makes the first mode the package sets fail with EIO,
// running act first, as a racing writer would act between the create and
// its rollback. Serial: enforceMode is package state.
func stubRefusedCreate(t *testing.T, act func()) {
	t.Helper()
	orig := enforceMode
	t.Cleanup(func() { enforceMode = orig })
	done := false
	enforceMode = func(f *os.File, want os.FileMode, name string) (os.FileMode, error) {
		if done {
			return orig(f, want, name)
		}
		done = true
		act()
		return 0, &fs.PathError{Op: "chmod", Path: f.Name(), Err: syscall.EIO}
	}
}

// rollbackForms are the calls that remove a directory they created when its
// mode or verdict is refused, each creating leaf inside dir.
var rollbackForms = []struct {
	name string
	leaf string
	call func(t *testing.T, dir string) error
}{
	{"OpenPrivateDir", "keys", func(_ *testing.T, dir string) error {
		_, err := judged(OpenPrivateDir(filepath.Join(dir, "keys")))
		return err
	}},
	{"OpenPrivateDirInRoot", "keys", func(t *testing.T, dir string) error {
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		_, err = judged(OpenPrivateDirInRoot(root, "keys"))
		return err
	}},
	{"WriteFile WithMkdirMode", "a", func(t *testing.T, dir string) error {
		_, err := WriteFile(t.Context(), filepath.Join(dir, "a", "f.txt"), []byte("x"), WithMkdirMode(0o750))
		return err
	}},
}

// A refused create is removed, so the next call does not find it as
// pre-existing. Serial: enforceMode is package state.
func TestRollback_ARefusedCreateIsRemoved(t *testing.T) {
	for _, form := range rollbackForms {
		t.Run(form.name, func(t *testing.T) {
			dir := t.TempDir()
			stubRefusedCreate(t, func() {})
			if err := form.call(t, dir); !errors.Is(err, syscall.EIO) {
				t.Fatalf("%s() = %v, want EIO", form.name, err)
			}
			if _, err := os.Lstat(filepath.Join(dir, form.leaf)); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("after the refused create, lstat = %v, want it gone", err)
			}
		})
	}
}

// A directory another writer put at the name in place of the created one
// stays. Serial: enforceMode is package state.
func TestRollback_AReplacedDirectoryStays(t *testing.T) {
	for _, form := range rollbackForms {
		t.Run(form.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, form.leaf)
			var theirs os.FileInfo
			stubRefusedCreate(t, func() {
				if err := os.Remove(path); err != nil {
					t.Fatalf("remove the created directory: %v", err)
				}
				theirs = mkdirStat(t, path)
			})
			if err := form.call(t, dir); !errors.Is(err, syscall.EIO) {
				t.Fatalf("%s() = %v, want EIO", form.name, err)
			}
			assertSameDir(t, path, theirs)
		})
	}
}

// A parent redirected after a refused create does not make the rollback
// remove the same-named directory the redirect leads to. Serial:
// enforceMode is package state.
func TestOpenPrivateDir_ARedirectedParentKeepsTheOtherDirectory(t *testing.T) {
	dir := t.TempDir()
	parent, other := filepath.Join(dir, "p"), filepath.Join(dir, "other")
	mkdirStat(t, parent)
	mkdirStat(t, other)
	theirs := mkdirStat(t, filepath.Join(other, "keys"))
	stubRefusedCreate(t, func() {
		if err := os.Rename(parent, parent+".moved"); err != nil {
			t.Fatalf("move the parent: %v", err)
		}
		if err := os.Symlink(other, parent); err != nil {
			t.Fatalf("redirect the parent: %v", err)
		}
	})
	if _, err := judged(OpenPrivateDir(filepath.Join(parent, "keys"))); !errors.Is(err, syscall.EIO) {
		t.Fatalf("OpenPrivateDir() = %v, want EIO", err)
	}
	assertSameDir(t, filepath.Join(other, "keys"), theirs)
}

// A refused rooted create another writer filled stays, and the error keeps
// both the refusal's errno and the failed removal's. Serial: enforceMode is
// package state.
func TestOpenPrivateDirInRoot_AFilledRefusedCreateReportsBoth(t *testing.T) {
	root, dir := openTestRoot(t)
	mkdirStat(t, filepath.Join(dir, "sub"))
	planted := filepath.Join(dir, "sub", "keys", "theirs")
	stubRefusedCreate(t, func() {
		if err := os.WriteFile(planted, []byte("theirs"), 0o600); err != nil {
			t.Fatalf("plant the racing entry: %v", err)
		}
	})
	_, err := judged(OpenPrivateDirInRoot(root, "sub/keys"))
	if !errors.Is(err, syscall.EIO) || !errors.Is(err, syscall.ENOTEMPTY) {
		t.Fatalf("OpenPrivateDirInRoot() = %v, want EIO joined with ENOTEMPTY", err)
	}
	if name, ok := FailedName(err); !ok || name != "sub/keys" {
		t.Errorf("FailedName = %q, %v; want sub/keys", name, ok)
	}
	assertOnlyPath(t, "OpenPrivateDirInRoot(filled refused create)", err, "sub/keys")
	if got, readErr := os.ReadFile(planted); readErr != nil || string(got) != "theirs" {
		t.Fatalf("the racing writer's entry = %q, %v; want it kept", got, readErr)
	}
}

// A created directory already gone when the rollback removes it leaves the
// refusal alone. Serial: enforceMode and removeCreatedHook are package
// state.
func TestRollback_ADirectoryGoneBeforeItsRemovalLeavesTheRefusalAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys")
	stubRefusedCreate(t, func() {})
	orig := removeCreatedHook
	t.Cleanup(func() { removeCreatedHook = orig })
	removeCreatedHook = func() {
		if err := os.Remove(path); err != nil {
			t.Fatalf("remove the created directory: %v", err)
		}
	}
	_, err := judged(OpenPrivateDir(path))
	if !errors.Is(err, syscall.EIO) || errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("OpenPrivateDir() = %v, want EIO and no fs.ErrNotExist match", err)
	}
}

// The data forms keep a directory they created and then refused. Serial:
// enforceMode is package state.
func TestOpenDataDir_ARefusedCreateStays(t *testing.T) {
	cases := []struct {
		name string
		call func(t *testing.T, dir string) error
	}{
		{"OpenDataDir", func(_ *testing.T, dir string) error {
			_, err := judged(OpenDataDir(filepath.Join(dir, "data")))
			return err
		}},
		{"OpenDataDirInRoot", func(t *testing.T, dir string) error {
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			_, err = judged(OpenDataDirInRoot(root, "data"))
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			stubRefusedCreate(t, func() {})
			if err := tc.call(t, dir); !errors.Is(err, syscall.EIO) {
				t.Fatalf("%s() = %v, want EIO", tc.name, err)
			}
			if fi, err := os.Lstat(filepath.Join(dir, "data")); err != nil || !fi.IsDir() {
				t.Fatalf("after the refused create, lstat = %v, %v; want the directory kept", fi, err)
			}
		})
	}
}

// A nested rooted create whose parent is redirected after the entry matched
// is removed through the parent the match used: the directory the redirect
// leads to stays. Serial: enforceMode and removeCreatedHook are package
// state.
func TestOpenPrivateDirInRoot_ARedirectAtTheRemovalKeepsTheOtherDirectory(t *testing.T) {
	root, dir := openTestRoot(t)
	sub, other := filepath.Join(dir, "sub"), filepath.Join(dir, "other")
	mkdirStat(t, sub)
	mkdirStat(t, other)
	theirs := mkdirStat(t, filepath.Join(other, "keys"))
	stubRefusedCreate(t, func() {})
	orig := removeCreatedHook
	t.Cleanup(func() { removeCreatedHook = orig })
	removeCreatedHook = func() {
		if err := os.Rename(sub, sub+".moved"); err != nil {
			t.Fatalf("move the parent: %v", err)
		}
		if err := os.Symlink("other", sub); err != nil {
			t.Fatalf("redirect the parent: %v", err)
		}
	}
	if _, err := judged(OpenPrivateDirInRoot(root, "sub/keys")); !errors.Is(err, syscall.EIO) {
		t.Fatalf("OpenPrivateDirInRoot(sub/keys) = %v, want EIO", err)
	}
	assertSameDir(t, filepath.Join(other, "keys"), theirs)
	if _, err := os.Lstat(filepath.Join(sub+".moved", "keys")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the created directory under the moved parent: lstat = %v, want it removed", err)
	}
}

// A WithMkdirMode level whose open fails right after its create is removed,
// so a retry does not take an unproven level as pre-existing. A 0300 level
// refuses the open to a uid without CAP_DAC_OVERRIDE.
func TestMkdirMode_ALevelWhoseOpenFailsIsRemoved(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	probe := filepath.Join(dir, "probe")
	if err := os.Mkdir(probe, 0o300); err != nil {
		t.Fatal(err)
	}
	if f, err := os.Open(probe); err == nil {
		_ = f.Close()
		t.Skip("this uid or filesystem opens a 0300 directory")
	}
	_, err := WriteFile(t.Context(), filepath.Join(dir, "a", "f.txt"), []byte("x"), WithMkdirMode(0o300))
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("WriteFile(WithMkdirMode(0300)) = %v, want fs.ErrPermission", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "a")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("after the failed open, lstat = %v, want the level gone", err)
	}
}

// A WithMkdirMode level replaced between its create and its open is
// ErrRaced, and the replacement is neither chmodded nor removed. Serial:
// levelCreatedHook is package state.
func TestMkdirMode_ALevelReplacedBeforeItsOpenIsRaced(t *testing.T) {
	dir := t.TempDir()
	level := filepath.Join(dir, "a")
	var (
		theirs     os.FileInfo
		theirsMode os.FileMode
	)
	orig := levelCreatedHook
	t.Cleanup(func() { levelCreatedHook = orig })
	levelCreatedHook = func() {
		// Renamed aside, not removed, so the new directory cannot reuse its inode.
		if err := os.Rename(level, level+".aside"); err != nil {
			t.Fatalf("move the created level aside: %v", err)
		}
		theirs = mkdirStat(t, level)
		theirsMode = permOf(t, level)
	}
	_, err := WriteFile(t.Context(), filepath.Join(level, "f.txt"), []byte("x"), WithMkdirMode(0o750))
	if !errors.Is(err, ErrRaced) {
		t.Fatalf("WriteFile(level replaced) = %v, want ErrRaced", err)
	}
	assertSameDir(t, level, theirs)
	if got := permOf(t, level); got != theirsMode {
		t.Errorf("the replacement's mode = %#o, want %#o unchanged", got, theirsMode)
	}
}

func mkdirStat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat %s: %v", path, err)
	}
	return fi
}

func assertSameDir(t *testing.T, path string, want os.FileInfo) {
	t.Helper()
	got, err := os.Lstat(path)
	if err != nil || want == nil || !os.SameFile(want, got) {
		t.Fatalf("after the refused create, lstat(%s) = %v, %v; want the other writer's directory kept", path, got, err)
	}
}

// The rollback takes only a directory: an entry that is a file now, even one
// whose identity matches, as inode reuse can make it, is left alone.
func TestRemoveCreated_ANonDirectoryEntryIsLeft(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "a")
	if err := os.WriteFile(path, []byte("theirs"), 0o600); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	refused, removed := errors.New("refused"), false
	got := removeCreated(func() (os.FileInfo, error) { return os.Lstat(path) },
		func() error { removed = true; return os.Remove(path) }, fi, refused)
	if got != refused { //nolint:errorlint // the refusal itself, unjoined
		t.Errorf("removeCreated(file entry) = %v, want the refusal alone", got)
	}
	if removed {
		t.Error("removeCreated ran the removal on a file")
	}
	if got, readErr := os.ReadFile(path); readErr != nil || string(got) != "theirs" {
		t.Errorf("the file = %q, %v; want it kept", got, readErr)
	}
}

// A rollback whose lookup fails for a reason other than absence keeps the
// entry, since it cannot tell it is the created one, and joins the lookup's
// errno to the refusal, so the caller sees why the directory stayed.
func TestRemoveCreated_AFailedLookupJoinsTheRefusal(t *testing.T) {
	t.Parallel()
	want, err := os.Lstat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	refused, removed := errors.New("refused"), false
	got := removeCreated(func() (os.FileInfo, error) { return nil, &fs.PathError{Op: "fstatat", Path: "a", Err: syscall.EIO} },
		func() error { removed = true; return nil }, want, refused)
	if !errors.Is(got, refused) || !errors.Is(got, syscall.EIO) {
		t.Errorf("removeCreated(failed lookup) = %v, want the refusal joined with EIO", got)
	}
	if _, ok := errors.AsType[*fs.PathError](got); ok {
		t.Errorf("removeCreated(failed lookup) = %v, want the lookup's cause reduced", got)
	}
	if removed {
		t.Error("removeCreated ran the removal after a failed lookup")
	}
}
