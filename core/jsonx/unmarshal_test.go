package jsonx_test

import (
	"encoding"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/core/jsonx"
)

// generous returns bounds no fixture in this file reaches except the one it is
// testing, so a test about one bound cannot fail on another.
func generous() jsonx.Limits {
	return jsonx.Limits{MaxBytes: 1 << 25, MaxElements: 1 << 21, MaxDepth: 512}
}

// pair is the destination the atomicity and replace tests use: two fields, so
// a document that mentions one says something about the other.
type pair struct {
	A int `json:"a"`
	B int `json:"b"`
}

// nest renders n nested arrays, which is nesting depth n and n-1 elements:
// every array but the outermost is one element of its parent.
func nest(n int) []byte {
	return []byte(strings.Repeat("[", n) + strings.Repeat("]", n))
}

// elements renders an array of n numbers, which is n elements at depth 1.
func elements(n int) []byte {
	var b strings.Builder
	b.WriteByte('[')
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('1')
	}
	b.WriteByte(']')
	return []byte(b.String())
}

// padded renders `{"a":"xxx"}`, one element at depth 1 whatever its length, so
// only the byte bound can refuse it.
func padded(total int) []byte {
	const frame = `{"a":"` + `"}`
	return []byte(`{"a":"` + strings.Repeat("x", total-len(frame)) + `"}`)
}

func limitErr(t *testing.T, err error) *jsonx.LimitError {
	t.Helper()
	le, ok := errors.AsType[*jsonx.LimitError](err)
	if !ok {
		t.Fatalf("error = %v (%T), want a *jsonx.LimitError", err, err)
	}
	if !errors.Is(err, jsonx.ErrLimit) {
		t.Errorf("errors.Is(%v, ErrLimit) = false, want true for every bound", err)
	}
	return le
}

func TestUnmarshalRefusesABodyOverMaxBytes(t *testing.T) {
	t.Parallel()
	const size = 64
	lim := jsonx.Limits{MaxBytes: size, MaxElements: 1 << 21, MaxDepth: 64}

	var got map[string]string
	if err := jsonx.Unmarshal(padded(size), &got, lim); err != nil {
		t.Fatalf("a body of exactly MaxBytes = %v, want nil", err)
	}
	le := limitErr(t, jsonx.Unmarshal(padded(size+1), &got, lim))
	if le.Kind != jsonx.KindBytes {
		t.Errorf("Kind = %v, want KindBytes", le.Kind)
	}
	if le.Limit != size {
		t.Errorf("Limit = %d, want the configured %d", le.Limit, size)
	}
	if le.Offset != 0 {
		t.Errorf("Offset = %d, want 0: the bound fires before a byte is read", le.Offset)
	}
}

// TestUnmarshalRefusesMoreElementsThanMaxElements pins the charge rule against
// RFC 8259's grammar: an array is a sequence of values, so every element is
// one charge whatever its kind; an object is a sequence of name/value members,
// so every member is one charge, taken once.
func TestUnmarshalRefusesMoreElementsThanMaxElements(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
		want int
	}{
		{"an empty object is no elements", `{}`, 0},
		{"an empty array is no elements", `[]`, 0},
		{"a top-level scalar is no elements", `1`, 0},
		{"a top-level null is no elements", `null`, 0},
		{"one object member", `{"a":1}`, 1},
		{"two object members", `{"a":1,"b":2}`, 2},
		{"three array scalars", `[1,2,3]`, 3},
		{"nested arrays charge the containers too", `[[1],[2]]`, 4},
		{"empty objects in an array are charged", `[{},{}]`, 2},
		{"a member plus its array's objects", `{"items":[{},{},{}]}`, 4},
		{"members at every depth", `{"a":{"b":{"c":[1,2]}}}`, 5},
		{"containers and members interleaved", `[{"a":[{"b":1}]}]`, 4},
		{"a scalar member beside an array of objects", `{"total":0,"items":[{},{}]}`, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lim := generous()
			if tc.want > 0 {
				lim.MaxElements = tc.want
				if err := jsonx.Unmarshal([]byte(tc.body), new(any), lim); err != nil {
					t.Fatalf("Unmarshal(%s) at MaxElements %d = %v, want nil", tc.body, tc.want, err)
				}
			}
			// A bound of 0 is not expressible, since a zero field takes its
			// default, so the pivot is taken on the shape as two elements of
			// an array: 2*want for the two copies, plus one each for the
			// copies themselves.
			pivot := 2*tc.want + 2
			both := "[" + tc.body + "," + tc.body + "]"
			lim.MaxElements = pivot
			if err := jsonx.Unmarshal([]byte(both), new(any), lim); err != nil {
				t.Fatalf("Unmarshal(%s) at MaxElements %d = %v, want nil", both, pivot, err)
			}
			lim.MaxElements = pivot - 1
			le := limitErr(t, jsonx.Unmarshal([]byte(both), new(any), lim))
			if le.Kind != jsonx.KindElements {
				t.Errorf("Unmarshal(%s) at MaxElements %d: Kind = %v, want KindElements", both, pivot-1, le.Kind)
			}
			if le.Limit != pivot-1 {
				t.Errorf("Limit = %d, want the configured %d", le.Limit, pivot-1)
			}
		})
	}
}

// TestUnmarshalChargesASubtreeTheDestinationIgnores pins that the charge is on
// the document, not on the destination type: a struct with one field still
// pays for the array it never looks at.
func TestUnmarshalChargesASubtreeTheDestinationIgnores(t *testing.T) {
	t.Parallel()
	const body = `{"keep":1,"drop":[1,2,3]}`
	// Two members plus three array elements.
	const want = 5
	lim := generous()
	lim.MaxElements = want
	var at struct{ Keep int }
	if err := jsonx.Unmarshal([]byte(body), &at, lim); err != nil {
		t.Fatalf("at MaxElements %d = %v, want nil", want, err)
	}
	lim.MaxElements = want - 1
	var over struct{ Keep int }
	if le := limitErr(t, jsonx.Unmarshal([]byte(body), &over, lim)); le.Kind != jsonx.KindElements {
		t.Errorf("Kind = %v, want KindElements", le.Kind)
	}
}

func TestUnmarshalRefusesNestingOverMaxDepth(t *testing.T) {
	t.Parallel()
	for _, depth := range []int{1, 2, 5, 64} {
		t.Run("depth "+strconv.Itoa(depth), func(t *testing.T) {
			t.Parallel()
			lim := generous()
			lim.MaxDepth = depth
			var at any
			if err := jsonx.Unmarshal(nest(depth), &at, lim); err != nil {
				t.Fatalf("%d nested arrays at MaxDepth %d = %v, want nil", depth, depth, err)
			}
			var over any
			le := limitErr(t, jsonx.Unmarshal(nest(depth+1), &over, lim))
			if le.Kind != jsonx.KindDepth {
				t.Errorf("Kind = %v, want KindDepth", le.Kind)
			}
			if le.Limit != depth {
				t.Errorf("Limit = %d, want the configured %d", le.Limit, depth)
			}
			if le.Offset <= 0 {
				t.Errorf("Offset = %d, want the byte offset of the refused opener", le.Offset)
			}
		})
	}
}

