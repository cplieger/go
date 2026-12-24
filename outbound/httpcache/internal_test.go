package httpcache

import (
	"testing"
)

func TestAZeroBoundHoldsTheDefault(t *testing.T) {
	if got := New(Config{}).max; got != 32<<20 {
		t.Errorf("a zero MaxBytes bounds the cache at %d bytes, want the documented 32 MiB", got)
	}
}
