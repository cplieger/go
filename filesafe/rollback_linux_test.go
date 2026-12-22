package filesafe

import (
	"errors"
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
		"EnsurePrivateDir": func(_ *testing.T, dir string) error {
			_, err := EnsurePrivateDir(filepath.Join(dir, "keys"))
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
