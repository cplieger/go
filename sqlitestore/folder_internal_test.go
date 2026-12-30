package sqlitestore

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore/internal/silent"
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

// silentAfter gives some bytes and then nothing any more, not even an end.
type silentAfter struct {
	n    int
	hold chan struct{}
}

func (s *silentAfter) Read(b []byte) (int, error) {
	if s.n == 0 {
		<-s.hold
		return 0, io.EOF
	}
	n := min(s.n, len(b))
	s.n -= n
	return n, nil
}

func TestPutFromShare_goesInTheMiddle(t *testing.T) {
	defer func(d time.Duration) { silent.Piece = d }(silent.Piece)
	silent.Piece = 100 * time.Millisecond
	from := &silentAfter{n: 3 << 20, hold: make(chan struct{})}
	defer close(from.hold)
	if err := putFromShare(t.Context(), from, filepath.Join(t.TempDir(), "x")); !errors.Is(err, ErrSilent) {
		t.Errorf("putFromShare() error = %v, want %v", err, ErrSilent)
	}
}