// TestUnmarshalRefusesNestedObjectsOverMaxDepth pins that objects nest on the
// same counter as arrays: both are containers in RFC 8259's grammar.
func TestUnmarshalRefusesNestedObjectsOverMaxDepth(t *testing.T) {
	t.Parallel()
	lim := generous()
	lim.MaxDepth = 2
	var at any
	if err := jsonx.Unmarshal([]byte(`{"a":{"b":1}}`), &at, lim); err != nil {
		t.Fatalf("two nested objects at MaxDepth 2 = %v, want nil", err)
	}
	var over any
	if le := limitErr(t, jsonx.Unmarshal([]byte(`{"a":{"b":{"c":1}}}`), &over, lim)); le.Kind != jsonx.KindDepth {
		t.Errorf("Kind = %v, want KindDepth", le.Kind)
	}
	var mixed any
	if le := limitErr(t, jsonx.Unmarshal([]byte(`{"a":[[1]]}`), &mixed, lim)); le.Kind != jsonx.KindDepth {
		t.Errorf("an object holding two nested arrays: Kind = %v, want KindDepth", le.Kind)
	}
}

// TestUnmarshalRefusesTrailingData pins the whole-input rule json.Unmarshal
// also keeps: the input is one value, plus the insignificant whitespace
// RFC 8259 permits around it.
func TestUnmarshalRefusesTrailingData(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
		want error
	}{
		{"whitespace after the value is insignificant", "{\"a\":1} \t\r\n", nil},
		{"a second value of the same kind", `{"a":1} {"b":2}`, jsonx.ErrTrailingData},
		{"a second value of another kind", `{"a":1}[]`, jsonx.ErrTrailingData},
		{"a second top-level scalar", `1 2`, jsonx.ErrTrailingData},
		{"a second value after an array", `[1] [2]`, jsonx.ErrTrailingData},
		{"garbage after the value", `{"a":1}x`, jsonx.ErrTrailingData},
		{"garbage after a scalar", `1x`, jsonx.ErrTrailingData},
		{"an unterminated string after the value", `{} "unterminated`, jsonx.ErrTrailingData},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got any
			err := jsonx.Unmarshal([]byte(tc.body), &got, generous())
			if tc.want == nil {
				if err != nil {
					t.Fatalf("Unmarshal(%q) = %v, want nil", tc.body, err)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("Unmarshal(%q) = %v, want %v", tc.body, err, tc.want)
			}
			if json.Unmarshal([]byte(tc.body), new(any)) == nil {
				t.Errorf("json.Unmarshal accepts %q, so the oracle for this case is wrong", tc.body)
			}
		})
	}
}

// TestUnmarshalRefusesARepeatedKey pins the duplicate rule's boundary: a
// repeat is per object, so two sibling objects may each carry the same key.
func TestUnmarshalRefusesARepeatedKey(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		body    string
		dst     any
		refused bool
	}{
		{"an exact repeat", `{"a":1,"a":2}`, new(any), true},
		{"a case-only repeat into a struct", `{"id":1,"ID":2}`, new(struct{ ID int }), true},
		{"a repeat in a nested object", `{"o":{"a":1,"a":2}}`, new(any), true},
		{"a repeat deeper than the first object", `{"o":{"p":{"a":1,"A":2}}}`, new(struct{ O struct{ P struct{ A int } } }), true},
		{"a repeat inside an array element", `[{"a":1,"A":2}]`, new([]struct{ A int }), true},
		{"sibling objects in an array reusing a key", `[{"a":1},{"a":2}]`, new(any), false},
		{"sibling objects in an object reusing a key", `{"x":{"a":1},"y":{"a":2}}`, new(any), false},
		{"a key reused one level down", `{"a":{"a":1}}`, new(any), false},
		{"three siblings reusing a key", `[{"a":1},{"a":2},{"a":3}]`, new(any), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := jsonx.Unmarshal([]byte(tc.body), tc.dst, generous())
			if refused := errors.Is(err, jsonx.ErrDuplicateKey); refused != tc.refused {
				t.Fatalf("Unmarshal(%s) duplicate-key refusal = %v (%v), want %v", tc.body, refused, err, tc.refused)
			}
			if tc.refused {
				return
			}
			if err != nil {
				t.Errorf("Unmarshal(%s) = %v, want nil", tc.body, err)
			}
		})
	}
}

// embeddedBase is promoted into withEmbedded, so a folded name there
// resolves to no field.
type embeddedBase struct{ ID int }

type withEmbedded struct {
	embeddedBase
	Env map[string]string
}

// envHolder's Env is promoted into promotedEnv and, under a tag, nested in
// taggedEmbed.
type envHolder struct{ Env map[string]string }

type promotedEnv struct{ envHolder }

type taggedEmbed struct {
	envHolder `json:"inner"`
}

// deepEnv's Env is hidden by shallowEnv's own, which json.Unmarshal fills.
type deepEnv struct{ Env struct{ X int } }

type shallowEnv struct {
	deepEnv
	Env map[string]string
}

// twinEnv embeds two structs that both give Env at one depth, so
// json.Unmarshal fills neither.
type twinEnv struct {
	envHolder
	deepEnv
}

// selfEmbedded embeds a pointer to itself, whose names its own hide.
type selfEmbedded struct {
	*selfEmbedded
	Env map[string]string
}

// oddTagBeside has a tag name outside v1 encoding/json's tag check beside a
// plain map field.
type oddTagBeside struct {
	Odd int `json:"a·b"`
	Env map[string]string
}

// For deadset, as fault_provenance_test.go explains. deadset-go sees no
// write through a promoted field, so these name the embedded one.
//
//nolint:modernize // embedlit: the named embedded field is the write deadset-go reads
var (
	_ = withEmbedded{embeddedBase: embeddedBase{ID: 0}, Env: nil}
	_ = promotedEnv{envHolder: envHolder{Env: nil}}
	_ = taggedEmbed{envHolder: envHolder{Env: nil}}
)

// For deadset, as fault_provenance_test.go explains.
var (
	_ = shallowEnv{deepEnv: deepEnv{Env: struct{ X int }{X: 0}}, Env: nil}
	_ = twinEnv{envHolder: envHolder{Env: nil}, deepEnv: deepEnv{Env: struct{ X int }{X: 0}}}
	_ = selfEmbedded{selfEmbedded: nil, Env: nil}
	_ = oddTagBeside{Odd: 0, Env: nil}
)

