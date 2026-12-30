package wiregen_test

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/basic"
	"github.com/cplieger/go/wiregen/v3/testdata/edges"
	"github.com/cplieger/go/wiregen/v3/testdata/integers"
)

// Tests for decoder emission: the primitive validators chosen per field, the
// empty / all-optional struct shapes, and the absence of an empty `import type {}` line.

func TestAllKindsDecoders(t *testing.T) {
	r := edgesReg(wiregen.TypeRef[edges.AllKinds]())
	dec := mustGen(t, r.decodersFile)
	if !strings.Contains(dec, "reqBool(o, \"bool\"") {
		t.Errorf("missing reqBool, got:\n%s", dec)
	}
	if !strings.Contains(dec, "reqNum(o, \"int\"") {
		t.Errorf("missing reqNum, got:\n%s", dec)
	}
	if !strings.Contains(dec, "reqStr(o, \"string\"") {
		t.Errorf("missing reqStr, got:\n%s", dec)
	}
}

func TestAllOptionalFieldsDecoder(t *testing.T) {
	r := edgesReg(wiregen.TypeRef[edges.AllOptional]())
	dec := mustGen(t, r.decodersFile)
	if !strings.Contains(dec, "const out: AllOptional = {") {
		t.Errorf("expected empty required block, got:\n%s", dec)
	}
}

func TestEmptyStructDecoder(t *testing.T) {
	r := edgesReg(wiregen.TypeRef[edges.EmptyStruct]())
	dec := mustGen(t, r.decodersFile)
	if !strings.Contains(dec, "decodeEmptyStruct") {
		t.Errorf("empty struct should still get a decoder, got:\n%s", dec)
	}
	// It checks the value is an object and binds nothing it would not read.
	if !strings.Contains(dec, "  asObject(v, \"$.empty_struct\");\n  return {};") || strings.Contains(dec, "const o =") {
		t.Errorf("decoder should check for an object and return {}, got:\n%s", dec)
	}
}

func TestNoEmptyTypeImport(t *testing.T) {
	r := newTestRegistry()
	r.Types = []wiregen.Type{wiregen.TypeRef[basic.HasBytes]()}
	dec := mustGen(t, r.decodersFile)
	// HasBytes references no other registered type, so type imports are empty —
	// the import block must be omitted, not emitted as `import type {}`.
	if strings.Contains(dec, "import type {  }") || strings.Contains(dec, "import type {}") {
		t.Errorf("should not emit empty type imports, got:\n%s", dec)
	}
}

// TestDecoders_OptionalEnumUsesReqOneOf pins the optional-enum branch of
// emitOptionalField: an optional enum field decodes via a guarded reqOneOf
// call against the enum value array, never a primitive helper.
func TestDecoders_OptionalEnumUsesReqOneOf(t *testing.T) {
	r := edgesReg(wiregen.TypeRef[edges.HasOptEnum]())
	r.Enums = []wiregen.EnumRef{wiregen.StringEnum[edges.MyEnum]()}
	dec := mustGen(t, r.decodersFile)
	if !strings.Contains(dec, `if ($v !== undefined && $v !== null) out.status = reqOneOf(o, "status", MY_ENUMS,`) {
		t.Errorf("optional enum field should decode with guarded reqOneOf, got:\n%s", dec)
	}
}

// TestDecoders_OptionalByteSliceIsGuardedString pins the optional []byte branch
// of emitOptionalField: a *[]byte field keeps the []byte-as-string mapping
// into the optional path, decoding via reqStr under the presence guard, which
// already read null as absent, and never decodeArray.
func TestDecoders_OptionalByteSliceIsGuardedString(t *testing.T) {
	r := edgesReg(wiregen.TypeRef[edges.OptionalByteSlice]())
	dec := mustGen(t, r.decodersFile)
	if !strings.Contains(dec, `if ($v !== undefined && $v !== null) out.data = reqStr(o, "data",`) {
		t.Errorf("optional *[]byte should decode as a string, got:\n%s", dec)
	}
	if strings.Contains(dec, `decodeArray(own(o, "data")`) {
		t.Errorf("optional *[]byte must not decode as an array, got:\n%s", dec)
	}
}

