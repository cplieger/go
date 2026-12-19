package wiregen_test

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/edges"
	"github.com/cplieger/go/wiregen/v3/testdata/maps"
)

// mapReg registers the named map fixtures as endpoints' request and
// response bodies, Settings in both directions.
func mapReg(t testing.TB, extra ...httpwire.Endpoint) *testRegistry {
	r := withRows(t, newTestRegistry(), append([]httpwire.Endpoint{{
		Name: "patch.settings", Method: "POST", Path: "/api/settings", Request: typ[maps.Settings](), Response: typ[maps.Labels](),
	}, {
		Name: "read.settings", Method: "GET", Path: "/api/settings", Response: typ[maps.Settings](),
	}}, extra...)...)
	r.Types = []wiregen.Type{wiregen.TypeRef[maps.Ranked](), wiregen.TypeRef[maps.Holder](), wiregen.TypeRef[maps.Item]()}
	return r
}

// streamRow is a stream row named name at path carrying events.
func streamRow(name, path string, events ...httpwire.Event) httpwire.Endpoint {
	return httpwire.Endpoint{
		Name: name, Method: "GET", Path: path, Kind: httpwire.Stream, Events: events,
		Errors: []errcode.Code{"internal_error"},
	}
}

// A registered named map type is a type alias of its record shape, with the
// type's doc.
func TestMapType_TypesFile(t *testing.T) {
	out := mustGen(t, mapReg(t).typesFile)
	for _, want := range []string{
		"/** Settings is an open settings patch: any key, each value raw JSON. */\nexport type Settings = { [key: string]: unknown };",
		"export type Labels = { [key: string]: Item };",
		"export type Ranked = { [key: string]: string };",
		// A field of a registered map type references it by name.
		"  labels: Labels;",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("types file missing %q, got:\n%s", want, out)
		}
	}
}

// The decoder of a named map type refuses a non-object, decodes each value
// with the value's decoder, and reads null as empty, as encoding/json writes a
// nil map.
func TestMapType_Decoder(t *testing.T) {
	out := mustGen(t, mapReg(t).decodersFile)
	for _, want := range []string{
		`export const decodeLabels: Decoder<Labels> = (v) => v === null ? {} : decodeRecord(v, decodeItem, "$.labels");`,
		`export const decodeSettings: Decoder<Settings> = (v) => v === null ? {} : decodeRecord(v, (v) => v as unknown, "$.settings");`,
		// A required field of a named map type is checked present; the map's
		// decoder reads null as {}.
		`labels: decodeLabels(reqRaw(o, "labels", "$.holder")),`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("decoders file missing %q, got:\n%s", want, out)
		}
	}
}

// Each named map type is a non-null object component of the value's schema;
// null is added on a body, and on a field or element encoding/json can write
// as null, so an omitempty field is a plain ref.
func TestMapType_OpenAPI(t *testing.T) {
	doc := mustGen(t, mapReg(t).openapiFile)
	if got := mustJSON(t, component(t, doc, "Labels")); got != `{"additionalProperties":{"$ref":"#/components/schemas/Item"},"type":"object"}` {
		t.Errorf("Labels component = %s", got)
	}
	// Raw values read alike both ways, so the request body shares one form.
	if got := mustJSON(t, component(t, doc, "Settings")); got != `{"additionalProperties":{},"type":"object"}` {
		t.Errorf("Settings component = %s, want an open object", got)
	}
	// A body adds the null a nil map is written as; so does a field that is
	// always written, and an omitempty one, never null, does not.
	op := operation(t, doc, "post", "/api/settings")
	if got := mustJSON(t, op["responses"]); !strings.Contains(got, `"schema":{"anyOf":[{"$ref":"#/components/schemas/Labels"},{"type":"null"}]}`) {
		t.Errorf("response = %s, want a nullable Labels body", got)
	}
	if got := mustJSON(t, op["requestBody"]); !strings.Contains(got, `"schema":{"anyOf":[{"$ref":"#/components/schemas/Settings"},{"type":"null"}]}`) {
		t.Errorf("request body = %s, want a nullable Settings body", got)
	}
	holder := component(t, doc, "Holder")
	if got := prop(t, holder, "labels"); got != `{"anyOf":[{"$ref":"#/components/schemas/Labels"},{"type":"null"}]}` {
		t.Errorf("Holder.labels = %s, want a nullable ref", got)
	}
	if got := prop(t, holder, "extra"); got != `{"$ref":"#/components/schemas/Labels"}` {
		t.Errorf("Holder.extra = %s, want a plain ref", got)
	}
	for body, ok := range map[string]bool{
		`{"a":{"name":"x"}}`: true,
		`{}`:                 true,
		`null`:               false,
		`{"a":{"nom":"x"}}`:  false,
		`[]`:                 false,
	} {
		if err := validates(t, compiled(t, doc, "#/components/schemas/Labels"), body); (err == nil) != ok {
			t.Errorf("Labels %s: validates = %v, want ok %v", body, err, ok)
		}
	}
}

