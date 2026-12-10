package wiregen

import (
	"strings"
	"testing"

	"github.com/cplieger/go/wiregen/v3/testdata/basic"
)

// White-box (package wiregen) unit tests for the unexported emitters in
// emitters.go. Shared helpers and package-path constants live in
// wiregen_internal_test.go.

// TestGenerateTypes_enumSortOrder pins that enums are emitted in ascending
// TS-name order.
func TestGenerateTypes_enumSortOrder(t *testing.T) {
	r := &Registry{}
	r.Enums = []EnumRef{
		StringEnum[basic.Status](),
		StringEnum[basic.Priority](),
	}
	out := mustGen(t, r.typesFile)

	pi := strings.Index(out, "export type Priority")
	si := strings.Index(out, "export type Status")
	if pi < 0 || si < 0 {
		t.Fatalf("missing enum declarations; Priority@%d Status@%d\n%s", pi, si, out)
	}
	if pi >= si {
		t.Errorf("enum order: Priority@%d should precede Status@%d (ascending)", pi, si)
	}
}

// TestGenerateDecoders_emptyRegistryImports pins the no-types case: with an
// empty registry no decoder is declared, so the module imports nothing, not
// even the Decoder type a consumer's noUnusedLocals would refuse unread.
func TestGenerateDecoders_emptyRegistryImports(t *testing.T) {
	r := &Registry{}
	out := mustGen(t, r.decodersFile)

	checkNotContains(t, "import", out, "import")
	checkNotContains(t, "Decoder", out, "Decoder")
}

// TestEmitDecoder_structLiteralShape pins the out-literal shape in emitDecoder:
// a struct with no fields emits `= {};` (empty literal) while a struct with
// only optional fields emits the populated `= {\n  };` block.
func TestEmitDecoder_structLiteralShape(t *testing.T) {
	r := &Registry{}
	r.Types = []Type{
		{PkgPath: edgesPkg, Name: "EmptyStruct"},
		{PkgPath: edgesPkg, Name: "AllOptional"},
	}
	out := mustGen(t, r.decodersFile)

	checkContains(t, "empty-struct", out, "export const decodeEmptyStruct: Decoder<EmptyStruct> = (v) => {\n  asObject(v, \"$.empty_struct\");\n  return {};\n};")
	checkContains(t, "all-optional", out, "const out: AllOptional = {\n  };")
}

// TestEmitOptionalField_nonIdentWireNameUsesBracketRef pins the
// non-identifier branch of tsMemberRef (reached via emitOptionalField): an
// optional field whose JSON key is not a valid TS identifier assigns through
// bracket access (out["content-type"] = ...) so the generated decoder stays
// valid TypeScript.
func TestEmitOptionalField_nonIdentWireNameUsesBracketRef(t *testing.T) {
	r := mustGenerator(t, &Registry{})
	var w strings.Builder
	r.emitOptionalField(&w, &fieldInfo{WireName: "content-type", TSType: tsString, Kind: kindString, Omittable: true}, "$.x", newUsedIdents())
	out := w.String()
	checkContains(t, "opt-nonident", out, `const $v = own(o, "content-type");`)
	checkContains(t, "opt-nonident", out, `if ($v !== undefined && $v !== null) out["content-type"] = reqStr(o, "content-type", "$.x");`)
}