// TestUnmarshalFollowsTheDestinationForRepeatedKeys pins which repeat each
// destination refuses: names equal under strings.EqualFold where a struct
// takes them, since json.Unmarshal matches its fields case-insensitively;
// exact repeats only where a map or an interface keeps each name; and the
// folded rule wherever the walk cannot resolve the destination.
func TestUnmarshalFollowsTheDestinationForRepeatedKeys(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		body    string
		dst     any
		refused bool
	}{
		{"case-different keys of a map field", `{"env":{"http_proxy":"a","HTTP_PROXY":"b"}}`, new(struct{ Env map[string]string }), false},
		{"case-different names of struct fields", `{"Name":1,"name":2}`, new(struct{ Name int }), true},
		{"an exact repeat in a map field", `{"env":{"a":"1","a":"2"}}`, new(struct{ Env map[string]string }), true},
		{"case-different keys of a top-level map", `{"a":1,"A":2}`, new(map[string]int), false},
		{"case-different keys of a map behind a pointer", `{"env":{"a":"1","A":"2"}}`, new(struct{ Env *map[string]string }), false},
		{"case-different keys of an interface field", `{"extra":{"a":1,"A":2}}`, new(struct{ Extra any }), false},
		{"case-different keys in a slice of maps", `[{"a":1,"A":2}]`, new([]map[string]int), false},
		{"case-different names of a struct in a map", `{"x":{"Name":1,"name":2}}`, new(map[string]struct{ Name int }), true},
		{"case-different keys of a type that decodes itself", `{"raw":{"a":1,"A":2}}`, new(struct{ Raw json.RawMessage }), true},
		{"case-different keys of a map whose key type decodes itself", `{"::a":1,"::A":2}`, new(map[netip.Addr]int), true},
		{"case-different keys of a member with no field", `{"drop":{"a":1,"A":2}}`, new(struct{ Keep int }), true},
		{"integer keys equal by value", `{"1":"a","01":"b"}`, new(map[int]string), true},
		{"float keys equal by value", `{"1":"a","1e0":"b"}`, new(map[float64]string), true},
		{"float keys of zero and negative zero", `{"0":"a","-0":"b"}`, new(map[float64]string), true},
		{"float32 keys equal at float32 width", `{"1":"a","1.00000001":"b"}`, new(map[float32]string), true},
		{"float32 keys above 2^24 equal at float32 width", `{"16777216":"a","16777217":"b"}`, new(map[float32]string), true},
		{"float64 keys of different values", `{"16777216":"a","16777217":"b"}`, new(map[float64]string), false},
		{"two NaN spellings of float keys", `{"NaN":"a","nan":"b"}`, new(map[float64]string), false},
		{"integer keys of different values", `{"1":"a","2":"b"}`, new(map[uint8]string), false},
		{"case-different keys of a map with a named string key", `{"a":1,"A":2}`, new(map[jsonx.Reason]int), false},
		{"a map field named exactly beside an embedded struct", `{"Env":{"a":"1","A":"2"}}`, new(withEmbedded), false},
		{"a map field reached by folding beside an embedded struct", `{"env":{"a":"1","A":"2"}}`, new(withEmbedded), false},
		{"case-different keys of a promoted map field", `{"env":{"http_proxy":"a","HTTP_PROXY":"b"}}`, new(promotedEnv), false},
		{"case-different keys of a map in a tagged embedded struct", `{"inner":{"env":{"a":"1","A":"2"}}}`, new(taggedEmbed), false},
		{"case-different names of a tagged embedded struct", `{"inner":{"Env":{},"env":{}}}`, new(taggedEmbed), true},
		{"a direct map field hiding a promoted struct field", `{"env":{"x":"1","X":"2"}}`, new(shallowEnv), false},
		{"a name two embedded structs give at one depth", `{"Env":{"a":"1","A":"2"}}`, new(twinEnv), true},
		{"case-different keys of a map beside a self-embedding pointer", `{"env":{"a":"1","A":"2"}}`, new(selfEmbedded), false},
		{"case-different keys of a map beside an odd tag name", `{"env":{"http_proxy":"a","HTTP_PROXY":"b"}}`, new(oddTagBeside), false},
		{"case-different spellings of an odd tag name", `{"a·b":1,"A·B":2}`, new(oddTagBeside), true},
		{"the exact field name before a folded one", `{"a":{"x":1,"X":2}}`, new(struct {
			M map[string]int  `json:"a"`
			S struct{ X int } `json:"A"`
		}), false},
		{"the exact field name of a struct before a folded map", `{"A":{"x":1,"X":2}}`, new(struct {
			M map[string]int  `json:"a"`
			S struct{ X int } `json:"A"`
		}), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := jsonx.Unmarshal([]byte(tc.body), tc.dst, generous())
			if refused := errors.Is(err, jsonx.ErrDuplicateKey); refused != tc.refused {
				t.Fatalf("Unmarshal(%s) duplicate-key refusal = %v (%v), want %v", tc.body, refused, err, tc.refused)
			}
			if !tc.refused && err != nil {
				t.Errorf("Unmarshal(%s) = %v, want nil", tc.body, err)
			}
		})
	}
}

// TestUnmarshalKeepsCaseDifferentMapKeys pins the decoded value behind the
// map rule: both keys reach the destination, as json.Unmarshal builds them.
func TestUnmarshalKeepsCaseDifferentMapKeys(t *testing.T) {
	t.Parallel()
	var got struct{ Env map[string]string }
	if err := jsonx.Unmarshal([]byte(`{"env":{"http_proxy":"a","HTTP_PROXY":"b"}}`), &got, generous()); err != nil {
		t.Fatalf("Unmarshal = %v, want nil", err)
	}
	if want := map[string]string{"http_proxy": "a", "HTTP_PROXY": "b"}; !maps.Equal(got.Env, want) {
		t.Errorf("Env = %v, want %v", got.Env, want)
	}
}

// TestUnmarshalRefusesARepeatedKeyInAnIgnoredSubtree pins that the rule is on
// the document: a destination that never looks at the subtree is refused too.
func TestUnmarshalRefusesARepeatedKeyInAnIgnoredSubtree(t *testing.T) {
	t.Parallel()
	var got struct{ Keep int }
	err := jsonx.Unmarshal([]byte(`{"keep":1,"drop":{"a":1,"A":2}}`), &got, generous())
	if !errors.Is(err, jsonx.ErrDuplicateKey) {
		t.Errorf("error = %v, want ErrDuplicateKey", err)
	}
}

// TestUnmarshalReplacesRatherThanMerges pins the destination contract against
// json.Unmarshal's, which merges: a field the document omits keeps its prior
// value there and takes the zero value here.
func TestUnmarshalReplacesRatherThanMerges(t *testing.T) {
	t.Parallel()
	const body = `{"a":1}`

	std := pair{A: 9, B: 9}
	if err := json.Unmarshal([]byte(body), &std); err != nil {
		t.Fatalf("oracle: json.Unmarshal = %v, want nil", err)
	}
	if std != (pair{A: 1, B: 9}) {
		t.Fatalf("oracle: json.Unmarshal left %+v, want {A:1 B:9}", std)
	}

	got := pair{A: 9, B: 9}
	if err := jsonx.Unmarshal([]byte(body), &got, generous()); err != nil {
		t.Fatalf("Unmarshal = %v, want nil", err)
	}
	if got != (pair{A: 1, B: 0}) {
		t.Errorf("Unmarshal left %+v, want {A:1 B:0}", got)
	}
}

