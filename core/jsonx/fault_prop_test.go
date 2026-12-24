package jsonx_test

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"reflect"
	"testing"

	"github.com/cplieger/go/core/jsonx"
	"pgregory.net/rapid"
)

// TestFaultDottedKeysProperty decodes a fault under two map keys drawn from
// dots, a member's name and the characters a Field escapes. encoding/json's
// dotted Field does not say where a key ends, so its path ends at the map of
// maps; v2's pointer always gives the document's.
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
		if got := f.Path(nameKey); got != "m" {
			t.Fatalf("v1 Path = %q, want m", got)
		}
		g, ok := jsonx.Fault(jsonv2.Unmarshal(doc, new(splitRoot)), rt)
		if !ok || g.Path(nameKey) != want {
			t.Fatalf("v2 Path = %v, want %q", g, want)
		}
	})
}

// TestFaultLeafKeyProperty decodes a fault under a map of numbers with a key
// drawn from dots, digits, a member's name and the characters a Field
// escapes: encoding/json's path names the whole key, never splits it and
// never reads its digits as an index.
func TestFaultLeafKeyProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		key := rapid.StringMatching(`[an0-9./~]{1,8}`).Draw(t, "key")
		doc, err := json.Marshal(map[string][]map[string]map[string]string{"items": {{"tags": {key: "x"}}}})
		if err != nil {
			t.Fatal(err)
		}
		f, ok := jsonx.Fault(json.Unmarshal(doc, new(faultDoc)), faultDocType)
		if !ok {
			t.Fatal("v1 Fault = false")
		}
		if got := f.Path(nameKey); got != "items[0].tags["+key+"]" {
			t.Fatalf("v1 Path = %q, want items[0].tags[%s]", got, key)
		}
		if got := f.Path(nil); got != "items[0].tags[*]" {
			t.Fatalf("v1 Path(nil) = %q, want items[0].tags[*]", got)
		}
	})
}

// TestFaultPlacedKeyProperty decodes a refusal under a map key drawn from
// dots, digits, a member's name and the characters a pointer escapes:
// jsonx.Unmarshal places it, so the path hands the hook the whole key and
// the offset is the byte after the refused token.
func TestFaultPlacedKeyProperty(t *testing.T) {
	rt := reflect.TypeFor[provProfiles]()
	rapid.Check(t, func(t *rapid.T) {
		key := rapid.StringMatching(`[an0-9./~"\\ ]{1,8}`).Draw(t, "key")
		doc, err := json.Marshal(map[string]map[string]map[string]string{"profiles": {key: {"mounts": "x"}}})
		if err != nil {
			t.Fatal(err)
		}
		f, ok := jsonx.Fault(jsonx.Unmarshal(doc, new(provProfiles), jsonx.Limits{}), rt)
		if !ok {
			t.Fatal("Fault = false")
		}
		if got := f.Path(nameKey); got != "profiles["+key+"].mounts" {
			t.Fatalf("Path = %q, want profiles[%s].mounts", got, key)
		}
		if want := int64(len(doc) - len(`}}}`)); f.Offset != want {
			t.Fatalf("Offset = %d, want %d", f.Offset, want)
		}
	})
}
