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

// redirectOnce returns a func that, the first time it runs, moves dir aside
// to dir+".moved" and puts a symlink to target, relative to dir's parent, in
// its place, as a writer of dir's parent can.
func redirectOnce(t *testing.T, dir, target string) func() {
	t.Helper()
	done := false
	return func() {
		if done {
			return
		}
		done = true
		if err := os.Rename(dir, dir+".moved"); err != nil {
			t.Fatalf("move %s aside: %v", dir, err)
		}
		if err := os.Symlink(target, dir); err != nil {
			t.Fatalf("redirect %s: %v", dir, err)
		}
	}
}

// stubModeProof runs act once, the first time a mode is proved, then proves
// it as the filesystem does. Serial: enforceMode is package state.
func stubModeProof(t *testing.T, act func()) {
	t.Helper()
	orig := enforceMode
	t.Cleanup(func() { enforceMode = orig })
	enforceMode = func(f *os.File, want os.FileMode, name string) (os.FileMode, error) {
		act()
		return orig(f, want, name)
	}
}

// A writer of an ancestor that redirects it while the chain proves a level it
// created moves nothing: the write finishes in the directory the chain made,
// and the same-named file in the directory the redirect leads to keeps its
// content. Serial: enforceMode is package state.
func TestMkdirMode_AnAncestorRedirectedDuringTheChainMovesNoStep(t *testing.T) {
	forms := []struct {
		name  string
		write func(t *testing.T, dir string) error
	}{
		{"WriteFile", func(t *testing.T, dir string) error {
			_, err := WriteFile(t.Context(), filepath.Join(dir, "p", "a", "f.txt"), []byte("mine"), WithMkdirMode(0o750))
			return err
		}},
		{"WriteFileInRoot", func(t *testing.T, dir string) error {
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			_, err = WriteFileInRoot(t.Context(), root, "p/a/f.txt", []byte("mine"), WithMkdirMode(0o750))
			return err
		}},
		{"NewPendingFileInRoot", func(t *testing.T, dir string) error {
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			pf, err := NewPendingFileInRoot(t.Context(), root, "p/a/f.txt", WithMkdirMode(0o750))
			if err != nil {
				return err
			}
			if _, err := pf.WriteString("mine"); err != nil {
				t.Fatal(err)
			}
			_, err = pf.Commit(t.Context())
			return err
		}},
	}
	for _, form := range forms {
		t.Run(form.name, func(t *testing.T) {
			dir := t.TempDir()
			mkdirStat(t, filepath.Join(dir, "p"))
			mkdirStat(t, filepath.Join(dir, "other"))
			mkdirStat(t, filepath.Join(dir, "other", "a"))
			theirs := filepath.Join(dir, "other", "a", "f.txt")
			if err := os.WriteFile(theirs, []byte("theirs"), 0o600); err != nil {
				t.Fatal(err)
			}
			stubModeProof(t, redirectOnce(t, filepath.Join(dir, "p"), "other"))
			if err := form.write(t, dir); err != nil {
				t.Fatalf("%s() = %v, want nil", form.name, err)
			}
			assertContent(t, theirs, "theirs")
			assertContent(t, filepath.Join(dir, "p.moved", "a", "f.txt"), "mine")
		})
	}
}

// A probe whose ancestor is redirected while the chain proves a level runs in
// the level it made, not in the directory the redirect leads to, which here
// holds no such level. Serial: enforceMode is package state.
func TestProbeWritableInRoot_AnAncestorRedirectedDuringTheChainMovesNoStep(t *testing.T) {
	root, dir := openTestRoot(t)
	mkdirStat(t, filepath.Join(dir, "p"))
	mkdirStat(t, filepath.Join(dir, "other"))
	stubModeProof(t, redirectOnce(t, filepath.Join(dir, "p"), "other"))
	res, err := ProbeWritableInRoot(t.Context(), root, "p/a", WithMkdirMode(0o750))
	if err != nil || res.Err != nil {
		t.Fatalf("ProbeWritableInRoot() = %+v, %v; want a passing probe", res, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "other", "a")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("lstat(other/a) = %v, want nothing made there", err)
	}
	assertDirMode(t, filepath.Join(dir, "p.moved", "a"), 0o750)
}

// A nested rooted write whose parent is redirected after its rename syncs the
// directory it renamed into, not the one the redirect leads to, so Durable
// speaks for the published file. Serial: fsyncRootDir is package state.
func TestWriteFileInRoot_ARedirectedParentSyncsTheDirectoryRenamedInto(t *testing.T) {
	root, dir := openTestRoot(t)
	sub := filepath.Join(dir, "sub")
	mkdirStat(t, sub)
	mkdirStat(t, filepath.Join(dir, "other"))
	redirect := redirectOnce(t, sub, "other")
	var synced os.FileInfo
	orig := fsyncRootDir
	t.Cleanup(func() { fsyncRootDir = orig })
	fsyncRootDir = func(r *os.Root, d string) error {
		redirect()
		fi, err := r.Stat(d)
		if err != nil {
			t.Fatalf("stat the synced directory: %v", err)
		}
		synced = fi
		return orig(r, d)
	}
	res, err := WriteFileInRoot(t.Context(), root, "sub/f.txt", []byte("mine"))
	if err != nil || !res.Durable {
		t.Fatalf("WriteFileInRoot() = %+v, %v; want a durable write", res, err)
	}
	moved, err := os.Lstat(sub + ".moved")
	if err != nil {
		t.Fatal(err)
	}
	if synced == nil || !os.SameFile(synced, moved) {
		t.Errorf("the synced directory is not the one renamed into")
	}
	assertContent(t, filepath.Join(sub+".moved", "f.txt"), "mine")
}

