package wiregen_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/arbforms"
	"github.com/cplieger/go/wiregen/v3/testdata/unions"
)

func arbformsUnions() []wiregen.Union {
	return []wiregen.Union{
		{
			Type: wiregen.TypeRef[arbforms.Checked](), Tag: "state",
			Cases:    map[string][]string{"gone": {"stored"}, "unchanged": {"stored"}},
			Required: map[string][]string{"gone": {"stored"}},
		},
		{
			Type: wiregen.TypeRef[arbforms.Forest](), Tag: "kind",
			Cases:    map[string][]string{"grove": {"trees"}, "leaf": {"label"}},
			Required: map[string][]string{"grove": {"trees"}},
		},
		{
			Type: wiregen.TypeRef[arbforms.Event](), Tag: "kind",
			Cases:    map[string][]string{"hint": {"shared"}, "note": {"note"}},
			Required: map[string][]string{"hint": {"shared"}},
		},
		{
			Type: wiregen.TypeRef[arbforms.Order](), Tag: "kind", Payload: "payload",
			Cases:        map[string][]string{"none": nil, "order": nil},
			PayloadTypes: map[string]wiregen.Type{"none": {}, "order": wiregen.TypeRef[arbforms.Item]()},
		},
		{
			Type: wiregen.TypeRef[arbforms.Parcel](), Tag: "kind",
			Cases: map[string][]string{"box": {"contents"}, "count": {"contents"}, "flag": {"contents"}},
		},
		{
			Type: wiregen.TypeRef[arbforms.Chainlet](), Tag: "kind",
			Cases:    map[string][]string{"branch": {"next"}, "leaf": {"prev"}},
			Required: map[string][]string{"branch": {"next"}},
		},
	}
}

// arbformsReg is arbforms' table with its unions, arbitraries on.
func arbformsReg(t *testing.T) *testRegistry {
	t.Helper()
	d, err := httpwire.Derive(arbforms.Table(), nil)
	if err != nil {
		t.Fatalf("Derive: %v", err)
	}
	r := tableRegistry(t, d)
	r.Unions = arbformsUnions()
	r.Enums = []wiregen.EnumRef{wiregen.StringEnum[arbforms.Mode]()}
	r.opts = append(r.opts, wiregen.WithArbitraries(true))
	return r
}

