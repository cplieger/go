package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// stubRootRename replaces rootRename with fn, restoring it on test end.
// Callers must not use t.Parallel: package state.
func stubRootRename(t *testing.T, fn func(root *os.Root, oldname, newname string) error) {
	t.Helper()
	orig := rootRename
	t.Cleanup(func() { rootRename = orig })
	rootRename = fn
}

// TestWriteFile_RenamePhaseErrorCanLeaveTheNewFileAtThePath pins what
// PhaseRename documents: a rename that fails after it took effect leaves the
// new file at the path, so the phase is the caller's signal to read the path
// back rather than to assume the old content is still there.
func TestWriteFile_RenamePhaseErrorCanLeaveTheNewFileAtThePath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatalf("seed the target: %v", err)
	}
	stubRootRename(t, func(root *os.Root, oldname, newname string) error {
		if err := root.Rename(oldname, newname); err != nil {
			return err
		}
		return syscall.EIO
	})

	_, err := WriteFile(t.Context(), path, []byte("new"))
	we, ok := errors.AsType[*WriteError](err)
	if !ok {
		t.Fatalf("err = %v, want a *WriteError", err)
	}
	if we.Phase != PhaseRename {
		t.Errorf("Phase = %v, want PhaseRename", we.Phase)
	}
	if !errors.Is(err, syscall.EIO) {
		t.Errorf("err = %v, want it to match the rename's EIO", err)
	}
	got, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatalf("read the target back: %v", readErr)
	}
	if string(got) != "new" {
		t.Errorf("content after the PhaseRename error = %q, want %q: the rename took effect before it failed", got, "new")
	}
}

// TestWriteFile_RenamePhaseErrorCanLeaveTheDestinationAbsent is the other half
// of the PhaseRename contract: a rename refused before it takes effect, into a
// name that did not exist, leaves the destination absent. Publication is
// unknown from the error alone, so the destination can hold nothing, and the
// temp is cleaned up rather than left behind.
func TestWriteFile_RenamePhaseErrorCanLeaveTheDestinationAbsent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	sentinel := syscall.EIO
	stubRootRename(t, func(*os.Root, string, string) error { return sentinel })

	_, err := WriteFile(t.Context(), path, []byte("new"))
	we, ok := errors.AsType[*WriteError](err)
	if !ok || we.Phase != PhaseRename {
		t.Fatalf("err = %v, want a *WriteError with PhaseRename", err)
	}
	if !errors.Is(err, sentinel) {
		t.Errorf("err = %v, want it to match the refused rename's error", err)
	}
	if _, statErr := os.Lstat(path); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("Lstat(destination) = %v, want fs.ErrNotExist: a refused rename published nothing", statErr)
	}
	entries, readErr := os.ReadDir(dir)
	if readErr != nil {
		t.Fatalf("ReadDir: %v", readErr)
	}
	if len(entries) != 0 {
		t.Errorf("directory holds %d entries, want 0: the temp was not cleaned up", len(entries))
	}
}
