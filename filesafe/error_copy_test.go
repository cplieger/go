package filesafe

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
)

// peerError is an error whose value is the other side's text, as reading a
// closed HTTP/2 connection returns one.
type peerError struct{ text string }

func (peerError) Error() string { return "peer" }

func TestWriteError_copyHidesTheCause(t *testing.T) {
	cause := peerError{"PEERTEXT"}
	_, err := WriteReader(t.Context(), filepath.Join(t.TempDir(), "file"), iotest.ErrReader(cause))
	we, ok := errors.AsType[*WriteError](err)
	if !ok || !errors.Is(we, cause) {
		t.Fatalf("WriteReader with a failing reader = %v, want a *WriteError that is the reader's error", err)
	}
	type holder struct{ v any }
	for _, v := range []any{we, *we, holder{we}, holder{*we}, []any{*we}} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
			if s := fmt.Sprintf(verb, v); strings.Contains(s, cause.text) || strings.Contains(s, fmt.Sprintf("%x", cause.text)) {
				t.Errorf("%s of %T shows the cause: %s", verb, v, s)
			}
		}
	}
}