// A type's arbitrary draws the form its own name declares: a request-only
// type its request form, which ties to a renamed type's request form, an
// entry of the model that nothing exports.
func TestGenerateArbitraries_RequestFormsAreDrawn(t *testing.T) {
	out := mustGen(t, arbformsReg(t).arbitrariesFile)
	create := letrecEntry(t, out, "Create")
	for _, want := range []string{
		`item: tie("Item"),`,
		`labels: fc.option(fc.dictionary(`,
		`tags: fc.option(fc.array(fc.string({ unit: "binary" }), `,
		`shared: tie("Shared.request"),`,
		`at: fc.date({ min: new globalThis.Date("0000-01-01T00:00:00.000Z"), max: new globalThis.Date("9999-12-31T23:59:59.999Z"), noInvalidDate: true }).map((d) => d.toISOString()),`,
		`{ requiredKeys: ["labels", "files", "shared", "limit", "at"] }`,
	} {
		if !strings.Contains(create, want) {
			t.Errorf("Create's arbitrary lacks %q:\n%s", want, create)
		}
	}
	if shared := letrecEntry(t, out, `"Shared.request"`); !strings.Contains(shared, "{ requiredKeys: [] }") || strings.Contains(shared, "nil: null") {
		t.Errorf("Shared's request entry does not leave hint out, never null:\n%s", shared)
	}
	if shared := letrecEntry(t, out, "Shared"); !strings.Contains(shared, `hint: fc.option(fc.string({ unit: "binary" }), { nil: null }),`) || !strings.Contains(shared, `{ requiredKeys: ["hint"] }`) {
		t.Errorf("Shared's arbitrary does not draw its answer form:\n%s", shared)
	}
	if node := letrecEntry(t, out, `"Node.request"`); !strings.Contains(node, `next: tie("Node.request"),`) || strings.Contains(node, "nil: null") {
		t.Errorf("Node's request entry does not tie itself, never null:\n%s", node)
	}
	if chain := letrecEntry(t, out, "Chain"); !strings.Contains(chain, `head: tie("Node.request"),`) {
		t.Errorf("Chain's arbitrary does not tie Node's request entry:\n%s", chain)
	}
	if event := letrecEntry(t, out, `"Event.request"`); !strings.Contains(event, `shared: tie("Shared.request"),`) {
		t.Errorf("Event's request entry's hint case does not tie Shared's:\n%s", event)
	}
	if event := letrecEntry(t, out, "Event"); !strings.Contains(event, `shared: tie("Shared"),`) {
		t.Errorf("Event's hint case does not tie Shared:\n%s", event)
	}
	for _, name := range []string{"Event", "Node", "Shared"} {
		if !strings.Contains(out, "  \""+name+".request\": "+name+"Input;\n") {
			t.Errorf("the letrec model has no request entry of %s typed %sInput", name, name)
		}
		if strings.Contains(out, "export const arb"+name+"Input") {
			t.Errorf("arb%sInput is exported", name)
		}
	}
	keys := arbitraryTableKeys(t, out)
	for _, want := range []string{"Chain", "Checked", "Create", "Event", "EventBatch", "Forest", "Grove", "Item", "Node", "Shared", "Sprout", "Stored"} {
		if !slices.Contains(keys, want) {
			t.Errorf("ARBITRARY_BY_TYPE keys %v lack %s", keys, want)
		}
	}
	for _, input := range []string{"EventInput", "NodeInput", "SharedInput"} {
		if slices.Contains(keys, input) {
			t.Errorf("ARBITRARY_BY_TYPE keys %v hold %s", keys, input)
		}
	}
}

// A capped draw of a record or a union case whose required list's Count
// needs items holds that many items, each a tie whose own cap ends it.
func TestGenerateArbitraries_CappedCountHoldsItsLeastItems(t *testing.T) {
	out := mustGen(t, arbformsReg(t).arbitrariesFile)
	grove := letrecEntry(t, out, "Grove")
	leaf := strings.Index(grove, `kids: fc.array(tie("Sprout"), { minLength: 1, maxLength: 1, depthIdentifier: "wiregen" }),`)
	full := strings.Index(grove, `kids: fc.array(tie("Sprout"), { minLength: 1, maxLength: 2, `)
	if leaf < 0 || full < 0 || leaf > full {
		t.Errorf("Grove's capped draw does not hold one Sprout before its full draw:\n%s", grove)
	}
	forest := letrecEntry(t, out, "Forest")
	leaf = strings.Index(forest, `trees: fc.array(tie("Forest"), { minLength: 1, maxLength: 1, depthIdentifier: "wiregen" }),`)
	full = strings.Index(forest, `trees: fc.array(tie("Forest"), { minLength: 1, maxLength: 2, `)
	if leaf < 0 || full < 0 || leaf > full {
		t.Errorf("Forest's capped grove does not hold one Forest before its full draw:\n%s", forest)
	}
	if !strings.HasPrefix(strings.TrimSpace(strings.SplitN(forest, `kind: fc.constant(`, 2)[1]), `"leaf" as const)`) {
		t.Errorf("Forest's first capped branch is not the leaf case:\n%s", forest)
	}
}

