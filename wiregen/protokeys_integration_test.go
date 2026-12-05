//go:build integration

package wiregen_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/client"
	"github.com/cplieger/go/wiregen/v3/testdata/enums"
	"github.com/cplieger/go/wiregen/v3/testdata/openapi"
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
	t.Run("optional query", func(t *testing.T) {
		// A member access on args reads an inherited __proto__ or
		// constructor when the caller omits it; JSON.parse makes both own.
		r := newEndpointRegistry(t, httpwire.Endpoint{Name: "protoQuery", Method: "GET", Path: "/p", Query: typ[client.ProtoQuery](), Response: typ[client.Item]()})
		_, out := recordedClient(t, r, `import { json, marked, recorded, respondWith } from "./api-client.ts";
import { protoQuery, type ProtoQueryArgs } from "./client.gen.ts";
respondWith(() => marked(json({ status: 200, body: { id: "i", name: "n" } })));
const omitted = await protoQuery({});
const given = await protoQuery(JSON.parse('{"__proto__":"x","constructor":"c"}') as ProtoQueryArgs);
console.log(JSON.stringify([omitted.ok, given.ok, recorded.map((s) => s.path)]));
`)
		if want := `[true,true,["/p","/p?__proto__=x&constructor=c"]]` + "\n"; out != want {
			t.Errorf("node output = %q, want %q", out, want)
		}
	})
	t.Run("mapped element", func(t *testing.T) {
		r := newTestRegistry()
		r.Types = []wiregen.Type{wiregen.TypeRef[openapi.ProtoStamps]()}
		r.Mappings = map[string]wiregen.Mapping{openapiPkg + ".Stamp": {TS: "number", Decoder: "reqNum"}}
		out := runTS(t, r, map[string]string{"main.ts": `import { decodeProtoStamps } from "./decoders.gen.js";
const d = decodeProtoStamps(JSON.parse('{"__proto__":[1,2]}'));
console.log(JSON.stringify([Object.hasOwn(d, "__proto__"), d]));
`})
		if want := `[true,{"__proto__":[1,2]}]` + "\n"; out != want {
			t.Errorf("node output = %q, want %q", out, want)
		}
	})
	t.Run("renamed type arbitrary", func(t *testing.T) {
		r := newTestRegistry(wiregen.WithArbitrariesFile("arbitraries.gen.ts"))
		r.Types = []wiregen.Type{wiregen.TypeRef[client.Tick]()}
		r.TSNameOverride = map[string]string{"Tick": "__proto__"}
		if out, want := runArbitraries(t, r), `[true,["__proto__"],true,[["__proto__"]]]`+"\n"; out != want {
			t.Errorf("node output = %q, want %q", out, want)
		}
	})
	t.Run("renamed enum arbitrary", func(t *testing.T) {
		r := enumsReg([]wiregen.EnumRef{wiregen.TextEnum[enums.Level]()})
		r.opts = append(r.opts, wiregen.WithArbitrariesFile("arbitraries.gen.ts"))
		r.EnumTSNameOverride = map[string]string{"Level": "__proto__"}
		if out, want := runArbitraries(t, r), `[true,["__proto__"],true,[]]`+"\n"; out != want {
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

// fastCheckRuntime stands in for fast-check at run time: every arbitrary is
// an inert object, and letrec records the names it binds, which fast-check
// 4 reads with Object.getOwnPropertyNames (src/arbitrary/letrec.ts), so a
// model key that is no own property is never tied.
const fastCheckRuntime = `export const letrecNames = [];
const arb = (kind) => ({ kind, filter() { return this; }, map() { return this; } });
export default new Proxy({
  letrec(build) {
    const model = build((key) => arb("tie:" + key));
    letrecNames.push(Object.getOwnPropertyNames(model));
    return model;
  },
}, { get: (fc, name) => fc[name] ?? (() => arb(String(name))) });
`

// runArbitraries generates r with a runtime fast-check stand-in and prints
// whether ARBITRARY_BY_TYPE holds __proto__ as an own key, its keys, whether
// that entry is the exported arb__proto__, and the names each letrec bound.
func runArbitraries(t *testing.T, r *testRegistry) string {
	t.Helper()
	dir := tsProject(t, r, map[string]string{"main.ts": `import { ARBITRARY_BY_TYPE, arb__proto__ } from "./arbitraries.gen.js";
import { letrecNames } from "fast-check";
console.log(JSON.stringify([Object.hasOwn(ARBITRARY_BY_TYPE, "__proto__"), Object.keys(ARBITRARY_BY_TYPE), ARBITRARY_BY_TYPE["__proto__"] === arb__proto__, letrecNames]));
`})
	stub := filepath.Join(dir, "node_modules", "fast-check")
	if err := os.MkdirAll(stub, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"package.json": `{"name": "fast-check", "type": "module", "exports": {".": {"types": "./index.d.ts", "default": "./index.js"}}}`,
		"index.d.ts":   fastCheckStub + "export declare const letrecNames: string[][];\n",
		"index.js":     fastCheckRuntime,
	} {
		if err := os.WriteFile(filepath.Join(stub, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := tsc(t, dir, "-p", "tsconfig.json"); err != nil {
		t.Fatalf("tsc: %v\n%s", err, out)
	}
	out, err := tool(t, dir, "node", filepath.Join("out", "main.js"))
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	return out
}