// TestUnmarshalLeavesTheDestinationUnchangedOnEveryError pins the atomicity
// contract across every refusal class, the decode's own type error included.
func TestUnmarshalLeavesTheDestinationUnchangedOnEveryError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
		lim  jsonx.Limits
	}{
		{"the byte bound", `{"a":1}`, jsonx.Limits{MaxBytes: 1}},
		{"the element bound", `{"a":1,"b":2}`, jsonx.Limits{MaxElements: 1}},
		{"the depth bound", `{"a":{"b":1}}`, jsonx.Limits{MaxDepth: 1}},
		{"trailing data", `{"a":1} {}`, jsonx.Limits{}},
		{"a repeated key", `{"a":1,"A":2}`, jsonx.Limits{}},
		{"malformed JSON", `{"a":`, jsonx.Limits{}},
		{"an empty document", ``, jsonx.Limits{}},
		{"a negative bound", `{"a":1}`, jsonx.Limits{MaxDepth: -1}},
		{"the decode's own type error", `{"a":"x"}`, jsonx.Limits{}},
		{"an unknown member", `{"a":1,"zz":2}`, jsonx.Limits{RefuseUnknownFields: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := pair{A: 9, B: 9}
			if err := jsonx.Unmarshal([]byte(tc.body), &got, tc.lim); err == nil {
				t.Fatalf("Unmarshal(%q) = nil, want an error", tc.body)
			}
			if got != (pair{A: 9, B: 9}) {
				t.Errorf("destination = %+v, want the untouched {A:9 B:9}", got)
			}
		})
	}
}

// TestUnmarshalLeavesANilReferenceDestinationUnchanged pins that atomicity
// covers reference state: the fresh-storage decode never allocates through the
// caller's own nil map or slice.
func TestUnmarshalLeavesANilReferenceDestinationUnchanged(t *testing.T) {
	t.Parallel()
	var m map[string]int
	if err := jsonx.Unmarshal([]byte(`{"a":1,"a":2}`), &m, jsonx.Limits{}); err == nil {
		t.Fatal("Unmarshal = nil, want ErrDuplicateKey")
	}
	if m != nil {
		t.Errorf("destination map = %v, want nil", m)
	}
	var s []int
	if err := jsonx.Unmarshal([]byte(`[1,2]`), &s, jsonx.Limits{MaxElements: 1}); err == nil {
		t.Fatal("Unmarshal = nil, want the element bound")
	}
	if s != nil {
		t.Errorf("destination slice = %v, want nil", s)
	}
}

// TestUnmarshalRefusesANilDestination pins the caller-mistake arm:
// json.Unmarshal reports this condition as *json.InvalidUnmarshalError, and
// this package reports its own sentinel without reading a byte.
func TestUnmarshalRefusesANilDestination(t *testing.T) {
	t.Parallel()
	var typedNil *pair
	for _, tc := range []struct {
		name string
		dst  any
	}{
		{"a nil any", nil},
		{"a non-pointer", pair{}},
		{"a typed nil pointer", typedNil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := jsonx.Unmarshal([]byte(`{"a":1}`), tc.dst, generous()); !errors.Is(err, jsonx.ErrNoDestination) {
				t.Errorf("Unmarshal = %v, want ErrNoDestination", err)
			}
		})
	}
}

// TestZeroLimitsTakeTheDefaults pins that no zero field reads as unbounded and
// that each default is the documented number.
func TestZeroLimitsTakeTheDefaults(t *testing.T) {
	t.Parallel()
	def := jsonx.DefaultLimits()
	if def != (jsonx.Limits{MaxBytes: 8 << 20, MaxElements: 100_000, MaxDepth: 64}) {
		t.Fatalf("DefaultLimits() = %+v, want {8 MiB, 100000, 64}", def)
	}

	t.Run("the element default bounds a zero field", func(t *testing.T) {
		t.Parallel()
		var at any
		if err := jsonx.Unmarshal(elements(def.MaxElements), &at, jsonx.Limits{}); err != nil {
			t.Fatalf("%d elements under zero Limits = %v, want nil", def.MaxElements, err)
		}
		var over any
		le := limitErr(t, jsonx.Unmarshal(elements(def.MaxElements+1), &over, jsonx.Limits{}))
		if le.Kind != jsonx.KindElements || le.Limit != def.MaxElements {
			t.Errorf("error = %+v, want KindElements at %d", le, def.MaxElements)
		}
	})
	t.Run("the depth default bounds a zero field", func(t *testing.T) {
		t.Parallel()
		var at any
		if err := jsonx.Unmarshal(nest(def.MaxDepth), &at, jsonx.Limits{}); err != nil {
			t.Fatalf("%d nested arrays under zero Limits = %v, want nil", def.MaxDepth, err)
		}
		var over any
		le := limitErr(t, jsonx.Unmarshal(nest(def.MaxDepth+1), &over, jsonx.Limits{}))
		if le.Kind != jsonx.KindDepth || le.Limit != def.MaxDepth {
			t.Errorf("error = %+v, want KindDepth at %d", le, def.MaxDepth)
		}
	})
	t.Run("the byte default bounds a zero field", func(t *testing.T) {
		t.Parallel()
		var over map[string]string
		le := limitErr(t, jsonx.Unmarshal(padded(def.MaxBytes+1), &over, jsonx.Limits{}))
		if le.Kind != jsonx.KindBytes || le.Limit != def.MaxBytes {
			t.Errorf("error = %+v, want KindBytes at %d", le, def.MaxBytes)
		}
	})
}

func TestNegativeLimitIsAConfigError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		lim   jsonx.Limits
		field string
	}{
		{"MaxBytes", jsonx.Limits{MaxBytes: -1}, "Limits.MaxBytes"},
		{"MaxElements", jsonx.Limits{MaxElements: -2}, "Limits.MaxElements"},
		{"MaxDepth", jsonx.Limits{MaxDepth: -3}, "Limits.MaxDepth"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := jsonx.Unmarshal([]byte(`{"a":1}`), new(any), tc.lim)
			ce, ok := errors.AsType[*jsonx.ConfigError](err)
			if !ok {
				t.Fatalf("error = %v (%T), want a *jsonx.ConfigError", err, err)
			}
			if ce.Field != tc.field {
				t.Errorf("Field = %q, want %q", ce.Field, tc.field)
			}
			if !errors.Is(err, jsonx.ErrInvalidLimits) {
				t.Errorf("errors.Is(err, ErrInvalidLimits) = false, want true")
			}
			if errors.Is(err, jsonx.ErrLimit) {
				t.Errorf("a caller mistake must not match ErrLimit, which is the document's class")
			}
		})
	}
}