// A named map type has an arbitrary and a row in the arbitrary table, like a
// struct.
func TestMapType_Arbitraries(t *testing.T) {
	out := mustGen(t, mapReg(t).arbitrariesFile)
	for _, want := range []string{
		"export const arbLabels: fc.Arbitrary<Labels>",
		"  Labels: arbLabels,",
		"  Settings: arbSettings,",
		// It draws keys and values, not only the empty map.
		`  Labels: fc.dictionary(fc.string(), tie("Item"), `,
		// A field of a registered map ties to the map's own arbitrary.
		`labels: tie("Labels")`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("arbitraries file missing %q, got:\n%s", want, out)
		}
	}
}

// A registered map that reaches itself, directly, through another map or
// through a struct, is referenced by name, so it generates, and its arbitrary
// is depth-capped with the empty map to end it.
func TestMapType_Recursion(t *testing.T) {
	r := newTestRegistry()
	r.Types = []wiregen.Type{
		wiregen.TypeRef[maps.Tree](), wiregen.TypeRef[maps.Left](), wiregen.TypeRef[maps.Right](),
		wiregen.TypeRef[maps.Node](), wiregen.TypeRef[maps.Kids](),
	}
	types := mustGen(t, r.typesFile)
	for _, want := range []string{
		"export type Tree = { [key: string]: Tree };",
		"export type Left = { [key: string]: Right };",
		"  kids: Kids;",
		"export type Kids = { [key: string]: Node };",
	} {
		if !strings.Contains(types, want) {
			t.Errorf("types file missing %q, got:\n%s", want, types)
		}
	}
	if dec := mustGen(t, r.decodersFile); !strings.Contains(dec, `export const decodeTree: Decoder<Tree> = (v) => v === null ? {} : decodeRecord(v, decodeTree, "$.tree");`) {
		t.Errorf("Tree decoder does not call itself by name:\n%s", dec)
	}
	arbs := mustGen(t, r.arbitrariesFile)
	if !strings.Contains(arbs, "  Tree: fc.oneof(\n    { maxDepth: 5") || !strings.Contains(arbs, "fc.constant({}),") {
		t.Errorf("Tree arbitrary is not capped by the empty map:\n%s", arbs)
	}
}

// An unlisted named map that reaches itself is generated as if listed, so
// the field references it by name.
func TestMapType_UnlistedSelfMap(t *testing.T) {
	r := newTestRegistry()
	r.Types = []wiregen.Type{wiregen.TypeRef[maps.HasLoop]()}
	out := mustGen(t, r.typesFile)
	for _, want := range []string{"loop: Loop;", "export type Loop = { [key: string]: Loop };"} {
		if !strings.Contains(out, want) {
			t.Errorf("types file lacks %q:\n%s", want, out)
		}
	}
}

// A map body's element path names the body itself, with no trailing dot.
func TestMapType_ElementPath(t *testing.T) {
	r := newTestRegistry()
	r.Types = []wiregen.Type{wiregen.TypeRef[maps.Lists]()}
	dec := mustGen(t, r.decodersFile)
	if !strings.Contains(dec, `"$.lists")`) || strings.Contains(dec, `"$.lists."`) {
		t.Errorf("Lists decoder path is not $.lists:\n%s", dec)
	}
}

