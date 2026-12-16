package jsonx_test

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"reflect"
	"testing"

	"github.com/cplieger/go/jsonx"
	"pgregory.net/rapid"
)

// TestFaultDottedKeysProperty decodes a fault under two map keys drawn from
// dots, a member's name and the characters a Field escapes. encoding/json's
// dotted Field may not say where a key ends, so its path is the document's or
// stops at a map, never a wrong key; v2's pointer always gives the document's.
func TestFaultDottedKeysProperty(t *testing.T) {
	rt := reflect.TypeFor[splitRoot]()
	rapid.Check(t, func(t *rapid.T) {
		key := rapid.StringMatching(`[an./~]{1,6}`)
		k1, k2 := key.Draw(t, "k1"), key.Draw(t, "k2")
		doc, err := json.Marshal(map[string]map[string]map[string]map[string]string{"m": {k1: {k2: {"n": "x"}}}})
		if err != nil {
			t.Fatal(err)
		}
		want := "m[" + k1 + "][" + k2 + "].n"
		f, ok := jsonx.Fault(json.Unmarshal(doc, new(splitRoot)), rt)
		if !ok {
			t.Fatal("v1 Fault = false")
		}
		if got := f.Path(nameKey); got != want && got != "m" && got != "m["+k1+"]" {
			t.Fatalf("v1 Path = %q, want %q or a map's prefix", got, want)
		}
		g, ok := jsonx.Fault(jsonv2.Unmarshal(doc, new(splitRoot)), rt)
		if !ok || g.Path(nameKey) != want {
			t.Fatalf("v2 Path = %v, want %q", g, want)
		}
	})
}
