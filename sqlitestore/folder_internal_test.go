package sqlitestore

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A file of some gigabytes takes longer than an app has to stop.
func TestCopyUntil_endsWithItsContext(t *testing.T) {
	dir := t.TempDir()
	from, to := filepath.Join(dir, "from"), filepath.Join(dir, "to")
	if err := os.WriteFile(from, bytes.Repeat([]byte("0123456789abcdef"), 40<<16), 0o600); err != nil { // more than two pieces
		t.Fatal(err)
	}
	if err := copyUntil(t.Context(), from, to); err != nil {
		t.Fatalf("copyUntil() error = %v", err)
	}
	if err := sameBytes(t.Context(), from, to); err != nil {
		t.Errorf("sameBytes() error = %v", err)
	}
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if err := copyUntil(gone, from, to); !errors.Is(err, context.Canceled) {
		t.Errorf("copyUntil() that was given up error = %v, want %v", err, context.Canceled)
	}
	if err := copyFile(from, to); err != nil {
		t.Fatal(err)
	}
	if err := sameBytes(gone, from, to); !errors.Is(err, context.Canceled) {
		t.Errorf("sameBytes() that was given up error = %v, want %v", err, context.Canceled)
	}
}
