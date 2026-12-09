package httpwire_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
)

// New holds each x-error-codes entry a document publishes to the row and
// the catalog it serves: the code in the row's union at its status, and
// no_effect and pre_lookup the catalog's flags, an absent flag false.
func TestNewRefusesADocumentDisagreeingOnCodeFlags(t *testing.T) {
	publish := func(entry map[string]any) func(map[string]any) {
		return func(paths map[string]any) {
			r := paths["/api/jobs/{id}"].(map[string]any)["get"].(map[string]any)["responses"].(map[string]any)
			r["404"] = map[string]any{"description": "Not Found: not_found", "x-error-codes": map[string]any{"not_found": entry}}
		}
	}
	right := map[string]any{"status": 404, "no_effect": false, "pre_lookup": false, "remediation": "x"}
	c := newCase(t)
	c.opts["schema"] = httpwire.WithSchema(editDoc(t, publish(right)))
	if _, err := c.build(); err != nil {
		t.Fatalf("New of a document whose flags match: %v", err)
	}
	for name, entry := range map[string]map[string]any{
		"a no_effect the catalog lacks":  {"status": 404, "no_effect": true, "remediation": "x"},
		"a pre_lookup the catalog lacks": {"status": 404, "pre_lookup": true, "remediation": "x"},
		"another status":                 {"status": 410, "remediation": "x"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			c.opts["schema"] = httpwire.WithSchema(editDoc(t, publish(entry)))
			if _, err := c.build(); err == nil || !strings.Contains(err.Error(), `"not_found"`) {
				t.Errorf("New = %v, want the published not_found refused", err)
			}
		})
	}
}

// A catalog an API serves no longer changes, so the flags New checked hold
// for the life of its Wire-Version.
func TestACatalogServingAnAPIIsFixed(t *testing.T) {
	c := newCase(t)
	c.mustBuild(t)
	cat := c.tb.Catalog
	if err := cat.Add("late_code", httpserver.CodeSpec{Status: http.StatusConflict, Remediation: "Retry."}); err == nil {
		t.Error("Add changed a catalog an API serves")
	}
	if err := cat.SetRemediation("job_busy", "Other words."); err == nil {
		t.Error("SetRemediation changed a catalog an API serves")
	}
}

// An absent flag is false: a document that leaves out a flag the catalog
// sets true disagrees with it, so New refuses it.
func TestNewRefusesADocumentDroppingATrueFlag(t *testing.T) {
	for name, entry := range map[string]map[string]any{
		"pre_lookup dropped": {"status": 409, "no_effect": true, "remediation": "x"},
		"no_effect dropped":  {"status": 409, "pre_lookup": true, "remediation": "x"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			c.opts["schema"] = httpwire.WithSchema(editDoc(t, func(paths map[string]any) {
				r := paths["/api/jobs/{id}"].(map[string]any)["get"].(map[string]any)["responses"].(map[string]any)
				r["409"] = map[string]any{"description": "Conflict: account_mismatch", "x-error-codes": map[string]any{"account_mismatch": entry}}
			}))
			if _, err := c.build(); err == nil || !strings.Contains(err.Error(), `"account_mismatch"`) {
				t.Errorf("New = %v, want the published account_mismatch refused", err)
			}
		})
	}
	c := newCase(t)
	c.opts["schema"] = httpwire.WithSchema(editDoc(t, func(paths map[string]any) {
		r := paths["/api/jobs/{id}"].(map[string]any)["get"].(map[string]any)["responses"].(map[string]any)
		r["409"] = map[string]any{"description": "Conflict: account_mismatch", "x-error-codes": map[string]any{"account_mismatch": map[string]any{"status": 409, "no_effect": true, "pre_lookup": true, "remediation": "x"}}}
	}))
	if _, err := c.build(); err != nil {
		t.Errorf("New of a document publishing both flags = %v", err)
	}
}