// TestDecoders_UncoveredEmitBranches pins the decoder-emission branches the
// existing suite leaves uncovered (emitOptionalField + elemDecoderExpr): an
// optional json:",string" field (reqStr under the guard), a number-typed collection element
// (typeof-number guard), and a nested-collection element (identity cast). Each
// asserts the exact emitted decoder expression so a regression in that branch
// is caught.
func TestDecoders_UncoveredEmitBranches(t *testing.T) {
	lo, hi := int64(math.MinInt32), int64(math.MaxInt32)
	cases := []struct {
		name  string
		types []wiregen.Type
		wants []string
	}{
		{
			name:  "optional json-string field decodes as the text of a JSON string under the guard",
			types: []wiregen.Type{wiregen.TypeRef[edges.ManyOptions]()},
			wants: []string{
				`const $v = own(o, "a");`,
				`if ($v !== undefined && $v !== null) out.a = checkPattern(reqStr(o, "a", "$.many_options"), "^\"(?:`,
				`)*\"$", "$.many_options.a");`,
			},
		},
		{
			name:  "pointer collection element keeps null and typeof-guards the rest",
			types: []wiregen.Type{wiregen.TypeRef[edges.MapOfPtrs]()},
			wants: []string{`decodeRecord(own(o, "scores"), (v) => v === null ? null : ((v) => checkRange(((v) => { if (typeof v !== "number" || !globalThis.Number.isFinite(v)) throw new globalThis.TypeError("expected number"); return v as number; })(v), ` + itoa(lo) + `, ` + itoa(hi) + `, "$.map_of_ptrs.scores"))(v), "$.map_of_ptrs.scores")`},
		},
		{
			name:  "nested collection element recurses with per-level validation",
			types: []wiregen.Type{wiregen.TypeRef[edges.SliceOfSlice]()},
			wants: []string{`decodeArray(own(o, "matrix"), (v) => v === null ? [] : decodeArray(v, (v) => { if (typeof v !== "string") throw new globalThis.TypeError("expected string"); return v as string; }, "$.slice_of_slice.matrix"), "$.slice_of_slice.matrix")`},
		},
		{
			name:  "map element inside a slice accepts null as the empty record",
			types: []wiregen.Type{wiregen.TypeRef[edges.SliceOfMap]()},
			wants: []string{`decodeArray(own(o, "items"), (v) => v === null ? {} : decodeRecord(v, (v) => { if (typeof v !== "string") throw new globalThis.TypeError("expected string"); return v as string; }, "$.slice_of_map.items"), "$.slice_of_map.items")`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dec := mustGen(t, edgesReg(tc.types...).decodersFile)
			for _, want := range tc.wants {
				if !strings.Contains(dec, want) {
					t.Errorf("decoder missing %q\n--- output ---\n%s", want, dec)
				}
			}
		})
	}
}

// TestDecoders_NullHandling pins the JSON-null decode contract: a required
// slice/map accepts null as empty (encoding/json marshals a nil non-omitempty
// slice/map to null), an optional field treats present-null as absent, and a
// required json.RawMessage is checked present and keeps null as data
// (docs/type-mapping.md "Null and presence").
func TestDecoders_NullHandling(t *testing.T) {
	dec := mustGen(t, edgesReg(wiregen.TypeRef[edges.AllKinds]()).decodersFile)
	wants := []string{
		// required slice: null -> empty array
		`slice: own(o, "slice") === null ? [] : decodeArray(own(o, "slice"),`,
		// required []byte (base64 string on the wire; nil marshals null): null -> ""
		`bytes: own(o, "bytes") === null ? "" : reqStr(o, "bytes", "$.all_kinds"),`,
		// required map (no omitempty — maps keep source optionality): null -> {}
		`map: own(o, "map") === null ? {} : decodeRecord(own(o, "map"),`,
		// a required json.RawMessage is refused absent and keeps null as data
		`raw: reqRaw(o, "raw", "$.all_kinds"),`,
	}
	for _, want := range wants {
		if !strings.Contains(dec, want) {
			t.Errorf("AllKinds decoder missing %q\n--- output ---\n%s", want, dec)
		}
	}

	dec = mustGen(t, edgesReg(wiregen.TypeRef[edges.NestedOptPtr](), wiregen.TypeRef[edges.Inner]()).decodersFile)
	if want := `if ($v !== undefined && $v !== null) out.inner = decodeInner(own(o, "inner"));`; !strings.Contains(dec, want) {
		t.Errorf("optional struct decoder missing null-skipping guard %q\n--- output ---\n%s", want, dec)
	}

	dec = mustGen(t, edgesReg(wiregen.TypeRef[edges.AllOptional]()).decodersFile)
	if want := `if ($v !== undefined && $v !== null) out.a = reqStr(o, "a", "$.all_optional");`; !strings.Contains(dec, want) {
		t.Errorf("optional primitive decoder missing the presence guard %q\n--- output ---\n%s", want, dec)
	}
}