// A request's case sends its typed payload as its case struct's member
// reads it: Order's order case holds it by value, so the request type, the
// OpenAPI case and the draw require it with no Required entry, and Knot,
// whose one case holds itself so, has no finite request value.
func TestGenerate_RequestCaseTakesItsPayloadAsItsStructReads(t *testing.T) {
	r := arbformsReg(t)
	if types, want := mustGen(t, r.typesFile), "export type Order =\n  | {\n      kind: \"none\";\n    }\n  | {\n      kind: \"order\";\n      payload: Item;\n    };"; !strings.Contains(types, want) {
		t.Errorf("types lack %q:\n%s", want, types)
	}
	if order := letrecEntry(t, mustGen(t, r.arbitrariesFile), "Order"); !strings.Contains(order, `payload: tie("Item"),`) || !strings.Contains(order, `{ requiredKeys: ["kind", "payload"] }`) {
		t.Errorf("Order's order case does not always draw its payload:\n%s", order)
	}
	doc := mustGen(t, r.openapiFile)
	if got := requiredOf(t, component(t, doc, "Order.order")); !slices.Equal(got, []string{"kind", "payload"}) {
		t.Errorf("Order.order required = %v, want [kind payload]", got)
	}
	if got := prop(t, component(t, doc, "Order.order"), "payload"); got != `{"$ref":"#/components/schemas/ItemInput"}` {
		t.Errorf("Order.order's payload = %s, want Item's request $ref with no null", got)
	}
}

// A type whose request draws differ where its declaration does not gets a
// model entry of its own: Note's raw pointer member draws null in an
// answer, never in a request, under the one TS declaration Note.
func TestGenerateArbitraries_RequestDrawsApartFromOneDeclaration(t *testing.T) {
	r := arbformsReg(t)
	out := mustGen(t, r.arbitrariesFile)
	if !strings.Contains(out, "  \"Note.request\": Note;\n") {
		t.Errorf("the model has no request entry of Note typed Note:\n%s", out)
	}
	if note := letrecEntry(t, out, "Note"); !strings.Contains(note, "extra: fc.jsonValue(),") {
		t.Errorf("Note's answer entry does not draw any JSON value:\n%s", note)
	}
	if note := letrecEntry(t, out, `"Note.request"`); !strings.Contains(note, "extra: fc.jsonValue().filter((v) => v !== null),") {
		t.Errorf("Note's request entry draws a null extra:\n%s", note)
	}
	if batch := letrecEntry(t, out, "NoteBatch"); !strings.Contains(batch, `tie("Note.request")`) {
		t.Errorf("NoteBatch does not tie Note's request entry:\n%s", batch)
	}
	if types := mustGen(t, r.typesFile); strings.Contains(types, "NoteInput") {
		t.Errorf("the types declare NoteInput, though both forms of Note read alike:\n%s", types)
	}
}

// A scalar draws what the binder reads by its Go type: a binary32 float
// from fc.float, and a ,string field its value's JSON encoding inside the
// string, an integer its decimal text.
func TestGenerateArbitraries_ScalarsDrawTheirGoType(t *testing.T) {
	reading := letrecEntry(t, mustGen(t, arbformsReg(t).arbitrariesFile), "Reading")
	for _, want := range []string{
		`temp: fc.float({ noNaN: true, noDefaultInfinity: true }),`,
		`exact: fc.double({ noNaN: true, noDefaultInfinity: true }).map((v) => globalThis.JSON.stringify(v)),`,
		`label: fc.string({ unit: "binary" }).map((v) => globalThis.JSON.stringify(v)),`,
		`mode: arbMode.map((v) => globalThis.JSON.stringify(v)),`,
		`count: fc.bigInt({ min: globalThis.BigInt("-9223372036854775808"), max: globalThis.BigInt("9223372036854775807") }).map(globalThis.String),`,
	} {
		if !strings.Contains(reading, want) {
			t.Errorf("Reading's arbitrary lacks %q:\n%s", want, reading)
		}
	}
}

