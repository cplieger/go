//go:build !linux

package filesafe

import (
	"errors"
	"testing"
)

func TestCheckCustody_IsUnsupportedOffLinux(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := (Trust{}).CheckCustody(dir, true); !errors.Is(err, ErrCustodyUnsupported) {
		t.Errorf("CheckCustody = %v, want ErrCustodyUnsupported", err)
	}
	if err := (Trust{}).CheckCustodyEntry(dir); !errors.Is(err, ErrCustodyUnsupported) {
		t.Errorf("CheckCustodyEntry = %v, want ErrCustodyUnsupported", err)
	}
}