// A refused create under a parent redirected before the rollback is removed
// through the parent the create used, and the same-named directory the
// redirect leads to stays. Serial: enforceMode is package state.
func TestEnsurePrivateDir_ARefusedCreateUnderARedirectedParentIsRemoved(t *testing.T) {
	forms := []struct {
		name   string
		parent string
		ensure func(t *testing.T, dir string) error
	}{
		{"EnsurePrivateDir", "p", func(_ *testing.T, dir string) error {
			_, err := EnsurePrivateDir(filepath.Join(dir, "p", "keys"))
			return err
		}},
		{"EnsurePrivateDirInRoot", "p", func(t *testing.T, dir string) error {
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			_, err = EnsurePrivateDirInRoot(root, "p/keys")
			return err
		}},
	}
	for _, form := range forms {
		t.Run(form.name, func(t *testing.T) {
			dir := t.TempDir()
			parent := filepath.Join(dir, form.parent)
			mkdirStat(t, parent)
			mkdirStat(t, filepath.Join(dir, "other"))
			theirs := mkdirStat(t, filepath.Join(dir, "other", "keys"))
			stubRefusedCreate(t, redirectOnce(t, parent, "other"))
			if err := form.ensure(t, dir); !errors.Is(err, syscall.EIO) {
				t.Fatalf("%s() = %v, want EIO", form.name, err)
			}
			assertSameDir(t, filepath.Join(dir, "other", "keys"), theirs)
			if _, err := os.Lstat(filepath.Join(parent+".moved", "keys")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the created directory under the moved parent: lstat = %v, want it removed", err)
			}
		})
	}
}

// A file or symlink another writer puts at a level right after this call's
// Mkdir made it is ErrRaced, and the entry is neither chmodded nor removed.
// Serial: levelMadeHook is package state.
func TestMkdirMode_ANonDirectoryAtTheMadeLevelIsRaced(t *testing.T) {
	occupants := map[string]func(t *testing.T, level string){
		"file": func(t *testing.T, level string) {
			if err := os.WriteFile(level, []byte("theirs"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"symlink": func(t *testing.T, level string) {
			if err := os.Symlink(".", level); err != nil {
				t.Fatal(err)
			}
		},
	}
	writes := map[string]func(t *testing.T, dir string) error{
		"WriteFile": func(t *testing.T, dir string) error {
			_, err := WriteFile(t.Context(), filepath.Join(dir, "a", "f.txt"), []byte("x"), WithMkdirMode(0o750))
			return err
		},
		"WriteFileInRoot WithMkdirAll": func(t *testing.T, dir string) error {
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			_, err = WriteFileInRoot(t.Context(), root, "a/f.txt", []byte("x"), WithMkdirAll(true))
			return err
		},
	}
	for oname, occupy := range occupants {
		for wname, write := range writes {
			t.Run(oname+"/"+wname, func(t *testing.T) {
				dir := t.TempDir()
				level := filepath.Join(dir, "a")
				orig := levelMadeHook
				t.Cleanup(func() { levelMadeHook = orig })
				levelMadeHook = func() {
					if err := os.Remove(level); err != nil {
						t.Fatalf("remove the made level: %v", err)
					}
					occupy(t, level)
				}
				before := lstatOf(t, level, occupy)
				if err := write(t, dir); !errors.Is(err, ErrRaced) {
					t.Fatalf("%s() = %v, want ErrRaced", wname, err)
				}
				now, err := os.Lstat(level)
				if err != nil || now.Mode() != before {
					t.Errorf("the occupant = %v, %v; want mode %v kept", now, err, before)
				}
			})
		}
	}
}

// lstatOf is the mode occupy gives an entry, read on a scratch name.
func lstatOf(t *testing.T, level string, occupy func(*testing.T, string)) os.FileMode {
	t.Helper()
	scratch := level + ".scratch"
	occupy(t, scratch)
	fi, err := os.Lstat(scratch)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(scratch); err != nil {
		t.Fatal(err)
	}
	return fi.Mode()
}

// A level whose open fails right after its create is removed through its
// parent, whoever the caller is, root included, and a level the chain made
// and proved before it stays. Serial: openLevel is package state.
func TestMkdirMode_ALevelWhoseOpenIsRefusedIsRemoved(t *testing.T) {
	for _, tc := range []struct{ name, refused, kept string }{
		{"first level", "a", ""},
		{"second level", "b", "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			orig := openLevel
			t.Cleanup(func() { openLevel = orig })
			openLevel = func(parent *os.Root, base string) (*os.Root, error) {
				if base == tc.refused {
					return nil, &fs.PathError{Op: "openat", Path: base, Err: syscall.EIO}
				}
				return orig(parent, base)
			}
			_, err := WriteFile(t.Context(), filepath.Join(dir, "a", "b", "f.txt"), []byte("x"), WithMkdirMode(0o750))
			if !errors.Is(err, syscall.EIO) {
				t.Fatalf("WriteFile() = %v, want EIO", err)
			}
			refused := filepath.Join(dir, tc.kept, tc.refused)
			if _, err := os.Lstat(refused); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("after the refused open, lstat(%s) = %v, want the level gone", refused, err)
			}
			if tc.kept != "" {
				assertDirMode(t, filepath.Join(dir, tc.kept), 0o750)
			}
		})
	}
}
