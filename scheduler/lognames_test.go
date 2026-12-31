package scheduler_test

import (
	"testing"

	"github.com/cplieger/go/core/slogx/lognames"
)

func TestLogNames(t *testing.T) {
	lognames.Check(t, ".", "docs/coordination.md", "docs/scheduling.md", "docs/trigger.md")
}
