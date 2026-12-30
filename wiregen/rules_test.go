package wiregen_test

import (
	"cmp"
	"context"
	"encoding/json"
	"math"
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
	"github.com/cplieger/go/wiregen/v3/testdata/unions"
)

const rulesPkg = "github.com/cplieger/go/wiregen/v3/testdata/rules"

// ruleCase is one declaration the binder and the generator both judge: its
// root is one row's part at, its answer when at is "".
type ruleCase struct {
	name string
	root reflect.Type
	// at is the part of the row root is: "" its answer, else a request
	// body, Params, Query or Headers, whose reading is the binder's alone.
	at     string
	enums  []wiregen.EnumRef
	unions []wiregen.Union
	// derive is a part of Derive's refusal, or "" when Derive accepts.
	derive string
	// reasons is every reason wiregen gives, "rules." standing for the
	// fixture package unless literal (a reflect type's name in a reason is
	// short): for a types-only registry of an answer root, or for the derived
	// table of a row Derive accepts at another part; nil: it generates.
	reasons []string
	literal bool
	// schema is, for an answer root wiregen generates, each property of the
	// component (root's own when it is "") as the document writes it, and
	// decoders a check its generated decoder holds.
	component string
	schema    map[string]string
	decoders  string
	// types is a line the types file holds for an answer root. A row at
	// another part checks what its derived table publishes: schema and
	// component for a request body, params each parameter's schema by "in
	// name", and client a check its generated client holds.
	types  string
	params map[string]string
	client string
}

// patternWhy is wiregen's refusal of a declared Pattern, after the type.
const patternWhy = "declares Pattern, which no check reads: a document carries only httpwire's fixed patterns, so make a fixed set of values an enum and any other shape an encoding.TextUnmarshaler with Bytes"

// Where ruleCase.at puts a root that is no answer.
const (
	atRequest = "request"
	atParams  = "params"
	atQuery   = "query"
	atHeaders = "headers"
	// atParamsAndEvent is a Params type a stream row also sends as an
	// event's data, which crosses as JSON.
	atParamsAndEvent = "params and event"
)

