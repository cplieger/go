package callgate_test

import (
	"os/exec"
	"strings"
	"testing"
)

// TestRootLinksNoWireModule keeps httpwire and httpserver out of the root
// package's build, so a program that only calls an upstream never links an
// API server; callwire holds everything that needs them.
func TestRootLinksNoWireModule(t *testing.T) {
	out, err := exec.CommandContext(t.Context(), "go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatalf("go list -deps: %v", err)
	}
	for dep := range strings.FieldsSeq(string(out)) {
		for _, banned := range []string{"github.com/cplieger/go/httpwire", "github.com/cplieger/go/httpserver"} {
			if dep == banned || strings.HasPrefix(dep, banned+"/") {
				t.Errorf("the callgate package depends on %s", dep)
			}
		}
	}
}
