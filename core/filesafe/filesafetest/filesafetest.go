// Package filesafetest builds filesafe's error values for tests of code that
// handles them.
package filesafetest

import (
	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/core/filesafe/internal/testhook"
)

// WriteError returns a *filesafe.WriteError at phase whose Unwrap returns
// cause and whose Name is "", as a test fake of a failed write.
func WriteError(phase filesafe.WritePhase, cause error) *filesafe.WriteError {
	we := &filesafe.WriteError{Phase: phase}
	testhook.SetWriteCause(we, cause)
	return we
}