// A role that needs a struct's fields refuses a named map type, and a map type
// with its own marshaler is refused like a struct with one.
func TestMapType_Refusals(t *testing.T) {
	const pkg = "github.com/cplieger/go/wiregen/v3/testdata/maps"
	for _, tc := range []struct {
		name string
		edit func(*testRegistry)
		want string
	}{
		{"a union over a map", func(r *testRegistry) {
			r.Unions = []wiregen.Union{{Type: wiregen.TypeRef[maps.Union](), Tag: "type", Cases: map[string][]string{"a": {}}}}
		}, "union " + pkg + ".Union: a union type is a struct"},
		{"a map as path parameters", func(r *testRegistry) {
			r.Table.Endpoints[0].Path, r.Table.Endpoints[0].Params = "/api/settings/{id}", typ[maps.Ranked]()
		}, "endpoint patch.settings Params type Ranked is a map; URL arguments are a plain struct's fields"},
		{"a map as a query", func(r *testRegistry) {
			r.Table.Endpoints[0].Query = typ[maps.Ranked]()
		}, "endpoint patch.settings Query type Ranked is a map; URL arguments are a plain struct's fields"},
		{"a map with its own marshaler", func(r *testRegistry) {
			r.Table.Endpoints[0].Response = typ[maps.Custom]()
		}, pkg + ".Custom: is the endpoint patch.settings success 200 Response type, but implements json.Marshaler"},
		{"an alias of a map", func(r *testRegistry) {
			r.Types = append(r.Types, wiregen.Type{PkgPath: pkg, Name: "Alias"})
		}, "registered type " + pkg + ".Alias is an alias; register the type it stands for"},
		{"an alias of a struct", func(r *testRegistry) {
			r.Types = append(r.Types, wiregen.Type{PkgPath: pkg, Name: "ItemAlias"})
		}, "registered type " + pkg + ".ItemAlias is an alias; register the type it stands for"},
		{"a Count bound on a map", func(r *testRegistry) {
			r.Types = append(r.Types, wiregen.TypeRef[maps.Counted]())
		}, pkg + ".Counted: declares Count, which bounds a slice type"},
		{"a key a request cannot decode", func(r *testRegistry) {
			r.Table.Endpoints[0].Request = typ[maps.Keyed]()
		}, pkg + ".Keyed: map key " + pkg + ".Key is written through AppendText or MarshalText but has no UnmarshalText to read the name back; declare UnmarshalText, and a request carries it"},
		{"a key written through AppendText alone", func(r *testRegistry) {
			r.Table.Endpoints[0].Request = typ[maps.ByAppended]()
		}, pkg + ".ByAppended: map key " + pkg + ".Appended is written through AppendText or MarshalText but has no UnmarshalText to read the name back; declare UnmarshalText, and a request carries it"},
		{"a pointer key", func(r *testRegistry) {
			r.Table.Endpoints[0].Response = typ[maps.ByPointer]()
		}, pkg + ".ByPointer: map key *" + pkg + ".Item is a pointer: encoding/json reads each name as a new address"},
		{"an interface key", func(r *testRegistry) {
			r.Table.Endpoints[0].Response = typ[maps.ByAny]()
		}, " is an interface: encoding/json carries no key's dynamic type"},
		{"a bool key with text methods", func(r *testRegistry) {
			r.Table.Endpoints[0].Response = typ[maps.ByFlag]()
		}, pkg + ".ByFlag: map key " + pkg + ".Flag is a bool"},
		{"a key holding an interface", func(r *testRegistry) {
			r.Table.Endpoints[0].Response = typ[maps.ByBoxed]()
		}, pkg + ".ByBoxed: map key " + pkg + ".Boxed holds an interface"},
		{"a field read only from a JSON string", func(r *testRegistry) {
			r.Table.Endpoints[0].Request = typ[maps.HasLevel]()
		}, pkg + ".HasLevel.Level: " + pkg + ".Level reads through UnmarshalText alone, so encoding/json reads it only from a JSON string, through a method that need not read the form it writes, and a request carries it"},
		{"a base64 field read through UnmarshalText", func(r *testRegistry) {
			r.Table.Endpoints[0].Request = typ[maps.HasBlob]()
		}, pkg + ".HasBlob.Blob: " + pkg + ".Blob reads through UnmarshalText alone"},
		{"a map body read only from a JSON string", func(r *testRegistry) {
			r.Table.Endpoints[0].Request = typ[maps.TextMap]()
		}, pkg + ".TextMap: " + pkg + ".TextMap reads through UnmarshalText alone, so encoding/json reads it only from a JSON string, through a method that need not read the form it writes, and a request carries it"},
		{"a tagged embedded pointer to an unexported struct", func(r *testRegistry) {
			r.Table.Endpoints[0].Request = typ[edges.TaggedPrivatePtr]()
		}, "which encoding/json cannot allocate to decode into; export the type or embed it by value, and a request carries it"},
		{"a plain type read through UnmarshalJSON beside UnmarshalText", func(r *testRegistry) {
			r.Table.Endpoints[0].Request = typ[maps.HasCoded]()
		}, pkg + ".HasCoded.Coded: " + pkg + ".Coded writes its plain shape but reads through json.Unmarshaler or json/v2's UnmarshalerFrom, which need not read that shape, and a request carries it"},
		{"a decimal key read through a pointer UnmarshalText", func(r *testRegistry) {
			r.Table.Endpoints[0].Request = typ[maps.ByPtrID]()
		}, pkg + ".ByPtrID: map key " + pkg + ".PtrID is written as its decimal but read through UnmarshalText, so a name may read as another key; declare MarshalText on the value or drop UnmarshalText, and a request carries it"},
	} {
		t.Run(tc.name+" is refused", func(t *testing.T) {
			r := mapReg(t)
			tc.edit(r)
			requireGenerateError(t, r, tc.want)
		})
	}
}

