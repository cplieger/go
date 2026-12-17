package httpserver

import (
	"errors"
	"testing"
)

// An error no row names, a class jsonx/v2's Unmarshal does not return today,
// comes back as it is rather than as a refusal it is not.
func TestDecodeRefusalPassesAnUnnamedErrorThrough(t *testing.T) {
	t.Parallel()
	unnamed := errors.New("unnamed")
	got := decodeRefusal(unnamed, new(int))
	if _, ok := errors.AsType[*DecodeRefusalError](got); ok || !errors.Is(got, unnamed) {
		t.Errorf("decodeRefusal(unnamed) = %v (%T), want the error itself", got, got)
	}
}
