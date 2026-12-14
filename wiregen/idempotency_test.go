package wiregen_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// The expected values here come from httpwire.PolicyOf, the policy New
// holds a Keyed operation's x-idempotency to.

func TestIdempotencyPolicy(t *testing.T) {
	d := derivedTable(t, withRowsNamed("notes.list", "jobs.import", "notes.import"))
	doc := tableDoc(t, d)
	keyed := 0
	for _, ep := range tableRows(d) {
		t.Run(ep.Name, func(t *testing.T) {
			got, has := operationOf(doc, &ep)["x-idempotency"]
			p, ok := httpwire.PolicyOf(&ep)
			if !ok {
				if has {
					t.Errorf("a row that is not Keyed carries x-idempotency %v", got)
				}
				return
			}
			keyed++
			if jsonOf(t, got) != jsonOf(t, decodeJSON(t, jsonOf(t, p))) {
				t.Errorf("x-idempotency = %s, want PolicyOf's %s", jsonOf(t, got), jsonOf(t, p))
			}
		})
	}
	t.Run("the fixture's windows and bounds", func(t *testing.T) {
		for name, want := range map[string]string{
			"jobs.start":   `{"window_s":600}`,
			"jobs.import":  `{"window_s":86400}`,
			"notes.import": `{"window_s":600}`,
		} {
			if got := jsonOf(t, operationOf(doc, rowNamed(t, d, name))["x-idempotency"]); got != want {
				t.Errorf("%s x-idempotency = %s, want %s", name, got, want)
			}
		}
		if keyed != 3 {
			t.Errorf("%d Keyed rows carry a policy, want 3", keyed)
		}
	})
}

// decodeJSON decodes s with its numbers kept exact.
func decodeJSON(t *testing.T, s string) any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}
