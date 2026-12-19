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

// WithMkdirAll and WithMkdirMode replace each other, so the last one decides
// what the created directories are: 0777 through the umask with nothing
// chmod'ed (0775 under umask 002, which tells 0777 from 0755), the proved
// mode, or no creation at all.
//
// Serial (no t.Parallel): umask is process state.
func TestMkdirAll_TheLastParentOptionDecides(t *testing.T) {
	withUmask(t, 0o002)
	for _, tc := range []struct {
		name string
		opts []WriteOption
		want os.FileMode // 0: no directory is created
	}{
		{"all", []WriteOption{WithMkdirAll(true)}, 0o775},
		{"mode then all", []WriteOption{WithMkdirMode(0o700), WithMkdirAll(true)}, 0o775},
		{"all then mode", []WriteOption{WithMkdirAll(true), WithMkdirMode(0o700)}, 0o700},
		{"mode then all false", []WriteOption{WithMkdirMode(0o700), WithMkdirAll(false)}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "a", "b", "f.txt")
			_, err := WriteFile(t.Context(), path, []byte("x"), tc.opts...)
			if tc.want == 0 {
				var we *WriteError
				if !errors.As(err, &we) || we.Phase != PhaseTempCreate {
					t.Fatalf("WriteFile() into a missing parent = %v, want a PhaseTempCreate WriteError", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("WriteFile() = %v", err)
			}
			assertDirMode(t, filepath.Join(dir, "a"), tc.want)
			assertDirMode(t, filepath.Join(dir, "a", "b"), tc.want)
		})
	}
}

// Each directory WithMkdirAll creates is synced into its parent, as under
// WithMkdirMode, on the absolute path (a root on the deepest existing
// ancestor) and the InRoot path, so a crash cannot drop the subtree.
//
// Serial (no t.Parallel): the fsyncRootDir seam is package state.
func TestMkdirAll_FsyncsEveryCreatedDirectoryParent(t *testing.T) {
	t.Run("WriteFile", func(t *testing.T) {
		dir := t.TempDir()
		recorded := recordFsyncRootDir(t, dir)
		path := filepath.Join(dir, "a", "b", "f.txt")
		res, err := WriteFile(t.Context(), path, []byte("payload"), WithMkdirAll(true))
		if err != nil {
			t.Fatalf("WriteFile(WithMkdirAll) = %v", err)
		}
		if !res.Durable {
			t.Errorf("Result.Durable = false, want true")
		}
		assertFsynced(t, recorded(), []string{".", "a", "a/b"})
	})
	t.Run("WriteFileInRoot", func(t *testing.T) {
		root, dir := openTestRoot(t)
		recorded := recordFsyncRootDir(t, dir)
		res, err := WriteFileInRoot(t.Context(), root, "a/b/f.txt", []byte("payload"), WithMkdirAll(true))
		if err != nil {
			t.Fatalf("WriteFileInRoot(WithMkdirAll) = %v", err)
		}
		if !res.Durable {
			t.Errorf("Result.Durable = false, want true")
		}
		assertFsynced(t, recorded(), []string{".", "a", "a/b"})
	})
}

// A probe that creates its directory under WithMkdirMode proves the mode on
// each level, as a write does; otherwise a later WithMkdirMode write into it
// would accept the umask's narrower mode, since a pre-existing level is never
// checked.
//
// Serial (no t.Parallel): umask is process state.
func TestMkdirMode_ProbesProveTheModeOnEachCreatedLevel(t *testing.T) {
	withUmask(t, 0o077)
	t.Run("ProbeWritable", func(t *testing.T) {
		dir := t.TempDir()
		res, err := ProbeWritable(t.Context(), filepath.Join(dir, "a", "b"), WithMkdirMode(0o750))
		if err != nil || res.Err != nil {
			t.Fatalf("ProbeWritable() = %+v, %v", res, err)
		}
		assertDirMode(t, filepath.Join(dir, "a"), 0o750)
		assertDirMode(t, filepath.Join(dir, "a", "b"), 0o750)
	})
	t.Run("ProbeWritableInRoot", func(t *testing.T) {
		root, dir := openTestRoot(t)
		res, err := ProbeWritableInRoot(t.Context(), root, "a/b", WithMkdirMode(0o750))
		if err != nil || res.Err != nil {
			t.Fatalf("ProbeWritableInRoot() = %+v, %v", res, err)
		}
		assertDirMode(t, filepath.Join(dir, "a"), 0o750)
		assertDirMode(t, filepath.Join(dir, "a", "b"), 0o750)
	})
}

