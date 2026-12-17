package health

import (
	"reflect"
	"testing"
)

// TestExportedStructsStayComparable pins that these exported structs stay
// comparable across compatible releases: gorelease reports the loss as an
// incompatible change.
func TestExportedStructsStayComparable(t *testing.T) {
	t.Parallel()
	for _, v := range []any{Check{}, Lease{}, Loop{}, LoopSpec{}, Series{}, Status{}} {
		if !reflect.TypeOf(v).Comparable() {
			t.Errorf("%T is not comparable", v)
		}
	}
}
