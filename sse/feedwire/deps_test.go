package feedwire

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestBuildsOnStdlibAndJSONX keeps the package's build to the standard library
// and jsonx, the module that holds the largest integer a JSON reader keeps
// exactly. wiregen imports feedwire for the feed's names and limits, so a
// generator that emits a feed client links no server code. The check reads
// the whole production package graph for each target system, so a dependency
// jsonx gains fails it, and it refuses a production file a build constraint
// leaves out, since an import in that file would pass unseen.
func TestBuildsOnStdlibAndJSONX(t *testing.T) {
	allowed := map[string]bool{
		"github.com/cplieger/go/jsonx/v2":        true,
		"github.com/cplieger/go/sse/v3/feedwire": true,
	}
	for _, goos := range []string{"linux", "darwin", "windows"} {
		seen := 0
		for dep := range strings.FieldsSeq(goList(t, goos, "-deps", "{{if not .Standard}}{{.ImportPath}}{{end}}")) {
			seen++
			if !allowed[dep] {
				t.Errorf("GOOS=%s: the feedwire package depends on %s", goos, dep)
			}
		}
		if seen == 0 {
			t.Fatalf("GOOS=%s: go list -deps named no package; the check read nothing", goos)
		}
		for file := range strings.FieldsSeq(goList(t, goos, "", "{{range .IgnoredGoFiles}}{{.}} {{end}}")) {
			if !strings.HasSuffix(file, "_test.go") {
				t.Errorf("GOOS=%s: a build constraint leaves out %s, so this check cannot read its imports", goos, file)
			}
		}
	}
}

// goList runs go list over this package for goos with no go.work and
// GOFLAGS set to a blank, which go reads as no flags (an empty value would
// fall back to the flags "go env -w" saved), so a caller's workspace and
// flags cannot change the package graph it reads. A failure reports go's own
// error output.
func goList(t *testing.T, goos, flag, format string) string {
	t.Helper()
	args := []string{"list"}
	if flag != "" {
		args = append(args, flag)
	}
	args = append(args, "-f", format, ".")
	cmd := exec.CommandContext(t.Context(), "go", args...)
	cmd.Env = append(os.Environ(), "GOFLAGS= ", "GOWORK=off", "GOOS="+goos, "GOARCH=amd64", "CGO_ENABLED=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go %s with GOOS=%s: %v\n%s", strings.Join(args, " "), goos, err, stderr.String())
	}
	return string(out)
}
