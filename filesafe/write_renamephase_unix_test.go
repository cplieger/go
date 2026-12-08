//go:build !windows

package filesafe

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestWriteFile_RenameErrorRemovesTheTempBeforeFlushingTheDirectory pins the
// order of the error branch's two best-effort steps. The flush exists so a
// publication that happened before the error reported is durable; running it
// while the staged temp is still linked would persist that entry too, and a
// crash would bring the temp back after the cleanup.
func TestWriteFile_RenameErrorRemovesTheTempBeforeFlushingTheDirectory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	stubRootRename(t, func(*os.Root, string, string) error { return syscall.EIO })
	var tempsAtFlush []string
	flushes := 0
	var flushed []os.FileInfo
	orig := fsyncRootDir
	t.Cleanup(func() { fsyncRootDir = orig })
	fsyncRootDir = func(root *os.Root, name string) error {
		flushes++
		if fi, statErr := root.Stat(name); statErr == nil {
			flushed = append(flushed, fi)
		} else {
			t.Errorf("Stat the flushed directory: %v", statErr)
		}
		entries, readErr := os.ReadDir(dir)
		if readErr != nil {
			t.Errorf("ReadDir during the flush: %v", readErr)
		}
		for _, e := range entries {
			tempsAtFlush = append(tempsAtFlush, e.Name())
		}
		return orig(root, name)
	}

	_, err := WriteFile(t.Context(), path, []byte("new"))
	we, ok := errors.AsType[*WriteError](err)
	if !ok || we.Phase != PhaseRename {
		t.Fatalf("err = %v, want a *WriteError with PhaseRename", err)
	}
	if flushes != 1 {
		t.Errorf("directory flushes = %d, want exactly 1", flushes)
	}
	if len(flushed) == 1 {
		want, statErr := os.Stat(dir)
		if statErr != nil {
			t.Fatalf("Stat(%s) = %v", dir, statErr)
		}
		if !os.SameFile(flushed[0], want) {
			t.Errorf("the flush ran on another directory than %s", dir)
		}
	}
	if len(tempsAtFlush) != 0 {
		t.Errorf("entries present when the directory was flushed = %v, want none: the temp is removed first", tempsAtFlush)
	}
	entries, readErr := os.ReadDir(dir)
	if readErr != nil {
		t.Fatalf("ReadDir: %v", readErr)
	}
	if len(entries) != 0 {
		t.Errorf("directory holds %d entries, want 0: the temp was not cleaned up", len(entries))
	}
}

// TestWriteFile_RenameErrorKeepsItsCauseWhenTheFlushFails pins which error the
// caller gets: the flush is best effort, so its failure is logged and the
// rename's own cause is what the *WriteError carries.
func TestWriteFile_RenameErrorKeepsItsCauseWhenTheFlushFails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	syncFailure := errors.New("injected dir fsync failure")
	stubRootRename(t, func(*os.Root, string, string) error { return syscall.EIO })
	stubFsyncRootDir(t, syncFailure)

	_, err := WriteFile(t.Context(), path, []byte("new"))
	we, ok := errors.AsType[*WriteError](err)
	if !ok || we.Phase != PhaseRename {
		t.Fatalf("err = %v, want a *WriteError with PhaseRename", err)
	}
	if !errors.Is(err, syscall.EIO) {
		t.Errorf("err = %v, want the rename's EIO, not the flush failure", err)
	}
	if errors.Is(err, syncFailure) {
		t.Errorf("err = %v, want the injected flush failure absent from the chain", err)
	}
	entries, readErr := os.ReadDir(dir)
	if readErr != nil {
		t.Fatalf("ReadDir: %v", readErr)
	}
	if len(entries) != 0 {
		t.Errorf("directory holds %d entries, want 0: the temp was not cleaned up", len(entries))
	}
}
