package filesafe

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// refuseLeafOpenAfter makes the next real leaf open (not an O_PATH lookup)
// fail with EACCES, after act runs: an open refusal the file itself could
// give, so its class comes from the second look alone. Serial: openatLeaf is
// package state.
func refuseLeafOpenAfter(t *testing.T, act func()) {
	t.Helper()
	orig := openatLeaf
	t.Cleanup(func() { openatLeaf = orig })
	done := false
	openatLeaf = func(dirfd int, path string, flags int, mode uint32) (int, error) {
		if flags&oPath == 0 && !done {
			done = true
			act()
			return -1, syscall.EACCES
		}
		return orig(dirfd, path, flags, mode)
	}
}

// The second look after a refused open goes through the parent the call
// opened: with an ancestor redirected before the open, that parent still
// holds the entry the check saw, so the access refusal comes back as it
// stands. A look by the caller's name would reach the other entry and answer
// ErrRaced.
func TestLeafParentForms_TheRefusalsLookStaysInTheOpenedParent(t *testing.T) {
	for _, form := range []string{"OpenRegularInRootNoFollow", "SyncDir", "SyncDirInRoot"} {
		t.Run(form, func(t *testing.T) {
			dir := t.TempDir()
			parent, other := filepath.Join(dir, "p"), filepath.Join(dir, "other")
			mkdirStat(t, parent)
			mkdirStat(t, other)
			leaf := "d"
			if form == "OpenRegularInRootNoFollow" {
				leaf = "f"
				for _, d := range []string{parent, other} {
					if err := os.WriteFile(filepath.Join(d, leaf), []byte(d), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				mkdirStat(t, filepath.Join(parent, leaf))
				mkdirStat(t, filepath.Join(other, leaf))
			}
			refuseLeafOpenAfter(t, redirectOnce(t, parent, "other"))
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()

			switch form {
			case "OpenRegularInRootNoFollow":
				_, _, err = OpenRegularInRootNoFollow(root, filepath.Join("p", leaf))
			case "SyncDir":
				_, err = SyncDir(filepath.Join(parent, leaf))
			default:
				_, err = SyncDirInRoot(root, filepath.Join("p", leaf))
			}
			if !errors.Is(err, syscall.EACCES) || errors.Is(err, ErrRaced) {
				t.Errorf("%s() = %v, want the open's EACCES and no ErrRaced", form, err)
			}
		})
	}
}

// A sync open the directory itself refuses keeps that refusal under the name
// as the caller gave it, its *fs.PathError included, although the open named
// only the base: the EACCES a directory the process may look up but not read
// gives, injected so the case runs as root too.
func TestSyncDir_ARefusedOpenIsNamedAsTheCallerGaveIt(t *testing.T) {
	dir := t.TempDir()
	leaf := filepath.Join(dir, "p", "d")
	mkdirStat(t, filepath.Dir(leaf))
	mkdirStat(t, leaf)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	for _, tc := range []struct {
		form, name string
		call       func() error
	}{
		{"SyncDir", leaf, func() error { _, err := SyncDir(leaf); return err }},
		{"SyncDirInRoot", filepath.Join("p", "d"), func() error { _, err := SyncDirInRoot(root, filepath.Join("p", "d")); return err }},
	} {
		t.Run(tc.form, func(t *testing.T) {
			refuseLeafOpenAfter(t, func() {})
			err := tc.call()
			if !errors.Is(err, syscall.EACCES) || errors.Is(err, ErrRaced) {
				t.Errorf("%s() = %v, want the open's EACCES and no ErrRaced", tc.form, err)
			}
			if name, ok := FailedName(err); !ok || name != tc.name {
				t.Errorf("FailedName = (%q, %v), want (%q, true)", name, ok, tc.name)
			}
			if pe, ok := errors.AsType[*fs.PathError](err); !ok || pe.Path != tc.name {
				t.Errorf("%s() = %v, want a *fs.PathError naming %q", tc.form, err, tc.name)
			}
		})
	}
}

// An ancestor redirected between OpenRegularInRootNoFollow's check and its
// open moves nothing: the file comes from the directory the check ran in, and
// the same-named file the redirect leads to is never opened. Serial:
// pinOpenHook is package state.
func TestOpenRegularInRootNoFollow_AnAncestorRedirectedAfterTheCheckMovesNoStep(t *testing.T) {
	dir := t.TempDir()
	parent, other := filepath.Join(dir, "p"), filepath.Join(dir, "other")
	mkdirStat(t, parent)
	mkdirStat(t, other)
	if err := os.WriteFile(filepath.Join(parent, "f"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "f"), []byte("theirs"), 0o600); err != nil {
		t.Fatal(err)
	}
	opened := watchOpens(t, filepath.Join(other, "f"))
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	redirect := redirectOnce(t, parent, "other")
	withPinOpenHook(t, func(string) { redirect() })

	f, _, err := OpenRegularInRootNoFollow(root, filepath.Join("p", "f"))
	if err != nil {
		t.Fatalf("OpenRegularInRootNoFollow() = %v, want the file the check saw", err)
	}
	defer func() { _ = f.Close() }()
	if got, err := io.ReadAll(f); err != nil || string(got) != "mine" {
		t.Errorf("read = (%q, %v), want (%q, nil): the file in the directory the check ran in", got, err, "mine")
	}
	if opened() {
		t.Error("the file the redirect leads to was opened")
	}
}

// An ancestor redirected between a sync's check and its open moves nothing:
// the directory flushed and reported durable is the one the check found, and
// the same-named directory the redirect leads to is never opened. Serial:
// pinOpenHook and syncDirFile are package state.
func TestSyncDir_AnAncestorRedirectedAfterTheCheckMovesNoStep(t *testing.T) {
	for _, form := range []string{"SyncDir", "SyncDirInRoot"} {
		t.Run(form, func(t *testing.T) {
			dir := t.TempDir()
			parent, other := filepath.Join(dir, "p"), filepath.Join(dir, "other")
			mkdirStat(t, parent)
			mkdirStat(t, other)
			want := mkdirStat(t, filepath.Join(parent, "d"))
			mkdirStat(t, filepath.Join(other, "d"))
			opened := watchOpens(t, filepath.Join(other, "d"))
			flushed := stubSyncDirFile(t, nil)
			redirect := redirectOnce(t, parent, "other")
			withPinOpenHook(t, func(string) { redirect() })

			var res SyncDirResult
			var err error
			if form == "SyncDir" {
				res, err = SyncDir(filepath.Join(parent, "d"))
			} else {
				root, rootErr := os.OpenRoot(dir)
				if rootErr != nil {
					t.Fatal(rootErr)
				}
				defer func() { _ = root.Close() }()
				res, err = SyncDirInRoot(root, filepath.Join("p", "d"))
			}
			if err != nil || !res.Durable {
				t.Fatalf("%s() = (%+v, %v), want a durable flush of the directory the check found", form, res, err)
			}
			if got := flushed(); len(got) != 1 || !os.SameFile(got[0], want) {
				t.Errorf("flushed %d directories, want exactly the one the check found", len(got))
			}
			if opened() {
				t.Error("the directory the redirect leads to was opened")
			}
		})
	}
}

// A directory the process can look up but not read fails the sync's open, and
// the error names the directory as the caller gave it, its cause too, never
// the base name the open used, for the absolute and a nested rooted form.
func TestSyncDir_AnUnreadableDirectoryIsNamedAsTheCallerGaveIt(t *testing.T) {
	skipIfRoot(t)
	dir := t.TempDir()
	leaf := filepath.Join(dir, "p", "d")
	mkdirStat(t, filepath.Dir(leaf))
	mkdirStat(t, leaf)
	if err := os.Chmod(leaf, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(leaf, 0o700) })
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	for _, tc := range []struct {
		form, name string
		call       func() error
	}{
		{"SyncDir", leaf, func() error { _, err := SyncDir(leaf); return err }},
		{"SyncDirInRoot", filepath.Join("p", "d"), func() error { _, err := SyncDirInRoot(root, filepath.Join("p", "d")); return err }},
	} {
		err := tc.call()
		if !errors.Is(err, fs.ErrPermission) {
			t.Errorf("%s() = %v, want fs.ErrPermission", tc.form, err)
		}
		if name, ok := FailedName(err); !ok || name != tc.name {
			t.Errorf("%s: FailedName = (%q, %v), want (%q, true)", tc.form, name, ok, tc.name)
		}
		if pe, ok := errors.AsType[*fs.PathError](err); !ok || pe.Path != tc.name {
			t.Errorf("%s() = %v, want a *fs.PathError naming %q", tc.form, err, tc.name)
		}
	}
}
