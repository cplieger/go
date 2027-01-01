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
		user bool // needs that the tests are not run by root
		do   func(t *testing.T, path string) error
	}{
		"damaged":     {do: func(_ *testing.T, path string) error { return os.Truncate(path, 0) }},
		"wrong_owner": {do: func(t *testing.T, _ string) error { stubGeteuid(t, os.Geteuid()+1); return nil }},
		"no_access":   {user: true, do: func(_ *testing.T, path string) error { return os.Chmod(path, 0) }},
		"other": {do: func(_ *testing.T, path string) error {
			if err := os.Remove(path); err != nil {
				return err
			}
			return os.Mkdir(path, 0o700)
		}},
	} {
		t.Run(want, func(t *testing.T) {
			if tt.user && os.Geteuid() == 0 {
				t.Skip("root may read every file")
			}
			path, _, _ := keyFileIn(t)
			if err := tt.do(t, path); err != nil {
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
