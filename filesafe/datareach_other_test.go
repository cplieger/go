//go:build !windows && !linux

package filesafe

import (
	"os"
	"path/filepath"
	"testing"
)

// Off Linux no list is read, so a data reach is ReachUnproven whatever the
// mode shows, with the mode's classes.
func TestCheckDataDir_IsUnprovenOffLinux(t *testing.T) {
	for _, tc := range []struct {
		mode os.FileMode
		want PrincipalClass
	}{
		{0o700, 0},
		{0o750, PrincipalGroupBits},
	} {
		dir := filepath.Join(t.TempDir(), "data")
		mkdirExact(t, dir, tc.mode)
		got, err := CheckDataDir(dir)
		if err != nil {
			t.Fatalf("CheckDataDir(%#o) = %v, want nil error", tc.mode, err)
		}
		if got == nil || *got != (Reach{Kind: ReachUnproven, Principals: tc.want}) {
			t.Errorf("CheckDataDir(%#o) = %v, want ReachUnproven observing %v", tc.mode, got, tc.want)
		}
	}
}
