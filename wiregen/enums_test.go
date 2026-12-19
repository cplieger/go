package wiregen_test

import (
	"strings"
	"testing"

	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/clash"
	"github.com/cplieger/go/wiregen/v3/testdata/enums"
	"github.com/cplieger/go/wiregen/v3/testdata/enums/a"
	"github.com/cplieger/go/wiregen/v3/testdata/enums/b"
	"github.com/cplieger/go/wiregen/v3/testdata/enums/owner"
	peer "github.com/cplieger/go/wiregen/v3/testdata/enums/peer.v1"
)

const enumsPkg = "github.com/cplieger/go/wiregen/v3/testdata/enums"

func enumsReg(refs []wiregen.EnumRef, types ...wiregen.Type) *testRegistry {
	r := newTestRegistry()
	r.Types = types
	r.Enums = refs
	return r
}

func TestRequiredEnumWithUnnamedZero(t *testing.T) {
	r := enumsReg([]wiregen.EnumRef{wiregen.TextEnum[enums.Level]()}, wiregen.TypeRef[enums.Job]())
	types := mustGen(t, r.typesFile)
	for _, want := range []string{`export type Level = "low" | "high";`, "level: Level;"} {
		if !strings.Contains(types, want) {
			t.Errorf("types missing %q:\n%s", want, types)
		}
	}
	dec := mustGen(t, r.decodersFile)
	for _, want := range []string{`const LEVELS = ["low", "high"] as const;`, `level: reqOneOf(o, "level", LEVELS, "$.job"),`} {
		if !strings.Contains(dec, want) {
			t.Errorf("decoders missing %q:\n%s", want, dec)
		}
	}
	r.OpenAPI = wiregen.OpenAPIInfo{Title: "t", Version: "0"}
	doc := mustGen(t, r.openapiFile)
	if got := mustJSON(t, component(t, doc, "Level")); got != `{"enum":["low","high"],"type":"string"}` {
		t.Errorf("Level component = %s, want exactly the named members", got)
	}
	if got := prop(t, component(t, doc, "Job"), "level"); got != `{"$ref":"#/components/schemas/Level"}` {
		t.Errorf("Job.level = %s", got)
	}
}

// An instantiation of a generic enum resolves through its origin, as the
// binder reads its Values.
func TestAGenericEnumGenerates(t *testing.T) {
	r := enumsReg([]wiregen.EnumRef{wiregen.StringEnum[enums.Code[int]]()}, wiregen.TypeRef[enums.Coded]())
	types := mustGen(t, r.typesFile)
	for _, want := range []string{`export type Code_int = "a" | "b";`, "c: Code_int;"} {
		if !strings.Contains(types, want) {
			t.Errorf("types missing %q:\n%s", want, types)
		}
	}
	dec := mustGen(t, r.decodersFile)
	if want := `const CODE_INTS = ["a", "b"] as const;`; !strings.Contains(dec, want) {
		t.Errorf("decoders missing %q:\n%s", want, dec)
	}
}

// A generic enum's type argument may come from a package only the enum
// names, which is loaded for it, and from an import path whose last
// element has a dot, which reflect spells %2e: the enum is keyed as the
// fields that name it are.
func TestAGenericEnumOfAnotherPackagesArgument(t *testing.T) {
	ref := wiregen.StringEnum[enums.Code[peer.Peer]]()
	t.Run("loaded through the enum alone", func(t *testing.T) {
		types := mustGen(t, enumsReg([]wiregen.EnumRef{ref, wiregen.StringEnum[enums.Code[int]]()}, wiregen.TypeRef[enums.Coded]()).typesFile)
		if want := `export type Code_Peer = "a" | "b";`; !strings.Contains(types, want) {
			t.Errorf("types missing %q:\n%s", want, types)
		}
	})
	t.Run("named by a field", func(t *testing.T) {
		types := mustGen(t, enumsReg([]wiregen.EnumRef{ref}, wiregen.TypeRef[peer.Holder]()).typesFile)
		for _, want := range []string{`export type Code_Peer = "a" | "b";`, "c: Code_Peer;"} {
			if !strings.Contains(types, want) {
				t.Errorf("types missing %q:\n%s", want, types)
			}
		}
	})
}

