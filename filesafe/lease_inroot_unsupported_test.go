//go:build darwin || dragonfly || freebsd || illumos || netbsd || openbsd

package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestLeaseInRoot_UnsupportedWithoutOpenat(t *testing.T) {
	forms := map[string]func(root *os.Root, name string) (*Lease, error){
		"AcquireLeaseInRoot":       func(r *os.Root, n string) (*Lease, error) { return AcquireLeaseInRoot(t.Context(), r, n) },
		"TryLeaseInRoot":           TryLeaseInRoot,
		"AcquireSharedLeaseInRoot": func(r *os.Root, n string) (*Lease, error) { return AcquireSharedLeaseInRoot(t.Context(), r, n) },
		"TrySharedLeaseInRoot":     TrySharedLeaseInRoot,
	}
	for name, take := range forms {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatalf("OpenRoot: %v", err)
			}
			t.Cleanup(func() { _ = root.Close() })
			if _, err := take(root, "app.lock"); !errors.Is(err, ErrModeUnsupported) || !errors.Is(err, errors.ErrUnsupported) {
				t.Errorf("err = %v, want ErrModeUnsupported and errors.ErrUnsupported", err)
			}
			if _, err := os.Lstat(filepath.Join(dir, "app.lock")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("Lstat(lock file) = %v, want fs.ErrNotExist: nothing created", err)
			}
		})
	}
}
