package wiregen_test

import (
	"strings"
	"testing"

	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/crossref"
)

func crossrefRegistry() *testRegistry {
	r := newTestRegistry()
	r.Types = []wiregen.Type{
		wiregen.TypeRef[crossref.Container](),
		wiregen.TypeRef[crossref.Item](),
		wiregen.TypeRef[crossref.Alpha](),
		wiregen.TypeRef[crossref.Beta](),
	}
	r.Enums = []wiregen.EnumRef{wiregen.StringEnum[crossref.Status]()}
	return r
}

// Regression: slice/map elements that are registered structs or enums must
// resolve to the element decoder, not the identity cast. The bug keyed the
// element lookup by full importpath.Type while r.typeNames/r.enums are keyed by
// short name, so every []Struct / map[string]Struct / []Enum silently emitted
// `(v) => v as unknown`.
func TestDecoders_SliceMapElementCrossRef(t *testing.T) {
	out := mustGen(t, crossrefRegistry().decodersFile)
	if strings.Contains(out, wiregenIdentityCast) {
		t.Errorf("identity cast leaked into element decoders:\n%s", out)
	}
	for _, want := range []string{
		`decodeArray(own(o, "items"), decodeItem,`,
		`decodeRecord(own(o, "by_key"), decodeItem,`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing element decoder %q in:\n%s", want, out)
		}
	}
}

const wiregenIdentityCast = "(v) => v as unknown"

// Regression: each field's JSDoc must come from its own struct, not the first
// same-named field declared earlier in the package.
func TestTypes_RecurringFieldDocScoped(t *testing.T) {
	out := mustGen(t, crossrefRegistry().typesFile)
	for _, want := range []string{"AlphaPathDoc marks alpha", "BetaPathDoc marks beta"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing per-struct field doc %q (cross-contaminated?) in:\n%s", want, out)
		}
	}
}

// A field promoted from an unregistered package keeps its doc: the engine
// reads that package's syntax, so a load that type-checks it from export data
// alone drops the doc.
func TestTypes_PromotedFieldDocFromAnotherPackage(t *testing.T) {
	r := newTestRegistry()
	r.Types = []wiregen.Type{wiregen.TypeRef[crossref.Wrapped]()}
	out := mustGen(t, r.typesFile)
	if !strings.Contains(out, "BaseNoteDoc marks the embedded note") {
		t.Errorf("promoted field doc missing in:\n%s", out)
	}
}
