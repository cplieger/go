package wiregen_test

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/edges"
	"github.com/cplieger/go/wiregen/v3/testdata/maps"
	"github.com/cplieger/go/wiregen/v3/testdata/rules"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
)

const rulesPkg = "github.com/cplieger/go/wiregen/v3/testdata/rules"

// ruleCase is one declaration the binder and the generator both judge: its
// root is one row's body, an answer unless request says otherwise.
type ruleCase struct {
	name    string
	root    reflect.Type
	request bool
	enums   []wiregen.EnumRef
	unions  []wiregen.Union
	// derive is a part of Derive's refusal, or "" when Derive accepts.
	derive string
	// reasons is every reason wiregen gives for a types-only registry of
	// root, "rules." standing for the fixture package; nil: it generates. A
	// request case has none: the read side is the binder's alone.
	reasons []string
	// schema is, for a root wiregen generates, each property of its
	// component as the document writes it, and decoders a check its
	// generated decoder holds.
	schema   map[string]string
	decoders string
}

// ruleCases are the rule harness's declarations. A case whose root Derive
// accepts and wiregen refuses is wiregen's policy: a rule method with the
// rule's signature that the binder does not read is refused, not left
// unchecked.
var ruleCases = []ruleCase{
	{
		name: "own Bytes is published", root: typ[rules.CaseOwnBytes](),
		schema: map[string]string{"v": `{"maxLength":8,"type":"string","x-max-bytes":8,"x-min-bytes":1}`},
	},
	{
		name: "an alias result is the rule's signature", root: typ[rules.CaseAliasBytes](),
		schema: map[string]string{"v": `{"maxLength":4,"type":"string","x-max-bytes":4,"x-min-bytes":1}`},
	},
	{
		name: "a defined result type is no rule", root: typ[rules.CaseDefinedResult](),
		schema: map[string]string{"v": `{"type":"string"}`},
	},
	{
		name: "another signature is no rule", root: typ[rules.CaseOtherSignatures](),
		schema: map[string]string{"d": `{"type":"string"}`, "f": `{"items":{"type":"string"},"type":["array","null"]}`},
	},
	{
		name: "a value promotion is read", root: typ[rules.CaseValuePromoted](),
		schema: map[string]string{"v": `{"maxLength":2,"type":"string","x-max-bytes":2,"x-min-bytes":1}`},
	},
	{name: "a pointer receiver is refused", root: typ[rules.CasePointerReceiver](), reasons: []string{
		"rules.CasePointerReceiver.V: rules.PtrName declares Bytes on the pointer receiver, which httpwire's binder does not read; declare it on the value",
	}},
	{name: "a pointer promotion is refused", root: typ[rules.CasePointerPromoted](), reasons: []string{
		"rules.CasePointerPromoted.V: rules.PtrToken has rules.Limit's Bytes through an embedded pointer or interface, which httpwire's binder does not read; declare Bytes on rules.PtrToken",
	}},
	{name: "an interface promotion is refused", root: typ[rules.CaseInterfacePromoted](), reasons: []string{
		"rules.CaseInterfacePromoted.V: rules.IfaceToken has rules.Bounder's Bytes through an embedded pointer or interface, which httpwire's binder does not read; declare Bytes on rules.IfaceToken",
	}},
	{name: "each rule takes one form", root: typ[rules.CaseWrongForm](), derive: "which only a value crossing as", reasons: []string{
		"rules.CaseWrongForm.B: rules.BytesNumber declares Bytes, which only a value crossing as text takes; it crosses as a number here",
		"rules.CaseWrongForm.C: rules.CountText declares Count, which only a value crossing as a list takes; it crosses as text here",
		"rules.CaseWrongForm.R: rules.RangeText declares Range, which only a value crossing as a number takes; it crosses as text here",
		"rules.CaseWrongForm.S: rules.SetText declares Set, which only a value crossing as a list takes; it crosses as text here",
	}},
	{name: "Range holds a signed integer within its kind", root: typ[rules.CaseRanges](), derive: "Range", reasons: []string{
		"rules.CaseRanges.E: rules.RangeEmpty Range 5 to 1 is empty",
		"rules.CaseRanges.F: rules.RangeFloat declares Range, which only a signed integer type takes",
		"rules.CaseRanges.L: rules.RangeLow Range -1000 to 1 is not within -128 to 127, its kind's range",
		"rules.CaseRanges.U: rules.RangeUint declares Range, which only a signed integer type takes",
		"rules.CaseRanges.I: rules.RangeInvertedWide Range 200 to 150 is empty",
		"rules.CaseRanges.W: rules.RangeWide Range 1 to 1000 is not within -128 to 127, its kind's range",
	}},
	{name: "a rule is read from source within a TypeScript number", root: typ[rules.CaseSourceLimits](), reasons: []string{
		"rules.CaseSourceLimits.C: rules.Computed Bytes must be one return of constants",
		"rules.CaseSourceLimits.H: rules.HugeBytes Bytes ends at 1152921504606846976, past 2^53 - 1, the maximum safe integer of a TypeScript number",
	}},
	{name: "Bytes and Count ends a value can meet", root: typ[rules.CaseEnds](), derive: "a bound takes 0 <= lo <= hi and hi >= 1", reasons: []string{
		"rules.CaseEnds.C: rules.CountInverted Count 3 to 1 is not 0 <= lo <= hi with hi >= 1",
		"rules.CaseEnds.I: rules.BytesInverted Bytes 5 to 1 is not 0 <= lo <= hi with hi >= 1",
		"rules.CaseEnds.N: rules.BytesNegative Bytes -1 to 3 is not 0 <= lo <= hi with hi >= 1",
		"rules.CaseEnds.Z: rules.BytesZero Bytes 0 to 0 is not 0 <= lo <= hi with hi >= 1",
	}},
	{name: "a misplaced rule's values are judged too", root: typ[rules.CaseTwoFaults](), derive: "which only a value crossing as", reasons: []string{
		"rules.CaseTwoFaults.B: rules.InvertedOnNumber Bytes 5 to 1 is not 0 <= lo <= hi with hi >= 1",
		"rules.CaseTwoFaults.B: rules.InvertedOnNumber declares Bytes, which only a value crossing as text takes; it crosses as a number here",
		"rules.CaseTwoFaults.S: rules.FalseOnText Set answers false; an ordered list declares no Set",
		"rules.CaseTwoFaults.S: rules.FalseOnText declares Set, which only a value crossing as a list takes; it crosses as text here",
	}},
	{
		name: "a valid set is published", root: typ[rules.CaseValidSet](),
		schema: map[string]string{"t": `{"items":{"type":"string"},"maxItems":3,"minItems":1,"type":"array","uniqueItems":true}`},
	},
	{name: "a set lists text members as a list", root: typ[rules.CaseBadSets](), derive: "Set", reasons: []string{
		"rules.CaseBadSets.B: rules.BlobSet declares Set, which only a value crossing as a list takes; it crosses as another form here",
		"rules.CaseBadSets.F: rules.FalseSet Set answers false; an ordered list declares no Set",
		"rules.CaseBadSets.I: rules.ItemSet declares Set over members with no wire text of their own; a set's members are strings, integers or bools",
		"rules.CaseBadSets.R: rules.Quiets declares Set over members with no wire text of their own; a set's members are strings, integers or bools",
		"rules.CaseBadSets.W: rules.Shouts declares Set over members with no wire text of their own; a set's members are strings, integers or bools",
	}},
	{name: "a registered struct takes no rule", root: typ[rules.CaseObjectRule](), derive: "has Range", reasons: []string{
		"rules.RangedObject: declares Range, which only a value crossing as a number takes; it crosses as another form here",
	}},
	{name: "a base64 element's rules are read", root: typ[rules.CaseBase64Element](), derive: "Range", reasons: []string{
		"rules.CaseBase64Element.V: element: rules.Octet declares Range, which only a signed integer type takes",
	}},
	{name: "an enum member fits its Bytes", root: typ[rules.CaseEnumBytes](), enums: []wiregen.EnumRef{wiregen.StringEnum[rules.Token]()}, derive: "rules.Token has Values listing", reasons: []string{
		"wiregen: enum rules.Token: has Values listing a member at position 0 of 1 bytes, outside its Bytes 2 to 3",
	}},
	{name: "an enum takes no Range", root: typ[rules.CaseEnumRange](), enums: []wiregen.EnumRef{wiregen.StringEnum[rules.Grade]()}, derive: "rules.Grade has Range", reasons: []string{
		"wiregen: enum rules.Grade: declares Range, which only a value crossing as a number takes; it crosses as text here",
	}},
	{
		name: "a decimal key's Range narrows its names", root: typ[rules.CaseDecimalKey](), decoders: `"0", "9"`,
		schema: map[string]string{"m": `{"additionalProperties":{"type":"boolean"},"propertyNames":{"pattern":"` + httpwire.PatternJSONInt + `"},"type":["object","null"]}`},
	},
	{name: "each key form takes its rules alone", root: typ[rules.CaseKeyRules](), derive: "map key", reasons: []string{
		"rules.CaseKeyRules.B: map key rules.BytesDecimalKey declares Bytes, which only a value crossing as text takes; it crosses as a number here",
		"rules.CaseKeyRules.C: map key rules.CountKey declares Count, which only a value crossing as a list takes; it crosses as text here",
		"rules.CaseKeyRules.I: map key rules.InvertedKey Bytes 5 to 1 is not 0 <= lo <= hi with hi >= 1",
		"rules.CaseKeyRules.R: map key rules.RangeKey declares Range, which only a value crossing as a number takes; it crosses as text here",
		"rules.CaseKeyRules.S: map key rules.SetKey declares Set, which only a value crossing as a list takes; it crosses as text here",
		"rules.CaseKeyRules.W: map key rules.WideKey Range 0 to 900 is not within -128 to 127, its kind's range",
		"rules.CaseKeyRules.X: map key rules.CasesKey declares Cases, which no map key takes; drop Cases",
	}},
	{name: "a key's Values are a registered enum's", root: typ[rules.CaseKeyValues](), reasons: []string{
		"rules.CaseKeyValues.M: map key rules.ValuesKey declares Values() []string, the members httpwire's binder holds it to, but is no registered enum; register it with StringEnum or TextEnum, or drop Values",
	}},
	{name: "a quoted integer keeps its kind past another refusal", root: typ[rules.CaseQuotedWide](), derive: "Range", reasons: []string{
		"rules.CaseQuotedWide.V: rules.RangeWide Range 1 to 1000 is not within -128 to 127, its kind's range",
	}},
	{name: "a wide integer keeps its reason past a misplaced rule", root: typ[rules.CaseWideMisfit](), derive: "Bytes", reasons: []string{
		"rules.CaseWideMisfit.V: can pass ±(2^53 - 1), past which a JavaScript number is not exact; give its type a Range within that, or send the field as decimal text with ,string",
		"rules.CaseWideMisfit.V: rules.HugeMisfit declares Bytes, which only a value crossing as text takes; it crosses as a number here",
	}},
	{
		name: "a raw union slot's concrete member is judged", root: typ[rules.CaseRawMember](), derive: "Range",
		unions: []wiregen.Union{{Type: wiregen.TypeRef[rules.Shape](), Tag: "kind", Cases: map[string][]string{"narrow": {"n"}}}}, reasons: []string{
			"rules.Shape: case \"narrow\" member \"n\": rules.Narrow Range 1 to 1000 is not within -128 to 127, its kind's range",
		},
	},
	// The read side is the binder's alone: each of these is a reader rule
	// wiregen no longer keeps, since Derive refuses the request first.
	{name: "a text key a request cannot read back", root: typ[maps.Keyed](), request: true, derive: "has no UnmarshalText to read the name back"},
	{name: "an appended key a request cannot read back", root: typ[maps.ByAppended](), request: true, derive: "has no UnmarshalText to read the name back"},
	{name: "a decimal key read as text", root: typ[maps.ByPtrID](), request: true, derive: "written as its decimal but read through UnmarshalText"},
	{name: "an embedded pointer to an unexported struct", root: typ[edges.TaggedPrivatePtr](), request: true, derive: "cannot allocate to decode into"},
}