// A named map serves every role that names a whole body: an event's data
// and a union case's payload.
func TestMapType_BodyRoles(t *testing.T) {
	r := mapReg(t, streamRow("events.stream", "/api/events", httpwire.Event{Name: "labels", Data: typ[maps.Labels]()}))
	r.Unions = []wiregen.Union{{
		Type: wiregen.TypeRef[maps.Command](), Tag: "type", Payload: "payload",
		Cases:        map[string][]string{"create": {}},
		PayloadTypes: map[string]wiregen.Type{"create": wiregen.TypeRef[maps.Labels]()},
	}}
	if events := mustGen(t, r.eventsFile); !strings.Contains(events, "labels: decodeLabels,") {
		t.Errorf("events module does not decode the map's data:\n%s", events)
	}
	if types := mustGen(t, r.typesFile); !strings.Contains(types, "      type: \"create\";\n      /** Payload is the command's argument, typed by its case. */\n      payload?: Labels;\n") {
		t.Errorf("types file does not type the payload as the map:\n%s", types)
	}
	doc := mustGen(t, r.openapiFile)
	if got := prop(t, component(t, doc, "Command.create"), "payload"); !strings.Contains(got, `"$ref":"#/components/schemas/Labels"`) {
		t.Errorf("create's payload = %s, want the Labels $ref", got)
	}
}

// A named map whose value reads differently by direction has a request form
// whose values are the value type's request form.
func TestMapType_RequestForm(t *testing.T) {
	r := withRows(t, newTestRegistry(), httpwire.Endpoint{Name: "opts.put", Method: "POST", Path: "/api/opts/put", Request: typ[maps.Opts](), Response: typ[maps.Opts]()})
	r.Types = []wiregen.Type{wiregen.TypeRef[maps.Opt]()}
	doc := mustGen(t, r.openapiFile)
	if got := mustJSON(t, component(t, doc, "OptsInput")); !strings.Contains(got, `"additionalProperties":{"$ref":"#/components/schemas/OptInput"}`) {
		t.Errorf("OptsInput = %s, want values of OptInput", got)
	}
	component(t, doc, "Opt")
}

// An integer key is decimal text on the wire: the schema says so, and the
// arbitrary draws keys encoding/json can read back.
func TestMapType_IntegerKeys(t *testing.T) {
	r := mapReg(t)
	r.opts = append(r.opts, wiregen.WithArbitraries(true))
	doc := mustGen(t, r.openapiFile)
	if got := mustJSON(t, component(t, doc, "Ranked")); !strings.Contains(got, `"propertyNames":{"pattern":`+strconv.Quote(httpwire.PatternJSONInt)+`}`) {
		t.Errorf("Ranked = %s, want decimal property names", got)
	}
	lo, hi := itoa(math.MinInt64), itoa(math.MaxInt64)
	if strconv.IntSize == 32 {
		lo, hi = itoa(math.MinInt32), itoa(math.MaxInt32)
	}
	if arbs := mustGen(t, r.arbitrariesFile); !strings.Contains(arbs, `Ranked: fc.dictionary(fc.bigInt({ min: globalThis.BigInt("`+lo+`"), max: globalThis.BigInt("`+hi+`") }).map(globalThis.String), `) {
		t.Errorf("Ranked arbitrary does not draw integer keys:\n%s", arbs)
	}
}