// TestUnmarshalKeepsIntegerPrecisionAboveTwoToTheFiftyThree pins UseNumber
// against IEEE 754: float64 has 53 significand bits, so 2^53+1 is not
// representable and rounds down to 2^53.
func TestUnmarshalKeepsIntegerPrecisionAboveTwoToTheFiftyThree(t *testing.T) {
	t.Parallel()
	const exact = "9007199254740993"
	if float64(1<<53)+1 != math.Pow(2, 53) {
		t.Fatalf("oracle: 2^53+1 is representable in float64, so this test is wrong")
	}

	var got map[string]any
	if err := jsonx.Unmarshal([]byte(`{"id":`+exact+`}`), &got, generous()); err != nil {
		t.Fatalf("Unmarshal = %v, want nil", err)
	}
	num, ok := got["id"].(json.Number)
	if !ok {
		t.Fatalf("got[\"id\"] = %#v, want a json.Number", got["id"])
	}
	if num.String() != exact {
		t.Errorf("got[\"id\"] = %s, want the exact %s", num, exact)
	}
	n, err := num.Int64()
	if err != nil || n != 9007199254740993 {
		t.Errorf("Int64() = (%d, %v), want (9007199254740993, nil)", n, err)
	}
}

// TestLimitErrorsCarryNoDocumentBytes pins the diagnostic policy: an error
// built from untrusted bytes is the amplification this package exists to stop,
// reintroduced through its own message.
func TestLimitErrorsCarryNoDocumentBytes(t *testing.T) {
	t.Parallel()
	const marker = "MARKERabcdefghij"
	for _, tc := range []struct {
		name string
		body string
		lim  jsonx.Limits
	}{
		{"the byte bound", `{"a":"` + marker + `"}`, jsonx.Limits{MaxBytes: 4}},
		{"the element bound", `{"a":"` + marker + `","b":2}`, jsonx.Limits{MaxElements: 1}},
		{"the depth bound", `{"a":{"b":"` + marker + `"}}`, jsonx.Limits{MaxDepth: 1}},
		{"trailing data", `{"a":1} "` + marker + `"`, jsonx.Limits{}},
		{"malformed JSON", `{"a":"` + marker, jsonx.Limits{}},
		{"an unexpected token", `{"a":1,` + marker + `}`, jsonx.Limits{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := jsonx.Unmarshal([]byte(tc.body), new(any), tc.lim)
			if err == nil {
				t.Fatalf("Unmarshal(%q) = nil, want an error", tc.body)
			}
			if strings.Contains(err.Error(), marker) {
				t.Errorf("error %q carries document bytes", err)
			}
		})
	}
}

func TestLimitErrorMessageNamesTheBound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  *jsonx.LimitError
		want string
	}{
		{"bytes", &jsonx.LimitError{Kind: jsonx.KindBytes, Limit: 8}, "jsonx: document longer than 8 bytes"},
		{"elements", &jsonx.LimitError{Kind: jsonx.KindElements, Limit: 5, Offset: 12}, "jsonx: element count over 5 at byte 12"},
		{"depth", &jsonx.LimitError{Kind: jsonx.KindDepth, Limit: 3, Offset: 4}, "jsonx: nesting depth over 3 at byte 4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.err.Error(); got != tc.want {
				t.Errorf("Error() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestKindStringNamesTheBound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind jsonx.Kind
		want string
	}{
		{jsonx.KindBytes, "document"},
		{jsonx.KindElements, "element count"},
		{jsonx.KindDepth, "nesting depth"},
		{jsonx.KindUnknown, "unknown bound"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			t.Parallel()
			if got := tc.kind.String(); got != tc.want {
				t.Errorf("Kind(%d).String() = %q, want %q", tc.kind, got, tc.want)
			}
		})
	}
}

// TestUnmarshalAcceptsAWholeTopLevelScalar pins that a document need not be a
// container: RFC 8259 allows any value at the top level, and json.Unmarshal
// accepts one.
func TestUnmarshalAcceptsAWholeTopLevelScalar(t *testing.T) {
	t.Parallel()
	for _, body := range []string{`1`, `"x"`, `true`, `false`, `null`, `{}`, `[]`} {
		t.Run(body, func(t *testing.T) {
			t.Parallel()
			if json.Unmarshal([]byte(body), new(any)) != nil {
				t.Fatalf("oracle: json.Unmarshal rejects %s", body)
			}
			if err := jsonx.Unmarshal([]byte(body), new(any), jsonx.Limits{MaxDepth: 1, MaxElements: 0}); err != nil {
				t.Errorf("Unmarshal(%s) = %v, want nil", body, err)
			}
		})
	}
}

// held is a destination with reference fields beside a scalar the document can
// get wrong, so one document can touch caller storage and then fail.
type held struct {
	M   map[string]int `json:"m"`
	S   []int          `json:"s"`
	Bad int            `json:"bad"`
}

