package jsonx_test

import (
	"math"
	"testing"

	"github.com/cplieger/go/core/jsonx"
)

// TestMaxSafeInteger pins the constant to the binary64 boundary it names: the
// value and its negation round-trip through float64, and the next integer up
// shares a float64 with the one past it, so a reader storing binary64 cannot
// tell them apart.
func TestMaxSafeInteger(t *testing.T) {
	const want = 9007199254740991
	if jsonx.MaxSafeInteger != want {
		t.Fatalf("MaxSafeInteger = %d, want %d", int64(jsonx.MaxSafeInteger), int64(want))
	}
	for _, v := range []int64{jsonx.MaxSafeInteger, -jsonx.MaxSafeInteger} {
		if got := int64(float64(v)); got != v {
			t.Errorf("int64(float64(%d)) = %d, want it kept exactly", v, got)
		}
	}
	above, past := int64(jsonx.MaxSafeInteger)+1, int64(jsonx.MaxSafeInteger)+2
	if float64(above) != float64(past) {
		t.Errorf("float64(%d) != float64(%d); 2^53+1 should round to 2^53 in binary64", above, past)
	}
	if uint64(jsonx.MaxSafeInteger) != 1<<53-1 || float64(jsonx.MaxSafeInteger) >= math.Exp2(53) {
		t.Errorf("MaxSafeInteger does not sit just below 2^53")
	}
}
