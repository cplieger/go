package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// fillDescriptors lowers the soft descriptor limit a little above the lowest
// free descriptor and fills every slot below it, so any further open fails
// with EMFILE until release, which closes the fillers and restores the limit.
// Process state: callers must not run in parallel.
func fillDescriptors(t *testing.T) (release func()) {
	t.Helper()
	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	low := syscall.Rlimit{Cur: min(uint64(f.Fd())+16, lim.Cur), Max: lim.Max}
	_ = f.Close()
	var fillers []*os.File
	released := false
	release = func() {
		if released {
			return
		}
		released = true
		for _, f := range fillers {
			_ = f.Close()
		}
		if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
			t.Errorf("restore the descriptor limit: %v", err)
		}
	}
	t.Cleanup(release)
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &low); err != nil {
		t.Fatal(err)
	}
	for {
		f, err := os.Open(os.DevNull)
		if err != nil {
			if !errors.Is(err, syscall.EMFILE) {
				t.Fatalf("fill the descriptor table: %v", err)
			}
			break
		}
		fillers = append(fillers, f)
	}
	return release
}

// A process at its descriptor limit right after a level's create still
// removes the level whose open that limit refused: the rollback goes through
// descriptors held since before the create, so a retry does not take an
// unproven level as pre-existing. Serial: levelCreatedHook and the process's
// descriptor limit are process state.
func TestMkdirMode_ALevelRefusedAtTheDescriptorLimitIsRemoved(t *testing.T) {
	for _, tc := range []struct{ name, rel string }{
		{"direct child", "a"},
		{"nested", filepath.Join("p", "a")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, dir := openTestRoot(t)
			if tc.rel != "a" {
				mkdirStat(t, filepath.Join(dir, "p"))
			}
			release := func() {}
			t.Cleanup(func() { release() })
			orig := levelCreatedHook
			t.Cleanup(func() { levelCreatedHook = orig })
			levelCreatedHook = func() { release = fillDescriptors(t) }
			_, err := WriteFileInRoot(t.Context(), root, filepath.Join(tc.rel, "f.txt"), []byte("x"), WithMkdirMode(0o750))
			release()
			if !errors.Is(err, syscall.EMFILE) {
				t.Fatalf("WriteFileInRoot() = %v, want EMFILE", err)
			}
			if _, err := os.Lstat(filepath.Join(dir, tc.rel)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("after the refused open, lstat = %v, want the level gone", err)
			}
		})
	}
}

// A process at its descriptor limit right after a private create removes the
// leaf it could not open, so a retry, here once descriptors are back, creates
// it afresh instead of finding a leaf it never judged. Serial:
// privateDirCreatedHook and the process's descriptor limit are process state.
func TestEnsurePrivateDir_ALeafRefusedAtTheDescriptorLimitIsRemoved(t *testing.T) {
	forms := map[string]func(t *testing.T, dir string) (PrivateDirResult, error){
		"EnsurePrivateDir": func(_ *testing.T, dir string) (PrivateDirResult, error) {
			return EnsurePrivateDir(filepath.Join(dir, "keys"))
		},
		"EnsurePrivateDirInRoot": func(t *testing.T, dir string) (PrivateDirResult, error) {
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			return EnsurePrivateDirInRoot(root, "keys")
		},
	}
	for name, ensure := range forms {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			release := func() {}
			t.Cleanup(func() { release() })
			orig := privateDirCreatedHook
			t.Cleanup(func() { privateDirCreatedHook = orig })
			privateDirCreatedHook = func(string) { release = fillDescriptors(t) }
			_, err := ensure(t, dir)
			release()
			if !errors.Is(err, syscall.EMFILE) {
				t.Fatalf("%s() = %v, want EMFILE", name, err)
			}
			if _, err := os.Lstat(filepath.Join(dir, "keys")); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("after the refused open, lstat = %v, want the leaf gone", err)
			}
			privateDirCreatedHook = orig
			if res, err := ensure(t, dir); err != nil || !res.Created {
				t.Errorf("the retry = %+v, %v; want a new directory", res, err)
			}
		})
	}
}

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