// ruleCases are the rule harness's declarations. A case whose root Derive
// accepts and wiregen refuses is wiregen's policy, such as a request byte
// slice whose element reads and writes in different forms.
var ruleCases = []ruleCase{
	{
		name: "own Bytes is published", root: typ[rules.CaseOwnBytes](),
		schema:   map[string]string{"v": `{"maxLength":8,"type":"string","x-max-bytes":8,"x-min-bytes":1}`},
		decoders: `), 1, 8, "$.case_own_bytes.v")`,
	},
	{
		name: "a defined pointer keeps its pointee's bounds", root: typ[rules.CaseDefinedPointer](),
		schema:   map[string]string{"v": `{"maxLength":8,"type":["string","null"],"x-max-bytes":8,"x-min-bytes":1}`},
		decoders: `), 1, 8, "$.case_defined_pointer.v")`,
	},
	{
		name: "an own method shadows a promoted one and two at one depth are none", root: typ[rules.CaseSelection](),
		schema: map[string]string{"s": `{"maxLength":5,"type":"string","x-max-bytes":5,"x-min-bytes":1}`, "a": `{"type":"string"}`},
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
	{name: "a generic rule method is refused, even alone", root: typ[rules.CaseGenericRule](), reasons: []string{
		"rules.GenericName: declares Bytes with type parameters, which neither httpwire's binder nor encoding/json ever calls; rename the generic method",
		"rules.GenericName: declares Pattern with type parameters, which neither httpwire's binder nor encoding/json ever calls; rename the generic method",
	}},
	{name: "a generic method shadowing a promoted rule is refused", root: typ[rules.CaseGenericShadow](), reasons: []string{
		"rules.GenericShadow: declares Bytes with type parameters, which neither httpwire's binder nor encoding/json ever calls; rename the generic method",
	}},
	{name: "a generic closed set, codec or rule is refused wherever wiregen reads it", root: typ[rules.CaseGenericReached](), reasons: []string{
		"rules.GenericValues: declares Values with type parameters, which neither httpwire's binder nor encoding/json ever calls; rename the generic method",
		"rules.GenericCases: declares Cases with type parameters, which neither httpwire's binder nor encoding/json ever calls; rename the generic method",
		"rules.GenericText: declares MarshalText with type parameters, which neither httpwire's binder nor encoding/json ever calls; rename the generic method",
		"rules.GenericOctet: declares Count with type parameters, which neither httpwire's binder nor encoding/json ever calls; rename the generic method",
		"rules.GenericKey: declares MarshalText with type parameters, which neither httpwire's binder nor encoding/json ever calls; rename the generic method",
		"rules.GenericBase: declares Set with type parameters, which neither httpwire's binder nor encoding/json ever calls; rename the generic method",
	}},
	{name: "a generic method behind an embedded alias of a struct literal is refused", root: typ[rules.CaseGenericLayer](), reasons: []string{
		"rules.GenericText: declares MarshalText with type parameters, which neither httpwire's binder nor encoding/json ever calls; rename the generic method",
	}},
	{name: "a generic method a struct literal key embeds is refused", root: typ[rules.CaseGenericAnonKey](), reasons: []string{
		"rules.GenericText: declares MarshalText with type parameters, which neither httpwire's binder nor encoding/json ever calls; rename the generic method",
	}},
	{name: "each generic declaration is refused once", root: typ[rules.CaseGenericOnce](), reasons: []string{
		"rules.GenericBase: declares Set with type parameters, which neither httpwire's binder nor encoding/json ever calls; rename the generic method",
		"rules.GenericName: declares Bytes with type parameters, which neither httpwire's binder nor encoding/json ever calls; rename the generic method",
		"rules.GenericName: declares Pattern with type parameters, which neither httpwire's binder nor encoding/json ever calls; rename the generic method",
	}},
	{
		name: "a key's generic MarshalJSON is no key codec", root: typ[rules.CaseJSONKey](),
		schema: map[string]string{"m": `{"additionalProperties":{"type":"boolean"},"type":["object","null"]}`},
	},
	{
		name: "a value promotion is read", root: typ[rules.CaseValuePromoted](),
		schema: map[string]string{"v": `{"maxLength":2,"type":"string","x-max-bytes":2,"x-min-bytes":1}`},
	},
	{name: "a pointer receiver is refused", root: typ[rules.CasePointerReceiver](), derive: "has Bytes on its pointer receiver, which the binder never reads", reasons: []string{
		"rules.CasePointerReceiver.V: rules.PtrName declares Bytes on the pointer receiver, which httpwire's binder does not read; declare it on the value",
	}},
	{name: "a pointer promotion is refused", root: typ[rules.CasePointerPromoted](), derive: "type rules.PtrToken has Bytes through an embedded pointer or interface, which the binder never reads", reasons: []string{
		"rules.CasePointerPromoted.V: rules.PtrToken has rules.Limit's Bytes through an embedded pointer or interface, which httpwire's binder does not read; declare Bytes on rules.PtrToken",
	}},
	{name: "an interface promotion is refused", root: typ[rules.CaseInterfacePromoted](), derive: "type rules.IfaceToken has Bytes through an embedded pointer or interface, which the binder never reads", reasons: []string{
		"rules.CaseInterfacePromoted.V: rules.IfaceToken has rules.Bounder's Bytes through an embedded pointer or interface, which httpwire's binder does not read; declare Bytes on rules.IfaceToken",
	}},
	{name: "each rule takes one form", root: typ[rules.CaseWrongForm](), derive: "which only a value crossing as", reasons: []string{
		"rules.CaseWrongForm.B: rules.BytesNumber declares Bytes, which only a value crossing as text takes; it crosses as a number here",
		"rules.CaseWrongForm.C: rules.CountText declares Count, which only a value crossing as a list takes; it crosses as text here",
		"rules.CaseWrongForm.R: rules.RangeText declares Range, which only a signed integer type takes",
		"rules.CaseWrongForm.R: rules.RangeText declares Range, which only a value crossing as a number takes; it crosses as text here",
		"rules.CaseWrongForm.S: rules.SetText declares Set, which only a value crossing as a list takes; it crosses as text here",
		"rules.CaseWrongForm.W: rules.TextWide Range 1 to 1000 is not within -128 to 127, its kind's range",
		"rules.CaseWrongForm.W: rules.TextWide declares Range, which only a value crossing as a number takes; it crosses as text here",
	}},
	{name: "a refusal ends no other check", root: typ[rules.CaseIndependentFaults](), derive: "has Bytes 5 to 1", reasons: []string{
		"rules.CaseIndependentFaults.P: rules.PatternBytes Bytes 5 to 1 is not 0 <= lo <= hi with hi >= 1",
		"rules.CaseIndependentFaults.P: rules.PatternBytes " + patternWhy,
		"rules.CaseIndependentFaults.V: rules.ValuesBytes Bytes 5 to 1 is not 0 <= lo <= hi with hi >= 1",
		"rules.CaseIndependentFaults.V: rules.ValuesBytes declares Values() []string, the members httpwire's binder holds it to, but is no registered enum; register it with StringEnum or TextEnum, or drop Values",
		"rules.ValuesRanged: declares Cases() (string, map[string]reflect.Type), the cases httpwire's binder holds it to, but is no registered union; register its Union, or drop Cases",
		"rules.ValuesRanged: declares Range, which only a signed integer type takes",
		"rules.ValuesRanged: declares Range, which only a value crossing as a number takes; it crosses as another form here",
		"rules.ValuesRanged: declares Values() []string, the members httpwire's binder holds it to, but is no registered enum; register it with StringEnum or TextEnum, or drop Values",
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
		"rules.CaseBadSets.B: rules.BlobSet declares Set over members with no wire text of their own; a set's members are strings, integers or bools",
		"rules.CaseBadSets.B: rules.BlobSet declares Set, which only a value crossing as a list takes; it crosses as another form here",
		"rules.CaseBadSets.F: rules.FalseSet Set answers false; an ordered list declares no Set",
		"rules.CaseBadSets.I: rules.ItemSet declares Set over members with no wire text of their own; a set's members are strings, integers or bools",
		"rules.CaseBadSets.R: rules.Quiets declares Set over members with no wire text of their own; a set's members are strings, integers or bools",
		"rules.CaseBadSets.W: rules.Shouts declares Set over members with no wire text of their own; a set's members are strings, integers or bools",
	}},
	{name: "a registered struct takes no rule", root: typ[rules.CaseObjectRule](), derive: "has Range", reasons: []string{
		"rules.RangedObject: declares Range, which only a signed integer type takes",
		"rules.RangedObject: declares Range, which only a value crossing as a number takes; it crosses as another form here",
	}},
	{
		name: "a named map and a union take no rule", root: typ[rules.CaseObjects](), derive: "has Range",
		unions: []wiregen.Union{{Type: wiregen.TypeRef[rules.RangedUnion](), Tag: "kind", Cases: map[string][]string{"empty": {}}}}, reasons: []string{
			"rules.RangedMap: declares Range, which only a signed integer type takes",
			"rules.RangedMap: declares Range, which only a value crossing as a number takes; it crosses as another form here",
			"rules.RangedUnion: declares Range, which only a signed integer type takes",
			"rules.RangedUnion: declares Range, which only a value crossing as a number takes; it crosses as another form here",
		},
	},
	{name: "a base64 element's rules are read", root: typ[rules.CaseBase64Element](), derive: "Range", reasons: []string{
		"rules.CaseBase64Element.V: element: rules.Octet declares Range, which only a signed integer type takes",
	}},
	// Base64 text carries no element, so the element's rules are judged as
	// declarations alone, on both halves.
	{name: "a base64 element's rules meet no crossing check", root: typ[rules.CaseBase64Taken](), schema: map[string]string{
		"b": base64Schema, "s": base64Schema, "v": base64Schema, "l": base64Schema, "c": base64Schema,
	}},
	{name: "a base64 element's bounds are judged", root: typ[rules.CaseBase64Bounds](), derive: "has Set answering false", reasons: []string{
		"rules.CaseBase64Bounds.B: element: rules.BytesEndsOctet Bytes 3 to 1 is not 0 <= lo <= hi with hi >= 1",
		"rules.CaseBase64Bounds.C: element: rules.CountEndsOctet Count 0 to 0 is not 0 <= lo <= hi with hi >= 1",
		"rules.CaseBase64Bounds.F: element: rules.FalseSetOctet Set answers false; an ordered list declares no Set",
	}},
	{name: "a base64 element's closed sets are judged", root: typ[rules.CaseBase64Lists](), derive: "has Values listing no value", reasons: []string{
		"rules.CaseBase64Lists.N: element: rules.EmptyListOctet Values lists no value",
		`rules.CaseBase64Lists.T: element: rules.TwiceListOctet Values lists "a" twice`,
		"rules.CaseBase64Lists.P: element: rules.PtrListOctet declares Values on the pointer receiver, which httpwire's binder does not read; declare it on the value",
		"rules.CaseBase64Lists.Q: element: rules.PtrCaseOctet declares Cases on the pointer receiver, which httpwire's binder does not read; declare it on the value",
	}},
	{name: "a base64 element's Values is read from source", root: typ[rules.CaseBase64Unread](), reasons: []string{
		"rules.CaseBase64Unread.K: element: rules.KeyedListOctet Values must return nil or one unkeyed slice literal of constant strings",
		"rules.CaseBase64Unread.V: element: rules.ComputedListOctet Values must return nil or one unkeyed slice literal of constant strings",
	}},
	{name: "an element that only reads text and lists Values is written as base64", root: typ[rules.CaseReadListOctets](), schema: map[string]string{"v": base64Schema}},
	// A slice of a uint8 kind crosses, on each side, as base64 where its
	// element has no codec of its own and as an array of it elsewhere.
	{name: "an element that only reads text is written as base64", root: typ[rules.CaseReadOctets](), schema: map[string]string{"v": base64Schema}},
	{name: "an element that only reads JSON is written as base64", root: typ[rules.CaseJSONReadOctets](), schema: map[string]string{"v": base64Schema}},
	{name: "an element that only writes text is written as an array", root: typ[rules.CaseWriteOctets](), schema: map[string]string{"v": `{"items":{"type":"string"},"type":["array","null"]}`}},
	{name: "an element with both text forms is an array its Count bounds", root: typ[rules.CaseTextOctets](), schema: map[string]string{"v": textOctetsSchema}},
	{name: "an enum member fits its Bytes", root: typ[rules.CaseEnumBytes](), enums: []wiregen.EnumRef{wiregen.StringEnum[rules.Token]()}, derive: "rules.Token has Values listing", reasons: []string{
		"wiregen: enum rules.Token: has Values listing a member at position 0 of 1 bytes, outside its Bytes 2 to 3",
	}},
	{name: "an enum's Bytes is never published", root: typ[rules.CaseEnumBigBytes](), enums: []wiregen.EnumRef{wiregen.StringEnum[rules.BigToken]()}},
	{name: "an enum takes no Range", root: typ[rules.CaseEnumRange](), enums: []wiregen.EnumRef{wiregen.StringEnum[rules.Grade]()}, derive: "rules.Grade has Range", reasons: []string{
		"wiregen: enum rules.Grade: declares Range, which only a value crossing as a number takes; it crosses as text here; declares Range, which only a signed integer type takes",
	}},
	{name: "an enum member is UTF-8 text", root: typ[rules.CaseEnumUTF8](), enums: []wiregen.EnumRef{wiregen.StringEnum[rules.Raw8]()}, derive: "rules.Raw8 has Values listing", reasons: []string{
		"wiregen: enum rules.Raw8: has Values listing a member at position 0 that is no UTF-8 text",
	}},
	{
		name: "a decimal key's Range narrows its names", root: typ[rules.CaseDecimalKey](), decoders: `"0", "9"`,
		schema: map[string]string{"m": `{"additionalProperties":{"type":"boolean"},"propertyNames":{"pattern":"` + httpwire.PatternJSONInt + `"},"type":["object","null"]}`},
	},
	{name: "each key form takes its rules alone", root: typ[rules.CaseKeyRules](), derive: "map key", reasons: []string{
		"rules.CaseKeyRules.B: map key rules.BytesDecimalKey declares Bytes, which only a value crossing as text takes; it crosses as a number here",
		"rules.CaseKeyRules.C: map key rules.CountKey declares Count, which only a value crossing as a list takes; it crosses as text here",
		"rules.CaseKeyRules.I: map key rules.InvertedKey Bytes 5 to 1 is not 0 <= lo <= hi with hi >= 1",
		"rules.CaseKeyRules.R: map key rules.RangeKey declares Range, which only a signed integer type takes",
		"rules.CaseKeyRules.R: map key rules.RangeKey declares Range, which only a value crossing as a number takes; it crosses as text here",
		"rules.CaseKeyRules.S: map key rules.SetKey declares Set, which only a value crossing as a list takes; it crosses as text here",
		"rules.CaseKeyRules.W: map key rules.WideKey Range 0 to 900 is not within -128 to 127, its kind's range",
		"rules.CaseKeyRules.X: map key rules.CasesKey declares Cases, which no map key takes; drop Cases",
		"rules.CaseKeyRules.Y: map key rules.BothKey declares Cases, which no map key takes; drop Cases",
		"rules.CaseKeyRules.Y: map key rules.BothKey declares Values, which a key named by its decimal does not take; drop Values",
	}},
	{name: "a key's Values are a registered enum's", root: typ[rules.CaseKeyValues](), reasons: []string{
		"rules.CaseKeyValues.M: map key rules.ValuesKey declares Values() []string, the members httpwire's binder holds it to, but is no registered enum; register it with StringEnum or TextEnum, or drop Values",
	}},
	{name: "a quoted integer keeps its kind past another refusal", root: typ[rules.CaseQuotedWide](), derive: "Range", reasons: []string{
		"rules.CaseQuotedWide.V: rules.RangeWide Range 1 to 1000 is not within -128 to 127, its kind's range",
	}},
	{name: "a quoted int64 keeps its refusal and takes no width reason", root: typ[rules.CaseQuotedInt64](), derive: "rules.RangeEmpty64 has Range 5 to 1", reasons: []string{
		"rules.CaseQuotedInt64.V: rules.RangeEmpty64 Range 5 to 1 is empty",
	}},
	{name: "a wide integer keeps its reason past a misplaced rule", root: typ[rules.CaseWideMisfit](), derive: "Bytes", reasons: []string{
		"rules.CaseWideMisfit.V: can pass ±(2^53 - 1), the maximum safe integer of a JavaScript number, past which not every integer is exact; give its type a Range within that, or send the field as decimal text with ,string",
		"rules.CaseWideMisfit.V: rules.HugeMisfit declares Bytes, which only a value crossing as text takes; it crosses as a number here",
	}},
	{name: "a whole number with no Range in an answer", root: typ[rules.CaseWhole](), schema: wholeSchemas, decoders: `-9007199254740991, 9007199254740991, "$.case_whole.i64")`},
	{name: "a whole number with no Range in a request", root: typ[rules.CaseWhole](), at: atRequest, schema: wholeSchemas},
	{name: "a whole number with no Range in a path", root: typ[rules.ParamsWhole](), at: atParams, params: map[string]string{"path v": wholeSchema}},
	{name: "a small signed number with no Range in a path", root: typ[rules.ParamsSmall](), at: atParams, params: map[string]string{
		"path v": `{"maximum":2147483647,"minimum":-2147483648,"type":"integer"}`,
	}},
	{name: "a small unsigned number with no Range in a header", root: typ[rules.HeadersSmall](), at: atHeaders, params: map[string]string{
		"header Rules-Count": `{"maximum":255,"minimum":0,"type":"integer"}`,
	}, client: `checkRange(hdr0, 0, 255, "$.rulesCount")`},
	{
		name: "a quoted whole number in a path", root: typ[rules.ParamsQuotedWhole](), at: atParams,
		params: map[string]string{"path v": wholeUnsigned}, client: `"0", "9007199254740991", "$.v")`,
	},
	{name: "a whole number with no Range in a query", root: typ[rules.QueryWhole](), at: atQuery, params: map[string]string{
		"query n": wholeSchema, "query l": `{"items":` + wholeUnsigned + `,"maxItems":3,"minItems":1,"type":"array"}`,
	}},
	{name: "a whole number with no Range in a header", root: typ[rules.HeadersWhole](), at: atHeaders, params: map[string]string{"header Rules-Count": wholeUnsigned}},
	// A member a union holds as raw JSON is published as any JSON value, so
	// its declaration is the binder's alone.
	{
		name: "a raw union slot's concrete member is the binder's", root: typ[rules.CaseRawMember](), derive: "rules.Narrow has Range 1 to 1000",
		unions:    []wiregen.Union{{Type: wiregen.TypeRef[rules.Shape](), Tag: "kind", Cases: map[string][]string{"narrow": {"n"}}}},
		component: "Shape.narrow", schema: map[string]string{"n": `{}`},
		types: "n: unknown;", decoders: `n: reqRaw(o, "n", "$.shape"),`,
	},
	{
		name: "a typed payload's set through a named map", root: typ[rules.CasePayloadSetMap](), derive: "which holds a set",
		unions: []wiregen.Union{{
			Type: wiregen.TypeRef[rules.BoxedMap](), Tag: "kind", Payload: "payload", Cases: map[string][]string{"map": {}},
			PayloadTypes: map[string]wiregen.Type{"map": wiregen.TypeRef[rules.MapBox]()},
		}},
		reasons: []string{
			"wiregen: union rules.BoxedMap: case \"map\" payload holds a set at rules.MapBox.M[], but the union holds its payload as raw JSON, whose bytes httpwire's binder neither sorts nor rids of repeats; drop Set from the payload's types",
		},
	},
	{
		name: "a typed payload's set through a list of structs", root: typ[rules.CasePayloadSetList](), derive: "which holds a set",
		unions: []wiregen.Union{{
			Type: wiregen.TypeRef[rules.BoxedList](), Tag: "kind", Payload: "payload", Cases: map[string][]string{"list": {}},
			PayloadTypes: map[string]wiregen.Type{"list": wiregen.TypeRef[rules.ListBox]()},
		}},
		reasons: []string{
			"wiregen: union rules.BoxedList: case \"list\" payload holds a set at rules.ListBox.L[].T, but the union holds its payload as raw JSON, whose bytes httpwire's binder neither sorts nor rids of repeats; drop Set from the payload's types",
		},
	},
	{
		name: "a quoted union tag keeps its quoted shape", root: typ[rules.CaseQuotedTag](), derive: "writes the tag inside another string",
		unions: []wiregen.Union{{Type: wiregen.TypeRef[rules.QuotedTag](), Tag: "kind", Cases: map[string][]string{"a": {}}}}, reasons: []string{
			"rules.QuotedTag.Kind: is bounded, and a ,string field crosses as text its bounds do not describe",
			"wiregen: union rules.QuotedTag: tag \"kind\" must be a required string or enum field that is never null",
		},
	},
	{
		name: "a union the quoting check refuses is not ranked", root: typ[rules.CaseQuoteLoop](), literal: true, derive: "whose ,string option differs from its own",
		unions: []wiregen.Union{{
			Type: wiregen.TypeRef[rules.QuoteLoop](), Tag: "type", Cases: map[string][]string{"a": {"n", "link"}},
			Required: map[string][]string{"a": {"link"}},
		}, {
			Type: wiregen.TypeRef[rules.NeedsLoop](), Tag: "kind", Cases: map[string][]string{"a": {"loop"}},
			Required: map[string][]string{"a": {"loop"}},
		}},
		reasons: []string{
			"wiregen: union " + rulesPkg + ".QuoteLoop: case \"a\" member \"n\" is unquoted in rules.QuoteLoop but quoted by ,string in rules.quoteLoopCase",
		},
	},
	{
		name: "a string or text key takes a fitting Bytes and a registered enum's Values", root: typ[rules.CaseTextKeys](),
		enums: []wiregen.EnumRef{wiregen.StringEnum[rules.EnumKey](), wiregen.TextEnum[rules.Level]()},
	},
	{name: "a field that cannot register a closed set still names it", root: typ[rules.CaseBox](), derive: "has Values", reasons: []string{
		"rules.CaseBox.B: rules.Box[struct{X int8 \"json:\\\"x\\\"\"}] has a type argument no generated name can spell; declare a named type for it",
		"rules.CaseBox.B: rules.Box[struct{X int8 \"json:\\\"x\\\"\"}] declares Values() []string, the members httpwire's binder holds it to, but is no registered enum; register it with StringEnum or TextEnum, or drop Values",
	}},
	{name: "a URL wrapper's rules are judged where it crosses as JSON", root: typ[rules.RangedParams](), derive: "has Range", reasons: []string{
		"rules.RangedParams: declares Range, which only a signed integer type takes",
		"rules.RangedParams: declares Range, which only a value crossing as a number takes; it crosses as another form here",
		"rules.RangedParams: declares Values() []string, the members httpwire's binder holds it to, but is no registered enum; register it with StringEnum or TextEnum, or drop Values",
	}},
	{
		name: "a typed payload holds no set", root: typ[rules.CasePayloadSet](), derive: "which holds a set",
		unions: []wiregen.Union{{
			Type: wiregen.TypeRef[rules.Boxed](), Tag: "kind", Payload: "payload", Cases: map[string][]string{"tags": {}},
			PayloadTypes: map[string]wiregen.Type{"tags": wiregen.TypeRef[rules.TagBox]()},
		}},
		reasons: []string{
			"wiregen: union rules.Boxed: case \"tags\" payload holds a set at rules.TagBox.T, but the union holds its payload as raw JSON, whose bytes httpwire's binder neither sorts nor rids of repeats; drop Set from the payload's types",
		},
	},
	{
		name: "a union tag is a Go string kind", root: typ[rules.CaseIntTag](), derive: "which is no string member of it",
		unions: []wiregen.Union{{Type: wiregen.TypeRef[rules.CodeTagged](), Tag: "kind", Cases: map[string][]string{"a": {}}}}, reasons: []string{
			"wiregen: union rules.CodeTagged: tag \"kind\" is no member of a Go string kind, which httpwire's binder reads a tag as",
			"rules.CaseIntTag.R: rules.RangeEmpty Range 5 to 1 is empty",
		},
	},
	// The read side is the binder's alone: each of these is a reader rule
	// wiregen does not keep, since Derive refuses the request first.
	{name: "a text key a request cannot read back", root: typ[maps.Keyed](), at: atRequest, derive: "has no UnmarshalText to read the name back"},
	{name: "an appended key a request cannot read back", root: typ[maps.ByAppended](), at: atRequest, derive: "has no UnmarshalText to read the name back"},
	{name: "a decimal key read as text", root: typ[maps.ByPtrID](), at: atRequest, derive: "written as its decimal but read through UnmarshalText"},
	{name: "a tagged embedded pointer to an unexported struct", root: typ[edges.TaggedPrivatePtr](), at: atRequest, derive: "cannot allocate to decode into"},
	{name: "a member an embedded pointer to an unexported struct promotes", root: typ[rules.PromotedPrivatePtr](), at: atRequest, derive: "is promoted through the embedded pointer promotedPrivate"},
	{name: "a union member quoted apart from its case when read", root: typ[rules.One[unions.ReadQuoted]](), at: atRequest, derive: "whose ,string option differs from its own"},
	{name: "a key's Values its reader refuses", root: typ[rules.CasePickyKey](), at: atRequest, derive: "has Values listing \"b\", which its type refuses"},
	{
		name: "a bounded request body", root: typ[rules.CaseOwnBytes](), at: atRequest,
		schema: map[string]string{"v": nameSchema},
	},
	{name: "a request byte slice whose element only reads text", root: typ[rules.CaseReadOctets](), at: atRequest, reasons: []string{
		"rules.CaseReadOctets.V: has element rules.ReadOctet with a reader or a writer of its own but not both, so httpwire's binder reads the slice in another form than encoding/json writes it, and a request carries it",
	}},
	{name: "a request byte slice whose element only writes text", root: typ[rules.CaseWriteOctets](), at: atRequest, reasons: []string{
		"rules.CaseWriteOctets.V: element: rules.WriteOctet implements encoding.TextMarshaler or encoding.TextAppender but no unmarshaler, so encoding/json cannot decode it, and a request carries it",
		"rules.CaseWriteOctets.V: has element rules.WriteOctet with a reader or a writer of its own but not both, so httpwire's binder reads the slice in another form than encoding/json writes it, and a request carries it",
	}},
	{name: "a request byte slice whose element has both text forms", root: typ[rules.CaseTextOctets](), at: atRequest, schema: map[string]string{"v": textOctetsSchema}},
	{name: "a request base64 element's rules meet no crossing check", root: typ[rules.CaseBase64Taken](), at: atRequest, schema: map[string]string{
		"b": base64Schema, "s": base64Schema, "v": base64Schema, "l": base64Schema, "c": base64Schema,
	}},
	{name: "a request byte slice whose element only reads text and lists Values", root: typ[rules.CaseReadListOctets](), at: atRequest, reasons: []string{
		"rules.CaseReadListOctets.V: has element rules.ReadListOctet with a reader or a writer of its own but not both, so httpwire's binder reads the slice in another form than encoding/json writes it, and a request carries it",
	}},
	{name: "a request byte slice whose element only reads JSON", root: typ[rules.CaseJSONReadOctets](), at: atRequest, reasons: []string{
		"rules.CaseJSONReadOctets.V: has element rules.JSONReadOctetAlias with a reader or a writer of its own but not both, so httpwire's binder reads the slice in another form than encoding/json writes it, and a request carries it",
	}},
	{name: "a request type with a reader of its own is refused for it alone", root: typ[rules.CaseOwnJSONParts](), at: atRequest, reasons: []string{
		"rules.CaseOwnJSONParts.S: rules.OwnJSONOctets writes its plain shape but reads through json.Unmarshaler or json/v2's UnmarshalerFrom, which need not read that shape, and a request carries it",
		"rules.OwnJSONStruct: rules.OwnJSONStruct writes its plain shape but reads through json.Unmarshaler or json/v2's UnmarshalerFrom, which need not read that shape, and a request carries it",
	}},
	{name: "a request byte slice with a reader of its own", root: typ[rules.CaseOwnReadOctets](), at: atRequest, reasons: []string{
		"rules.CaseOwnReadOctets.V: rules.OwnReadOctets reads through UnmarshalText alone, so encoding/json reads it only from a JSON string, through a method that need not read the form it writes, and a request carries it",
	}},
	{name: "a bounded path parameter", root: typ[rules.ParamsName](), at: atParams, params: map[string]string{"path v": nameSchema}},
	{name: "a URL wrapper's own rules are no field's", root: typ[rules.RangedParams](), at: atParams, derive: "type rules.RangedParams has Range, which the binder never reads on a Params"},
	{name: "a Query wrapper's own Cases is no field's", root: typ[rules.CasesQuery](), at: atQuery, derive: "type rules.CasesQuery has Cases, which the binder never reads on a Params"},
	{name: "a Params wrapper streamed as event data has its rules judged as JSON", root: typ[rules.RangedParams](), at: atParamsAndEvent, derive: `event "ranged": type rules.RangedParams has Values`},
	{
		name: "a counted set in a query", root: typ[rules.QueryTags](), at: atQuery,
		params: map[string]string{"query t": `{"items":` + nameSchema + `,"maxItems":3,"minItems":1,"type":"array","uniqueItems":true}`},
		client: `checkUnique(checkCount(qryCopy0, 1, 3, "$.t"), "$.t");`,
	},
	{
		name: "a bounded header", root: typ[rules.HeadersName](), at: atHeaders,
		params: map[string]string{"header Rules-Name": `{"pattern":` + strconv.Quote(httpwire.PatternHeader) + `,"type":"string","x-max-bytes":8,"x-min-bytes":1}`},
		client: `checkBytes(hdr0, 1, 8, "$.rulesName")`,
	},
}

// nameSchema is rules.Name's published schema: Bytes 1 to 8.
const nameSchema = `{"maxLength":8,"type":"string","x-max-bytes":8,"x-min-bytes":1}`

// textOctetsSchema is rules.TextOctets' published schema, an array its Count
// bounds, the same in a request and an answer.
const textOctetsSchema = `{"items":{"type":"string"},"maxItems":3,"minItems":1,"type":"array"}`

// wholeSchema and wholeUnsigned are an integer with no Range as published:
// ±(2^53 - 1), the integers a JavaScript number holds exactly (ECMA-262
// Number.MAX_SAFE_INTEGER).
const (
	wholeSchema   = `{"maximum":9007199254740991,"minimum":-9007199254740991,"type":"integer"}`
	wholeUnsigned = `{"maximum":9007199254740991,"minimum":0,"type":"integer"}`
)

// wholeSchemas are rules.CaseWhole's published members.
var wholeSchemas = map[string]string{
	"i64": wholeSchema, "u64": wholeUnsigned,
	"u32":    `{"maximum":4294967295,"minimum":0,"type":"integer"}`,
	"list":   `{"items":` + wholeSchema + `,"type":["array","null"]}`,
	"values": `{"additionalProperties":` + wholeUnsigned + `,"type":["object","null"]}`,
	"text":   `{"pattern":` + strconv.Quote(httpwire.PatternJSONUint) + `,"type":"string"}`,
}

const base64Schema = `{"contentEncoding":"base64","type":["string","null"]}`

// binderRules isolate each binder rule and key-table cell in its own row,
// so dropping any one rule from httpwire turns its case red.
var binderRules = []struct {
	name   string
	root   reflect.Type
	derive string
}{
	{"Bytes takes a text", typ[rules.One[rules.BytesNumber]](), "type rules.BytesNumber has Bytes, which only a value crossing as text takes"},
	{"Values takes a text", typ[rules.One[rules.ValuesNumber]](), "type rules.ValuesNumber has Values, which only a value crossing as text takes"},
	{"Count takes a list", typ[rules.One[rules.CountText]](), "type rules.CountText has Count, which only a value crossing as a list takes"},
	{"Set takes a list", typ[rules.One[rules.SetText]](), "type rules.SetText has Set, which only a value crossing as a list takes"},
	{"Range takes a number", typ[rules.One[rules.RangeText]](), "type rules.RangeText has Range, which only a value crossing as a number takes"},
	{"Range takes a signed integer", typ[rules.One[rules.RangeUint]](), "type rules.RangeUint has a Range, which only a signed integer type takes"},
	{"Range stays within its kind", typ[rules.One[rules.RangeWide]](), "type rules.RangeWide has Range 1 to 1000, outside the -128 to 127 it holds"},
	{"Range stays above its kind's floor", typ[rules.One[rules.RangeLow]](), "type rules.RangeLow has Range -1000 to 1, outside the -128 to 127 it holds"},
	{"Range is not empty", typ[rules.One[rules.RangeEmpty]](), "type rules.RangeEmpty has Range 5 to 1, outside"},
	{"Bytes has ends a value meets", typ[rules.One[rules.BytesInverted]](), "type rules.BytesInverted has Bytes 5 to 1; a bound takes"},
	{"Count has ends a value meets", typ[rules.One[rules.CountInverted]](), "type rules.CountInverted has Count 3 to 1; a bound takes"},
	{"Set answers true", typ[rules.One[rules.FalseSet]](), "type rules.FalseSet has Set answering false"},
	{"Set is over text members", typ[rules.One[rules.ItemSet]](), "type rules.ItemSet has Set over rules.Item"},
	{"Values lists a value", typ[rules.One[rules.NoValues]](), "type rules.NoValues has Values listing no value"},
	{"a generic method hides no promoted rule from the binder", typ[rules.One[rules.HidesInverted]](), "type rules.HidesInverted has Bytes 5 to 1; a bound takes"},
	{"Values lists each once", typ[rules.One[rules.Twice]](), "type rules.Twice has Values listing \"a\" twice"},
	{"Values lists what its type takes", typ[rules.One[rules.Raw8]](), "type rules.Raw8 has Values listing"},
	{"an own JSON form takes no rule", typ[rules.One[rules.OwnRanged]](), "type rules.OwnRanged encodes its own JSON, so its Range is never checked"},
	{"a decimal key takes no Bytes", typ[rules.One[map[rules.BytesDecimalKey]bool]](), "has map key rules.BytesDecimalKey, with Bytes, which a key named by its decimal does not take"},
	{"a decimal key takes no Values", typ[rules.One[map[rules.DecimalValuesKey]bool]](), "has map key rules.DecimalValuesKey, with Values, which a key named by its decimal does not take"},
	{"a decimal key takes no Count", typ[rules.One[map[rules.CountDecimalKey]bool]](), "has map key rules.CountDecimalKey, with Count, which a key named by its decimal does not take"},
	{"a decimal key's Range stays within its kind", typ[rules.One[map[rules.WideKey]bool]](), "type rules.WideKey has Range 0 to 900, outside"},
	{"a string key takes no Range", typ[rules.One[map[rules.RangeKey]bool]](), "has map key rules.RangeKey, with Range, which a key named by its string does not take"},
	{"a key takes no Count", typ[rules.One[map[rules.CountKey]bool]](), "has map key rules.CountKey, with Count, which a key named by its string does not take"},
	{"a key takes no Set", typ[rules.One[map[rules.SetKey]bool]](), "has map key rules.SetKey, with Set, which a key named by its string does not take"},
	{"a key takes no Cases", typ[rules.One[map[rules.CasesKey]bool]](), "has map key rules.CasesKey, with Cases, which a key named by its string does not take"},
	{"a key's Bytes has ends a value meets", typ[rules.One[map[rules.InvertedKey]bool]](), "type rules.InvertedKey has Bytes 5 to 1; a bound takes"},
	{"a key's Values are what it takes", typ[rules.One[map[rules.Raw8]bool]](), "type rules.Raw8 has Values listing"},
	{"a raw member's struct is walked", typ[rules.One[rules.RawStruct]](), "type rules.Narrow has Range 1 to 1000"},
	{"a raw member's list is walked", typ[rules.One[rules.RawList]](), "type rules.Narrow has Range 1 to 1000"},
	{"a raw member's Null is walked", typ[rules.One[rules.RawNull]](), "type rules.Narrow has Range 1 to 1000"},
	{"a pointer receiver's rule is never read", typ[rules.One[rules.PtrName]](), "type rules.PtrName has Bytes on its pointer receiver, which the binder never reads"},
	{"a rule an embedded pointer promotes is never read", typ[rules.One[rules.PtrToken]](), "type rules.PtrToken has Bytes through an embedded pointer or interface, which the binder never reads"},
	{"a rule an embedded interface promotes is never read", typ[rules.One[rules.IfaceToken]](), "type rules.IfaceToken has Bytes through an embedded pointer or interface, which the binder never reads"},
	{"a raw member's unread rule is refused", typ[rules.One[rules.RawUnread]](), "type rules.PtrName has Bytes on its pointer receiver, which the binder never reads"},
	{"a base64 element's Set answers true", typ[rules.One[[]rules.FalseSetOctet]](), "type rules.FalseSetOctet has Set answering false"},
	{"a base64 element's Bytes has ends a value meets", typ[rules.One[[]rules.BytesEndsOctet]](), "type rules.BytesEndsOctet has Bytes 3 to 1; a bound takes"},
	{"a base64 element's Count has ends a value meets", typ[rules.One[[]rules.CountEndsOctet]](), "type rules.CountEndsOctet has Count 0 to 0; a bound takes"},
	{"a base64 element's Values lists a value", typ[rules.One[[]rules.EmptyListOctet]](), "type rules.EmptyListOctet has Values listing no value"},
	{"a base64 element's Values lists each once", typ[rules.One[[]rules.TwiceListOctet]](), "type rules.TwiceListOctet has Values listing \"a\" twice"},
	{"a base64 element's pointer Values is never read", typ[rules.One[[]rules.PtrListOctet]](), "type rules.PtrListOctet has Values on its pointer receiver, which the binder never reads"},
	{"a base64 element's pointer Cases is never read", typ[rules.One[[]rules.PtrCaseOctet]](), "type rules.PtrCaseOctet has Cases on its pointer receiver, which the binder never reads"},
}

// TestEachBinderRuleAlone holds each binder rule the harness relies on to
// its own row: Derive refuses each answer naming its rule.
func TestEachBinderRuleAlone(t *testing.T) {
	for _, c := range binderRules {
		t.Run(c.name, func(t *testing.T) {
			ep := httpwire.Endpoint{Name: "read.rules", Method: "GET", Path: "/api/rules", Response: c.root}
			if _, err := httpwire.Derive(rowsTable(t, ep), table.GuardCodes); err == nil || !strings.Contains(err.Error(), c.derive) {
				t.Errorf("Derive = %v, want a refusal naming %q", err, c.derive)
			}
		})
	}
}

// TestAGenericMethodRefusesAnEnum: an enum's generic Bytes fails the enum
// once, before reflection calls its Values, which panics.
func TestAGenericMethodRefusesAnEnum(t *testing.T) {
	r := newTestRegistry()
	r.Types, r.Enums = []wiregen.Type{wiregen.TypeOf(typ[rules.One[rules.GenericEnum]]())}, []wiregen.EnumRef{wiregen.StringEnum[rules.GenericEnum]()}
	want := "enum " + rulesPkg + ".GenericEnum: declares Bytes with type parameters, which neither httpwire's binder nor encoding/json ever calls; rename the generic method"
	if err := generateErr(t, r); err == nil || !strings.Contains(err.Error(), want) || strings.Count(err.Error(), "with type parameters") != 1 {
		t.Errorf("Generate = %v, want %q alone", err, want)
	}
}

// TestAnUnpublishedBoundIsNeverWritten holds an enum's Bytes and a base64
// element's bounds, which may end past 2^53 - 1, out of every output.
func TestAnUnpublishedBoundIsNeverWritten(t *testing.T) {
	end := strconv.Itoa(math.MaxInt)
	for _, c := range []struct {
		root  reflect.Type
		enums []wiregen.EnumRef
	}{
		{typ[rules.CaseEnumBigBytes](), []wiregen.EnumRef{wiregen.StringEnum[rules.BigToken]()}},
		{typ[rules.CaseBase64Taken](), nil},
	} {
		r := newTestRegistry()
		r.Types, r.Enums = []wiregen.Type{wiregen.TypeOf(c.root)}, c.enums
		r.OpenAPI = wiregen.OpenAPIInfo{Title: "t"}
		for role, gen := range map[string]func(context.Context) (string, error){
			"document": r.openapiFile, "decoders": r.decodersFile, "validators": r.validatorsFile, "arbitraries": r.arbitrariesFile,
		} {
			if strings.Contains(mustGen(t, gen), end) {
				t.Errorf("%s: the %s writes the end %s", c.root.Name(), role, end)
			}
		}
	}
}

// TestRulesParity holds wiregen to httpwire's binder on every rule case:
// Derive's verdict on the row, then for an answer root wiregen's every
// reason for a types-only registry of it and the document it publishes; a
// row at another part Derive accepts generates from its derived table, and
// one Derive refuses is the binder's alone.
func TestRulesParity(t *testing.T) {
	for _, c := range ruleCases {
		t.Run(c.name, func(t *testing.T) {
			eps := ruleRows(c.root, c.at)
			_, err := httpwire.Derive(rowsTable(t, eps...), table.GuardCodes)
			switch {
			case c.derive == "" && err != nil:
				t.Fatalf("Derive refuses it: %v", err)
			case c.derive != "" && (err == nil || !strings.Contains(err.Error(), c.derive)):
				t.Errorf("Derive = %v, want a refusal naming %q", err, c.derive)
			}
			if c.at != "" {
				if c.derive == "" && c.reasons != nil {
					_, err := withRows(t, newTestRegistry(), eps...).openapiFile(t.Context())
					if got := ruleReasons(t, err); !slices.Equal(got, sortedReasons(c.reasons)) {
						t.Errorf("reasons:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(sortedReasons(c.reasons), "\n  "))
					}
				} else if c.derive == "" {
					rr := withRows(t, newTestRegistry(), eps...)
					doc := mustGen(t, rr.openapiFile)
					for name, want := range c.schema {
						if got := prop(t, component(t, doc, c.root.Name()), name); got != want {
							t.Errorf("%s schema = %s, want %s", name, got, want)
						}
					}
					for key, want := range c.params {
						if got := paramSchema(t, doc, key); got != want {
							t.Errorf("parameter %s schema = %s, want %s", key, got, want)
						}
					}
					if c.client != "" {
						if out := mustGen(t, rr.clientFile); !strings.Contains(out, c.client) {
							t.Errorf("the client does not hold %s", c.client)
						}
					}
				}
				return
			}
			r := newTestRegistry()
			r.Types, r.Enums, r.Unions = []wiregen.Type{wiregen.TypeOf(c.root)}, c.enums, c.unions
			r.OpenAPI = wiregen.OpenAPIInfo{Title: "t"}
			doc, err := r.openapiFile(t.Context())
			want := sortedReasons(c.reasons)
			if c.literal {
				want = slices.Sorted(slices.Values(c.reasons))
			}
			if got := ruleReasons(t, err); !slices.Equal(got, want) {
				t.Errorf("reasons:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
			}
			if err != nil {
				return
			}
			s := component(t, doc, cmp.Or(c.component, c.root.Name()))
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
			if c.types != "" {
				if out := mustGen(t, r.typesFile); !strings.Contains(out, c.types) {
					t.Errorf("types do not hold %q:\n%s", c.types, out)
				}
			}
		})
	}
}

// paramSchema is the schema, as JSON with sorted keys, of the parameter key
// names ("in name") in doc's operations.
func paramSchema(t *testing.T, doc, key string) string {
	t.Helper()
	var d struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal([]byte(doc), &d); err != nil {
		t.Fatal(err)
	}
	for _, item := range d.Paths {
		for _, raw := range item {
			var op struct {
				Parameters []struct {
					In, Name string
					Schema   map[string]any
				}
			}
			if json.Unmarshal(raw, &op) != nil {
				continue
			}
			for _, p := range op.Parameters {
				if p.In+" "+p.Name == key {
					b, err := json.Marshal(p.Schema)
					if err != nil {
						t.Fatal(err)
					}
					return string(b)
				}
			}
		}
	}
	t.Fatalf("no parameter %s in:\n%s", key, doc)
	return ""
}

// ruleRows are the rows carrying root at part at (ruleCase.at), each
// answering rules.CaseOwnBytes where root is not its answer.
func ruleRows(root reflect.Type, at string) []httpwire.Endpoint {
	ep := httpwire.Endpoint{Name: "read.rules", Method: "GET", Path: "/api/rules", Response: typ[rules.CaseOwnBytes]()}
	switch at {
	case atRequest:
		ep = httpwire.Endpoint{Name: "write.rules", Method: "POST", Path: "/api/rules", Request: root}
	case atParams, atParamsAndEvent:
		ep.Name, ep.Path, ep.Params = "rules.get", "/api/rules/{v}", root
	case atQuery:
		ep.Query = root
	case atHeaders:
		ep.Headers = root
	default:
		ep.Response = root
	}
	if at == atParamsAndEvent {
		return []httpwire.Endpoint{ep, streamRow("events.stream", "/api/events", httpwire.Event{Name: "ranged", Data: root})}
	}
	return []httpwire.Endpoint{ep}
}

// ruleReasons is every reason err gives, sorted: each line of the field
// and type reasons, which come last, sorted, under a count header they
// must match, and each other error, such as an enum's or a union's, whole.
func ruleReasons(t *testing.T, err error) []string {
	t.Helper()
	if err == nil {
		return nil
	}
	var out, listed []string
	count := -1
	for line := range strings.Lines(err.Error()) {
		line = strings.TrimSuffix(line, "\n")
		switch reason, ok := strings.CutPrefix(line, "  "); {
		case ok:
			listed = append(listed, reason)
		case strings.Contains(line, " reason(s) "):
			count, _ = strconv.Atoi(strings.Fields(strings.TrimPrefix(line, "wiregen: "))[0])
		case count >= 0:
			t.Errorf("an error follows the counted reasons, which come last: %s", line)
		default:
			out = append(out, line)
		}
	}
	if len(listed) > 0 && count != len(listed) {
		t.Errorf("the error counts %d reasons (-1: no count header) and lists %d:\n%v", count, len(listed), err)
	}
	if !slices.IsSorted(listed) {
		t.Errorf("the counted reasons are not listed in order:\n%v", err)
	}
	out = append(out, listed...)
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
