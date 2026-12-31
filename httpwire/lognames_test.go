package httpwire_test

import (
	"testing"

	"github.com/cplieger/go/core/slogx/lognames"
)

// Each log line has a name, and each name stands on the page.
func TestLogNames(t *testing.T) { lognames.Check(t, ".", "docs/logs.md") }
