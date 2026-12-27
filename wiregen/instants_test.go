package wiregen_test

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/instants"
)

// instantsRegistry is the registry of instants.Table, derived, with Mark's
// union.
func instantsRegistry(t *testing.T) *testRegistry {
	t.Helper()
	d, err := httpwire.Derive(instants.Table(), nil)
	if err != nil {
		t.Fatalf("Derive: %v", err)
	}
	r := tableRegistry(t, d)
	r.Unions = []wiregen.Union{{Type: wiregen.TypeRef[instants.Mark](), Tag: "kind", Cases: map[string][]string{"at": {"at"}, "none": nil}}}
	return r
}

// TestInstantSchemaAtEveryPlace: the document states a time.Time as
// httpwire's instant text wherever it crosses, in the request and the
// answer: the body member, the map key, the list item, the map value, the
// pointer, the Null and the nested member, the path value, the query
// value, each query list's items and the header. A nullable place keeps its
// null.
func TestInstantSchemaAtEveryPlace(t *testing.T) {
	doc := decodeDoc(t, mustGen(t, instantsRegistry(t).openapiFile))
	want := map[string]any{
		"type": "string", "format": "date-time",
		"maxLength": float64(httpwire.MaxInstantBytes), "pattern": httpwire.PatternInstant,
	}
	schemas := obj(obj(doc["components"])["schemas"])
	places := map[string]map[string]any{}
	for _, name := range []string{"EventInput", "Event"} {
		props := obj(obj(schemas[name])["properties"])
		places[name+".at"] = obj(props["at"])
		places[name+".marks key"] = obj(obj(props["marks"])["propertyNames"])
	}
	for _, name := range []string{"SpreadInput", "Spread"} {
		props := obj(obj(schemas[name])["properties"])
		places[name+".items item"] = obj(obj(props["items"])["items"])
		places[name+".by_name value"] = obj(obj(props["by_name"])["additionalProperties"])
		places[name+".ptr"] = obj(props["ptr"])
		places[name+".maybe"] = obj(props["maybe"])
	}
	for _, name := range []string{"InnerInput", "Inner"} {
		places[name+".at"] = obj(obj(obj(schemas[name])["properties"])["at"])
	}
	for _, name := range []string{"MarkInput", "Mark"} {
		// The union's at case is its own component, the oneOf's reference.
		ats := propsNamed(schemas[name+".at"], "at")
		if len(ats) != 1 {
			t.Fatalf("%s.at holds %d properties named at, want one: %v", name, len(ats), schemas[name+".at"])
		}
		places[name+".at"] = ats[0]
	}
	for _, p := range operationOf(doc, &httpwire.Endpoint{Name: "event.get", Method: "GET"})["parameters"].([]any) {
		p := obj(p)
		name := p["in"].(string) + " " + p["name"].(string)
		if s := obj(p["schema"]); s["type"] == "array" {
			places[name+" item"] = obj(s["items"])
		} else {
			places[name] = s
		}
	}
	nullable := []string{"Spread.ptr", "SpreadInput.maybe", "Spread.maybe"}
	wantPlaces := []string{
		"EventInput.at", "EventInput.marks key", "Event.at", "Event.marks key",
		"SpreadInput.items item", "SpreadInput.by_name value", "SpreadInput.ptr", "SpreadInput.maybe",
		"Spread.items item", "Spread.by_name value", "Spread.ptr", "Spread.maybe", "InnerInput.at", "Inner.at", "MarkInput.at", "Mark.at",
		"path at", "query after", "query days item", "query weeks item", "header Event-Since",
	}
	if len(places) != len(wantPlaces) {
		t.Errorf("found the places %v, want %v", slices.Sorted(maps.Keys(places)), wantPlaces)
	}
	for _, place := range wantPlaces {
		w := want
		if slices.Contains(nullable, place) {
			w = maps.Clone(want)
			w["type"] = []any{"string", "null"}
		}
		if got := places[place]; !reflect.DeepEqual(got, w) {
			t.Errorf("%s's schema is %v, want %v", place, got, w)
		}
	}
}

// propsNamed is every schema under v, at any depth, that a properties
// object names name.
func propsNamed(v any, name string) []map[string]any {
	var out []map[string]any
	switch v := v.(type) {
	case map[string]any:
		if p, ok := v["properties"].(map[string]any); ok {
			if s, ok := p[name].(map[string]any); ok {
				out = append(out, s)
			}
		}
		for _, k := range slices.Sorted(maps.Keys(v)) {
			out = append(out, propsNamed(v[k], name)...)
		}
	case []any:
		for _, e := range v {
			out = append(out, propsNamed(e, name)...)
		}
	}
	return out
}

