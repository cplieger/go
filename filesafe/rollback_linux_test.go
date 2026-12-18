package filesafe

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A file swapped in after the entry matched the created directory stays:
// the removal takes a directory only. Serial: enforceMode and
// removeCreatedHook are package state.
func TestRollback_AFileSwappedInAfterTheMatchStays(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys")
	stubRefusedCreate(t, func() {})
	orig := removeCreatedHook
	t.Cleanup(func() { removeCreatedHook = orig })
	removeCreatedHook = func(string) {
		if err := os.Remove(path); err != nil {
			t.Fatalf("remove the created directory: %v", err)
		}
		if err := os.WriteFile(path, []byte("theirs"), 0o600); err != nil {
			t.Fatalf("plant a file at the name: %v", err)
		}
	}
	_, err := EnsurePrivateDir(path)
	if !errors.Is(err, syscall.EIO) || !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("EnsurePrivateDir() = %v, want EIO joined with ENOTDIR", err)
	}
	if got, readErr := os.ReadFile(path); readErr != nil || string(got) != "theirs" {
		t.Fatalf("the swapped-in file = %q, %v; want it kept", got, readErr)
	}
}
