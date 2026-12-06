package httpwire_test

import (
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// Keyed rows are not served by this dev tag: New refuses a table holding
// one, naming the row, so no app builds on their settlement yet.
func TestNewRefusesAKeyedRow(t *testing.T) {
	c := newCase(t)
	c.opts["zz"] = httpwire.RefuseKeyed()
	_, err := c.build()
	if err == nil || !strings.Contains(err.Error(), `row "jobs.start" is Keyed`) || !strings.Contains(err.Error(), "later dev tag") {
		t.Fatalf("New = %v, want the Keyed row refused", err)
	}
}
