package httpwire

import (
	"reflect"
	"testing"
)

type (
	valueCode   string
	pointerCode string
	otherCode   string
	codeIface   interface{ Refusal() string }
	// overPointer embeds a pointer to a type holding Refusal.
	overPointer   struct{ *valueCode }
	overIface     struct{ codeIface }
	overPtrMethod struct{ *pointerCode }
	twoDeep       struct{ overPointer }
	// ownBesidePointer declares Refusal itself, shadowing the embedded
	// pointer's.
	ownBesidePointer struct{ *valueCode }
	// shallowBeatsPointer holds valueCode's Refusal at depth 1, shadowing
	// the one overPointer holds at depth 2.
	shallowBeatsPointer struct {
		valueCode
		overPointer
	}
	// tied holds Refusal at depth 1 twice.
	tied struct {
		valueCode
		otherCode
	}
	byValueTwice struct{ shallowEmbed }
	shallowEmbed struct{ valueCode }
	// unrelatedPointer declares Refusal and embeds a pointer to a type
	// without it.
	unrelatedPointer struct{ *otherStruct }
	otherStruct      struct{ N int }
	selfPointer      struct{ *selfPointer }
)

func (valueCode) Refusal() string        { return "value_code" }
func (*pointerCode) Refusal() string     { return "pointer_code" }
func (otherCode) Refusal() string        { return "other_code" }
func (ownBesidePointer) Refusal() string { return "own_code" }
func (unrelatedPointer) Refusal() string { return "own_code" }

// methodOf answers a method only when the zero value calls it through
// values alone, decided from the type by the Go spec's selector rule: the
// shallowest depth declaring the method wins, a tie there is no method
// (go-runtime-owner 9568, PLAN K10h).
func TestMethodOfFollowsTheSelectorRule(t *testing.T) {
	for name, tc := range map[string]struct {
		typ  reflect.Type
		want string // the code answered, "" for no method
	}{
		"declared on the type":                       {reflect.TypeFor[valueCode](), "value_code"},
		"on the pointer receiver only":               {reflect.TypeFor[pointerCode](), ""},
		"a pointer type":                             {reflect.TypeFor[*valueCode](), ""},
		"promoted through embedded values":           {reflect.TypeFor[byValueTwice](), "value_code"},
		"promoted through an embedded pointer":       {reflect.TypeFor[overPointer](), ""},
		"a pointer-receiver method through one":      {reflect.TypeFor[overPtrMethod](), ""},
		"promoted through an embedded interface":     {reflect.TypeFor[overIface](), ""},
		"through a pointer two levels down":          {reflect.TypeFor[twoDeep](), ""},
		"declared beside an embedded pointer's":      {reflect.TypeFor[ownBesidePointer](), "own_code"},
		"declared beside an unrelated pointer":       {reflect.TypeFor[unrelatedPointer](), "own_code"},
		"shadowing a pointer's at a deeper depth":    {reflect.TypeFor[shallowBeatsPointer](), "value_code"},
		"tied at one depth":                          {reflect.TypeFor[tied](), ""},
		"absent on a type embedding its own pointer": {reflect.TypeFor[selfPointer](), ""},
	} {
		t.Run(name, func(t *testing.T) {
			r, ok := methodOf[refuser](tc.typ)
			got := ""
			if ok {
				got = r.Refusal()
			}
			if got != tc.want {
				t.Errorf("methodOf[refuser](%s) answers %q, want %q", tc.typ, got, tc.want)
			}
		})
	}
}
