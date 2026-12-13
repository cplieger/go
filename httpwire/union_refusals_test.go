package httpwire_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// A bytes row's union holds bad_body, which an empty upload answers.
func TestABytesRowsUnionHoldsBadBody(t *testing.T) {
	c := newCase(t)
	bytesExport(t, c)
	d, err := httpwire.Derive(described(c.tb), guardCodes)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(row(d, "archive.export").Errors, "bad_body") {
		t.Errorf("the union %v has no bad_body", row(d, "archive.export").Errors)
	}
}

// New of a table with no catalog answers its refusals, never a panic, even
// where the document publishes error codes.
func TestNewWithNoCatalogDoesNotPanic(t *testing.T) {
	c := newCase(t)
	c.tb.Catalog = nil
	c.opts["schema"] = httpwire.WithSchema(editDoc(t, func(paths map[string]any) {
		r := opOf(paths, "/api/jobs/{id}", "get")["responses"].(map[string]any)
		r["404"] = map[string]any{"description": "Not Found: not_found", "x-error-codes": map[string]any{"not_found": map[string]any{"status": 404}}}
	}))
	if _, err := c.build(); err == nil || !strings.Contains(err.Error(), "Catalog") {
		t.Errorf("New = %v, want the missing catalog named", err)
	}
}
