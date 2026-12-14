//go:build unix

package systembin

import (
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
)

func TestPath_RefusesAFIFO(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "afifo"), 0o755); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	withDirs(t, dir)

	assertRefused(t, "afifo")
}

// TestPath_FollowsSymlinksAndKeepsTheLinkName covers binaries shipped as links
// (xz's tools, every busybox applet): the target is judged, and argv[0] keeps
// the link's name, which a multi-call binary dispatches on.
func TestPath_FollowsSymlinksAndKeepsTheLinkName(t *testing.T) {
	dir, elsewhere := t.TempDir(), t.TempDir()
	target := writeExecutable(t, elsewhere, "busybox")
	link := filepath.Join(dir, "unxz")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	withDirs(t, dir)

	if got, err := Path("unxz"); err != nil || got != link {
		t.Errorf("Path(unxz) = (%q, %v), want the link %q", got, err, link)
	}
	cmd, err := Command(t.Context(), "unxz", "-c")
	if err != nil {
		t.Fatalf("Command(unxz) = %v", err)
	}
	if want := []string{link, "-c"}; !slices.Equal(cmd.Args, want) {
		t.Errorf("cmd.Args = %q, want %q", cmd.Args, want)
	}
}

func TestPath_RefusesALinkToSomethingUnusable(t *testing.T) {
	dir, elsewhere := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(elsewhere, "noexec"), []byte("x"), 0o644); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	for name, target := range map[string]string{
		"dangling": filepath.Join(elsewhere, "absent"),
		"todir":    elsewhere,
		"tonoexec": filepath.Join(elsewhere, "noexec"),
	} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatalf("Setup: %v", err)
		}
	}
	withDirs(t, dir)

	for _, name := range []string{"dangling", "todir", "tonoexec"} {
		assertRefused(t, name)
	}
}