// A role that needs fields names only a struct; one that takes a whole body
// names a struct or a map.
func TestMapType_RoleShape(t *testing.T) {
	const pkg = "github.com/cplieger/go/wiregen/v3/testdata/maps"
	query := mapReg(t)
	query.Table.Endpoints[0].Query = typ[maps.Word]()
	event := mapReg(t, streamRow("events.stream", "/api/events", httpwire.Event{Name: "w", Data: typ[maps.Word]()}))
	for name, tc := range map[string]struct {
		r    *testRegistry
		want string
	}{
		"Query":      {query, "wiregen: endpoint patch.settings Query type " + pkg + ".Word is not a struct"},
		"event data": {event, `wiregen: event "w" data type ` + pkg + ".Word is not a struct or a map"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := tc.r.generate(t.Context(), t.TempDir()); err == nil || err.Error() != tc.want {
				t.Errorf("Generate() error = %v, want %q", err, tc.want)
			}
		})
	}
}

// Nested instances of one generic map are two generated types and of one
// slice two inline levels, not a cycle; a map instance that reaches itself is
// referenced by name, and a slice that does is refused with the fix.
func TestMapType_GenericsAndSelfSlices(t *testing.T) {
	const pkg = "github.com/cplieger/go/wiregen/v3/testdata/maps"
	ok := newTestRegistry()
	ok.Types = []wiregen.Type{wiregen.TypeRef[maps.Nested]()}
	types := mustGen(t, ok.typesFile)
	for _, want := range []string{"maps: G_G_int16;", "export type G_G_int16 = { [key: string]: G_int16 };", "export type G_int16 = { [key: string]: number };", "slices: string[][];"} {
		if !strings.Contains(types, want) {
			t.Errorf("types file missing %q:\n%s", want, types)
		}
	}
	loop := newTestRegistry()
	loop.Types = []wiregen.Type{wiregen.TypeRef[maps.HasGLoop]()}
	if got := ifaceBody(mustGen(t, loop.typesFile), "HasGLoop"); !strings.Contains(got, "loop: GLoop_int16;") {
		t.Errorf("HasGLoop.loop should reference the registered GLoop[int16], got:\n%s", got)
	}
	sl := newTestRegistry()
	sl.Types = []wiregen.Type{wiregen.TypeRef[maps.HasSL]()}
	requireGenerateError(t, sl, pkg+".SL reaches itself, which no inline shape can hold; route the cycle through a struct or named map")
}

// A bounded map value is checked at the body's path, with no trailing dot.
func TestMapType_BoundedValuePath(t *testing.T) {
	r := newTestRegistry()
	r.Types = []wiregen.Type{wiregen.TypeRef[maps.Slugs]()}
	dec := mustGen(t, r.decodersFile)
	if !strings.Contains(dec, `"$.slugs"`) || strings.Contains(dec, `"$.slugs."`) {
		t.Errorf("Slugs decoder does not check values at $.slugs:\n%s", dec)
	}
}

// An array response of named maps has nullable items, as a nil map element is
// written as null, and an event of a named map is nullable; a response-only
// map keyed through UnmarshalText generates.
func TestMapType_NullByUse(t *testing.T) {
	internal := []errcode.Code{"internal_error"}
	r := mapReg(t, httpwire.Endpoint{
		Name: "labels.all", Method: "GET", Path: "/api/labels/all", Response: typ[[]maps.Labels](), Errors: internal,
	}, httpwire.Endpoint{
		Name: "prefixed.get", Method: "GET", Path: "/api/prefixed", Response: typ[maps.ByPrefixed](), Errors: internal,
	}, streamRow("labels.stream", "/api/stream", httpwire.Event{Name: "labels", Data: typ[maps.Labels]()}))
	doc := mustGen(t, r.openapiFile)
	if got := mustJSON(t, operation(t, doc, "get", "/api/labels/all")["responses"]); !strings.Contains(got, `"schema":{"items":{"anyOf":[{"$ref":"#/components/schemas/Labels"},{"type":"null"}]},"type":["array","null"]}`) {
		t.Errorf("array response = %s, want a nullable array of nullable Labels items", got)
	}
	if got := mustJSON(t, operation(t, doc, "get", "/api/stream")["responses"]); !strings.Contains(got, `"labels":{"anyOf":[{"$ref":"#/components/schemas/Labels"},{"type":"null"}]}`) {
		t.Errorf("event stream = %s, want a nullable labels event", got)
	}
}

