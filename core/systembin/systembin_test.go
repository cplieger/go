package systembin_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cplieger/go/core/systembin"
)

func TestSearchPath_IsUsrBinThenBin(t *testing.T) {
	want := "/usr/bin" + string(os.PathListSeparator) + "/bin"
	if got := systembin.SearchPath(); got != want {
		t.Errorf("SearchPath() = %q, want %q", got, want)
	}
}

// TestPath_ResolvesTheHostBinaries asserts against the host rather than a
// fixture, so it catches a directory set that is wrong for a real image. A
// binary the host lacks is skipped, never failed.
func TestPath_ResolvesTheHostBinaries(t *testing.T) {
	dirs := []string{"/usr/bin", "/bin"}
	for _, name := range []string{"sh", "true", "tar", "xz", "apt-get", "dpkg", "bash"} {
		present := false
		for _, dir := range dirs {
			if info, err := os.Stat(filepath.Join(dir, name)); err == nil && info.Mode().IsRegular() {
				present = true
			}
		}
		if !present {
			t.Logf("%s is not on this host; skipping it", name)
			continue
		}
		got, err := systembin.Path(name)
		if err != nil {
			t.Errorf("Path(%q) = %v, but the host has it", name, err)
			continue
		}
		if filepath.Base(got) != name || !slices.Contains(dirs, filepath.Dir(got)) {
			t.Errorf("Path(%q) = %q, want %s in one of %q", name, got, name, dirs)
		}
		if !systembin.Has(name) {
			t.Errorf("Has(%q) = false, but Path found %q", name, got)
		}
	}
}

func TestCommand_RunsTheHostBinary(t *testing.T) {
	if _, err := os.Stat("/usr/bin/true"); err != nil {
		t.Skip("/usr/bin/true is not on this host")
	}
	cmd, err := systembin.Command(t.Context(), "true")
	if err != nil {
		t.Fatalf("Command(true) = %v", err)
	}
	if err := cmd.Run(); err != nil {
		t.Errorf("running %s = %v, want success", cmd.Path, err)
	}
}

func TestCommand_RefusesAPathEvenToARealBinary(t *testing.T) {
	for _, name := range []string{"/bin/sh", "/usr/bin/true", "../bin/sh"} {
		if cmd, err := systembin.Command(t.Context(), name); !errors.Is(err, systembin.ErrNotFound) || cmd != nil {
			t.Errorf("Command(%q) = (%v, %v), want (nil, ErrNotFound)", name, cmd, err)
		}
	}
}