func TestEnumsByType(t *testing.T) {
	t.Run("two packages' same-named enums with no TSNames entry are refused", func(t *testing.T) {
		r := enumsReg([]wiregen.EnumRef{wiregen.StringEnum[a.Outcome](), wiregen.StringEnum[b.Outcome]()})
		err := generateErr(t, r)
		want := "enum " + enumsPkg + "/a.Outcome and enum " + enumsPkg + "/b.Outcome both emit the TS identifier Outcome"
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want it to contain %q", err, want)
		}
	})
	t.Run("an enum in a package with no registered type is discovered", func(t *testing.T) {
		r := enumsReg([]wiregen.EnumRef{wiregen.StringEnum[owner.Role]()}, wiregen.TypeRef[enums.Member]())
		out := mustGen(t, r.typesFile)
		for _, want := range []string{`export type Role = "admin" | "user";`, "role: Role;"} {
			if !strings.Contains(out, want) {
				t.Errorf("types missing %q:\n%s", want, out)
			}
		}
	})
	t.Run("an unregistered enum type is refused", func(t *testing.T) {
		err := generateErr(t, enumsReg(nil, wiregen.TypeRef[enums.Job]()))
		if want := enumsPkg + ".Job.Level: " + enumsPkg + ".Level declares Values() []string"; err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want it to contain %q", err, want)
		}
	})
	t.Run("a same-named type from another package is not the registered one", func(t *testing.T) {
		r := enumsReg([]wiregen.EnumRef{wiregen.StringEnum[a.Outcome](), wiregen.StringEnum[b.Outcome]()}, wiregen.TypeRef[a.Thing](), wiregen.TypeRef[b.Report]())
		r.TSNames = map[wiregen.Type]string{wiregen.TypeRef[b.Outcome](): "ReportOutcome"}
		err := generateErr(t, r)
		want := "type " + enumsPkg + "/a.Thing and type " + enumsPkg + "/b.Thing both emit the TS identifier Thing; rename one of the Go types, or give one a TSNames entry"
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want it to contain %q", err, want)
		}
		one := enumsReg([]wiregen.EnumRef{wiregen.StringEnum[a.Outcome]()}, wiregen.TypeRef[b.Thing](), wiregen.TypeRef[b.Report]())
		want = enumsPkg + "/b.Report.Outcome: " + enumsPkg + "/b.Outcome declares Values() []string, the members httpwire's binder holds it to, but is no registered enum"
		if err := generateErr(t, one); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("b.Report.Outcome took a.Outcome's enum: err = %v, want it to contain %q", err, want)
		}
	})
	t.Run("an enum and a type sharing a name are refused", func(t *testing.T) {
		r := enumsReg([]wiregen.EnumRef{wiregen.StringEnum[enums.Thing]()}, wiregen.TypeRef[a.Thing]())
		want := "type " + enumsPkg + "/a.Thing and enum " + enumsPkg + ".Thing both emit the TS identifier Thing"
		if err := generateErr(t, r); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want the shared name refused", err)
		}
	})
}

