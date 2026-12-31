package httpclient_test

import (
	"testing"

	"github.com/cplieger/go/core/slogx/lognames"
)

func TestLogNames(t *testing.T) { lognames.Check(t, ".", "docs/retries.md") }