// TestUnmarshalNeverWritesThroughTheCallersReferences pins the replace rule on
// reference state: json.Unmarshal writes into an existing map and reuses an
// existing slice's backing array, so a caller holding either sees the write.
// Here neither alias changes, whether the decode fails or succeeds.
func TestUnmarshalNeverWritesThroughTheCallersReferences(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
		fail bool
	}{
		{"a type error after both references were decoded", `{"m":{"new":1},"s":[2],"bad":"x"}`, true},
		{"a success replacing both references", `{"m":{"new":1},"s":[2],"bad":3}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := held{M: map[string]int{"old": 1}, S: []int{1}}
			m, s := got.M, got.S
			err := jsonx.Unmarshal([]byte(tc.body), &got, generous())
			if tc.fail {
				if _, ok := errors.AsType[*json.UnmarshalTypeError](err); !ok {
					t.Fatalf("Unmarshal = %v, want the decode's *json.UnmarshalTypeError", err)
				}
				if !maps.Equal(got.M, map[string]int{"old": 1}) || !slices.Equal(got.S, []int{1}) {
					t.Errorf("destination = %+v, want the untouched {M:map[old:1] S:[1]}", got)
				}
			} else {
				if err != nil {
					t.Fatalf("Unmarshal = %v, want nil", err)
				}
				if !maps.Equal(got.M, map[string]int{"new": 1}) || !slices.Equal(got.S, []int{2}) || got.Bad != 3 {
					t.Errorf("destination = %+v, want {M:map[new:1] S:[2] Bad:3}", got)
				}
			}
			if !maps.Equal(m, map[string]int{"old": 1}) {
				t.Errorf("the caller's map alias = %v, want map[old:1]", m)
			}
			if !slices.Equal(s, []int{1}) {
				t.Errorf("the caller's slice alias = %v, want [1]", s)
			}
		})
	}
}

// selfRef is an address-sensitive type: its UnmarshalJSON aims P at its own N.
type selfRef struct {
	P *int
	N int
}

func (r *selfRef) UnmarshalJSON([]byte) error {
	r.N = 7
	r.P = &r.N
	return nil
}

// TestUnmarshalIntoAPointerKeepsAnAddressSensitiveValueWhole pins the form
// the Unmarshal godoc gives such a type: the decoded value is committed by
// pointer, so the receiver UnmarshalJSON ran on is the value the caller holds.
func TestUnmarshalIntoAPointerKeepsAnAddressSensitiveValueWhole(t *testing.T) {
	t.Parallel()
	var p *selfRef
	if err := jsonx.Unmarshal([]byte(`{}`), &p, generous()); err != nil {
		t.Fatalf("Unmarshal = %v, want nil", err)
	}
	if p == nil || p.P != &p.N || *p.P != 7 {
		t.Errorf("Unmarshal into &p left p = %+v, want P aimed at the committed value's own N", p)
	}
}

// TestUnmarshalRefusesNestingPastTheTokenizersCeiling pins the class at Go's
// own limit (encoding/json/jsontext state.go, maxNestingDepth = 10000): above
// it the tokenizer refuses the opener, so a MaxDepth configured past it yields
// ErrMalformed, never a *LimitError the caller's bound did not cause.
func TestUnmarshalRefusesNestingPastTheTokenizersCeiling(t *testing.T) {
	t.Parallel()
	lim := generous()
	lim.MaxDepth = 20_000
	if err := jsonx.Unmarshal(nest(10_000), new(any), lim); err != nil {
		t.Fatalf("10000 nested arrays = %v, want nil: the tokenizer's ceiling is 10000", err)
	}
	err := jsonx.Unmarshal(nest(10_001), new(any), lim)
	if !errors.Is(err, jsonx.ErrMalformed) {
		t.Errorf("10001 nested arrays at MaxDepth 20000 = %v, want ErrMalformed", err)
	}
	if errors.Is(err, jsonx.ErrLimit) {
		t.Errorf("10001 nested arrays at MaxDepth 20000 = %v, want no ErrLimit: the configured bound was not reached", err)
	}
}

// TestAMalformedErrorNamesTheEndOfTheLastCompleteToken pins the offset's
// meaning: a top-level string with a bad escape has no complete token before
// it, so the offset is 0 though the fault is at byte 4.
func TestAMalformedErrorNamesTheEndOfTheLastCompleteToken(t *testing.T) {
	t.Parallel()
	err := jsonx.Unmarshal([]byte(`"abc\q"`), new(any), generous())
	if !errors.Is(err, jsonx.ErrMalformed) {
		t.Fatalf("Unmarshal = %v, want ErrMalformed", err)
	}
	if want := "last complete token ends at byte 0"; !strings.HasSuffix(err.Error(), want) {
		t.Errorf("Unmarshal = %q, want it to end %q", err, want)
	}
}

// TestUnmarshalRefusesTextThatIsNotUTF8 pins the text rule of RFC 8259 §8.1
// in names and values, where json.Unmarshal substitutes U+FFFD.
func TestUnmarshalRefusesTextThatIsNotUTF8(t *testing.T) {
	t.Parallel()
	type held struct {
		Data json.RawMessage `json:"data"`
	}
	for _, tc := range []struct {
		name string
		body string
		dst  any
	}{
		{"an invalid byte in a value", "{\"a\":\"x\xffy\"}", nil},
		{"an invalid byte in a name", "{\"a\xff\":1}", nil},
		{"a truncated sequence in a value", "[\"x\xe2\x82y\"]", nil},
		{"an invalid byte in a raw member", "{\"data\":\"x\xff\"}", new(held)},
		{"a lone high surrogate", `["\ud800"]`, nil},
		{"a lone low surrogate", `["\udc00"]`, nil},
		{"a high surrogate before a non-surrogate escape", `["\ud800\u0041"]`, nil},
		{"a lone surrogate in a name", `{"\ud800":1}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.dst == nil {
				tc.dst = new(any)
			}
			err := jsonx.Unmarshal([]byte(tc.body), tc.dst, generous())
			if !errors.Is(err, jsonx.ErrInvalidUTF8) {
				t.Fatalf("Unmarshal(%q) = %v, want ErrInvalidUTF8", tc.body, err)
			}
			if errors.Is(err, jsonx.ErrMalformed) {
				t.Errorf("Unmarshal(%q) = %v, want no ErrMalformed", tc.body, err)
			}
		})
	}
}

// TestUnmarshalAdmitsNoncharacters pins that a noncharacter decodes as the
// valid Unicode it is, raw or escaped, in a name or a value.
func TestUnmarshalAdmitsNoncharacters(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{"raw U+FFFE and U+FDD0", "\"a\uFFFEb\uFDD0c\"", "a\uFFFEb\uFDD0c"},
		{"escaped U+FFFE and U+FDD0", `"a\ufffeb\ufdd0c"`, "a\uFFFEb\uFDD0c"},
		{"a raw U+1FFFF", "\"\U0001FFFF\"", "\U0001FFFF"},
		{"an escaped U+1FFFF", `"\ud83f\udfff"`, "\U0001FFFF"},
		{"a raw U+10FFFE", "\"\U0010FFFE\"", "\U0010FFFE"},
		{"an escaped U+FDEF", `"\ufdef"`, "\uFDEF"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got string
			if err := jsonx.Unmarshal([]byte(tc.body), &got, jsonx.Limits{}); err != nil || got != tc.want {
				t.Errorf("Unmarshal(%q) = %q, %v, want %q, nil", tc.body, got, err, tc.want)
			}
			name := `{` + tc.body + `:1}`
			var names map[string]int
			if err := jsonx.Unmarshal([]byte(name), &names, jsonx.Limits{}); err != nil || len(names) != 1 || names[tc.want] != 1 {
				t.Errorf("Unmarshal(%q) = %v, %v, want map[%+q:1], nil", name, names, err, tc.want)
			}
		})
	}
}

// TestUnmarshalAcceptsASupplementaryPlanePair pins the other side of the
// surrogate rule: a high surrogate followed by its low half is one code point.
func TestUnmarshalAcceptsASupplementaryPlanePair(t *testing.T) {
	t.Parallel()
	var got map[string]string
	if err := jsonx.Unmarshal([]byte(`{"\ud83d\ude00":"\ud83d\ude00"}`), &got, generous()); err != nil {
		t.Fatalf("Unmarshal = %v, want nil", err)
	}
	if got["\U0001F600"] != "\U0001F600" {
		t.Errorf("Unmarshal = %q, want map[U+1F600:U+1F600]", got)
	}
}

// TestAnInvalidTextErrorCarriesNoDocumentBytes pins the diagnostic policy for
// the text refusal: neither the offending sequence nor the string around it
// reaches the message.
func TestAnInvalidTextErrorCarriesNoDocumentBytes(t *testing.T) {
	t.Parallel()
	const marker = "MARKERabcdefghij"
	for _, tc := range []struct {
		name    string
		body    string
		offense string
	}{
		{"an invalid byte", "{\"" + marker + "\xff\":1}", "\xff"},
		{"a lone surrogate", `{"a":"` + marker + `\ud800"}`, `\ud800`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := jsonx.Unmarshal([]byte(tc.body), new(any), generous())
			if !errors.Is(err, jsonx.ErrInvalidUTF8) {
				t.Fatalf("Unmarshal(%q) = %v, want ErrInvalidUTF8", tc.body, err)
			}
			for _, part := range []string{marker, tc.offense} {
				if strings.Contains(err.Error(), part) {
					t.Errorf("error %q carries the document bytes %q", err, part)
				}
			}
		})
	}
}

