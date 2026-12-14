//go:build unix

package kirocli_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cplieger/go/kirocli"
)

func TestEnv_RuntimeRoot_resolvesLinkedBinary(t *testing.T) {
	real, linked := t.TempDir(), t.TempDir()
	bin := install(t, real)
	lib := mkdir(t, real, "lib", "kiro-cli")
	mkdir(t, linked, "lib", "kiro-cli")
	link := filepath.Join(mkdir(t, linked, "bin"), "kiro-cli")
	if err := os.Symlink(bin, link); err != nil {
		t.Fatal(err)
	}
	got, err := kirocli.Env{Home: abs(t, "home")}.RuntimeRoot(link)
	want, _ := filepath.EvalSymlinks(lib)
	if err != nil || got != want {
		t.Errorf("RuntimeRoot(link) = %q, %v; want the target's prefix lib %q", got, err, want)
	}
}
