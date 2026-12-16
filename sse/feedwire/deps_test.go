package feedwire

import (
	"os/exec"
	"strings"
	"testing"
)

// TestBuildsOnStdlibAndJSONX keeps the package's build to the standard library
// and jsonx, the module that holds the largest integer a JSON reader keeps
// exactly. wiregen imports feedwire for the feed's names and limits, so a
// generator that emits a feed client links no server code. The check reads
// the whole production package graph, so a dependency jsonx gains fails it.
func TestBuildsOnStdlibAndJSONX(t *testing.T) {
	out, err := exec.CommandContext(t.Context(), "go", "list", "-deps",
		"-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".").Output()
	if err != nil {
		t.Fatalf("go list -deps: %v", err)
	}
	allowed := map[string]bool{
		"github.com/cplieger/go/jsonx":           true,
		"github.com/cplieger/go/sse/v3/feedwire": true,
	}
	seen := 0
	for dep := range strings.FieldsSeq(string(out)) {
		seen++
		if !allowed[dep] {
			t.Errorf("the feedwire package depends on %s", dep)
		}
	}
	if seen == 0 {
		t.Fatal("go list -deps named no package; the check read nothing")
	}
}
