package httpwire_test

import (
	"reflect"
	"testing"

	"github.com/cplieger/go/httpwire"
)

type (
	evValue   string
	evPointer string
	evOther   string
	evIface   interface{ Values() []string }
	// evOverPointer embeds a pointer to a type holding Values.
	evOverPointer   struct{ *evValue }
	evOverIface     struct{ evIface }
	evOverPtrMethod struct{ *evPointer }
	evTwoDeep       struct{ evOverPointer }
	// evOwnBesidePointer declares Values itself, shadowing the embedded
	// pointer's.
	evOwnBesidePointer struct{ *evValue }
	// evShallowBeatsPointer holds evValue's Values at depth 1, shadowing
	// the one evOverPointer holds at depth 2.
	evShallowBeatsPointer struct {
		evValue
		evOverPointer
	}
	// evTied holds Values at depth 1 twice.
	evTied struct {
		evValue
		evOther
	}
	evByValueTwice struct{ evShallowEmbed }
	evShallowEmbed struct{ evValue }
	// evUnrelatedPointer declares Values and embeds a pointer to a type
	// without it.
	evUnrelatedPointer struct{ *evPlain }
	evPlain            struct{ N int }
	evSelfPointer      struct{ *evSelfPointer }
	// evIfaceShadows holds the interface's Values at depth 1, shadowing
	// evValue's at depth 2.
	evIfaceShadows struct {
		evIface
		evShallowEmbed
	}
	// evPtrShadows holds evPointer's pointer-receiver Values at depth 1,
	// shadowing evValue's at depth 2.
	evPtrShadows struct {
		*evPointer
		evShallowEmbed
	}
	evPtrStruct struct{ N int }
	// evPtrStructShadows holds evPtrStruct's pointer-receiver Values at
	// depth 1, shadowing evValue's at depth 2.
	evPtrStructShadows struct {
		*evPtrStruct
		evShallowEmbed
	}
)

func (evValue) Values() []string            { return []string{"value_code"} }
func (*evPointer) Values() []string         { return []string{"pointer_code"} }
func (evOther) Values() []string            { return []string{"other_code"} }
func (evOwnBesidePointer) Values() []string { return []string{"own_code"} }
func (evUnrelatedPointer) Values() []string { return []string{"own_code"} }
func (*evPtrStruct) Values() []string       { return []string{"ptrstruct_code"} }

// EnumValues answers Values only when the zero value calls it through
// values alone, decided from the type by the Go spec's selector rule: the
// shallowest depth declaring the method wins, and a tie there is no method.
func TestEnumValuesFollowsTheSelectorRule(t *testing.T) {
	for name, tc := range map[string]struct {
		typ  reflect.Type
		want string // the value listed, "" for none read
	}{
		"declared on the type":                       {reflect.TypeFor[evValue](), "value_code"},
		"on the pointer receiver only":               {reflect.TypeFor[evPointer](), ""},
		"a pointer type":                             {reflect.TypeFor[*evValue](), ""},
		"promoted through embedded values":           {reflect.TypeFor[evByValueTwice](), "value_code"},
		"promoted through an embedded pointer":       {reflect.TypeFor[evOverPointer](), ""},
		"a pointer-receiver method through one":      {reflect.TypeFor[evOverPtrMethod](), ""},
		"promoted through an embedded interface":     {reflect.TypeFor[evOverIface](), ""},
		"through a pointer two levels down":          {reflect.TypeFor[evTwoDeep](), ""},
		"declared beside an embedded pointer's":      {reflect.TypeFor[evOwnBesidePointer](), "own_code"},
		"declared beside an unrelated pointer":       {reflect.TypeFor[evUnrelatedPointer](), "own_code"},
		"shadowing a pointer's at a deeper depth":    {reflect.TypeFor[evShallowBeatsPointer](), "value_code"},
		"tied at one depth":                          {reflect.TypeFor[evTied](), ""},
		"absent on a type embedding its own pointer": {reflect.TypeFor[evSelfPointer](), ""},

		"an embedded interface shadowing a deeper value's":                              {reflect.TypeFor[evIfaceShadows](), ""},
		"a pointer-receiver method through a pointer shadowing a deeper value's":        {reflect.TypeFor[evPtrShadows](), ""},
		"a pointer-receiver struct method through a pointer shadowing a deeper value's": {reflect.TypeFor[evPtrStructShadows](), ""},

		"no type": {nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			values, ok := httpwire.EnumValues(tc.typ)
			got := ""
			if ok {
				got = values[0]
			}
			if got != tc.want || ok != (tc.want != "") {
				t.Errorf("EnumValues(%v) answers %q %v, want %q", tc.typ, values, ok, tc.want)
			}
		})
	}
}