// TestInstantHeaderOnly: a registry whose only time.Time is a header still
// holds the instant checks: the validators module imports parseInstant and
// holds checkInstant (TestInstantHeaderOnlyRequest runs request()).
func TestInstantHeaderOnly(t *testing.T) {
	d, err := httpwire.Derive(instants.HeaderTable(), nil)
	if err != nil {
		t.Fatalf("Derive: %v", err)
	}
	v := mustGen(t, tableRegistry(t, d).validatorsFile)
	if !strings.Contains(v, `import { parseInstant } from "@cplieger/httpwire";`) || !strings.Contains(v, "export function checkInstant<") {
		t.Errorf("the validators module of a header-only registry lacks parseInstant or checkInstant:\n%s", v)
	}
}

// TestInstantNone: a registry with no time.Time leaves the validators
// module free of @cplieger/httpwire and of the instant checks.
func TestInstantNone(t *testing.T) {
	v := mustGen(t, literalReg().validatorsFile)
	for _, absent := range []string{"@cplieger/httpwire", "parseInstant", "checkInstant"} {
		if strings.Contains(v, absent) {
			t.Errorf("the validators module of a registry with no time.Time holds %q", absent)
		}
	}
}

// TestInstantWrapperByPlace: a type that is not time.Time is refused
// exactly where httpwire's binder runs a method of time.Time's on it,
// promoted through embedded values: UnmarshalText for a URL argument, a
// query list's item and a header; the reader of a request value and the
// writer of an answer value, through collections too; a map key's text
// reader in a request and its writer in an answer. A writer an embedded
// pointer promotes is refused for nil, never as an instant.
func TestInstantWrapperByPlace(t *testing.T) {
	const (
		pkg    = "github.com/cplieger/go/wiregen/v3/testdata/instants."
		reader = "ReadStamp has time.Time's UnmarshalText through an embedded field"
		url    = "URLStamp has time.Time's UnmarshalText through an embedded field"
		writer = "WriteStamp has time.Time's AppendText through an embedded field"
	)
	for _, c := range []struct {
		name, at string
		root     reflect.Type
		want     string // a part of the refusal, "" where Generate accepts
	}{
		{"request member, reader", atRequest, typ[instants.ReadHolder](), pkg + reader},
		{"answer member, reader", "", typ[instants.ReadHolder](), ""},
		{"request map key, reader", atRequest, typ[instants.ReadKeys](), "map key " + pkg + reader},
		{"answer map key, reader", "", typ[instants.ReadKeys](), ""},
		{"path argument", atParams, typ[instants.URLParams](), "Params field URLParams.V: " + pkg + url},
		{"query argument", atQuery, typ[instants.URLQuery](), "Query field URLQuery.After: " + pkg + url},
		{"query list item", atQuery, typ[instants.URLDays](), "Query field URLDays.Days: " + pkg + url},
		{"header", atHeaders, typ[instants.ReadSince](), `Headers field "Event-Since" takes time.Time's text through an embedded field`},
		{"request member, writer", atRequest, typ[instants.WriteHolder](), ""},
		{"answer member, writer", "", typ[instants.WriteHolder](), "WriteHolder.At: " + pkg + writer},
		{"request list item, writer", atRequest, typ[instants.WriteItems](), ""},
		{"answer list item, writer", "", typ[instants.WriteItems](), "WriteItems.Items: element: " + pkg + writer},
		{"answer named map value, writer", "", typ[instants.WriteMap](), "WriteMap: map value: " + pkg + writer},
		{"request map key, writer", atRequest, typ[instants.WriteKeys](), ""},
		{"answer map key, writer", "", typ[instants.WriteKeys](), "map key " + pkg + writer},
		{"path argument, writer", atParams, typ[instants.WriteParams](), ""},
		{"answer map key, both", "", typ[instants.StampKeys](), "map key " + pkg + "Stamp has time.Time's AppendText through an embedded field"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := withRows(t, newTestRegistry(), ruleRows(c.root, c.at)...).typesFile(t.Context())
			switch {
			case c.want == "" && err != nil:
				t.Errorf("Generate refused it: %v", err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Errorf("Generate answered %v, want a refusal naming %q", err, c.want)
			}
		})
	}
	t.Run("embedded pointer", func(t *testing.T) {
		_, err := typesRegistry(wiregen.TypeRef[instants.PtrHolder]()).typesFile(t.Context())
		if err == nil || !strings.Contains(err.Error(), "has time.Time's AppendText through an embedded pointer or interface") || strings.Contains(err.Error(), "instant grammar") {
			t.Errorf("Generate answered %v, want the embedded pointer's refusal alone", err)
		}
	})
}

// typesRegistry is a registry of types alone.
func typesRegistry(types ...wiregen.Type) *testRegistry {
	r := newTestRegistry()
	r.Types = types
	return r
}
