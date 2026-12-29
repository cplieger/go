package textsafe_test

import (
	"os/exec"
	"strings"
	"testing"
)

// TestLinksNoNetHTTP keeps net/http out of the package's build, so a program
// that imports textsafe only for its sanitizers links no HTTP stack.
func TestLinksNoNetHTTP(t *testing.T) {
	out, err := exec.CommandContext(t.Context(), "go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatalf("go list -deps: %v", err)
	}
	for dep := range strings.FieldsSeq(string(out)) {
		if dep == "net/http" || strings.HasPrefix(dep, "net/http/") {
			t.Errorf("the textsafe package depends on %s", dep)
		}
	}
}
