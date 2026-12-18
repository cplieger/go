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
	{"EnsurePrivateDir", "keys", func(_ *testing.T, dir string) error {
		_, err := EnsurePrivateDir(filepath.Join(dir, "keys"))
		return err
	}},
	{"EnsurePrivateDirInRoot", "keys", func(t *testing.T, dir string) error {
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		_, err = EnsurePrivateDirInRoot(root, "keys")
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
func TestEnsurePrivateDir_ARedirectedParentKeepsTheOtherDirectory(t *testing.T) {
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
	if _, err := EnsurePrivateDir(filepath.Join(parent, "keys")); !errors.Is(err, syscall.EIO) {
		t.Fatalf("EnsurePrivateDir() = %v, want EIO", err)
	}
	assertSameDir(t, filepath.Join(other, "keys"), theirs)
}

// A refused rooted create another writer filled stays, and the error keeps
// both the refusal's errno and the failed removal's. Serial: enforceMode is
// package state.
func TestEnsurePrivateDirInRoot_AFilledRefusedCreateReportsBoth(t *testing.T) {
	root, dir := openTestRoot(t)
	planted := filepath.Join(dir, "keys", "theirs")
	stubRefusedCreate(t, func() {
		if err := os.WriteFile(planted, []byte("theirs"), 0o600); err != nil {
			t.Fatalf("plant the racing entry: %v", err)
		}
	})
	_, err := EnsurePrivateDirInRoot(root, "keys")
	if !errors.Is(err, syscall.EIO) || !errors.Is(err, syscall.ENOTEMPTY) {
		t.Fatalf("EnsurePrivateDirInRoot() = %v, want EIO joined with ENOTEMPTY", err)
	}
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
	removeCreatedHook = func(string) {
		if err := os.Remove(path); err != nil {
			t.Fatalf("remove the created directory: %v", err)
		}
	}
	_, err := EnsurePrivateDir(path)
	if !errors.Is(err, syscall.EIO) || errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("EnsurePrivateDir() = %v, want EIO and no fs.ErrNotExist match", err)
	}
}

// The data forms keep a directory they created and then refused. Serial:
// enforceMode is package state.
func TestEnsureDataDir_ARefusedCreateStays(t *testing.T) {
	cases := []struct {
		name string
		call func(t *testing.T, dir string) error
	}{
		{"EnsureDataDir", func(_ *testing.T, dir string) error {
			_, err := EnsureDataDir(filepath.Join(dir, "data"))
			return err
		}},
		{"EnsureDataDirInRoot", func(t *testing.T, dir string) error {
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			_, err = EnsureDataDirInRoot(root, "data")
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
