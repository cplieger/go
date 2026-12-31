package outbound_test

import (
	"os"
	"strings"
	"testing"
)

// Go offers no version of this module, the one with this file included.
func TestEveryVersionIsWithdrawn(t *testing.T) {
	mod, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	if want := "\nretract [v1.0.0-dev.1, v1.0.0-dev.7]\n"; !strings.Contains(string(mod), want) {
		t.Errorf("go.mod has no line %q", want)
	}
}
