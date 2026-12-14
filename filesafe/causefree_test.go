package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// A real refusal holds the operating system's path error, and no default
// rendering of it reaches that error's path, while errors.As still does.
func TestRealRefusals_RenderNoPath(t *testing.T) {
	t.Parallel()
	t.Run("SyncDir_NameError", func(t *testing.T) {
		t.Parallel()
		_, err := SyncDir(filepath.Join(t.TempDir(), "tok3n-abc123"))
		if _, ok := errors.AsType[*NameError](err); !ok {
			t.Fatalf("SyncDir(missing) = %v, want a *NameError", err)
		}
		assertRendersNoPath(t, err)
		if _, ok := errors.AsType[*fs.PathError](err); !ok {
			t.Errorf("errors.As(err, &pathError) = false, want the cause reached")
		}
	})
	t.Run("WriteFile_WriteError", func(t *testing.T) {
		t.Parallel()
		_, err := WriteFile(t.Context(), filepath.Join(t.TempDir(), "tok3n-abc123", "state.json"), []byte("x"))
		if _, ok := errors.AsType[*WriteError](err); !ok {
			t.Fatalf("WriteFile(missing parent) = %v, want a *WriteError", err)
		}
		assertRendersNoPath(t, err)
		if _, ok := errors.AsType[*fs.PathError](err); !ok {
			t.Errorf("errors.As(err, &pathError) = false, want the cause reached")
		}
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
		if _, ok := errors.AsType[*os.LinkError](err); !ok {
			t.Errorf("errors.As(err, &linkError) = false, want the cause reached")
		}
	})
}