// A text map key draws its domain, an enum's members or a string within
// its Bytes, and a set's draw holds no more items than its members.
func TestGenerateArbitraries_KeysAndSetsDrawTheirDomain(t *testing.T) {
	tally := letrecEntry(t, mustGen(t, arbformsReg(t).arbitrariesFile), "Tally")
	for _, want := range []string{
		`votes: fc.option(fc.dictionary(arbMode, `,
		`notes: fc.option(fc.dictionary(fc.string({ unit: "binary", minLength: 1, maxLength: 16 }).filter((s) => { const n = new globalThis.TextEncoder().encode(s).length; return n >= 1 && n <= 16; }), `,
		`flags: fc.uniqueArray(fc.boolean(), { minLength: 1, maxLength: 2, size: "small", depthIdentifier: "wiregen" }),`,
	} {
		if !strings.Contains(tally, want) {
			t.Errorf("Tally's arbitrary lacks %q:\n%s", want, tally)
		}
	}
	if want := `ones: fc.option(fc.uniqueArray(fc.integer({ min: 5, max: 5 }), { minLength: 0, maxLength: 1, size: "small", depthIdentifier: "wiregen" }), { nil: null }),`; !strings.Contains(tally, want) {
		t.Errorf("Tally's arbitrary lacks %q:\n%s", want, tally)
	}
}

// A member a union holds as raw JSON draws, in a request, as its case
// struct types it: RawQuoted's n is a quoted int32 there.
func TestGenerateArbitraries_RawMemberDrawsItsCaseType(t *testing.T) {
	r := newEndpointRegistry(t, httpwire.Endpoint{Name: "raws.send", Method: "POST", Path: "/api/raws/send", Request: typ[unions.RawQuoted](), Response: typ[arbforms.Item]()})
	r.Types = nil
	r.Unions = []wiregen.Union{{Type: wiregen.TypeRef[unions.RawQuoted](), Tag: "kind", Cases: map[string][]string{"a": {"n"}}}}
	r.opts = append(r.opts, wiregen.WithArbitraries(true))
	raw := letrecEntry(t, mustGen(t, r.arbitrariesFile), "RawQuoted")
	if want := `n: fc.bigInt({ min: globalThis.BigInt("-2147483648"), max: globalThis.BigInt("2147483647") }).map(globalThis.String),`; !strings.Contains(raw, want) {
		t.Errorf("RawQuoted's request draw lacks %q:\n%s", want, raw)
	}
	if types := mustGen(t, r.typesFile); !strings.Contains(types, "n?: unknown;") {
		t.Errorf("RawQuoted's n is no longer published as raw JSON:\n%s", types)
	}
}

