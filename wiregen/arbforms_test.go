package wiregen_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/arbforms"
	"github.com/cplieger/go/wiregen/v3/testdata/unions"
)

// arbformsUnions declares arbforms' unions.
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
		`tags: fc.option(fc.array(fc.string(), `,
		`shared: tie("SharedInput"),`,
		`at: fc.date({ min: new globalThis.Date("0000-01-01T00:00:00.000Z"), max: new globalThis.Date("9999-12-31T23:59:59.999Z"), noInvalidDate: true }).map((d) => d.toISOString()),`,
		`{ requiredKeys: ["labels", "files", "shared", "limit", "at"] }`,
	} {
		if !strings.Contains(create, want) {
			t.Errorf("Create's arbitrary lacks %q:\n%s", want, create)
		}
	}
	if shared := letrecEntry(t, out, "SharedInput"); !strings.Contains(shared, "{ requiredKeys: [] }") || strings.Contains(shared, "nil: null") {
		t.Errorf("SharedInput's arbitrary does not leave hint out, never null:\n%s", shared)
	}
	if shared := letrecEntry(t, out, "Shared"); !strings.Contains(shared, `hint: fc.option(fc.string(), { nil: null }),`) || !strings.Contains(shared, `{ requiredKeys: ["hint"] }`) {
		t.Errorf("Shared's arbitrary does not draw its answer form:\n%s", shared)
	}
	if node := letrecEntry(t, out, "NodeInput"); !strings.Contains(node, `next: tie("NodeInput"),`) || strings.Contains(node, "nil: null") {
		t.Errorf("NodeInput's arbitrary does not tie its own form, never null:\n%s", node)
	}
	if chain := letrecEntry(t, out, "Chain"); !strings.Contains(chain, `head: tie("NodeInput"),`) {
		t.Errorf("Chain's arbitrary does not tie NodeInput:\n%s", chain)
	}
	if event := letrecEntry(t, out, "EventInput"); !strings.Contains(event, `shared: tie("SharedInput"),`) {
		t.Errorf("EventInput's hint case does not tie SharedInput:\n%s", event)
	}
	if event := letrecEntry(t, out, "Event"); !strings.Contains(event, `shared: tie("Shared"),`) {
		t.Errorf("Event's hint case does not tie Shared:\n%s", event)
	}
	for _, input := range []string{"EventInput", "NodeInput", "SharedInput"} {
		if !strings.Contains(out, "  "+input+": "+input+";\n") {
			t.Errorf("the letrec model has no %s entry", input)
		}
		if strings.Contains(out, "export const arb"+input) {
			t.Errorf("arb%s is exported", input)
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

// A type every value of which holds a counted list of itself has no finite
// value, so Generate refuses it, naming it, and its request form when only
// that form has none.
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
	r = newEndpointRegistry(t, httpwire.Endpoint{Name: "knots.send", Method: "POST", Path: "/api/knots/send", Request: typ[arbforms.Knot](), Response: typ[arbforms.Item]()})
	r.Unions = []wiregen.Union{{
		Type: wiregen.TypeRef[arbforms.Knot](), Tag: "kind", Payload: "payload",
		Cases:        map[string][]string{"knot": nil},
		PayloadTypes: map[string]wiregen.Type{"knot": wiregen.TypeRef[arbforms.Knot]()},
	}}
	requireGenerateError(t, r, "union github.com/cplieger/go/wiregen/v3/testdata/arbforms.Knot in its request form: every case requires a field no finite value fills (Knot.payload holds Knot)")
}

// A type whose request draws differ where its declaration does not gets a
// model entry of its own: Note's raw pointer member draws null in an
// answer, never in a request, under the one TS declaration Note.
func TestGenerateArbitraries_RequestDrawsApartFromOneDeclaration(t *testing.T) {
	r := arbformsReg(t)
	out := mustGen(t, r.arbitrariesFile)
	if !strings.Contains(out, "  NoteInput: Note;\n") {
		t.Errorf("the model has no NoteInput entry typed Note:\n%s", out)
	}
	if note := letrecEntry(t, out, "Note"); !strings.Contains(note, "extra: fc.jsonValue(),") {
		t.Errorf("Note's answer entry does not draw any JSON value:\n%s", note)
	}
	if note := letrecEntry(t, out, "NoteInput"); !strings.Contains(note, "extra: fc.jsonValue().filter((v) => v !== null),") {
		t.Errorf("NoteInput's entry draws a null extra:\n%s", note)
	}
	if batch := letrecEntry(t, out, "NoteBatch"); !strings.Contains(batch, `tie("NoteInput")`) {
		t.Errorf("NoteBatch does not tie NoteInput:\n%s", batch)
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
		`label: fc.string().map((v) => globalThis.JSON.stringify(v)),`,
		`mode: arbMode.map((v) => globalThis.JSON.stringify(v)),`,
		`count: fc.bigInt({ min: globalThis.BigInt("-9223372036854775808"), max: globalThis.BigInt("9223372036854775807") }).map(globalThis.String),`,
	} {
		if !strings.Contains(reading, want) {
			t.Errorf("Reading's arbitrary lacks %q:\n%s", want, reading)
		}
	}
}

// A text map key draws its domain, an enum's members or a string within
// its Bytes, and a set's draw stays within its members; a set whose Count
// exceeds its members is refused.
func TestGenerateArbitraries_KeysAndSetsDrawTheirDomain(t *testing.T) {
	tally := letrecEntry(t, mustGen(t, arbformsReg(t).arbitrariesFile), "Tally")
	for _, want := range []string{
		`votes: fc.option(fc.dictionary(arbMode, `,
		`notes: fc.option(fc.dictionary(fc.string({ minLength: 1, maxLength: 16 }).filter((s) => { const n = new globalThis.TextEncoder().encode(s).length; return n >= 1 && n <= 16; }), `,
		`flags: fc.uniqueArray(fc.boolean(), { minLength: 1, maxLength: 2, size: "small", depthIdentifier: "wiregen" }),`,
	} {
		if !strings.Contains(tally, want) {
			t.Errorf("Tally's arbitrary lacks %q:\n%s", want, tally)
		}
	}
	r := newTestRegistry()
	r.Types = []wiregen.Type{wiregen.TypeRef[arbforms.Triple]()}
	requireGenerateError(t, r, "testdata/arbforms.Bools3 declares Count of at least 3 items over a set whose members take 2 values, so no value fills it")
}

// A union case holds present a field promoted through the embedded pointer
// a field it requires holds non-nil: Crate's packed case writes its items.
func TestGenerate_RequiredFieldHoldsItsEmbedsFieldsPresent(t *testing.T) {
	r := newTestRegistry()
	r.Types = []wiregen.Type{wiregen.TypeRef[arbforms.Crate]()}
	r.Unions = []wiregen.Union{{
		Type: wiregen.TypeRef[arbforms.Crate](), Tag: "kind",
		Cases:    map[string][]string{"packed": {"label", "items"}},
		Required: map[string][]string{"packed": {"label"}},
	}}
	if types, want := mustGen(t, r.typesFile), "      label: string;\n      items: string[];\n"; !strings.Contains(types, want) {
		t.Errorf("Crate's packed case does not send its items: want %q in\n%s", want, types)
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

func TestGenerate_RefusesATypeWithNoFiniteValue(t *testing.T) {
	r := newTestRegistry()
	r.Types = []wiregen.Type{wiregen.TypeRef[arbforms.Dir]()}
	requireGenerateError(t, r, "testdata/arbforms.Dir: a field it requires holds no finite value (Dir.subs[] holds Dir)")
	r = newEndpointRegistry(t, httpwire.Endpoint{Name: "loops.send", Method: "POST", Path: "/api/loops/send", Request: typ[arbforms.Loop](), Response: typ[arbforms.Loop]()})
	err := r.generate(t.Context(), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "testdata/arbforms.Loop in its request form: a field it requires holds no finite value (Loop.next holds Loop)") || strings.Count(err.Error(), "arbforms.Loop") != 1 {
		t.Errorf("Generate() error = %v, want Loop's request form refused alone", err)
	}
}
