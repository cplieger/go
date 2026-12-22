//go:build integration

package wiregen_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/clash/protoenum"
	"github.com/cplieger/go/wiregen/v3/testdata/client"
	"github.com/cplieger/go/wiregen/v3/testdata/unions"
)

// protoEnum is a string enum whose Go name, and so TS name, is __proto__.
var protoEnum = wiregen.EnumRef{Type: wiregen.TypeOf(protoenum.Type)}

// An object literal's "__proto__" key, bare or quoted, sets the prototype
// instead of an own property (ECMA-262 PropertyDefinitionEvaluation), so
// every generated record keeps a key of that name as an own property.
func TestProtoKeys(t *testing.T) {
	t.Run("ENUM_VALUES", func(t *testing.T) {
		r := enumsReg([]wiregen.EnumRef{protoEnum})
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
	t.Run("optional query", func(t *testing.T) {
		// A member access on args reads an inherited __proto__ or
		// constructor when the caller omits it; JSON.parse makes both own.
		r := newEndpointRegistry(t, httpwire.Endpoint{Name: "proto.get", Method: "GET", Path: "/p", Query: typ[client.ProtoQuery](), Response: typ[client.Item]()})
		_, out := recordedClient(t, r, `import { json, marked, recorded, respondWith } from "./api-client.ts";
import { protoGet, type ProtoGetArgs } from "./client.gen.ts";
respondWith(() => marked(json({ status: 200, body: { id: "i", name: "n" } })));
const omitted = await protoGet({});
const given = await protoGet(JSON.parse('{"__proto__":"x","constructor":"c"}') as ProtoGetArgs);
console.log(JSON.stringify([omitted.ok, given.ok, recorded.map((s) => s.path)]));
`)
		if want := `[true,true,["/p","/p?__proto__=x&constructor=c"]]` + "\n"; out != want {
			t.Errorf("node output = %q, want %q", out, want)
		}
	})
	t.Run("type arbitrary", func(t *testing.T) {
		r := newTestRegistry(wiregen.WithArbitraries(true))
		r.Types = []wiregen.Type{{PkgPath: clashPkg, Name: "__proto__"}}
		if out, want := runArbitraries(t, r), `[true,["__proto__"],true,3]`+"\n"; out != want {
			t.Errorf("node output = %q, want %q", out, want)
		}
	})
	t.Run("enum arbitrary", func(t *testing.T) {
		r := enumsReg([]wiregen.EnumRef{protoEnum})
		r.opts = append(r.opts, wiregen.WithArbitraries(true))
		if out, want := runArbitraries(t, r), `[true,["__proto__"],true,3]`+"\n"; out != want {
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

// runArbitraries generates r, compiles it against fast-check and prints
// whether ARBITRARY_BY_TYPE holds __proto__ as an own key, its keys, whether
// that entry is the exported arb__proto__, and how many values fast-check
// draws from it: a letrec model key that is no own property is never tied,
// so its arbitrary is no arbitrary and drawing from it throws.
func runArbitraries(t *testing.T, r *testRegistry) string {
	t.Helper()
	dir := tsProject(t, r, map[string]string{"main.ts": `import * as fc from "fast-check";
import { ARBITRARY_BY_TYPE, arb__proto__ } from "./arbitraries.gen.js";
console.log(JSON.stringify([Object.hasOwn(ARBITRARY_BY_TYPE, "__proto__"), Object.keys(ARBITRARY_BY_TYPE), ARBITRARY_BY_TYPE["__proto__"] === arb__proto__, (await fc.sample(arb__proto__, { numRuns: 3, seed: 1 })).length]));
`})
	linkFastCheck(t, dir)
	if out, err := tsc(t, dir, "-p", "tsconfig.json"); err != nil {
		t.Fatalf("tsc: %v\n%s", err, out)
	}
	out, err := tool(t, dir, "node", filepath.Join("out", "main.js"))
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	return out
}