// Generate refuses a declared form no value fills, arbitraries on or off,
// wherever it is reached, naming one chain of required fields that never
// ends: Loop's request form alone, since its answer form ends.
func TestGenerate_RefusesADeclarationNoValueFills(t *testing.T) {
	types := func(ts ...wiregen.Type) func(*testing.T) *testRegistry {
		return func(*testing.T) *testRegistry {
			r := newTestRegistry()
			r.Types = ts
			return r
		}
	}
	rows := func(req, resp reflect.Type, u ...wiregen.Union) func(*testing.T) *testRegistry {
		return func(t *testing.T) *testRegistry {
			r := newEndpointRegistry(t, httpwire.Endpoint{Name: "rows.send", Method: "POST", Path: "/api/rows/send", Request: req, Response: resp})
			r.Unions = u
			return r
		}
	}
	const pkg = "github.com/cplieger/go/wiregen/v3/testdata/arbforms."
	for _, tc := range []struct {
		name string
		reg  func(*testing.T) *testRegistry
		want string
	}{
		{"a counted list of itself", types(wiregen.TypeRef[arbforms.Dir]()), "testdata/arbforms.Dir: a field it requires holds no finite value (Dir.subs[] holds Dir)"},
		{"behind an empty map", types(wiregen.TypeRef[arbforms.Atlas]()), "testdata/arbforms.Dir: a field it requires holds no finite value (Dir.subs[] holds Dir)"},
		{"a request form alone", rows(typ[arbforms.Loop](), typ[arbforms.Loop]()), "testdata/arbforms.Loop in its request form: a field it requires holds no finite value (Loop.next holds Loop)"},
		{"a payload of itself", rows(typ[arbforms.Knot](), typ[arbforms.Knot](), wiregen.Union{
			Type: wiregen.TypeRef[arbforms.Knot](), Tag: "kind", Payload: "payload",
			Cases:        map[string][]string{"knot": nil},
			PayloadTypes: map[string]wiregen.Type{"knot": wiregen.TypeRef[arbforms.Knot]()},
		}), "union " + pkg + "Knot in its request form: every case requires a field no finite value fills (Knot.payload holds Knot)"},
		{"a raw member its case types as the union", rows(typ[arbforms.Spiral](), typ[arbforms.Spiral](), wiregen.Union{
			Type: wiregen.TypeRef[arbforms.Spiral](), Tag: "kind", Cases: map[string][]string{"turn": {"next"}},
		}), "union " + pkg + "Spiral in its request form: every case requires a field no finite value fills (Spiral.next holds Spiral)"},
		{"more bools than exist", types(wiregen.TypeRef[arbforms.Triple]()), "testdata/arbforms.Bools3 declares Count of at least 3 items over a set whose members take 2 values, so no value fills it"},
		{"an optional set no value fills", types(wiregen.TypeRef[arbforms.MaybeTriple]()), "testdata/arbforms.Bools3 declares Count of at least 3 items over a set whose members take 2 values, so no value fills it"},
		{"more one-byte texts than exist", types(wiregen.TypeRef[arbforms.Alphabet]()), "testdata/arbforms.Letters declares Count of at least 129 items over a set whose members take 128 values, so no value fills it"},
		{"more integers than a range holds", types(wiregen.TypeRef[arbforms.Spread]()), "testdata/arbforms.Spans declares Count of at least 1048578 items over a set whose members take 1048577 values, so no value fills it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.reg(t)
			r.opts = append(r.opts, wiregen.WithArbitraries(false))
			err := r.generate(t.Context(), t.TempDir())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Generate() error = %v, want %q", err, tc.want)
			}
			if tc.name == "a request form alone" && strings.Count(err.Error(), "arbforms.Loop") != 1 {
				t.Errorf("Generate() error = %v, want Loop's request form refused alone", err)
			}
		})
	}
}

// A raw member a case types as a registered struct draws, in a request,
// that struct's request form, a model entry of its own where no request
// publishes the struct: Box's label is never null there.
func TestGenerateArbitraries_CaseMemberDrawsItsRequestForm(t *testing.T) {
	r := arbformsReg(t)
	out := mustGen(t, r.arbitrariesFile)
	if !strings.Contains(out, "  \"Box.request\": unknown;\n") {
		t.Errorf("the model has no request entry of Box typed unknown:\n%s", out)
	}
	if box := letrecEntry(t, out, `"Box.request"`); !strings.Contains(box, "{ requiredKeys: [] }") || strings.Contains(box, "nil: null") {
		t.Errorf("Box's request entry may draw a null label:\n%s", box)
	}
	parcel := letrecEntry(t, out, "Parcel")
	for _, want := range []string{
		`contents: tie("Box.request"),`,
		`contents: fc.bigInt({ min: globalThis.BigInt("-2147483648"), max: globalThis.BigInt("2147483647") }).map(globalThis.String),`,
		`contents: fc.option(fc.boolean(), { nil: null }),`,
	} {
		if !strings.Contains(parcel, want) {
			t.Errorf("Parcel's arbitrary lacks %q:\n%s", want, parcel)
		}
	}
	if types := mustGen(t, r.typesFile); strings.Contains(types, "BoxInput") || !strings.Contains(types, "contents: unknown;") {
		t.Errorf("Parcel's contents are no longer published as raw JSON:\n%s", types)
	}
}