// stubModeProof runs act each time a mode is proved, then proves it as the
// filesystem does. Serial: enforceMode is package state.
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
	// Each form returns the name it reports, Result.Path or PendingFile.Name's
	// directory, and the spelling it should be, the caller's own.
	forms := []struct {
		name  string
		write func(t *testing.T, dir string) (got, want string, err error)
	}{
		{"WriteFile", func(t *testing.T, dir string) (string, string, error) {
			want := filepath.Join(dir, "p", "a", "f.txt")
			res, err := WriteFile(t.Context(), want, []byte("mine"), WithMkdirMode(0o750))
			return res.Path, want, err
		}},
		{"WriteFileInRoot", func(t *testing.T, dir string) (string, string, error) {
			res, err := WriteFileInRoot(t.Context(), mustOpenRoot(t, dir), "p/a/f.txt", []byte("mine"), WithMkdirMode(0o750))
			return res.Path, filepath.Join(dir, "p", "a", "f.txt"), err
		}},
		{"NewPendingFileInRoot", func(t *testing.T, dir string) (string, string, error) {
			pf, err := NewPendingFileInRoot(t.Context(), mustOpenRoot(t, dir), "p/a/f.txt", WithMkdirMode(0o750))
			if err != nil {
				return "", "", err
			}
			staged := filepath.Dir(pf.Name())
			if _, err := pf.WriteString("mine"); err != nil {
				t.Fatal(err)
			}
			_, err = pf.Commit(t.Context())
			return staged, filepath.Join(dir, "p", "a"), err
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
			got, want, err := form.write(t, dir)
			if err != nil {
				t.Fatalf("%s() = %v, want nil", form.name, err)
			}
			if got != want {
				t.Errorf("%s reports %q, want the caller's spelling %q", form.name, got, want)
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
	if want := filepath.Join(dir, "p", "a"); res.Dir != want {
		t.Errorf("ProbeResult.Dir = %q, want the caller's spelling %q", res.Dir, want)
	}
	if _, err := os.Lstat(filepath.Join(dir, "other", "a")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("lstat(other/a) = %v, want nothing made there", err)
	}
	assertDirMode(t, filepath.Join(dir, "p.moved", "a"), 0o750)
}

// A nested rooted write whose parent is redirected after its rename syncs the
// directory it renamed into, not the one the redirect leads to, so Durable
// speaks for the published file: both the directory the write hands its
// fsync and the descriptor that fsync flushes are the renamed-into one.
// Serial: fsyncRootDir and syncDirFile are package state.
func TestWriteFileInRoot_ARedirectedParentSyncsTheDirectoryRenamedInto(t *testing.T) {
	root, dir := openTestRoot(t)
	sub := filepath.Join(dir, "sub")
	mkdirStat(t, sub)
	mkdirStat(t, filepath.Join(dir, "other"))
	redirect := redirectOnce(t, sub, "other")
	var handed, flushed os.FileInfo
	orig := fsyncRootDir
	t.Cleanup(func() { fsyncRootDir = orig })
	fsyncRootDir = func(r *os.Root, d string) error {
		redirect()
		fi, err := r.Stat(d)
		if err != nil {
			t.Fatalf("stat the synced directory: %v", err)
		}
		handed = fi
		return orig(r, d)
	}
	origSync := syncDirFile
	t.Cleanup(func() { syncDirFile = origSync })
	syncDirFile = func(f *os.File) error {
		fi, err := f.Stat()
		if err != nil {
			t.Fatalf("stat the flushed descriptor: %v", err)
		}
		flushed = fi
		return origSync(f)
	}
	res, err := WriteFileInRoot(t.Context(), root, "sub/f.txt", []byte("mine"))
	if err != nil || !res.Durable {
		t.Fatalf("WriteFileInRoot() = %+v, %v; want a durable write", res, err)
	}
	moved, err := os.Lstat(sub + ".moved")
	if err != nil {
		t.Fatal(err)
	}
	if handed == nil || !os.SameFile(handed, moved) {
		t.Errorf("the directory handed to the fsync is not the one renamed into")
	}
	if flushed == nil || !os.SameFile(flushed, moved) {
		t.Errorf("the descriptor flushed is not the one renamed into")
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
		"ProbeWritable WithMkdirAll": func(t *testing.T, dir string) error {
			res, err := ProbeWritable(t.Context(), filepath.Join(dir, "a"), WithMkdirAll(true))
			if err != nil {
				return err
			}
			return res.Err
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

// A level another writer removes right after this call's Mkdir made it is
// ErrRaced, and nothing is made in its place. Serial: levelMadeHook is
// package state.
func TestMkdirMode_AMadeLevelGoneBeforeItsLstatIsRaced(t *testing.T) {
	dir := t.TempDir()
	level := filepath.Join(dir, "a")
	orig := levelMadeHook
	t.Cleanup(func() { levelMadeHook = orig })
	levelMadeHook = func() {
		if err := os.Remove(level); err != nil {
			t.Fatalf("remove the made level: %v", err)
		}
	}
	_, err := WriteFile(t.Context(), filepath.Join(level, "f.txt"), []byte("x"), WithMkdirMode(0o750))
	if !errors.Is(err, ErrRaced) {
		t.Fatalf("WriteFile() = %v, want ErrRaced", err)
	}
	if _, err := os.Lstat(level); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("lstat(level) = %v, want nothing made in its place", err)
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

// swapInTheirs moves the entry at name aside, keeping its inode, and renames
// theirs into its place, as a writer of name's parent can.
func swapInTheirs(t *testing.T, name, theirs string) {
	t.Helper()
	if err := os.Rename(name, name+".aside"); err != nil {
		t.Fatalf("move %s aside: %v", name, err)
	}
	if err := os.Rename(theirs, name); err != nil {
		t.Fatalf("swap in %s: %v", theirs, err)
	}
}

// makeTheirs makes a non-empty directory at path with mode 0755.
func makeTheirs(t *testing.T, path string) {
	t.Helper()
	mkdirExact(t, path, 0o755)
	if err := os.WriteFile(filepath.Join(path, "f.txt"), []byte("theirs"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// stubCreatedHook runs act once a rooted ensure made its leaf.
func stubCreatedHook(t *testing.T, act func()) {
	orig := privateDirCreatedHook
	t.Cleanup(func() { privateDirCreatedHook = orig })
	privateDirCreatedHook = func(string) { act() }
}

// A non-empty directory a writer of the parent swaps in right after this
// call's Mkdir is ErrRaced, and no mode, list or owner change lands on it: a
// directory this call just made holds no entry. Serial: levelMadeHook and
// privateDirCreatedHook are package state.
func TestCreate_ANonEmptyDirectorySwappedInIsRaced(t *testing.T) {
	forms := []struct {
		name string
		hook func(t *testing.T, act func())
		call func(t *testing.T, dir string) error
	}{
		{"WriteFile WithMkdirMode", func(t *testing.T, act func()) {
			orig := levelMadeHook
			t.Cleanup(func() { levelMadeHook = orig })
			levelMadeHook = act
		}, func(t *testing.T, dir string) error {
			_, err := WriteFile(t.Context(), filepath.Join(dir, "a", "f.txt"), []byte("mine"), WithMkdirMode(0o700))
			return err
		}},
		{"EnsurePrivateDir", stubCreatedHook, func(_ *testing.T, dir string) error {
			_, err := EnsurePrivateDir(filepath.Join(dir, "a"))
			return err
		}},
		{"EnsurePrivateDirInRoot", stubCreatedHook, func(t *testing.T, dir string) error {
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			_, err = EnsurePrivateDirInRoot(root, "a")
			return err
		}},
		{"EnsureDataDir", stubCreatedHook, func(_ *testing.T, dir string) error {
			_, err := EnsureDataDir(filepath.Join(dir, "a"))
			return err
		}},
		{"EnsureDataDirInRoot", stubCreatedHook, func(t *testing.T, dir string) error {
			_, err := EnsureDataDirInRoot(mustOpenRoot(t, dir), "a")
			return err
		}},
	}
	for _, form := range forms {
		t.Run(form.name, func(t *testing.T) {
			dir := t.TempDir()
			level, theirs := filepath.Join(dir, "a"), filepath.Join(dir, "theirs")
			makeTheirs(t, theirs)
			form.hook(t, func() { swapInTheirs(t, level, theirs) })
			if err := form.call(t, dir); !errors.Is(err, ErrRaced) {
				t.Fatalf("%s() = %v, want ErrRaced", form.name, err)
			}
			if got := permOf(t, level); got != 0o755 {
				t.Errorf("the swapped-in directory's mode = %#o, want 0755 unchanged", got)
			}
			assertContent(t, filepath.Join(level, "f.txt"), "theirs")
		})
	}
}

// A level replaced, between its made lookup and its open, by another
// directory whose open is then refused is ErrRaced holding the refusal, and
// the replacement stays: the refused open is read against what the mkdir
// made, whatever its errno. Serial: levelCreatedHook and openLevel are
// package state.
func TestMkdirMode_ALevelSwappedBeforeARefusedOpenIsRaced(t *testing.T) {
	dir := t.TempDir()
	level, theirs := filepath.Join(dir, "a"), filepath.Join(dir, "theirs")
	mine := mkdirStat(t, theirs)
	origHook, origOpen := levelCreatedHook, openLevel
	t.Cleanup(func() { levelCreatedHook, openLevel = origHook, origOpen })
	levelCreatedHook = func() { swapInTheirs(t, level, theirs) }
	openLevel = func(_ *os.Root, base string) (*os.Root, error) {
		return nil, &fs.PathError{Op: "openat", Path: base, Err: syscall.EACCES}
	}
	_, err := WriteFile(t.Context(), filepath.Join(level, "f.txt"), []byte("x"), WithMkdirMode(0o750))
	if !errors.Is(err, ErrRaced) || !errors.Is(err, syscall.EACCES) {
		t.Fatalf("WriteFile() = %v, want ErrRaced holding EACCES", err)
	}
	assertSameDir(t, level, mine)
}

// A level removed, or turned into a file, after its Lstat and before its open
// is ErrRaced holding the open's errno, for a write and a probe, whose phase
// is ProbePhaseMkdir. Serial: levelCreatedHook is package state.
func TestMkdirMode_ALevelChangedBeforeItsOpenIsRaced(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(t *testing.T, level string)
		errno  error
	}{
		"gone": {func(t *testing.T, level string) {
			if err := os.Remove(level); err != nil {
				t.Fatal(err)
			}
		}, fs.ErrNotExist},
		"a file": {func(t *testing.T, level string) {
			if err := os.Remove(level); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(level, []byte("theirs"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, syscall.ENOTDIR},
	} {
		t.Run(name, func(t *testing.T) {
			root, dir := openTestRoot(t)
			level := filepath.Join(dir, "a")
			orig := levelCreatedHook
			t.Cleanup(func() { levelCreatedHook = orig })
			levelCreatedHook = func() { tc.change(t, level) }
			_, err := WriteFileInRoot(t.Context(), root, "a/f.txt", []byte("x"), WithMkdirMode(0o750))
			if !errors.Is(err, ErrRaced) || !errors.Is(err, tc.errno) {
				t.Fatalf("WriteFileInRoot() = %v, want ErrRaced holding %v", err, tc.errno)
			}
			_ = os.Remove(level)
			res, err := ProbeWritableInRoot(t.Context(), root, "a", WithMkdirMode(0o750))
			if err != nil || res.Phase != ProbePhaseMkdir || !errors.Is(res.Err, ErrRaced) {
				t.Fatalf("ProbeWritableInRoot() = %+v, %v; want ProbePhaseMkdir with ErrRaced", res, err)
			}
			if name, ok := FailedName(res.Err); !ok || name != level {
				t.Errorf("FailedName = %q, %v; want %s", name, ok, level)
			}
		})
	}
}

// A level that is gone when its open runs and back by the time the call looks
// again is still ErrRaced, holding the open's errno, and the level, this
// call's own, is removed. Serial: openLevel is package state.
func TestMkdirMode_ALevelBackAfterAFailedOpenIsRacedAndRemoved(t *testing.T) {
	dir := t.TempDir()
	level := filepath.Join(dir, "a")
	orig := openLevel
	t.Cleanup(func() { openLevel = orig })
	openLevel = func(parent *os.Root, base string) (*os.Root, error) {
		if err := os.Rename(level, level+".aside"); err != nil {
			t.Fatal(err)
		}
		r, err := orig(parent, base)
		if rerr := os.Rename(level+".aside", level); rerr != nil {
			t.Fatal(rerr)
		}
		return r, err
	}
	_, err := WriteFile(t.Context(), filepath.Join(level, "f.txt"), []byte("x"), WithMkdirMode(0o750))
	if !errors.Is(err, ErrRaced) || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("WriteFile() = %v, want ErrRaced holding fs.ErrNotExist", err)
	}
	if _, err := os.Lstat(level); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("lstat(level) = %v, want this call's level removed", err)
	}
}

// A regular file where a rooted write needs its parent directory fails at the
// stage that reaches the parent: PhaseTempCreate naming the destination
// without a mkdir option, the parent-directory NameError naming that parent
// with one; both match ENOTDIR.
func TestWriteFileInRoot_AFileInTheParentsPlace(t *testing.T) {
	t.Parallel()
	root, dir := openTestRoot(t)
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := WriteFileInRoot(t.Context(), root, "file/f.txt", []byte("x"))
	we, ok := errors.AsType[*WriteError](err)
	if !ok || we.Phase != PhaseTempCreate || !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("WriteFileInRoot() = %v, want a PhaseTempCreate WriteError matching ENOTDIR", err)
	}
	if name, ok := FailedName(err); !ok || name != filepath.Join(dir, "file", "f.txt") {
		t.Errorf("FailedName = %q, %v; want the destination", name, ok)
	}
	_, err = WriteFileInRoot(t.Context(), root, "file/f.txt", []byte("x"), WithMkdirMode(0o750))
	if _, isWrite := errors.AsType[*WriteError](err); isWrite || !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("WriteFileInRoot(WithMkdirMode) = %v, want the parent-directory error matching ENOTDIR", err)
	}
	if name, ok := FailedName(err); !ok || name != "file" {
		t.Errorf("FailedName = %q, %v; want file", name, ok)
	}
}

// A nested rooted PendingFile whose Cleanup failed retries in the directory it
// staged in, though its parent was moved and redirected in between, and leaves
// the caller's root open. A non-empty directory at the temp's name makes the
// first removal fail, as root too.
func TestPendingFileInRoot_ACleanupRetryStaysInTheStagingDirectory(t *testing.T) {
	t.Parallel()
	root, dir := openTestRoot(t)
	sub := filepath.Join(dir, "sub")
	mkdirStat(t, sub)
	mkdirStat(t, filepath.Join(dir, "other"))
	pf, err := NewPendingFileInRoot(t.Context(), root, "sub/f.txt")
	if err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(sub, filepath.Base(pf.Name()))
	replaceWithNonEmptyDir(t, tmp)
	if err := pf.Cleanup(); err == nil {
		t.Fatal("Cleanup() of a non-empty directory = nil, want its refusal")
	}
	redirectOnce(t, sub, "other")()
	if err := os.Remove(filepath.Join(sub+".moved", filepath.Base(tmp), "child")); err != nil {
		t.Fatal(err)
	}
	if err := pf.Cleanup(); err != nil {
		t.Fatalf("retried Cleanup() = %v, want nil", err)
	}
	for _, d := range []string{sub + ".moved", filepath.Join(dir, "other")} {
		if entries, err := os.ReadDir(d); err != nil || len(entries) != 0 {
			t.Errorf("ReadDir(%s) = %v, %v; want it empty", d, entries, err)
		}
	}
	if _, err := root.Stat("."); err != nil {
		t.Errorf("the caller's root after Cleanup: %v, want it open", err)
	}
}

// A symlink at a nested target is refused, the check reading the target
// through the parent the rename goes through, and the link is kept.
func TestWriteFileInRoot_ANestedSymlinkTargetIsRefused(t *testing.T) {
	t.Parallel()
	root, dir := openTestRoot(t)
	mkdirStat(t, filepath.Join(dir, "sub"))
	link := filepath.Join(dir, "sub", "f.txt")
	if err := os.Symlink("elsewhere", link); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteFileInRoot(t.Context(), root, "sub/f.txt", []byte("x")); !errors.Is(err, ErrSymlinkTarget) {
		t.Fatalf("WriteFileInRoot(nested symlink) = %v, want ErrSymlinkTarget", err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link = %v, %v; want it kept", fi, err)
	}
}

// An empty directory, a file or a symlink swapped in for a private leaf
// between the made lookup and the held lookup is ErrRaced, with the type
// class for a non-directory, and is left unchanged: the two looks must find
// one object. Serial: leafMadeHook is package state.
func TestEnsurePrivateDirInRoot_ALeafSwappedAfterItsMadeLookupIsRaced(t *testing.T) {
	for name, tc := range map[string]struct {
		make  func(t *testing.T, path string)
		class error
	}{
		"an empty directory": {func(t *testing.T, path string) { mkdirExact(t, path, 0o755) }, nil},
		"a file": {func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte("theirs"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, ErrNotDirectory},
		"a symlink": {func(t *testing.T, path string) {
			if err := os.Symlink(".", path); err != nil {
				t.Fatal(err)
			}
		}, ErrSymlinkTarget},
	} {
		t.Run(name, func(t *testing.T) {
			root, dir := openTestRoot(t)
			leaf, theirs := filepath.Join(dir, "keys"), filepath.Join(dir, "theirs")
			tc.make(t, theirs)
			before, err := os.Lstat(theirs)
			if err != nil {
				t.Fatal(err)
			}
			orig := leafMadeHook
			t.Cleanup(func() { leafMadeHook = orig })
			leafMadeHook = func(string) { swapInTheirs(t, leaf, theirs) }
			_, err = EnsurePrivateDirInRoot(root, "keys")
			if !errors.Is(err, ErrRaced) || tc.class != nil && !errors.Is(err, tc.class) {
				t.Fatalf("EnsurePrivateDirInRoot() = %v, want ErrRaced (and %v)", err, tc.class)
			}
			now, err := os.Lstat(leaf)
			if err != nil || !os.SameFile(before, now) || now.Mode() != before.Mode() {
				t.Errorf("the swapped-in entry = %v, %v; want it unchanged", now, err)
			}
		})
	}
}

// A level whose open meets a link that leaves its parent, os.Root's own
// refusal, and that is back by the time the call looks again is ErrRaced, and
// this call's level is removed. Serial: openLevel is package state.
func TestMkdirMode_ALevelBehindAnEscapingLinkAtItsOpenIsRaced(t *testing.T) {
	dir := t.TempDir()
	level := filepath.Join(dir, "a")
	orig := openLevel
	t.Cleanup(func() { openLevel = orig })
	openLevel = func(parent *os.Root, base string) (*os.Root, error) {
		if err := os.Rename(level, level+".aside"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("..", level); err != nil {
			t.Fatal(err)
		}
		r, err := orig(parent, base)
		if rerr := os.Remove(level); rerr != nil {
			t.Fatal(rerr)
		}
		if rerr := os.Rename(level+".aside", level); rerr != nil {
			t.Fatal(rerr)
		}
		return r, err
	}
	_, err := WriteFile(t.Context(), filepath.Join(level, "f.txt"), []byte("x"), WithMkdirMode(0o750))
	if !errors.Is(err, ErrRaced) {
		t.Fatalf("WriteFile() = %v, want ErrRaced", err)
	}
	if _, err := os.Lstat(level); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("lstat(level) = %v, want this call's level removed", err)
	}
}
