package health_test

import (
	"strings"
	"testing"

	"github.com/cplieger/go/health/v2"
)

// TestValidID pins the condition id grammar: 1 to 128 bytes of a-z, 0-9, '.',
// '_', ':' and '-', the empty id excluded.
func TestValidID(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"a", "0", strings.Repeat("a", 128), "data_dir:folder", "store:main:lock", "z9.-_:"} {
		if !health.ValidID(id) {
			t.Errorf("ValidID(%q) = false, want true", id)
		}
	}
	for _, id := range []string{
		"", strings.Repeat("b", 129), "data_dir/folder", "Data_dir", "f\xc3\xb6lder", "a b", "a\x00b", "a\n",
	} {
		if health.ValidID(id) {
			t.Errorf("ValidID(%q) = true, want false", id)
		}
	}
}