// TestDecoders_OptionalPassthroughKeepsNull: an optional json.RawMessage field
// passes a present null through as data, like its required
// form, while every other optional field reads null as absent.
func TestDecoders_OptionalPassthroughKeepsNull(t *testing.T) {
	r := newTestRegistry()
	r.Types = []wiregen.Type{wiregen.TypeRef[basic.HasOptionalPassthrough]()}
	dec := mustGen(t, r.decodersFile)
	for _, want := range []string{
		`if ($v !== undefined) out.raw = own(o, "raw");`,
	} {
		if !strings.Contains(dec, want) {
			t.Errorf("HasOptionalPassthrough decoder missing %q\n--- output ---\n%s", want, dec)
		}
	}
	if strings.Contains(dec, "!== null") {
		t.Errorf("optional pass-through fields must keep null as data, got:\n%s", dec)
	}
}

const integersPkg = "github.com/cplieger/go/wiregen/v3/testdata/integers"

// Each integer decodes only as an integer within its declared Range, else
// its Go kind's range (https://go.dev/ref/spec#Numeric_types), and the
// schema states the same bounds; each Range here lies within JavaScript's
// safe integers (ECMA-262 Number.MAX_SAFE_INTEGER), as TestWideIntegers
// requires.
func TestIntegerDecoders(t *testing.T) {
	r := newTestRegistry()
	r.Types = []wiregen.Type{wiregen.TypeRef[integers.Counts](), wiregen.TypeRef[integers.Inner]()}
	r.OpenAPI = wiregen.OpenAPIInfo{Title: "t"}
	const safe = "9007199254740991"
	lo, hi := int64(math.MinInt32), int64(math.MaxInt32)
	t.Run("schema", func(t *testing.T) {
		counts := component(t, mustGen(t, r.openapiFile), "Counts")
		for name, want := range map[string]string{
			"i":      `{"maximum":` + itoa(hi) + `,"minimum":` + itoa(lo) + `,"type":"integer"}`,
			"i64":    `{"maximum":` + safe + `,"minimum":-` + safe + `,"type":"integer"}`,
			"u32":    `{"maximum":4294967295,"minimum":0,"type":"integer"}`,
			"i8":     `{"maximum":127,"minimum":-128,"type":"integer"}`,
			"u8":     `{"maximum":255,"minimum":0,"type":"integer"}`,
			"small":  `{"maximum":3,"minimum":-3,"type":"integer"}`,
			"f":      `{"type":"number"}`,
			"list":   `{"items":{"maximum":` + safe + `,"minimum":-` + safe + `,"type":"integer"},"type":["array","null"]}`,
			"values": `{"additionalProperties":{"maximum":255,"minimum":0,"type":"integer"},"type":["object","null"]}`,
		} {
			if got := prop(t, counts, name); got != want {
				t.Errorf("%s schema = %s, want %s", name, got, want)
			}
		}
		if got := prop(t, component(t, mustGen(t, r.openapiFile), "Inner"), "n"); got != `{"maximum":2147483647,"minimum":-2147483648,"type":"integer"}` {
			t.Errorf("inner n schema = %s", got)
		}
	})
	t.Run("decoder", func(t *testing.T) {
		base := map[string]any{
			"values": map[string]any{"a": 1}, "inner": map[string]any{"n": 1}, "list": []any{1},
			"i": 1, "i64": 1, "u32": 1, "f": 1.5, "i8": 1, "u8": 1, "small": 1,
		}
		with := func(key, raw string) string {
			b, err := json.Marshal(base)
			if err != nil {
				t.Fatal(err)
			}
			m := map[string]json.RawMessage{}
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatal(err)
			}
			m[key] = json.RawMessage(raw)
			out, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			return string(out)
		}
		cases := []struct{ name, body, want string }{
			{"base", with("i", "1"), "ok"},
			{"int fraction", with("i", "1.5"), "$.counts.i: expected an integer from " + itoa(lo) + " to " + itoa(hi)},
			{"int at its top", with("i", itoa(hi)), "ok"},
			{"int past its top", with("i", itoa(hi+1)), "$.counts.i: expected an integer from " + itoa(lo)},
			{"int64 at 2^53-1", with("i64", safe), "ok"},
			{"int64 at -(2^53-1)", with("i64", "-"+safe), "ok"},
			{"int64 at 2^53", with("i64", "9007199254740992"), "$.counts.i64: expected an integer"},
			{"int64 at -2^53", with("i64", "-9007199254740992"), "$.counts.i64: expected an integer"},
			{"uint32 below zero", with("u32", "-1"), "$.counts.u32: expected an integer from 0 to 4294967295"},
			{"uint32 at its top", with("u32", "4294967295"), "ok"},
			{"uint8 at 255", with("u8", "255"), "ok"},
			{"uint8 at 256", with("u8", "256"), "expected an integer from 0 to 255"},
			{"int8 at -128", with("i8", "-128"), "ok"},
			{"int8 at -129", with("i8", "-129"), "expected an integer from -128 to 127"},
			{"Range at 3", with("small", "3"), "ok"},
			{"Range at 4", with("small", "4"), "expected an integer from -3 to 3"},
			{"Range at -4", with("small", "-4"), "expected an integer from -3 to 3"},
			{"float fraction", with("f", "2.25"), "ok"},
			{"nested at int32 max", with("inner", `{"n":2147483647}`), "ok"},
			{"nested past int32 max", with("inner", `{"n":2147483648}`), "expected an integer from -2147483648 to 2147483647"},
			{"element at 2^53-1", with("list", "["+safe+"]"), "ok"},
			{"element at 2^53", with("list", "[9007199254740992]"), "expected an integer"},
			{"element fraction", with("list", "[0.5]"), "expected an integer"},
			{"map value at 255", with("values", `{"a":255}`), "ok"},
			{"map value at 256", with("values", `{"a":256}`), "expected an integer from 0 to 255"},
		}
		bodies := make([]string, 0, len(cases))
		for _, c := range cases {
			bodies = append(bodies, c.body)
		}
		got := decodeVerdicts(t, r, "decodeCounts", bodies)
		for i, c := range cases {
			if ok := c.want == "ok"; ok && got[i] != "ok" || !ok && !strings.Contains(got[i], c.want) {
				t.Errorf("%s: verdict %q, want %q", c.name, got[i], c.want)
			}
		}
	})
}

