package wiregen_test

import (
	"testing"

	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/unions"
)

const unionsPkg = "github.com/cplieger/go/wiregen/v3/testdata/unions"

// TestUnionCasesRefusals: a Union is held to its type's Cases, the one
// source httpwire's binder reads, so a union the document states and the
// binder decodes differently is refused at generation.
func TestUnionCasesRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		u    func() wiregen.Union
		want string
	}{
		{"a type with no Cases", func() wiregen.Union {
			return wiregen.Union{Type: wiregen.TypeRef[unions.NoCases](), Tag: "kind", Cases: map[string][]string{"a": {"n"}}}
		}, "unions.NoCases: has no Cases() (tag string, cases map[string]reflect.Type)"},
		{"a hand-written Type", func() wiregen.Union {
			return wiregen.Union{Type: wiregen.Type{PkgPath: "github.com/cplieger/go/wiregen/v3/testdata/unions", Name: "Shape"}, Tag: "type", Cases: shapeUnion().Cases}
		}, "unions.Shape: its Type names no Go type to call Cases on"},
		{"another tag", func() wiregen.Union {
			return wiregen.Union{Type: wiregen.TypeRef[unions.Retagged](), Tag: "a", Cases: map[string][]string{"x": {"b"}}}
		}, `unions.Retagged: its Tag is "a", but its Cases names another tag`},
		{"a case the type lacks", func() wiregen.Union {
			u := shapeUnion()
			u.Cases["triangle"] = []string{"side", "tags"}
			return u
		}, "its Union lists the cases [triangle], which its Cases method does not name"},
		{"a renamed case", func() wiregen.Union {
			u := shapeUnion()
			u.Cases["squares"] = u.Cases["square"]
			delete(u.Cases, "square")
			return u
		}, "its Union lists the cases [squares], which its Cases method does not name, and its Cases method names 1 case(s) its Union does not list"},
		{"a case's other fields", func() wiregen.Union {
			u := shapeUnion()
			u.Cases["circle"] = []string{"radius", "side", "tags"}
			return u
		}, `case "circle" lists [radius side tags], but unions.shapeCircle has the members [radius tags]`},
		{"a case that is no struct", func() wiregen.Union {
			return wiregen.Union{Type: wiregen.TypeRef[unions.BadCase](), Tag: "kind", Cases: map[string][]string{"x": {}}}
		}, `case "x" is string in its Cases method, which is no struct`},
		{"another payload type", func() wiregen.Union {
			u := commandUnion()
			u.PayloadTypes["rename"] = wiregen.TypeRef[unions.CreateChat]()
			return u
		}, `case "rename" has the payload type CreateChat, but unions.commandRename carries "payload" as *unions.Rename`},
		{"a same-named payload type of another package", func() wiregen.Union {
			u := commandUnion()
			u.PayloadTypes["rename"] = wiregen.Type{PkgPath: unionsPkg + "/other", Name: "Rename"}
			return u
		}, `case "rename" has the payload type Rename, but unions.commandRename carries "payload" as *unions.Rename`},
		{"no payload type where the case carries one", func() wiregen.Union {
			u := commandUnion()
			u.PayloadTypes["rename"] = wiregen.Type{}
			return u
		}, `case "rename" has no PayloadTypes entry, but unions.commandRename carries the payload "payload"`},
		{"a payload type where the case carries none", func() wiregen.Union {
			u := commandUnion()
			u.PayloadTypes["close"] = wiregen.TypeRef[unions.Rename]()
			return u
		}, `case "close" has the payload type Rename, but unions.commandClose carries no "payload"`},
		{"a case member required where the union's is optional", func() wiregen.Union {
			return presenceUnion()
		}, `case "a" member "name" is optional in unions.Presence but required in unions.presenceRequired`},
		{"a case member at another pointer depth", func() wiregen.Union {
			return wiregen.Union{
				Type: wiregen.TypeRef[unions.PresencePointer](), Tag: "kind",
				Cases: map[string][]string{"b": {"name", "note"}, "c": {"name", "note"}},
			}
		}, `case "b" member "note" is *string in unions.PresencePointer but string in unions.presencePointer`},
		// encoding/json and the binder read omitempty as leaving out no
		// struct, so the case requires the member omitzero lets the union
		// leave out.
		{"a struct member omitempty in its case and omitzero in the union", func() wiregen.Union {
			return wiregen.Union{Type: wiregen.TypeRef[unions.PresenceStruct](), Tag: "kind", Cases: map[string][]string{"a": {"when"}}}
		}, `case "a" member "when" is optional in unions.PresenceStruct but required in unions.presenceStruct`},
		{"a case member unquoted where the union's is quoted", func() wiregen.Union {
			return wiregen.Union{Type: wiregen.TypeRef[unions.PresenceQuoted](), Tag: "kind", Cases: map[string][]string{"a": {"n"}}}
		}, `case "a" member "n" is quoted by ,string in unions.PresenceQuoted but unquoted in unions.presenceQuoted`},
		{"a case member of another type", func() wiregen.Union {
			return wiregen.Union{Type: wiregen.TypeRef[unions.Terminal](), Tag: "kind", Cases: map[string][]string{"a": {"name"}}}
		}, `case "a" member "name" is string in unions.Terminal but int32 in unions.terminalName`},
		{"a Required case member of another type", func() wiregen.Union {
			return wiregen.Union{
				Type: wiregen.TypeRef[unions.TerminalRequired](), Tag: "kind",
				Cases: map[string][]string{"a": {"count"}, "b": {}}, Required: map[string][]string{"a": {"count"}},
			}
		}, `case "a" member "count" is *int32 in unions.TerminalRequired but string in unions.terminalRequiredCount`},
		{"a Required member optional in its case struct", func() wiregen.Union {
			u := checkedUnion()
			u.Required["unchanged"] = []string{"stored"}
			return u
		}, `case "unchanged" requires "stored", but unions.checkedStored leaves it optional`},
		{"a case member pointing to itself", func() wiregen.Union {
			return wiregen.Union{Type: wiregen.TypeRef[unions.PointerLoop](), Tag: "kind", Cases: map[string][]string{"a": {"loop"}}}
		}, `case "a" member "loop" in unions.pointerLoopCase is unions.SelfPointer, which enters a cycle through pointers alone`},
		{"a Cases promoted through an embedded pointer", func() wiregen.Union {
			return wiregen.Union{Type: wiregen.TypeRef[unions.Promoted](), Tag: "kind", Cases: map[string][]string{"a": {}}}
		}, "unions.Promoted: has no Cases() (tag string, cases map[string]reflect.Type)"},
		// Refused even though calling it on the zero value would not
		// panic: Generate decides from the type, never by calling it.
		{"a pointer-receiver Cases promoted through an embedded pointer", func() wiregen.Union {
			return wiregen.Union{Type: wiregen.TypeRef[unions.PromotedPointerCases](), Tag: "kind", Cases: map[string][]string{"a": {}}}
		}, "unions.PromotedPointerCases: has no Cases() (tag string, cases map[string]reflect.Type)"},
		{"a Cases promoted through an embedded interface", func() wiregen.Union {
			return wiregen.Union{Type: wiregen.TypeRef[unions.PromotedInterfaceCases](), Tag: "kind", Cases: map[string][]string{"a": {}}}
		}, "unions.PromotedInterfaceCases: has no Cases() (tag string, cases map[string]reflect.Type)"},
	} {
		t.Run(tc.name+" is refused", func(t *testing.T) {
			r := newTestRegistry()
			r.Types = []wiregen.Type{wiregen.TypeRef[unions.CreateChat](), wiregen.TypeRef[unions.Rename]()}
			r.Unions = []wiregen.Union{tc.u()}
			requireGenerateError(t, r, tc.want)
		})
	}
}

