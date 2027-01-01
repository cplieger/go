package sqlitestore_test

import (
	"testing"

	"github.com/cplieger/go/core/slogx/lognames"
)

// Whoever writes a rule over the log of an app relies on the page.
func TestLogNames(t *testing.T) { lognames.Check(t, ".", "docs/log-lines.md") }
