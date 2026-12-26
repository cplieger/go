package webpush

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// peerError is an error whose value is the other side's text, as a closed
// HTTP/2 connection returns one.
type peerError struct{ text string }

func (peerError) Error() string { return "peer" }

func TestError_copyHidesTheCause(t *testing.T) {
	e := newError("push.example.com", ReasonTransport, peerError{"PEERTEXT"}, "reset")
	type holder struct{ v any }
	for _, v := range []any{e, *e, holder{e}, holder{*e}, []any{*e}} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
			if s := fmt.Sprintf(verb, v); strings.Contains(s, "PEERTEXT") || strings.Contains(s, "5045455254455854") {
				t.Errorf("%s of %T shows the cause: %s", verb, v, s)
			}
		}
	}
	if !errors.Is(e, peerError{"PEERTEXT"}) {
		t.Error("the cause is lost for errors.Is")
	}
}
