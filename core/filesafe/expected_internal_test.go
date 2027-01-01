package filesafe

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// Two files can have been changed in the same moment.
func TestUnchanged_twoFilesOfOneMoment(t *testing.T) {
	stat := func(name string) os.FileInfo {
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return fi
	}
	a, b := stat("a"), stat("b")
	x, ok := a.Sys().(*syscall.Stat_t)
	y, also := b.Sys().(*syscall.Stat_t)
	if !ok || !also {
		t.Fatal("no Stat_t on Linux")
	}
	y.Ctim = x.Ctim
	if unchanged(a, b) || !unchanged(a, a) {
		t.Error("another file of the same moment counts as the same one, or the same one does not")
	}
}