// presenceUnion is the Presence fixture's Union, whose case structs state
// presence other than Presence does.
func presenceUnion() wiregen.Union {
	return wiregen.Union{
		Type: wiregen.TypeRef[unions.Presence](), Tag: "kind",
		Cases: map[string][]string{"a": {"name", "note"}, "c": {"name", "note"}},
	}
}

// A case struct that embeds itself is read once, as encoding/json reads it.
func TestUnionCaseEmbeddingItselfEnds(t *testing.T) {
	r := newTestRegistry()
	r.Unions = []wiregen.Union{{Type: wiregen.TypeRef[unions.Selfish](), Tag: "kind", Cases: map[string][]string{"a": {"n"}}}}
	mustGen(t, r.typesFile)
}

// A case member's ,string quoting is held to the union's as encoding/json
// writes both, the form the document publishes; the read side is the
// binder's: a union whose case quotes a member only where it is read
// generates.
func TestUnionQuotingOnTheSidesItCrosses(t *testing.T) {
	r := newTestRegistry()
	r.Unions = []wiregen.Union{{Type: wiregen.TypeRef[unions.ReadQuoted](), Tag: "kind", Cases: map[string][]string{"a": {"n"}}}}
	mustGen(t, r.typesFile)
}

// A member the union holds as raw JSON keeps no quoting of its own, so its
// case may describe the bytes as a quoted number, as the binder reads it.
func TestUnionQuotingSkipsARawMember(t *testing.T) {
	r := newTestRegistry()
	r.Unions = []wiregen.Union{{Type: wiregen.TypeRef[unions.RawQuoted](), Tag: "kind", Cases: map[string][]string{"a": {"n"}}}}
	mustGen(t, r.typesFile)
}