func TestEnumRefusals(t *testing.T) {
	cases := []struct {
		name string
		ref  wiregen.EnumRef
		want string
	}{
		{"Values listing nothing", wiregen.StringEnum[enums.Empty](), "enums.Empty: has Values listing no member"},
		{"no Values", wiregen.StringEnum[enums.Unlisted](), "enums.Unlisted: has no Values() []string on the value receiver"},
		{"Values on the pointer receiver", wiregen.StringEnum[enums.OnPointer](), "enums.OnPointer: has no Values() []string on the value receiver"},
		{"Values listing a member twice", wiregen.StringEnum[enums.Twice](), `enums.Twice: has Values listing one member at positions 0 and 1`},
		{"a hand-written Type", wiregen.EnumRef{Type: wiregen.Type{PkgPath: enumsPkg, Name: "Twice"}}, "enums.Twice: its Type names no Go type to call Values on"},
		{"two constants encoding alike", wiregen.TextEnum[enums.Clash](), `constants ClashOne and ClashTwo encode alike`},
		{"an integer enum without Wire", wiregen.EnumRef{Type: wiregen.TypeRef[enums.Level]()}, "needs Wire"},
		{"a string enum with Wire", wiregen.EnumRef{Type: wiregen.TypeRef[owner.Role](), Wire: func(uint64) (string, error) { return "x", nil }}, "Wire is for an integer enum"},
		{"a struct as an enum", wiregen.EnumRef{Type: wiregen.TypeRef[enums.Job]()}, "must be a string or an integer"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := generateErr(t, enumsReg([]wiregen.EnumRef{tc.ref}))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
	t.Run("every failing enum is reported", func(t *testing.T) {
		err := generateErr(t, enumsReg([]wiregen.EnumRef{wiregen.StringEnum[enums.Empty](), wiregen.TextEnum[enums.Clash]()}))
		if err == nil || !strings.Contains(err.Error(), "enums.Empty") || !strings.Contains(err.Error(), "enums.Clash") {
			t.Errorf("err = %v, want both enums named", err)
		}
	})
}

// An enum's members are its Values, in their order, the one source the
// binder also reads: a member no constant names is still a member.
func TestEnumMembersFromValues(t *testing.T) {
	r := enumsReg([]wiregen.EnumRef{wiregen.StringEnum[enums.Spare]()})
	if out := mustGen(t, r.typesFile); !strings.Contains(out, `export type Spare = "b" | "a";`) {
		t.Errorf("Spare is not its Values in order:\n%s", out)
	}
}

func TestTextEnumWire(t *testing.T) {
	wire := wiregen.TextEnum[enums.Level]().Wire
	for _, tc := range []struct {
		value  uint64
		want   string
		wantOK bool
	}{{1, "low", true}, {2, "high", true}, {0, "", false}, {257, "", false}} {
		got, err := wire(tc.value)
		if (err == nil) != tc.wantOK || got != tc.want {
			t.Errorf("Wire(%d) = %q, %v; want %q, ok %v", tc.value, got, err, tc.want, tc.wantOK)
		}
	}
}

// The values are each enum's wire names in its Go const block's order, so an
// app's label-coverage test can walk them without a list of its own.
func TestEnumValuesExport(t *testing.T) {
	r := enumsReg([]wiregen.EnumRef{wiregen.TextEnum[enums.Level](), wiregen.StringEnum[owner.Role]()}, wiregen.TypeRef[enums.Job](), wiregen.TypeRef[enums.Member]())
	want := "export const ENUM_VALUES = {\n  Level: [\"low\", \"high\"],\n  Role: [\"admin\", \"user\"],\n} as const;\n"
	if out := mustGen(t, r.typesFile); !strings.Contains(out, want) {
		t.Errorf("types missing\n%s\ngot:\n%s", want, out)
	}
	t.Run("no enum, no listing", func(t *testing.T) {
		if out := mustGen(t, enumsReg(nil, wiregen.TypeRef[a.Thing]()).typesFile); strings.Contains(out, "ENUM_VALUES") {
			t.Errorf("types without enums export ENUM_VALUES:\n%s", out)
		}
	})
	t.Run("an app type of that name is refused", func(t *testing.T) {
		bad := enumsReg(nil, wiregen.TypeRef[a.Thing](), wiregen.TypeRef[clash.ENUM_VALUES]())
		if err := generateErr(t, bad); err == nil || !strings.Contains(err.Error(), "TS identifier ENUM_VALUES") {
			t.Errorf("err = %v, want ENUM_VALUES refused as a type name", err)
		}
	})
}