// A string type or key read through UnmarshalText is a decodable request
// shape, the key named by its string; a decimal key with JSON methods is
// named by its decimal, which the answer's decoder checks on byRank itself.
func TestMapType_TextDecodersAccepted(t *testing.T) {
	r := mapReg(t)
	r.Table.Endpoints[0].Request = typ[maps.Accepted]()
	r.Table.Endpoints[0].Response = typ[maps.Accepted]()
	want := `byRank: own(o, "byRank") === null ? {} : checkKeys(decodeRecord(own(o, "byRank"),`
	if dec := mustGen(t, r.decodersFile); !strings.Contains(dec, want) || !strings.Contains(dec, `"$.accepted.byRank"), `+strconv.Quote(httpwire.PatternJSONInt)) {
		t.Errorf("decoders do not check byRank's decimal names:\n%s", dec)
	}
}

// A key written through AppendText alone is its text in an answer, so its
// names carry no decimal pattern.
func TestMapType_AppendTextKeyAnswer(t *testing.T) {
	r := mapReg(t)
	r.Types = append(r.Types, wiregen.TypeRef[maps.ByAppended]())
	if got := mustJSON(t, component(t, mustGen(t, r.openapiFile), "ByAppended")); strings.Contains(got, "propertyNames") {
		t.Errorf("ByAppended = %s, want names with no decimal pattern", got)
	}
}

// The PtrID fixture reads back only its prefixed form, so encoding/json's
// decimal key is the refusal TestMapType_Refusals pins.
func TestMapType_PtrIDFixture(t *testing.T) {
	var got maps.ByPtrID
	if err := json.Unmarshal([]byte(`{"1":"x"}`), &got); err == nil {
		t.Error("an unprefixed key decoded")
	}
	if err := json.Unmarshal([]byte(`{"id1":"x"}`), &got); err != nil || got[1] != "x" {
		t.Errorf("a prefixed key decoded to %v, %v", got, err)
	}
}

// A registered type with a marshaler is refused for it, not also as
// text-only.
func TestMapType_MarshalerOneReason(t *testing.T) {
	r := mapReg(t)
	r.Table.Endpoints[0].Request = typ[maps.Coin]()
	err := r.generate(t.Context(), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "implements encoding.TextMarshaler") || strings.Contains(err.Error(), "has a pointer UnmarshalText") {
		t.Errorf("Generate() = %v, want the marshaler refusal alone", err)
	}
}

// A registered type's own refusal is reported once, by the type, however a
// request reaches it.
func TestMapType_RegisteredRefusalOnce(t *testing.T) {
	r := mapReg(t)
	r.Types = append(r.Types, wiregen.TypeRef[maps.TextMap]())
	r.Table.Endpoints[0].Request = typ[maps.HasTextMap]()
	requireGenerateError(t, r, "wiregen: 1 field(s)", "maps.TextMap: ")
}

// A decimal key's declared Range narrows the names the generated checks
// and draws admit, as the binder holds them: byRank's Rank takes 1 to 9,
// with the pattern of a signed key.
func TestMapType_DecimalKeyRange(t *testing.T) {
	r := mapReg(t)
	r.Table.Endpoints[0].Request = typ[maps.Accepted]()
	r.Table.Endpoints[0].Response = typ[maps.Accepted]()
	if dec := mustGen(t, r.decodersFile); !strings.Contains(dec, strconv.Quote(httpwire.PatternJSONInt)+`, "1", "9", `) {
		t.Errorf("decoders do not hold byRank's names to 1 to 9:\n%s", dec)
	}
	if arbs := mustGen(t, r.arbitrariesFile); !strings.Contains(arbs, `fc.dictionary(fc.bigInt({ min: globalThis.BigInt("1"), max: globalThis.BigInt("9") })`) {
		t.Errorf("arbitraries do not draw byRank's names from 1 to 9:\n%s", arbs)
	}
}

// A key type's Range must lie within its kind's, as a field type's must.
func TestMapType_KeyRangeOutsideItsKind(t *testing.T) {
	r := newTestRegistry()
	r.Types = []wiregen.Type{wiregen.TypeRef[maps.ByTiny]()}
	want := "maps.ByTiny: map key github.com/cplieger/go/wiregen/v3/testdata/maps.Tiny Range 1 to 1000 is not within -128 to 127, its kind's range"
	if err := generateErr(t, r); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("err = %v, want it to contain %q", err, want)
	}
}
