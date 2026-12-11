package wiregen_test

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestModuleGraphHoldsNoV2Server holds that building wiregen pulls in no
// sse/v2 or httpserver/v2: a v3 app that generates its client would inherit
// them otherwise.
func TestModuleGraphHoldsNoV2Server(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "go", "list", "-m", "all")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -m all: %v\n%s", err, &stderr)
	}
	for line := range strings.Lines(string(out)) {
		path, _, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch path {
		case "github.com/cplieger/go/sse/v2", "github.com/cplieger/go/httpserver/v2":
			t.Errorf("wiregen's module graph holds %s", strings.TrimSpace(line))
		}
	}
}
