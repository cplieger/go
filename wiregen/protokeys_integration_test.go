//go:build integration

package wiregen_test

import (
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/client"
	"github.com/cplieger/go/wiregen/v3/testdata/enums"
	"github.com/cplieger/go/wiregen/v3/testdata/unions"
)

// An object literal's "__proto__" key, bare or quoted, sets the prototype
// instead of an own property (ECMA-262 PropertyDefinitionEvaluation), so
// every generated record keeps a key of that name as an own property.
func TestProtoKeys(t *testing.T) {
	t.Run("ENUM_VALUES", func(t *testing.T) {
		r := enumsReg([]wiregen.EnumRef{wiregen.TextEnum[enums.Level]()}, wiregen.TypeRef[enums.Job]())
		r.EnumTSNameOverride = map[string]string{"Level": "__proto__"}
		out := runTS(t, r, map[string]string{"main.ts": `import { ENUM_VALUES } from "./types.gen.js";
console.log(JSON.stringify([Object.hasOwn(ENUM_VALUES, "__proto__"), Object.keys(ENUM_VALUES), ENUM_VALUES]));
`})
		if want := `[true,["__proto__"],{"__proto__":["low","high"]}]` + "\n"; out != want {
			t.Errorf("node output = %q, want %q", out, want)
		}
	})
	t.Run("EVENT_DECODERS", func(t *testing.T) {
		r := newTestRegistry()
		r.Events = []wiregen.Event{
			{Name: "__proto__", Data: wiregen.TypeRef[client.Tick]()},
			{Name: "tick", Data: wiregen.TypeRef[client.Tick]()},
		}
		out := runTS(t, r, map[string]string{"main.ts": `import { EVENT_DECODERS } from "./events.gen.js";
console.log(JSON.stringify([Object.hasOwn(EVENT_DECODERS, "__proto__"), Object.keys(EVENT_DECODERS), EVENT_DECODERS["__proto__"]({ at: 1 })]));
`})
		if want := `[true,["__proto__","tick"],{"at":1}]` + "\n"; out != want {
			t.Errorf("node output = %q, want %q", out, want)
		}
	})
	t.Run("union tag", func(t *testing.T) {
		r := newTestRegistry()
		r.Types = []wiregen.Type{wiregen.TypeRef[unions.ProtoTag]()}
		r.Unions = []wiregen.Union{{
			Type:  wiregen.TypeRef[unions.ProtoTag](),
			Tag:   "__proto__",
			Cases: map[string][]string{"a": {"n"}, "b": {}},
		}}
		out := runTS(t, r, map[string]string{"main.ts": `import { decodeProtoTag } from "./decoders.gen.js";
for (const body of ['{"__proto__":"a","n":1}', '{"__proto__":"b"}']) {
  const d = decodeProtoTag(JSON.parse(body));
  console.log(JSON.stringify([Object.hasOwn(d, "__proto__"), d]));
}
`})
		want := strings.Join([]string{`[true,{"__proto__":"a","n":1}]`, `[true,{"__proto__":"b"}]`, ""}, "\n")
		if out != want {
			t.Errorf("node output = %q, want %q", out, want)
		}
	})
	t.Run("ENDPOINTS", func(t *testing.T) {
		r := newEndpointRegistry(t, httpwire.Endpoint{Name: "__proto__", Method: "GET", Path: "/p", Response: typ[client.Item]()})
		_, out := recordedClient(t, r, `import { ENDPOINTS } from "./client.gen.ts";
console.log(JSON.stringify([Object.hasOwn(ENDPOINTS, "__proto__"), Object.keys(ENDPOINTS), ENDPOINTS["__proto__"].name]));
`)
		if want := `[true,["__proto__"],"__proto__"]` + "\n"; out != want {
			t.Errorf("node output = %q, want %q", out, want)
		}
	})
	t.Run("KINDS", func(t *testing.T) {
		d := derivedTable(t, func(tbl *httpwire.Table) {
			tbl.Kinds = append(tbl.Kinds, httpwire.FeedKind{Name: "__proto__", Source: "store"})
		})
		got, _, _ := tableExports(t, d)
		if src, ok := got.Kinds["__proto__"]; !ok || src != "store" || len(got.Kinds) != len(d.Kinds) {
			t.Errorf("KINDS = %v, want every kind of %v with __proto__ an own key", got.Kinds, d.Kinds)
		}
	})
}