// A Range no value of its kind meets is refused, as no value could decode,
// and so is one past the safe integers, and one on an unsigned type, which
// httpwire's Derive refuses on every table type.
func TestIntegerRangeOutsideKind(t *testing.T) {
	r := newTestRegistry()
	r.Types = []wiregen.Type{wiregen.TypeRef[integers.Outside]()}
	_, err := r.typesFile(t.Context())
	if err == nil {
		t.Fatal("Generate accepted an unsatisfiable Range")
	}
	for _, want := range []string{
		integersPkg + ".Outside.U: can pass ±(2^53 - 1)",
		integersPkg + ".Outside.N: " + integersPkg + ".Narrow Range 300 to 400 is not within -128 to 127",
		integersPkg + ".Outside.US: " + integersPkg + ".USafe declares Range, which only a signed integer type takes",
		integersPkg + ".Outside.UN: " + integersPkg + ".UNegative declares Range, which only a signed integer type takes",
		integersPkg + ".Outside.M: " + integersPkg + ".Misfit declares Bytes, which only a value crossing as text takes; it crosses as a number here",
		integersPkg + ".Outside.M: " + integersPkg + ".Misfit declares Count, which only a value crossing as a list takes; it crosses as a number here",
		integersPkg + ".Outside.M: " + integersPkg + ".Misfit Range 1 to 1000 is not within -128 to 127",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not contain %q:\n%v", want, err)
		}
	}
	if strings.Contains(err.Error(), "UNegative Range") {
		t.Errorf("error checks a refused Range against the kind's range:\n%v", err)
	}
}