// The binder refuses a value outside the members EnumValues answers, and
// reads no members where EnumValues answers none.
func TestEnumValuesAreWhatTheBinderChecks(t *testing.T) {
	read := reflect.TypeFor[struct {
		V evValue `json:"v"`
	}]()
	if values, ok := httpwire.EnumValues(reflect.TypeFor[evValue]()); !ok || len(values) != 1 {
		t.Fatalf("EnumValues(evValue) = %q %v", values, ok)
	}
	if got := httpwire.CheckBodyAs(read, []byte(`{"v":"value_code"}`)); len(got) != 0 {
		t.Errorf("a listed value is refused: %+v", got)
	}
	if got := httpwire.CheckBodyAs(read, []byte(`{"v":"other_code"}`)); len(got) != 1 || got[0].Path != "v" {
		t.Errorf("an unlisted value answers %+v, want one refusal at v", got)
	}
	unread := reflect.TypeFor[struct {
		V evPointer `json:"v"`
	}]()
	if _, ok := httpwire.EnumValues(reflect.TypeFor[evPointer]()); ok {
		t.Fatal("EnumValues reads a pointer receiver's Values")
	}
	if got := httpwire.CheckBodyAs(unread, []byte(`{"v":"other_code"}`)); len(got) != 0 {
		t.Errorf("a type whose Values the binder does not read refuses %+v", got)
	}
}

type (
	ucCircle struct {
		Kind   string  `json:"kind"`
		Radius float64 `json:"radius"`
	}
	ucSquare struct {
		Kind string  `json:"kind"`
		Side float64 `json:"side"`
	}
	ucShape struct {
		Kind   string  `json:"kind"`
		Radius float64 `json:"radius,omitzero"`
		Side   float64 `json:"side,omitzero"`
	}
	ucPointerShape struct {
		Kind   string  `json:"kind"`
		Radius float64 `json:"radius,omitzero"`
		Side   float64 `json:"side,omitzero"`
	}
	ucPromoted    struct{ ucShape }
	ucOverPointer struct{ *ucShape }
)

func (ucShape) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"circle": reflect.TypeFor[ucCircle](), "square": reflect.TypeFor[ucSquare]()}
}

func (*ucPointerShape) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"circle": reflect.TypeFor[ucCircle]()}
}

// UnionCases answers Cases by EnumValues' rule.
func TestUnionCasesFollowsTheSelectorRule(t *testing.T) {
	for name, tc := range map[string]struct {
		typ   reflect.Type
		cases int // 0 for none read
	}{
		"declared on the type":                 {reflect.TypeFor[ucShape](), 2},
		"on the pointer receiver only":         {reflect.TypeFor[ucPointerShape](), 0},
		"a pointer type":                       {reflect.TypeFor[*ucShape](), 0},
		"promoted through an embedded value":   {reflect.TypeFor[ucPromoted](), 2},
		"promoted through an embedded pointer": {reflect.TypeFor[ucOverPointer](), 0},
		"no type":                              {nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			tag, cases, ok := httpwire.UnionCases(tc.typ)
			if ok != (tc.cases > 0) || len(cases) != tc.cases || ok && tag != "kind" {
				t.Errorf("UnionCases(%v) answers %q %v %v, want %d cases tagged kind", tc.typ, tag, cases, ok, tc.cases)
			}
		})
	}
}

// The binder refuses a tag value outside the cases UnionCases answers.
func TestUnionCasesAreWhatTheBinderChecks(t *testing.T) {
	shape := reflect.TypeFor[ucShape]()
	if got := httpwire.CheckBodyAs(shape, []byte(`{"kind":"circle","radius":1}`)); len(got) != 0 {
		t.Errorf("a listed case is refused: %+v", got)
	}
	if got := httpwire.CheckBodyAs(shape, []byte(`{"kind":"triangle"}`)); len(got) == 0 {
		t.Error("a tag outside the cases UnionCases answers is accepted")
	}
}
