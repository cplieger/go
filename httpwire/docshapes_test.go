package httpwire_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// editComponent answers the fixture document after f edits one component.
func editComponent(t *testing.T, name string, f func(map[string]any)) []byte {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(apiDoc(t), &doc); err != nil {
		t.Fatal(err)
	}
	f(doc["components"].(map[string]any)["schemas"].(map[string]any)[name].(map[string]any))
	return mustJSON(t, doc)
}

// New refuses a document whose schema for a closed request type admits a
// member the type lacks, which the binder would refuse.
func TestNewRefusesAnOpenSchemaForAClosedRequest(t *testing.T) {
	for name, edit := range map[string]func(map[string]any){
		"additionalProperties omitted": func(s map[string]any) { delete(s, "additionalProperties") },
		"additionalProperties true":    func(s map[string]any) { s["additionalProperties"] = true },
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			c.opts["schema"] = httpwire.WithSchema(editComponent(t, "OtherBody", edit))
			if _, err := c.build(); err == nil || !strings.Contains(err.Error(), "additionalProperties") {
				t.Errorf("New = %v, want the open OtherBody refused", err)
			}
		})
	}
}

// New refuses a document whose closed answer schema lacks a member the
// row's type writes, and a JSON success answered under another media
// type.
func TestNewRefusesAnAnswerShapeOffTheType(t *testing.T) {
	t.Run("a member the type writes", func(t *testing.T) {
		c := newCase(t)
		c.opts["schema"] = httpwire.WithSchema(editComponent(t, "Job", func(s map[string]any) {
			s["properties"] = map[string]any{"other": map[string]any{"type": "string"}}
			s["required"] = []any{}
		}))
		if _, err := c.build(); err == nil || !strings.Contains(err.Error(), `"id"`) {
			t.Errorf("New = %v, want Job's undeclared id refused", err)
		}
	})
	t.Run("another media type", func(t *testing.T) {
		c := newCase(t)
		c.opts["schema"] = httpwire.WithSchema(editDoc(t, func(paths map[string]any) {
			r := paths["/api/jobs/{id}"].(map[string]any)["get"].(map[string]any)["responses"].(map[string]any)["200"].(map[string]any)
			r["content"] = map[string]any{"text/plain": r["content"].(map[string]any)["application/json"]}
		}))
		if _, err := c.build(); err == nil || !strings.Contains(err.Error(), "text/plain") {
			t.Errorf("New = %v, want a JSON success under text/plain refused", err)
		}
	})
}
