package toast_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// covered are the modules toast and its tests may not link or require, so an
// app that adopts toast never inherits an HTTP server, its wire tables or
// its event stream; toasthttp holds everything that needs them.
var covered = []string{
	"github.com/cplieger/go/httpwire",
	"github.com/cplieger/go/httpserver",
	"github.com/cplieger/go/sse",
}

func isCovered(path string) bool {
	for _, c := range covered {
		if path == c || strings.HasPrefix(path, c+"/") {
			return true
		}
	}
	return false
}

// goStandalone runs go with GOWORK=off, so the build list is the one a
// consumer gets and never a workspace's.
func goStandalone(t *testing.T, args ...string) []byte {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", args...)
	cmd.Env = append(os.Environ(), "GOWORK=off")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go %s: %v", strings.Join(args, " "), err)
	}
	return out
}

func TestRootLinksNoCoveredModule(t *testing.T) {
	out := goStandalone(t, "list", "-deps", "-test", "./...")
	listed := 0
	for dep := range strings.FieldsSeq(string(out)) {
		listed++
		if isCovered(dep) {
			t.Errorf("the toast module depends on %s", dep)
		}
	}
	if listed == 0 {
		t.Fatal("go list answered no package; the check read nothing")
	}
}

func TestModuleRequiresNoCoveredModule(t *testing.T) {
	var mod struct{ Require []struct{ Path string } }
	if err := json.Unmarshal(goStandalone(t, "mod", "edit", "-json"), &mod); err != nil {
		t.Fatalf("go mod edit -json: %v", err)
	}
	if len(mod.Require) == 0 {
		t.Fatal("go.mod lists no requirement; the check read nothing")
	}
	for _, r := range mod.Require {
		if isCovered(r.Path) {
			t.Errorf("toast's go.mod requires %s", r.Path)
		}
	}
}