// TestALimitErrorUnwrapsToErrLimit pins the wrap the ErrLimit doc promises,
// as errors.Unwrap reads it.
func TestALimitErrorUnwrapsToErrLimit(t *testing.T) {
	t.Parallel()
	if got := errors.Unwrap(&jsonx.LimitError{Kind: jsonx.KindDepth, Limit: 1}); got != jsonx.ErrLimit {
		t.Errorf("errors.Unwrap(*LimitError) = %v, want ErrLimit", got)
	}
}

// taggedX and plainX both give X at one depth of tagWins; the tagged one
// takes it, as Go's embedding rule does.
type taggedX struct {
	X int `json:"X"`
}

type plainX struct{ X int }

type tagWins struct {
	taggedX
	plainX
}

// taggedV and plainV both give V at one depth of tagWinsStruct, the tagged
// one a struct.
type taggedV struct {
	V struct{ B int } `json:"V"`
}

type plainV struct{ V int }

type tagWinsStruct struct {
	taggedV
	plainV
}

// dashed's S is skipped by its tag.
type dashed struct {
	S int `json:"-"`
}

// selfDecoding decodes itself, so no member of it is judged.
type selfDecoding struct{ X int }

func (*selfDecoding) UnmarshalJSON([]byte) error { return nil }

// For deadset, as fault_provenance_test.go explains.
var (
	_ json.Unmarshaler = (*selfDecoding)(nil)

	_ = tagWins{taggedX: taggedX{X: 0}, plainX: plainX{X: 0}}
	_ = tagWinsStruct{taggedV: taggedV{V: struct{ B int }{B: 0}}, plainV: plainV{V: 0}}
	_ = dashed{S: 0}
	_ = selfDecoding{X: 0}
)

// stdlibRefusesUnknown reports whether encoding/json's DisallowUnknownFields
// refuses body into a fresh value of dst's element type. That refusal is an
// untyped error, so only its text tells it from a type error.
func stdlibRefusesUnknown(body string, dst any) bool {
	dec := json.NewDecoder(strings.NewReader(body))
	dec.DisallowUnknownFields()
	err := dec.Decode(reflect.New(reflect.TypeOf(dst).Elem()).Interface())
	return err != nil && strings.HasPrefix(err.Error(), "json: unknown field ")
}

func TestUnmarshalRefusesUnknownFieldsAsEncodingJSONDoes(t *testing.T) {
	t.Parallel()
	type x struct{ X int }
	for _, tc := range []struct {
		name    string
		body    string
		dst     any
		refused bool
	}{
		{"an unknown top-level member", `{"name":"a","intall":1}`, new(struct {
			Name string `json:"name"`
		}), true},
		{"an unknown nested member", `{"o":{"b":1,"zz":2}}`, new(struct {
			O struct{ B int } `json:"o"`
		}), true},
		{"an unknown member with a null value", `{"zz":null}`, new(x), true},
		{"any member of an empty struct", `{"a":1}`, new(struct{}), true},
		{"a known member in another case", `{"x":1}`, new(x), false},
		{"a known member folded by Unicode", "{\"\u212a\":1}", new(struct{ K int }), false},
		{"any member of a map", `{"anything":{"deeper":1}}`, new(map[string]any), false},
		{"any member of an any", `{"anything":{"deeper":1}}`, new(any), false},
		{"any member of an interface field", `{"v":{"zz":1}}`, new(struct {
			V any `json:"v"`
		}), false},
		{"an unknown member of a struct in a map", `{"k":{"zz":1}}`, new(map[string]x), true},
		{"an unknown member of a struct in a slice", `[{"X":1},{"zz":1}]`, new([]x), true},
		{"an unknown member of a struct behind a pointer", `{"p":{"zz":1}}`, new(struct {
			P *x `json:"p"`
		}), true},
		{"an unknown member of a struct in a fixed array", `[{"zz":1}]`, new([1]x), true},
		{"an unknown member past a fixed array's length", `[{"X":1},{"zz":1}]`, new([1]x), false},
		{"an unknown member below an element past a fixed array's length", `[{},{"O":{"zz":1}}]`, new([1]struct{ O x }), false},
		{"a field skipped by its tag, by its Go name", `{"S":1}`, new(dashed), true},
		{"a promoted field", `{"ID":1}`, new(withEmbedded), false},
		{"a field hidden by a shallower one", `{"Env":{"x":"1"}}`, new(shallowEnv), false},
		{"a name two embedded structs give at one depth", `{"Env":{}}`, new(twinEnv), true},
		{"a name the tagged one of two embedded structs takes", `{"X":1}`, new(tagWins), false},
		{"an unknown member below the tagged one of two embedded fields", `{"V":{"zz":1}}`, new(tagWinsStruct), true},
		{"an unknown member beside a self-embedding pointer", `{"zz":1}`, new(selfEmbedded), true},
		{"any member of a RawMessage", `{"raw":{"zz":1}}`, new(struct{ Raw json.RawMessage }), false},
		{"any member of a type that decodes itself", `{"c":{"zz":1}}`, new(struct {
			C selfDecoding `json:"c"`
		}), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := stdlibRefusesUnknown(tc.body, tc.dst); got != tc.refused {
				t.Fatalf("encoding/json DisallowUnknownFields refusal of %s = %v, want %v; the table no longer matches encoding/json", tc.body, got, tc.refused)
			}
			lim := generous()
			lim.RefuseUnknownFields = true
			err := jsonx.Unmarshal([]byte(tc.body), tc.dst, lim)
			if refused := errors.Is(err, jsonx.ErrUnknownField); refused != tc.refused {
				t.Fatalf("Unmarshal(%s) unknown-field refusal = %v (%v), want %v", tc.body, refused, err, tc.refused)
			}
			if !tc.refused && err != nil {
				t.Errorf("Unmarshal(%s) = %v, want nil", tc.body, err)
			}
		})
	}
}

// tagNames has tag names v1 encoding/json's tag check refuses, so only the
// linked encoding/json's own rule says which name each field takes.
//
//nolint:staticcheck // SA5008 reports these tags as malformed; how encoding/json names a field anyway is the test.
type tagNames struct {
	Dot         int `json:"a·b"`
	Escaped     int `json:"o\\k"`
	Quoted      int `json:"'q"`
	Digit       int `json:"1'x"`
	Cut         int `json:"c-d'e"`
	quotedEmbed `json:"'z"`
}

type quotedEmbed struct{ X int }

