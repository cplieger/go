package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A process at its descriptor limit right after a level's create still
// removes the level whose open that limit refused: the rollback goes through
// descriptors held since before the create, so a retry does not take an
// unproven level as pre-existing. Serial: levelCreatedHook and the process's
// descriptor limit are process state.
func TestMkdirMode_ALevelRefusedAtTheDescriptorLimitIsRemoved(t *testing.T) {
	for _, tc := range []struct{ name, rel string }{
		{"direct child", "a"},
		{"nested", filepath.Join("p", "a")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, dir := openTestRoot(t)
			if tc.rel != "a" {
				mkdirStat(t, filepath.Join(dir, "p"))
			}
			var lim syscall.Rlimit
			if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
				t.Fatal(err)
			}
			restore := func() {
				if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
					t.Errorf("restore the descriptor limit: %v", err)
				}
			}
			t.Cleanup(restore)
			orig := levelCreatedHook
			t.Cleanup(func() { levelCreatedHook = orig })
			levelCreatedHook = func() {
				// The lowest free descriptor is the next one any open gets, so a
				// limit at its number refuses every further open.
				f, err := os.Open(os.DevNull)
				if err != nil {
					t.Fatal(err)
				}
				next := uint64(f.Fd())
				_ = f.Close()
				low := syscall.Rlimit{Cur: next, Max: lim.Max}
				if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &low); err != nil {
					t.Fatal(err)
				}
			}
			_, err := WriteFileInRoot(t.Context(), root, filepath.Join(tc.rel, "f.txt"), []byte("x"), WithMkdirMode(0o750))
			restore()
			if !errors.Is(err, syscall.EMFILE) {
				t.Fatalf("WriteFileInRoot() = %v, want EMFILE", err)
			}
			if _, err := os.Lstat(filepath.Join(dir, tc.rel)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("after the refused open, lstat = %v, want the level gone", err)
			}
		})
	}
}
