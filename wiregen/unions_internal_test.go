package wiregen

import (
	"reflect"
	"testing"
)

type (
	selValue   string
	selPointer string
	selOther   string
	selIface   interface{ Values() []string }
	// selOverPointer embeds a pointer to a type holding Values.
	selOverPointer   struct{ *selValue }
	selOverIface     struct{ selIface }
	selOverPtrMethod struct{ *selPointer }
	selTwoDeep       struct{ selOverPointer }
	// selOwnBesidePointer declares Values itself, shadowing the embedded
	// pointer's.
	selOwnBesidePointer struct{ *selValue }
	// selShallowBeatsPointer holds selValue's Values at depth 1, shadowing
	// the one selOverPointer holds at depth 2.
	selShallowBeatsPointer struct {
		selValue
		selOverPointer
	}
	// selTied holds Values at depth 1 twice.
	selTied struct {
		selValue
		selOther
	}
	selByValueTwice struct{ selShallowEmbed }
	selShallowEmbed struct{ selValue }
	// selUnrelatedPointer declares Values and embeds a pointer to a type
	// without it.
	selUnrelatedPointer struct{ *selPlain }
	selPlain            struct{ N int }
	selSelfPointer      struct{ *selSelfPointer }
	// selIfaceShadows holds the interface's Values at depth 1, shadowing
	// selValue's at depth 2.
	selIfaceShadows struct {
		selIface
		selShallowEmbed
	}
	// selPtrShadows holds selPointer's pointer-receiver Values at depth 1,
	// shadowing selValue's at depth 2.
	selPtrShadows struct {
		*selPointer
		selShallowEmbed
	}
	selPtrStruct struct{ N int }
	// selPtrStructShadows holds selPtrStruct's pointer-receiver Values at
	// depth 1, shadowing selValue's at depth 2.
	selPtrStructShadows struct {
		*selPtrStruct
		selShallowEmbed
	}
)

func (selValue) Values() []string            { return []string{"value_code"} }
func (*selPointer) Values() []string         { return []string{"pointer_code"} }
func (selOther) Values() []string            { return []string{"other_code"} }
func (selOwnBesidePointer) Values() []string { return []string{"own_code"} }
func (selUnrelatedPointer) Values() []string { return []string{"own_code"} }
func (*selPtrStruct) Values() []string       { return []string{"ptrstruct_code"} }

// valueMethod answers a method only when the zero value calls it through
// values alone, decided from the type by the Go spec's selector rule: the
// shallowest depth declaring the method wins, and a tie there is no method.
func TestValueMethodFollowsTheSelectorRule(t *testing.T) {
	for name, tc := range map[string]struct {
		typ  reflect.Type
		want string // the value listed, "" for no method
	}{
		"declared on the type":                       {reflect.TypeFor[selValue](), "value_code"},
		"on the pointer receiver only":               {reflect.TypeFor[selPointer](), ""},
		"a pointer type":                             {reflect.TypeFor[*selValue](), ""},
		"promoted through embedded values":           {reflect.TypeFor[selByValueTwice](), "value_code"},
		"promoted through an embedded pointer":       {reflect.TypeFor[selOverPointer](), ""},
		"a pointer-receiver method through one":      {reflect.TypeFor[selOverPtrMethod](), ""},
		"promoted through an embedded interface":     {reflect.TypeFor[selOverIface](), ""},
		"through a pointer two levels down":          {reflect.TypeFor[selTwoDeep](), ""},
		"declared beside an embedded pointer's":      {reflect.TypeFor[selOwnBesidePointer](), "own_code"},
		"declared beside an unrelated pointer":       {reflect.TypeFor[selUnrelatedPointer](), "own_code"},
		"shadowing a pointer's at a deeper depth":    {reflect.TypeFor[selShallowBeatsPointer](), "value_code"},
		"tied at one depth":                          {reflect.TypeFor[selTied](), ""},
		"absent on a type embedding its own pointer": {reflect.TypeFor[selSelfPointer](), ""},

		// An indirect embedding at a shallower depth shadows a value's.
		"an embedded interface shadowing a deeper value's":                              {reflect.TypeFor[selIfaceShadows](), ""},
		"a pointer-receiver method through a pointer shadowing a deeper value's":        {reflect.TypeFor[selPtrShadows](), ""},
		"a pointer-receiver struct method through a pointer shadowing a deeper value's": {reflect.TypeFor[selPtrStructShadows](), ""},
	} {
		t.Run(name, func(t *testing.T) {
			m, ok := valueMethod[interface{ Values() []string }](tc.typ)
			got := ""
			if ok {
				got = m.Values()[0]
			}
			if got != tc.want {
				t.Errorf("valueMethod(%s) answers %q, want %q", tc.typ, got, tc.want)
			}
		})
	}
}