// A level a racing writer created between mkdirAllAbs's scan and its mkdir
// is synced into its parent too, so a write that lost the race reports
// Durable only once that entry is flushed; the same chain serves the InRoot
// forms.
//
// Serial (no t.Parallel): the fsyncRootDir seam is package state.
func TestMkdirAllAbs_SyncsALevelARacingWriterCreated(t *testing.T) {
	dir := t.TempDir()
	recorded := recordFsyncRootDir(t, dir)
	base, rel, err := deepestExistingDir(filepath.Join(dir, "a", "b"), os.Stat)
	if err != nil || base != dir || rel != filepath.Join("a", "b") {
		t.Fatalf("deepestExistingDir() = %q, %q, %v", base, rel, err)
	}
	// The racing writer's level appears between the scan and the mkdir.
	if err := os.Mkdir(filepath.Join(dir, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	cur, err := os.OpenRoot(dirOpenName(base))
	if err != nil {
		t.Fatal(err)
	}
	made, durable, err := mkdirBelow(cur, base, rel, 0o777, false, buildWriteCfg(nil))
	if err != nil || !durable {
		t.Fatalf("mkdirBelow() = %v, %v; want true, nil", durable, err)
	}
	made.Close()
	assertFsynced(t, recorded(), []string{".", "a"})
}

// A level whose mode the filesystem refused is removed again while it is
// still an empty directory, so a retried write or a write after a refused
// probe cannot publish under a directory that was never proved, as a
// pre-existing level would be accepted.
//
// Serial (no t.Parallel): the enforceMode seam is package state.
func TestMkdirMode_ARefusedLevelIsRemoved(t *testing.T) {
	stubEnforceMode(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "a", "b", "f.txt")
	for attempt := range 3 {
		if _, err := WriteFile(t.Context(), path, []byte("x"), WithMkdirMode(0o750)); !errors.Is(err, ErrModeNotStored) {
			t.Fatalf("WriteFile() attempt %d = %v, want ErrModeNotStored", attempt+1, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "a")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("after attempt %d the refused level is %v, want it gone", attempt+1, err)
		}
	}
	res, err := ProbeWritable(t.Context(), filepath.Join(dir, "a"), WithMkdirMode(0o750))
	if err != nil || res.Phase != ProbePhaseMkdir || !errors.Is(res.Err, ErrModeNotStored) {
		t.Fatalf("ProbeWritable() = %+v, %v; want ProbePhaseMkdir with ErrModeNotStored", res, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "a")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("after the refused probe the level is %v, want it gone", err)
	}
}

// A refused level another writer already filled stays, with its contents,
// and the error carries both the refusal and the failed removal.
//
// Serial (no t.Parallel): the enforceMode seam is package state.
func TestMkdirMode_AFilledRefusedLevelStaysAndIsReported(t *testing.T) {
	orig := enforceMode
	t.Cleanup(func() { enforceMode = orig })
	enforceMode = func(f *os.File, want os.FileMode, name string) (os.FileMode, error) {
		// The racing writer's entry lands while the level is being proved.
		if err := os.WriteFile(filepath.Join(f.Name(), "other"), []byte("theirs"), 0o600); err != nil {
			t.Fatalf("plant the racing entry: %v", err)
		}
		return want | 0o070, &ModeNotStoredError{name: new(f.Name()), Requested: want, Stored: want | 0o070}
	}
	dir := t.TempDir()
	_, err := WriteFile(t.Context(), filepath.Join(dir, "a", "f.txt"), []byte("x"), WithMkdirMode(0o750))
	if !errors.Is(err, ErrModeNotStored) || !errors.Is(err, syscall.ENOTEMPTY) {
		t.Fatalf("WriteFile() = %v, want ErrModeNotStored joined with ENOTEMPTY", err)
	}
	if got, readErr := os.ReadFile(filepath.Join(dir, "a", "other")); readErr != nil || string(got) != "theirs" {
		t.Fatalf("the racing writer's entry = %q, %v; want it kept", got, readErr)
	}
}

// A level the refusal window swapped for a file or a symlink is not this
// call's directory, so it is left alone.
//
// Serial (no t.Parallel): the enforceMode seam is package state.
func TestMkdirMode_ASwappedRefusedLevelIsLeftAlone(t *testing.T) {
	orig := enforceMode
	t.Cleanup(func() { enforceMode = orig })
	enforceMode = func(f *os.File, want os.FileMode, name string) (os.FileMode, error) {
		level := filepath.Clean(f.Name())
		if err := os.Remove(level); err != nil {
			t.Fatalf("remove the fresh level: %v", err)
		}
		if err := os.WriteFile(level, []byte("theirs"), 0o600); err != nil {
			t.Fatalf("plant a file at the level: %v", err)
		}
		return want | 0o070, &ModeNotStoredError{name: new(f.Name()), Requested: want, Stored: want | 0o070}
	}
	dir := t.TempDir()
	_, err := WriteFile(t.Context(), filepath.Join(dir, "a", "f.txt"), []byte("x"), WithMkdirMode(0o750))
	if !errors.Is(err, ErrModeNotStored) {
		t.Fatalf("WriteFile() = %v, want ErrModeNotStored", err)
	}
	if got, readErr := os.ReadFile(filepath.Join(dir, "a")); readErr != nil || string(got) != "theirs" {
		t.Fatalf("the swapped-in file = %q, %v; want it kept", got, readErr)
	}
}
