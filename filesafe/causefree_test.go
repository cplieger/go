package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// No default rendering of a real refusal reaches a path. errors.As reaches
// the operating system's path error only when it names the path the caller
// passed; a cause about a name this package derived (a parent, a temp) is
// reduced, and errors.Is still matches its errno (security.md).
func TestRealRefusals_RenderNoPath(t *testing.T) {
	t.Parallel()
	t.Run("SyncDir_NameError", func(t *testing.T) {
		t.Parallel()
		missing := filepath.Join(t.TempDir(), "tok3n-abc123")
		_, err := SyncDir(missing)
		if _, ok := errors.AsType[*NameError](err); !ok {
			t.Fatalf("SyncDir(missing) = %v, want a *NameError", err)
		}
		assertRendersNoPath(t, err)
		if pe, ok := errors.AsType[*fs.PathError](err); !ok || pe.Path != missing {
			t.Errorf("errors.As(err, &pathError) = %v, want the cause naming the caller's path reached", pe)
		}
		assertOnlyPath(t, "SyncDir(missing)", err, missing)
	})
	t.Run("WriteFile_WriteError", func(t *testing.T) {
		t.Parallel()
		_, err := WriteFile(t.Context(), filepath.Join(t.TempDir(), "tok3n-abc123", "state.json"), []byte("x"))
		if _, ok := errors.AsType[*WriteError](err); !ok {
			t.Fatalf("WriteFile(missing parent) = %v, want a *WriteError", err)
		}
		assertRendersNoPath(t, err)
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("errors.Is(err, fs.ErrNotExist) = false, want the reduced cause matched")
		}
		assertNoPathCause(t, "WriteFile(missing parent)", err)
	})
	t.Run("Commit_rename_WriteError", func(t *testing.T) {
		t.Parallel()
		target := filepath.Join(t.TempDir(), "tok3n-abc123")
		pf, err := NewPendingFile(t.Context(), target)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = pf.Cleanup() })
		if err := os.MkdirAll(filepath.Join(target, "blocker"), 0o700); err != nil {
			t.Fatal(err)
		}
		_, err = pf.Commit(t.Context())
		if we, ok := errors.AsType[*WriteError](err); !ok || we.Phase != PhaseRename {
			t.Fatalf("Commit(onto a non-empty directory) = %v, want a *WriteError at PhaseRename", err)
		}
		assertRendersNoPath(t, err)
		if _, ok := errors.AsType[syscall.Errno](err); !ok {
			t.Errorf("Commit(onto a non-empty directory) = %v, want the rename's errno kept", err)
		}
		assertNoPathCause(t, "Commit(onto a non-empty directory)", err)
	})
}