func TestUnmarshalNamesFieldsAsEncodingJSONReadsTheirTags(t *testing.T) {
	t.Parallel()
	lim := generous()
	lim.RefuseUnknownFields = true
	for _, body := range []string{
		`{"a·b":1}`, `{"Dot":1}`, `{"o":1}`, `{"Escaped":1}`, `{"Quoted":1}`, `{"'q":1}`,
		`{"Digit":1}`, `{"1'x":1}`, `{"c":1}`, `{"Cut":1}`, `{"X":1}`, `{"quotedEmbed":{}}`,
	} {
		var want tagNames
		dec := json.NewDecoder(strings.NewReader(body))
		dec.DisallowUnknownFields()
		wantErr := dec.Decode(&want)
		var got tagNames
		err := jsonx.Unmarshal([]byte(body), &got, lim)
		if (err != nil) != (wantErr != nil) || got != want {
			t.Errorf("Unmarshal(%s) = %+v, %v; encoding/json DisallowUnknownFields = %+v, %v", body, got, err, want, wantErr)
		}
		if err != nil && !errors.Is(err, jsonx.ErrUnknownField) {
			t.Errorf("Unmarshal(%s) = %v, want ErrUnknownField", body, err)
		}
	}
}

func TestUnmarshalAcceptsUnknownFieldsByDefault(t *testing.T) {
	t.Parallel()
	got := pair{A: 9}
	if err := jsonx.Unmarshal([]byte(`{"b":2,"zz":3}`), &got, generous()); err != nil {
		t.Fatalf("Unmarshal = %v, want nil with RefuseUnknownFields unset", err)
	}
	if got != (pair{B: 2}) {
		t.Errorf("destination = %+v, want {A:0 B:2}", got)
	}
}

func TestAnUnknownFieldErrorCarriesNoDocumentBytes(t *testing.T) {
	t.Parallel()
	const marker = "MARKERabcdefghij"
	lim := generous()
	lim.RefuseUnknownFields = true
	err := jsonx.Unmarshal([]byte(`{"a":1,"`+marker+`":"`+marker+`"}`), new(pair), lim)
	if !errors.Is(err, jsonx.ErrUnknownField) {
		t.Fatalf("Unmarshal = %v, want ErrUnknownField", err)
	}
	for _, format := range []string{"%s", "%v", "%+v", "%#v"} {
		if text := fmt.Sprintf(format, err); strings.Contains(text, "MARKER") {
			t.Errorf("Sprintf(%q, err) = %q, carries the member name", format, text)
		}
	}
}

// errOwnDecode is the error a destination's own decode method returns.
var errOwnDecode = errors.New("own decode refused")

// ownJSON and ownText are destinations whose own decode methods refuse.
type (
	ownJSON struct{}
	ownText struct{}
	ownFrom struct{}
	// ownNested calls Unmarshal itself, so its refusal is jsonx's own type.
	ownNested struct{}
)

func (*ownJSON) UnmarshalJSON([]byte) error { return errOwnDecode }
func (*ownText) UnmarshalText([]byte) error { return errOwnDecode }

func (*ownFrom) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	_ = dec.SkipValue()
	return errOwnDecode
}

func (*ownNested) UnmarshalJSON([]byte) error {
	var v pair
	return jsonx.Unmarshal([]byte(`{"a":1,"a":2}`), &v, jsonx.Limits{})
}

var (
	_ json.Unmarshaler         = (*ownJSON)(nil)
	_ encoding.TextUnmarshaler = (*ownText)(nil)
	_ jsonv2.UnmarshalerFrom   = (*ownFrom)(nil)
	_ json.Unmarshaler         = (*ownNested)(nil)
)

// TestUnmarshalReturnsADecodeFailureAsAValueError pins the line between the
// two kinds of refusal: every failure of the decode is a *jsonx.ValueError
// around the decoder's or the method's own error, and every refusal of the
// document by jsonx itself is not.
func TestUnmarshalReturnsADecodeFailureAsAValueError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
		dst  any
		lim  jsonx.Limits
		// inner reports whether the ValueError holds the expected error.
		inner func(error) bool
	}{
		{"a JSON kind its Go type refuses", `{"a":"x"}`, new(pair), jsonx.Limits{}, isTypeError},
		{"a number past its Go type's range", `300`, new(int8), jsonx.Limits{}, isTypeError},
		{"an UnmarshalJSON error", `{}`, new(ownJSON), jsonx.Limits{}, isOwnDecode},
		{"an UnmarshalText error", `"x"`, new(ownText), jsonx.Limits{}, isOwnDecode},
		{"an UnmarshalJSONFrom error", `{}`, new(ownFrom), jsonx.Limits{}, isOwnDecode},
		{"a method's own jsonx refusal", `{}`, new(ownNested), jsonx.Limits{}, isRepeatedKeyAt(7)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := jsonx.Unmarshal([]byte(tc.body), tc.dst, tc.lim)
			ve, ok := errors.AsType[*jsonx.ValueError](err)
			if !ok {
				t.Fatalf("Unmarshal = %v (%T), want a *jsonx.ValueError", err, err)
			}
			if !tc.inner(ve.Unwrap()) {
				t.Errorf("Unwrap() = %v (%T), want the decoder's or the method's own error", ve.Unwrap(), ve.Unwrap())
			}
			if ve.Error() != ve.Unwrap().Error() {
				t.Errorf("Error() = %q, want the inner error's text %q", ve.Error(), ve.Unwrap().Error())
			}
		})
	}
	for _, tc := range []struct {
		name string
		body string
		dst  any
		lim  jsonx.Limits
		want error
	}{
		{"a repeated key", `{"a":1,"a":2}`, new(pair), jsonx.Limits{}, jsonx.ErrDuplicateKey},
		{"text that is not UTF-8", "\"\xff\"", new(string), jsonx.Limits{}, jsonx.ErrInvalidUTF8},
		{"a document that is not JSON", `{"a":`, new(pair), jsonx.Limits{}, jsonx.ErrMalformed},
		{"data after the value", `1 2`, new(int), jsonx.Limits{}, jsonx.ErrTrailingData},
		{"an unknown member", `{"c":1}`, new(pair), jsonx.Limits{RefuseUnknownFields: true}, jsonx.ErrUnknownField},
		{"a bound", `[1,2]`, new([]int), jsonx.Limits{MaxElements: 1}, jsonx.ErrLimit},
		{"no destination", `1`, nil, jsonx.Limits{}, jsonx.ErrNoDestination},
		{"a negative bound", `1`, new(int), jsonx.Limits{MaxDepth: -1}, jsonx.ErrInvalidLimits},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := jsonx.Unmarshal([]byte(tc.body), tc.dst, tc.lim)
			if !errors.Is(err, tc.want) {
				t.Fatalf("Unmarshal = %v, want %v", err, tc.want)
			}
			if _, ok := errors.AsType[*jsonx.ValueError](err); ok {
				t.Errorf("Unmarshal = %v is a *jsonx.ValueError, want jsonx's own refusal of the document", err)
			}
		})
	}
}

func isTypeError(err error) bool {
	_, ok := errors.AsType[*json.UnmarshalTypeError](err)
	return ok
}

func isOwnDecode(err error) bool { return errors.Is(err, errOwnDecode) }

// isRepeatedKeyAt reports an *OffsetError for a repeated key at offset.
func isRepeatedKeyAt(offset int) func(error) bool {
	return func(err error) bool {
		oe, ok := errors.AsType[*jsonx.OffsetError](err)
		return ok && errors.Is(oe, jsonx.ErrDuplicateKey) && oe.Offset == offset
	}
}
