//go:build !linux && !windows

package filesafe

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Off Linux the final lookup opens the parent as a root, which needs search
// there, so a parent swapped during the ensure's sync for one the caller
// cannot search fails that open. A confined stat of the parent then tells the
// replacement from the pin: ErrRaced, not the permission error.
func TestEnsureDataDirInRoot_ParentSwappedForAnUnsearchableOneIsErrRaced(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root searches a mode-0 directory")
	}
	root, dir := openPrivateTestRoot(t)
	p := filepath.Join(dir, "p")
	mkdirExact(t, p, 0o700)
	orig := syncDirFile
	t.Cleanup(func() { syncDirFile = orig })
	syncDirFile = func(d *os.File) error {
		mustRename(t, p, p+".old")
		mkdirExact(t, p, 0o700)
		mkdirExact(t, filepath.Join(p, "data"), 0o700)
		if err := os.Chmod(p, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(p, 0o700) })
		return orig(d)
	}
	if _, err := EnsureDataDirInRoot(root, "p/data"); !errors.Is(err, ErrRaced) {
		t.Errorf("EnsureDataDirInRoot(p/data) = %v, want ErrRaced", err)
	}
}