// TestFloatElements: JSON.parse reads 1e400 as Infinity, which no Go float
// holds and encoding/json refuses, so a float element of a slice or map is
// refused as a float field is.
func TestFloatElements(t *testing.T) {
	r := newTestRegistry()
	r.Types = []wiregen.Type{wiregen.TypeRef[integers.Floats]()}
	cases := []struct{ name, body, want string }{
		{"finite", `{"list":[1.5],"values":{"a":-2}}`, "ok"},
		{"list Infinity", `{"list":[1e400],"values":{}}`, "$.floats.list[0]: expected number"},
		{"list -Infinity", `{"list":[-1e400],"values":{}}`, "$.floats.list[0]: expected number"},
		{"map Infinity", `{"list":[],"values":{"a":1e400}}`, "expected number"},
	}
	bodies := make([]string, 0, len(cases))
	for _, c := range cases {
		bodies = append(bodies, c.body)
	}
	got := decodeVerdicts(t, r, "decodeFloats", bodies)
	for i, c := range cases {
		if ok := c.want == "ok"; ok && got[i] != "ok" || !ok && !strings.Contains(got[i], c.want) {
			t.Errorf("%s: verdict %q, want %q", c.name, got[i], c.want)
		}
	}
}

// TestMachineIntegerWidth: int, uint and uintptr are 32 or 64 bits by
// target (https://go.dev/ref/spec#Numeric_types), so their range comes from
// the GOARCH the packages load under; at 64 bits it passes JavaScript's safe
// integers, which then are its limits.
func TestMachineIntegerWidth(t *testing.T) {
	machine := func() *testRegistry {
		r := newTestRegistry()
		r.Types = []wiregen.Type{wiregen.TypeRef[integers.Machine]()}
		r.OpenAPI = wiregen.OpenAPIInfo{Title: "t"}
		return r
	}
	t.Run("386", func(t *testing.T) {
		t.Setenv("GOARCH", "386")
		const i, u = `{"maximum":2147483647,"minimum":-2147483648,"type":"integer"}`, `{"maximum":4294967295,"minimum":0,"type":"integer"}`
		r := machine()
		schema := component(t, mustGen(t, r.openapiFile), "Machine")
		if got := prop(t, schema, "i"); got != i {
			t.Errorf("i schema = %s, want %s", got, i)
		}
		for _, name := range []string{"u", "p"} {
			if got := prop(t, schema, name); got != u {
				t.Errorf("%s schema = %s, want %s", name, got, u)
			}
		}
		got := decodeVerdicts(t, r, "decodeMachine", []string{`{"i":2147483647,"u":4294967295,"p":4294967295}`, `{"i":2147483648,"u":0,"p":0}`, `{"i":0,"u":0,"p":4294967296}`})
		if got[0] != "ok" || !strings.Contains(got[1], "expected an integer from -2147483648 to 2147483647") || !strings.Contains(got[2], "$.machine.p: expected an integer from 0 to 4294967295") {
			t.Errorf("verdicts = %q, want ok, then the int32 and uint32 range refusals", got)
		}
	})
	t.Run("amd64", func(t *testing.T) {
		t.Setenv("GOARCH", "amd64")
		r := machine()
		schema, arbs := component(t, mustGen(t, r.openapiFile), "Machine"), mustGen(t, r.arbitrariesFile)
		for _, want := range []struct{ name, least, schema string }{
			{"i", "-9007199254740991", wholeSchema}, {"u", "0", wholeUnsigned}, {"p", "0", wholeUnsigned},
		} {
			if got := prop(t, schema, want.name); got != want.schema {
				t.Errorf("%s schema = %s, want %s", want.name, got, want.schema)
			}
			if draw := want.name + ": fc.integer({ min: " + want.least + ", max: 9007199254740991 }),"; !strings.Contains(arbs, draw) {
				t.Errorf("the arbitraries have no %q", draw)
			}
		}
		got := decodeVerdicts(t, r, "decodeMachine", []string{
			`{"i":-9007199254740991,"u":9007199254740991,"p":0}`, `{"i":-9007199254740992,"u":0,"p":0}`, `{"i":0,"u":9007199254740992,"p":0}`,
		})
		if got[0] != "ok" || !strings.Contains(got[1], "$.machine.i: expected an integer from -9007199254740991 to 9007199254740991") || !strings.Contains(got[2], "$.machine.u: expected an integer from 0 to 9007199254740991") {
			t.Errorf("verdicts = %q, want ok, then a refusal of i and of u", got)
		}
	})
}

