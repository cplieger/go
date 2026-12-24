package filesafetest_test

import (
	"errors"
	"syscall"
	"testing"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/core/filesafe/filesafetest"
)

// The fake reads as a write failure at its phase, and its cause stays
// reachable.
func TestWriteError(t *testing.T) {
	t.Parallel()
	err := error(filesafetest.WriteError(filesafe.PhaseRename, syscall.EIO))
	we, ok := errors.AsType[*filesafe.WriteError](err)
	if !ok || we.Phase != filesafe.PhaseRename || we.Name() != "" {
		t.Fatalf("WriteError = %#v, want a nameless *filesafe.WriteError at PhaseRename", err)
	}
	if want := "filesafe: rename to final path: " + syscall.EIO.Error(); err.Error() != want {
		t.Errorf("Error() = %q, want %q", err.Error(), want)
	}
	if !errors.Is(err, syscall.EIO) {
		t.Errorf("errors.Is(err, EIO) = false, want true")
	}
}