// A union both directions carry whose case types its raw member as the
// union ends, in each form, at the case that form ends first: an answer's
// branch at its raw next, a request's at its leaf.
func TestGenerateArbitraries_EachFormEndsAtItsOwnCase(t *testing.T) {
	out := mustGen(t, arbformsReg(t).arbitrariesFile)
	for entry, first := range map[string]string{"Chainlet": "branch", `"Chainlet.request"`: "leaf"} {
		arb := letrecEntry(t, out, entry)
		_, capped, _ := strings.Cut(arb, "maxDepth: 5")
		if i := strings.Index(capped, `kind: fc.constant("`); i < 0 || !strings.HasPrefix(capped[i:], `kind: fc.constant("`+first+`"`) {
			t.Errorf("%s's capped draw does not start at its %s case:\n%s", entry, first, arb)
		}
	}
	if branch := letrecEntry(t, out, `"Chainlet.request"`); !strings.Contains(branch, `next: tie("Chainlet.request"),`) {
		t.Errorf("Chainlet's request branch does not tie its own request entry:\n%s", branch)
	}
}

// A request entry's key is no identifier, so a registered BoxInput keeps
// its own entry beside Box's request entry.
func TestGenerateArbitraries_RequestEntryTakesNoRegisteredName(t *testing.T) {
	r := arbformsReg(t)
	r.Types = append(r.Types, wiregen.TypeRef[arbforms.BoxInput]())
	out := mustGen(t, r.arbitrariesFile)
	for _, want := range []string{"  \"Box.request\": unknown;\n", "  BoxInput: BoxInput;\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("the model lacks %q:\n%s", want, out)
		}
	}
}

// With arbitraries on, Generate refuses a raw member a request draws whose
// case member wiregen cannot plan, naming the case, the member and why; with
// them off, it refuses nothing.
func TestGenerate_RefusesAnUndrawableCaseMember(t *testing.T) {
	reg := func(arbs bool) *testRegistry {
		r := newEndpointRegistry(t, httpwire.Endpoint{Name: "wraps.send", Method: "POST", Path: "/api/wraps/send", Request: typ[arbforms.Wrapped](), Response: typ[arbforms.Wrapped]()})
		r.Unions = []wiregen.Union{{Type: wiregen.TypeRef[arbforms.Wrapped](), Tag: "kind", Cases: map[string][]string{"anon": {"v"}, "loose": {"v"}}}}
		r.opts = append(r.opts, wiregen.WithArbitraries(arbs))
		return r
	}
	err := reg(true).generate(t.Context(), t.TempDir())
	for _, want := range []string{
		`union github.com/cplieger/go/wiregen/v3/testdata/arbforms.Wrapped: case "anon" member "v" has no request draw: its case struct struct {`,
		`is anonymous, which wiregen cannot read; declare a named case struct`,
		`case "loose" member "v" has no request draw: github.com/cplieger/go/wiregen/v3/testdata/arbforms.Unlisted is no type the registry lists or reaches; list it in Types`,
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Generate() error = %v, want %q", err, want)
		}
	}
	if err := reg(false).generate(t.Context(), t.TempDir()); err != nil {
		t.Errorf("Generate() without arbitraries = %v, want nil", err)
	}
}

// A case payload behind two pointers is the payload type, which a request
// may leave out.
func TestGenerate_DeepPayloadIsItsType(t *testing.T) {
	r := newTestRegistry()
	r.Types = []wiregen.Type{wiregen.TypeRef[arbforms.Deep]()}
	r.Unions = []wiregen.Union{{
		Type: wiregen.TypeRef[arbforms.Deep](), Tag: "kind", Payload: "payload",
		Cases: map[string][]string{"item": nil}, PayloadTypes: map[string]wiregen.Type{"item": wiregen.TypeRef[arbforms.Item]()},
	}}
	if types := mustGen(t, r.typesFile); !strings.Contains(types, "payload?: Item;") {
		t.Errorf("Deep's item case does not carry its Item payload:\n%s", types)
	}
}