// TestEnvelopeRangeDecoder holds the table's generated decodeEnvelope to
// httpwire's EnvelopeRange: each range httpwire writes decodes member for
// member into the value httpwire's own DecodeEnvelope reads, and a unit
// outside errcode's RangeUnit is refused by both.
func TestEnvelopeRangeDecoder(t *testing.T) {
	lo, hi, days := int64(2), int64(8), int64(400)
	written := []httpwire.EnvelopeField{
		{Path: "tags", Code: errcode.FieldRange, Message: "m", Range: &httpwire.EnvelopeRange{Min: new(int64(1)), Max: &hi, Of: errcode.RangeItems}},
		{Path: "days", Code: errcode.FieldRange, Message: "m", Range: &httpwire.EnvelopeRange{Min: new(int64(1)), Max: &days, Of: errcode.RangeValue}},
		{Path: "name", Code: errcode.FieldRange, Message: "m", Range: &httpwire.EnvelopeRange{Min: &lo, Of: errcode.RangeBytes}},
		{Path: "title", Code: errcode.FieldRequired, Message: "m"},
	}
	env := httpwire.Envelope{Code: "invalid_input", Message: "m", Remediation: "r", RequestID: "req-1", Fields: written}
	body, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	want, err := httpwire.DecodeEnvelope(body)
	if err != nil {
		t.Fatalf("httpwire refused its own envelope: %v", err)
	}
	badUnit := strings.Replace(string(body), `"of":"items"`, `"of":"furlongs"`, 1)
	if _, err := httpwire.DecodeEnvelope([]byte(badUnit)); err == nil {
		t.Fatal("httpwire accepted the unit furlongs; the refusal case below has no source")
	}
	got := decodeResults(t, tableRegistry(t, derivedTable(t)), "decodeEnvelope", []string{string(body), badUnit})
	var decoded httpwire.Envelope
	if err := json.Unmarshal([]byte(got[0]), &decoded); err != nil {
		t.Fatalf("decodeEnvelope answered %q: %v", got[0], err)
	}
	if !reflect.DeepEqual(decoded.Fields, want.Fields) {
		t.Errorf("decoded fields = %s, want httpwire's %s", got[0], body)
	}
	if !strings.Contains(got[1], "$.envelope_range.of: expected one of value|characters|bytes|items") {
		t.Errorf("decodeEnvelope of the unit furlongs = %q, want the of refusal", got[1])
	}
}

// Decoders read answers, so a type only a request carries has none, while
// a type an answer carries, the error envelope among them, has one.
func TestDecoders_onlyForAnswers(t *testing.T) {
	out := mustGen(t, fullReg(t).decodersFile)
	for name, want := range map[string]bool{
		"decodeCreate": false, "decodeRetime": false, "decodeDetail": true, "decodeShared": true, "decodeEnvelope": true,
	} {
		if got := strings.Contains(out, "export const "+name+":"); got != want {
			t.Errorf("%s emitted %v, want %v", name, got, want)
		}
	}
}