// TestRulesParity holds wiregen to httpwire's binder on every rule case:
// Derive's verdict on the row, then wiregen's every reason for a
// types-only registry of the same root, and the document it publishes.
func TestRulesParity(t *testing.T) {
	for _, c := range ruleCases {
		t.Run(c.name, func(t *testing.T) {
			ep := httpwire.Endpoint{Name: "read.rules", Method: "GET", Path: "/api/rules", Response: c.root}
			if c.request {
				ep = httpwire.Endpoint{Name: "write.rules", Method: "POST", Path: "/api/rules", Request: c.root}
			}
			_, err := httpwire.Derive(rowsTable(t, ep), table.GuardCodes)
			switch {
			case c.derive == "" && err != nil:
				t.Errorf("Derive refuses it: %v", err)
			case c.derive != "" && (err == nil || !strings.Contains(err.Error(), c.derive)):
				t.Errorf("Derive = %v, want a refusal naming %q", err, c.derive)
			}
			if c.request {
				return
			}
			r := newTestRegistry()
			r.Types, r.Enums, r.Unions = []wiregen.Type{wiregen.TypeOf(c.root)}, c.enums, c.unions
			r.OpenAPI = wiregen.OpenAPIInfo{Title: "t", Version: "0"}
			doc, err := r.openapiFile(t.Context())
			if got := ruleReasons(t, err); !slices.Equal(got, sortedReasons(c.reasons)) {
				t.Errorf("reasons:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(sortedReasons(c.reasons), "\n  "))
			}
			if err != nil {
				return
			}
			s := component(t, doc, c.root.Name())
			for name, want := range c.schema {
				if got := prop(t, s, name); got != want {
					t.Errorf("%s schema = %s, want %s", name, got, want)
				}
			}
			if c.decoders != "" {
				if out := mustGen(t, r.decodersFile); !strings.Contains(out, c.decoders) {
					t.Errorf("decoders do not hold %q:\n%s", c.decoders, out)
				}
			}
		})
	}
}

// ruleReasons is every reason err gives, sorted: each line of the field
// and type reasons, which the error's count must match, and each other
// error, such as an enum's or a union's, whole.
func ruleReasons(t *testing.T, err error) []string {
	t.Helper()
	if err == nil {
		return nil
	}
	var out []string
	count, listed := -1, 0
	for line := range strings.Lines(err.Error()) {
		line = strings.TrimSuffix(line, "\n")
		switch reason, ok := strings.CutPrefix(line, "  "); {
		case ok:
			listed++
			out = append(out, reason)
		case strings.Contains(line, " reason(s) "):
			count, _ = strconv.Atoi(strings.Fields(strings.TrimPrefix(line, "wiregen: "))[0])
		default:
			out = append(out, line)
		}
	}
	if count >= 0 && count != listed {
		t.Errorf("the error counts %d reasons and lists %d:\n%v", count, listed, err)
	}
	slices.Sort(out)
	return out
}

// sortedReasons is want with "rules." standing for the fixture package.
func sortedReasons(want []string) []string {
	if want == nil {
		return nil
	}
	out := make([]string, 0, len(want))
	for _, w := range want {
		out = append(out, strings.ReplaceAll(w, "rules.", rulesPkg+"."))
	}
	slices.Sort(out)
	return out
}
