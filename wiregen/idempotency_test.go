package wiregen_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
)

// The expected values here come from httpwire.PolicyOf, the policy New
// holds a Keyed operation's x-idempotency to, and httpwire's docs/wire.md,
// which fixes the scope as "credential,operation".

func TestIdempotencyPolicy(t *testing.T) {
	d := derivedTable(t)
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
			if scope := obj(got)["scope"]; scope != "credential,operation" {
				t.Errorf("scope = %v, want credential,operation", scope)
			}
		})
	}
	t.Run("the fixture's windows and bounds", func(t *testing.T) {
		for name, want := range map[string]map[string]any{
			"jobs.start":   {"window_s": float64(600)},
			"jobs.import":  {"window_s": float64(86400), "max_kept": float64(1000)},
			"notes.import": {"window_s": float64(600), "result": "notes.list"},
		} {
			p := obj(operationOf(doc, rowNamed(t, d, name))["x-idempotency"])
			for k, v := range want {
				if p[k] != v {
					t.Errorf("%s x-idempotency[%s] = %v, want %v", name, k, p[k], v)
				}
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

// TestIdempotencyPolicyExact: x-idempotency's integers are written exactly,
// since New compares them by value (httpwire's publishedPolicy), so a
// MaxKept past 2^53 neither rounds nor stops the app starting.
func TestIdempotencyPolicyExact(t *testing.T) {
	const maxKept = 9007199254740993
	big := func(tbl *httpwire.Table) {
		for i := range tbl.Endpoints {
			if tbl.Endpoints[i].Name == "jobs.import" {
				tbl.Endpoints[i].MaxKept = maxKept
			}
		}
	}
	d := derivedTable(t, big)
	doc := mustGen(t, tableRegistry(t, d).openapiFile)
	got := obj(operationOf(obj(decodeJSON(t, doc)), rowNamed(t, d, "jobs.import"))["x-idempotency"])
	if n, _ := got["max_kept"].(json.Number); n != "9007199254740993" {
		t.Errorf("max_kept = %v, want 9007199254740993", got["max_kept"])
	}
	tbl := table.Table()
	big(tbl)
	opts := append(productOptions(t), httpwire.WithSchema([]byte(doc)))
	if _, err := httpwire.New(tbl, productBindings(), opts...); err != nil {
		t.Errorf("New refused the generated document:\n%v", err)
	}
}
