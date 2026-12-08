package webbundle

import (
	"os"
	"path/filepath"
	"testing"
)

// A path reaching Src through an alias its string does not show, here a
// link left unresolved, still overlaps Src.
func TestOverlapComparesFileIdentity(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	src := filepath.Join(root, "web")
	if err := os.Mkdir(src, 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(src, alias); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{src, alias, true},
		{src, filepath.Join(alias, "static"), true},
		{filepath.Join(alias, "static"), src, true},
		{alias, filepath.Join(src, "dist", "static"), true},
		{src, filepath.Join(root, "static"), false},
	} {
		if got := overlap(tc.a, tc.b); got != tc.want {
			t.Errorf("overlap(%s, %s) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}
