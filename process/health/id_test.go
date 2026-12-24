package health_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/cplieger/go/process/health"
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

// validIDPattern is the grammar written independently of ValidID's byte loop,
// so widening the loop to an untested byte fails FuzzValidID.
var validIDPattern = regexp.MustCompile(`\A[a-z0-9._:-]{1,128}\z`)

// FuzzValidID holds ValidID to the anchored pattern on arbitrary input.
func FuzzValidID(f *testing.F) {
	for _, seed := range []string{"", "a", "data_dir:folder", "A", "a/b", "a\n", strings.Repeat("a", 129), "f\xc3\xb6"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, id string) {
		if got, want := health.ValidID(id), validIDPattern.MatchString(id); got != want {
			t.Errorf("ValidID(%q) = %v, want %v", id, got, want)
		}
	})
}
