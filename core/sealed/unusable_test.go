package sealed

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Each fault is made with a real file, and both ways of opening it give the same word.
func TestUnusableReason(t *testing.T) {
	for want, tt := range map[string]struct {
		root bool // needs root, or needs that the tests are not run by it
		any  bool
		do   func(path string) error
	}{
		"damaged":     {any: true, do: func(path string) error { return os.Truncate(path, 0) }},
		"wrong_owner": {root: true, do: func(path string) error { return os.Chown(path, 12345, -1) }},
		"no_access":   {do: func(path string) error { return os.Chmod(path, 0) }},
		"other": {any: true, do: func(path string) error {
			if err := os.Remove(path); err != nil {
				return err
			}
			return os.Mkdir(path, 0o700)
		}},
	} {
		t.Run(want, func(t *testing.T) {
			if root := os.Geteuid() == 0; !tt.any && root != tt.root {
				t.Skipf("runs as root: %v", tt.root)
			}
			path, _, _ := keyFileIn(t)
			if err := tt.do(path); err != nil {
				t.Fatal(err)
			}
			for name, open := range map[string]func(context.Context, string, ...KeyFileOption) error{
				"OpenKeyFile": func(ctx context.Context, p string, o ...KeyFileOption) error {
					_, err := OpenKeyFile(ctx, p, o...)
					return err
				},
				"OpenKeyFileReadOnly": func(ctx context.Context, p string, o ...KeyFileOption) error {
					_, err := OpenKeyFileReadOnly(ctx, p, o...)
					return err
				},
			} {
				if err := open(t.Context(), path); UnusableReason(err) != want {
					t.Errorf("%s: UnusableReason(%v) = %q, want %q", name, err, UnusableReason(err), want)
				}
			}
		})
	}
	_, missing := OpenKeyFileReadOnly(t.Context(), filepath.Join(t.TempDir(), "sealing.key"))
	if UnusableReason(nil) != "" || UnusableReason(missing) != "" {
		t.Errorf("UnusableReason = %q without an error and %q for no file (%v), want none", UnusableReason(nil), UnusableReason(missing), missing)
	}
}
