package wiregen_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/arbforms"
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
func TestGenerate_RefusesATypeWithNoFiniteValue(t *testing.T) {
	r := newTestRegistry()
	r.Types = []wiregen.Type{wiregen.TypeRef[arbforms.Dir]()}
	requireGenerateError(t, r, "testdata/arbforms.Dir: a field it requires holds no finite value")
	r = newEndpointRegistry(t, httpwire.Endpoint{Name: "loops.send", Method: "POST", Path: "/api/loops/send", Request: typ[arbforms.Loop](), Response: typ[arbforms.Loop]()})
	err := r.generate(t.Context(), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "testdata/arbforms.Loop in its request form: a field it requires holds no finite value") || strings.Count(err.Error(), "arbforms.Loop") != 1 {
		t.Errorf("Generate() error = %v, want Loop's request form refused alone", err)
	}
}
