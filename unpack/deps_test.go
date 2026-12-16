package unpack

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestRootImportsOnlyTheStandardLibrary holds the root package, with the source boundary it shares with the
// subpackages, to the standard library, so a binary links a third-party decoder only by importing a subpackage.
func TestRootImportsOnlyTheStandardLibrary(t *testing.T) {
	t.Parallel()
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go is not on PATH")
	}
	cmd := exec.CommandContext(t.Context(), gobin, "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".")
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	for line := range strings.Lines(string(out)) {
		if p := strings.TrimSpace(line); p != "" && p != "github.com/cplieger/go/unpack" && p != "github.com/cplieger/go/unpack/internal/ingress" {
			t.Errorf("the root package depends on %s, want the standard library only", p)
		}
	}
}
