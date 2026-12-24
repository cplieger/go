package jsonx_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"reflect"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/cplieger/go/core/jsonx"
)

// stackLone holds the one map of int values; below n every map holds
// strings, so only a walk that follows n to the Field's end rules it out.
type stackLone struct {
	Next   *stackWords    `json:"n"`
	Values map[string]int `json:"n.n"`
}

type stackWords struct {
	Next  *stackWords       `json:"n"`
	Words map[string]string `json:"n.n"`
}

const faultStackChild = "JSONX_FAULT_STACK_CHILD"

// TestFaultWalkDoesNotRecurse walks a Field of 64k tokens from a document two
// objects deep under a 4 MiB stack limit, which a walk recursing per token
// exceeds. The limit is process-wide and its overflow fatal, so the walk runs
// in a child process, and its path needs the long run walked to its end.
func TestFaultWalkDoesNotRecurse(t *testing.T) {
	if os.Getenv(faultStackChild) == "" {
		t.Setenv(faultStackChild, "1")
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1", "-test.v") // #nosec G204 -- re-executes this test binary
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "--- PASS: "+t.Name()) {
			t.Errorf("the walk under a 4 MiB stack = %v:\n%s", err, out)
		}
		return
	}
	err := json.Unmarshal([]byte(`{"n.n":{"`+strings.Repeat("n.", 64_000)+`x":"s"}}`), new(stackLone))
	debug.SetMaxStack(4 << 20)
	f, ok := jsonx.Fault(err, reflect.TypeFor[stackLone]())
	if !ok || f.Path(nil) != "n.n[*]" {
		t.Fatalf("Fault = %v, %v, want the path n.n[*]", f, ok)
	}
}
