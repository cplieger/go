package jsonx_test

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/jsonx"
)

type faultItem struct {
	Tags map[string]int `json:"tags"`
	N    int            `json:"n"`
}

// faultOwn decodes itself, so encoding/json reports a fault inside it
// relative to faultItem, not to the struct holding it.
type faultOwn struct{ V faultItem }

func (o *faultOwn) UnmarshalJSON(b []byte) error { return json.Unmarshal(b, &o.V) }

// faultDoc holds no interface and no type that decodes itself outside the
// standard library's fixed set, so encoding/json's own Field is placed.
type faultDoc struct {
	At     time.Time            `json:"at"`
	ByName map[string]faultItem `json:"by_name"`
	Times  map[string]time.Time `json:"times"`
	Codes  map[int]string       `json:"codes"`
	Lists  map[int][]int        `json:"lists"`
	Ptr    *faultItem           `json:"ptr"`
	Name   string               `json:"name"`
	Items  []faultItem          `json:"items"`
	Fixed  [2]int               `json:"fixed"`
	Num    json.Number          `json:"num"`
	Raw    []byte               `json:"raw"`
	Flag   bool                 `json:"flag"`
}

// faultMixed holds an interface and a value that decodes itself, so no
// Field of encoding/json's own error is placed in it.
type faultMixed struct {
	Any  any      `json:"any"`
	Own  faultOwn `json:"own"`
	Name string   `json:"name"`
	// N shares faultOwn's inner member name, which a Field relative to
	// faultOwn's decode must not resolve to.
	N int `json:"n"`
}

// Named roots, which encoding/json names in UnmarshalTypeError.Struct.
type (
	faultItems  []faultItem
	faultByName map[string]faultItem
)

// Declared names holding a dot, which encoding/json's Field cannot tell
// from a nesting; dotMap's a then b reaches the same int as its a.b.
type (
	dotOnly struct {
		AB int `json:"a.b"`
	}
	dotStruct struct {
		A struct {
			X int `json:"x"`
		} `json:"a"`
		AB int `json:"a.b"`
	}
	dotMap struct {
		A  map[string]int `json:"a"`
		AB int            `json:"a.b"`
	}
)

// Shapes a dotted Field or a pointer can misplace a fault in.
type (
	keyBeside struct {
		A map[int]string `json:"a"`
		B []int          `json:"a.key"`
	}
	tagOptions struct {
		Items []int                     `json:"items,case:strict"`
		Extra map[string]map[string]int `json:",embed"`
	}
	droppedName struct {
		embedA
		embedB
		AB int `json:"ab"`
	}
	embedA    struct{ Ab int }
	embedB    struct{ Ab int }
	byDefault struct {
		M map[string]defaulted `json:"m"`
	}
	defaulted struct {
		Next *defaulted `json:"next"`
	}
	pastTheEnd struct {
		A [0]float64 `json:"a"`
		B any        `json:"a.0"`
	}
	intCounts struct {
		Counts map[int]int     `json:"counts"`
		Small  map[int8]int8   `json:"small"`
		Bytes  map[uint8]uint8 `json:"bytes"`
	}
	// delegatingCounts's Own decodes an inner counts map through
	// encoding/json/v2, whose error encoding/json labels with the outer root.
	delegatingCounts struct {
		Counts map[int]int    `json:"counts"`
		Own    delegateCounts `json:"own"`
	}
	delegateCounts struct {
		Counts map[string]int `json:"counts"`
	}
	// sharedPrefix's r holds two runs to one int, a then b and a.b; both
	// lie under r.
	sharedPrefix struct {
		R  innerFork `json:"r"`
		RA string    `json:"r.a"`
	}
	innerFork struct {
		A struct {
			B int `json:"b"`
		} `json:"a"`
		AB int `json:"a.b"`
	}
	numericName struct {
		Zero struct {
			N int `json:"n"`
		} `json:"0"`
	}
	// besideHidden embeds an unexported scalar, which encoding/json never
	// reads, whatever its tag.
	besideHidden struct {
		hiddenScalar `json:",embed"`
		Count        int `json:"count"`
	}
	delegating struct {
		A   any        `json:"a"`
		AN  string     `json:"a.n"`
		Own delegateV2 `json:"own"`
	}
	delegateV2 struct {
		X int `json:"a.n"`
	}
	hiddenScalar int
)

// UnmarshalJSON decodes through encoding/json/v2, whose error encoding/json
// labels with the outer root's name.
func (d *delegateV2) UnmarshalJSON(b []byte) error {
	return jsonv2.Unmarshal(b, (*struct {
		X int `json:"a.n"`
	})(d))
}

// UnmarshalJSON decodes through encoding/json/v2, as delegateV2's does.
func (d *delegateCounts) UnmarshalJSON(b []byte) error {
	return jsonv2.Unmarshal(b, (*struct {
		Counts map[string]int `json:"counts"`
	})(d))
}

// UnmarshalJSONFrom hands every value back to the default decoder.
func (*defaulted) UnmarshalJSONFrom(*jsontext.Decoder) error { return errors.ErrUnsupported }

// junkTag is a struct with a fallback map Extra under tag and a list a.k,
// built at run time because the linter refuses a malformed tag in a
// literal.
func junkTag(tag reflect.StructTag) reflect.Type {
	return reflect.StructOf([]reflect.StructField{
		{Name: "Extra", Type: reflect.TypeFor[map[string]map[string]int](), Tag: tag},
		{Name: "Items", Type: reflect.TypeFor[[]int](), Tag: `json:"a.k"`},
	})
}

// json.Unmarshal reads each of these tags as embed: an option with trailing
// bytes, and one straight after a quoted format value.
var (
	junkOption  = junkTag(`json:",embed!"`)
	afterFormat = junkTag(`json:",format:'x'embed"`)
)

var (
	faultDocType   = reflect.TypeFor[faultDoc]()
	faultMixedType = reflect.TypeFor[faultMixed]()
)

// nameKey names every map key as sent, the hook a caller answering the
// sender would pass.
func nameKey(key string) (string, bool) { return key, true }

func v1Err(doc string) error { return json.Unmarshal([]byte(doc), new(faultDoc)) }

func v2Err(doc string, opts ...jsonv2.Options) error {
	return jsonv2.Unmarshal([]byte(doc), new(faultDoc), opts...)
}

// jsontextErr is the error jsontext gives reading doc, which follows the
// document alone.
func jsontextErr(doc string) error {
	_, err := jsontext.NewDecoder(strings.NewReader(doc)).ReadValue()
	return err
}

func mustFault(t *testing.T, err error) *jsonx.DecodeFault {
	t.Helper()
	f, ok := jsonx.Fault(err, faultDocType)
	if !ok {
		t.Fatalf("Fault(%v) = false, want a DecodeFault", err)
	}
	return f
}

func TestFaultPaths(t *testing.T) {
	cases := []struct {
		err   error
		class error
		// dst is the type decoded into, faultDoc where nil.
		dst             reflect.Type
		name, path      string
		named           string
		want, got       string
		offset          int64
		hasOffsetChecks bool
	}{
		{name: "v1 member", err: v1Err(`{"name":5}`), class: jsonx.ErrWrongKind, path: "name", named: "name", want: "string", got: "number", offset: 9, hasOffsetChecks: true},
		{name: "v1 case variant renders the declared name", err: v1Err(`{"NAME":5}`), class: jsonx.ErrWrongKind, path: "name", named: "name", want: "string", got: "number"},
		{name: "v1 index", err: v1Err(`{"items":[{"n":1},{"n":"x"}]}`), class: jsonx.ErrWrongKind, path: "items[1].n", named: "items[1].n", want: "number", got: "string"},
		{name: "v1 array", err: v1Err(`{"fixed":[1,true]}`), class: jsonx.ErrWrongKind, path: "fixed[1]", named: "fixed[1]", want: "number", got: "boolean"},
		{name: "v1 pointer", err: v1Err(`{"ptr":{"n":[]}}`), class: jsonx.ErrWrongKind, path: "ptr.n", named: "ptr.n", want: "number", got: "array"},
		{name: "v1 member-less map takes the dotted rest as one key", err: v1Err(`{"items":[{"tags":{"a.b":"x"}}]}`), class: jsonx.ErrWrongKind, path: "items[0].tags[*]", named: "items[0].tags[a.b]", want: "number", got: "string"},
		{name: "v1 self-decoding values take the dotted rest as one key", err: v1Err(`{"times":{"a.b.c":5}}`), class: jsonx.ErrWrongKind, path: "times[*]", named: "times[a.b.c]", got: "number"},
		{name: "v1 member-less map takes a key of dots and digits whole", err: v1Err(`{"items":[{"tags":{"a.1.2":"x"}}]}`), class: jsonx.ErrWrongKind, path: "items[0].tags[*]", named: "items[0].tags[a.1.2]", want: "number", got: "string"},
		{name: "v1 key under struct values ends the path at the map", err: v1Err(`{"by_name":{"a.n":{"n":"x"}}}`), class: jsonx.ErrWrongKind, path: "by_name", named: "by_name", want: "number", got: "string"},
		{name: "v1 key of dots and digits under list values ends the path at the map", err: v1Err(`{"lists":{"key.123":[]}}`), class: jsonx.ErrWrongKind, path: "lists", named: "lists", want: "number", got: "number"},
		{name: "v1 key with / and ~ is unescaped", err: v1Err(`{"items":[{"tags":{"a/b":"x"}}]}`), class: jsonx.ErrWrongKind, path: "items[0].tags[*]", named: "items[0].tags[a/b]", want: "number", got: "string"},
		{name: "v1 key with ~ is unescaped", err: v1Err(`{"items":[{"tags":{"a~1":"x"}}]}`), class: jsonx.ErrWrongKind, path: "items[0].tags[*]", named: "items[0].tags[a~1]", want: "number", got: "string"},
		{name: "v1 named slice root", err: json.Unmarshal([]byte(`[{"n":"x"}]`), new(faultItems)), dst: reflect.TypeFor[faultItems](), class: jsonx.ErrWrongKind, path: "[0].n", named: "[0].n", want: "number", got: "string"},
		{name: "v1 named map root of structs has no path", err: json.Unmarshal([]byte(`{"k":{"n":"x"}}`), new(faultByName)), dst: reflect.TypeFor[faultByName](), class: jsonx.ErrWrongKind, want: "number", got: "string"},
		{name: "v2 named map root", err: jsonv2.Unmarshal([]byte(`{"k.n":{"n":"x"}}`), new(faultByName)), dst: reflect.TypeFor[faultByName](), class: jsonx.ErrWrongKind, path: "[*].n", named: "[k.n].n", want: "number", got: "string"},
		{name: "v1 dotted declared name", err: json.Unmarshal([]byte(`{"a.b":"x"}`), new(dotOnly)), dst: reflect.TypeFor[dotOnly](), class: jsonx.ErrWrongKind, path: "a.b", named: "a.b", want: "number", got: "string"},
		{name: "v1 dotted declared name beside a struct a", err: json.Unmarshal([]byte(`{"a.b":"x"}`), new(dotStruct)), dst: reflect.TypeFor[dotStruct](), class: jsonx.ErrWrongKind, path: "a.b", named: "a.b", want: "number", got: "string"},
		{name: "v1 dotted declared name beside a map a has no path", err: json.Unmarshal([]byte(`{"a.b":"x"}`), new(dotMap)), dst: reflect.TypeFor[dotMap](), class: jsonx.ErrWrongKind, want: "number", got: "string"},
		{name: "v2 dotted declared name", err: jsonv2.Unmarshal([]byte(`{"a.b":"x"}`), new(dotMap)), dst: reflect.TypeFor[dotMap](), class: jsonx.ErrWrongKind, path: "a.b", named: "a.b", want: "number", got: "string"},
		{name: "v1 map key error stops at the map", err: v1Err(`{"codes":{"x":"a"}}`), class: jsonx.ErrWrongKind, path: "codes", named: "codes", want: "number", got: "number"},
		{name: "v1 refused key beside a dotted list has no path", err: json.Unmarshal([]byte(`{"a":{"key.123":"ok"}}`), new(keyBeside)), dst: reflect.TypeFor[keyBeside](), class: jsonx.ErrWrongKind, want: "number", got: "number"},
		{name: "v1 key under values that can decode by default has no path", err: json.Unmarshal([]byte(`{"m":{"k":{"next":[]}}}`), new(byDefault)), dst: reflect.TypeFor[byDefault](), class: jsonx.ErrWrongKind, got: "array"},
		{name: "v1 interface beside an index past an array's end has no path", err: json.Unmarshal([]byte(`{"a.0":1e1000}`), new(pastTheEnd)), dst: reflect.TypeFor[pastTheEnd](), class: jsonx.ErrWrongKind, want: "number", got: "number"},
		{name: "v1 interface beside a run the fault is not of has no path", err: json.Unmarshal([]byte(`{"own":{"a.n":"x"}}`), new(delegating)), dst: reflect.TypeFor[delegating](), class: jsonx.ErrWrongKind, want: "number", got: "string"},
		{name: "v1 option with trailing bytes ends the path", err: json.Unmarshal([]byte(`{"a":{"k.123":"x"}}`), reflect.New(junkOption).Interface()), dst: junkOption, class: jsonx.ErrWrongKind, want: "number", got: "string"},
		{name: "v1 bad value under a canonical int key names it", err: json.Unmarshal([]byte(`{"counts":{"42":"x"}}`), new(intCounts)), dst: reflect.TypeFor[intCounts](), class: jsonx.ErrWrongKind, path: "counts[*]", named: "counts[42]", want: "number", got: "string"},
		{name: "v1 refused int key of an int map ends at the map", err: json.Unmarshal([]byte(`{"counts":{"x":1}}`), new(intCounts)), dst: reflect.TypeFor[intCounts](), class: jsonx.ErrWrongKind, path: "counts", named: "counts", want: "number", got: "number"},
		{name: "v1 bad value under a padded int key names it", err: json.Unmarshal([]byte(`{"counts":{"0042":"x"}}`), new(intCounts)), dst: reflect.TypeFor[intCounts](), class: jsonx.ErrWrongKind, path: "counts[*]", named: "counts[0042]", want: "number", got: "string"},
		{name: "v1 bad value under a signed int key names it", err: json.Unmarshal([]byte(`{"counts":{"+42":"x"}}`), new(intCounts)), dst: reflect.TypeFor[intCounts](), class: jsonx.ErrWrongKind, path: "counts[*]", named: "counts[+42]", want: "number", got: "string"},
		{name: "v1 bad value under a null int key names it", err: json.Unmarshal([]byte(`{"counts":{"null":"x"}}`), new(intCounts)), dst: reflect.TypeFor[intCounts](), class: jsonx.ErrWrongKind, path: "counts[*]", named: "counts[null]", want: "number", got: "string"},
		{name: "v1 int key past its type's width ends at the map", err: json.Unmarshal([]byte(`{"small":{"300":1}}`), new(intCounts)), dst: reflect.TypeFor[intCounts](), class: jsonx.ErrWrongKind, path: "small", named: "small", want: "number", got: "number"},
		{name: "v1 bad value under a padded uint key names it", err: json.Unmarshal([]byte(`{"bytes":{"007":"x"}}`), new(intCounts)), dst: reflect.TypeFor[intCounts](), class: jsonx.ErrWrongKind, path: "bytes[*]", named: "bytes[007]", want: "number", got: "string"},
		{name: "v1 signed uint key ends at the map", err: json.Unmarshal([]byte(`{"bytes":{"+1":1}}`), new(intCounts)), dst: reflect.TypeFor[intCounts](), class: jsonx.ErrWrongKind, path: "bytes", named: "bytes", want: "number", got: "number"},
		{name: "v1 int key beside a delegating decoder has no path", err: json.Unmarshal([]byte(`{"own":{"counts":{"42":"x"}}}`), new(delegatingCounts)), dst: reflect.TypeFor[delegatingCounts](), class: jsonx.ErrWrongKind, want: "number", got: "string"},
		{name: "v1 inner fork keeps the prefix both runs share", err: json.Unmarshal([]byte(`{"r":{"a":{"b":"x"}}}`), new(sharedPrefix)), dst: reflect.TypeFor[sharedPrefix](), class: jsonx.ErrWrongKind, path: "r", named: "r", want: "number", got: "string"},
		{name: "v1 option after a quoted format value ends the path", err: json.Unmarshal([]byte(`{"a":{"k.123":"x"}}`), reflect.New(afterFormat).Interface()), dst: afterFormat, class: jsonx.ErrWrongKind, want: "number", got: "string"},
		{name: "v1 unexported embedded scalar does not end the path", err: json.Unmarshal([]byte(`{"count":"x"}`), &besideHidden{hiddenScalar: 1}), dst: reflect.TypeFor[besideHidden](), class: jsonx.ErrWrongKind, path: "count", named: "count", want: "number", got: "string"},
		{name: "v1 name two embedded fields drop takes its folded match", err: json.Unmarshal([]byte(`{"Ab":"x"}`), new(droppedName)), dst: reflect.TypeFor[droppedName](), class: jsonx.ErrWrongKind, path: "ab", named: "ab", want: "number", got: "string"},
		{name: "v1 case and embed options end the path", err: json.Unmarshal([]byte(`{"ITEMS":{"123":"x"}}`), new(tagOptions)), dst: reflect.TypeFor[tagOptions](), class: jsonx.ErrWrongKind, want: "number", got: "string"},
		{name: "v2 case and embed options end the path", err: jsonv2.Unmarshal([]byte(`{"ITEMS":{"123":"x"}}`), new(tagOptions)), dst: reflect.TypeFor[tagOptions](), class: jsonx.ErrWrongKind, want: "number", got: "string"},
		{name: "v1 json.Number takes no one kind", err: v1Err(`{"num":"nope"}`), class: jsonx.ErrWrongKind, got: "string"},
		{name: "v1 []byte takes no one kind", err: v1Err(`{"raw":1}`), class: jsonx.ErrWrongKind, path: "raw", named: "raw", got: "number"},
		{name: "v1 inside a self-decoding type has no path", err: json.Unmarshal([]byte(`{"own":{"n":"x"}}`), new(faultMixed)), dst: faultMixedType, class: jsonx.ErrWrongKind, want: "number", got: "string"},
		{name: "v1 member beside an interface and a self-decoding type has no path", err: json.Unmarshal([]byte(`{"name":5}`), new(faultMixed)), dst: faultMixedType, class: jsonx.ErrWrongKind, want: "string", got: "number"},
		{name: "v1 top level", err: v1Err(`[1]`), class: jsonx.ErrWrongKind, want: "object", got: "array"},
		{name: "v1 fraction for an int", err: v1Err(`{"items":[{"n":1.5}]}`), class: jsonx.ErrWrongKind, path: "items[0].n", named: "items[0].n", want: "number", got: "number"},
		{name: "v1 syntax", err: v1Err(`{"name":`), class: jsonx.ErrMalformed, offset: 8, hasOffsetChecks: true},
		{name: "v2 time.ParseError", err: v2Err(`{"times":{"k":"nope"}}`), class: jsonx.ErrWrongKind, path: "times[*]", named: "times[k]", got: "string"},
		{name: "v2 pointer key is unescaped", err: v2Err(`{"times":{"a/b~c":"nope"}}`), class: jsonx.ErrWrongKind, path: "times[*]", named: "times[a/b~c]", got: "string"},
		{name: "v2 member", err: v2Err(`{"flag":"x"}`), class: jsonx.ErrWrongKind, path: "flag", named: "flag", want: "boolean", got: "string", offset: 8, hasOffsetChecks: true},
		{name: "v2 unknown member ends the path", err: v2Err(`{"ptr":{"zz":1}}`, jsonv2.RejectUnknownMembers(true)), class: jsonx.ErrUnknownField, path: "ptr", named: "ptr"},
		{name: "v2 case-variant unknown member at the top", err: v2Err(`{"NAME":"a"}`, jsonv2.RejectUnknownMembers(true)), class: jsonx.ErrUnknownField},
		{name: "v2 case-variant unknown member is placed at its object", err: v2Err(`{"ptr":{"N":1}}`, jsonv2.RejectUnknownMembers(true)), class: jsonx.ErrUnknownField, path: "ptr", named: "ptr"},
		{name: "jsontext duplicate ends before an index", err: v2Err(`{"items":[{"n":1,"n":2}]}`), class: jsonx.ErrDuplicateKey, path: "items", named: "items"},
		{name: "jsontext object where a list is declared ends before the key", err: jsontextErr(`{"items":{"123":{"n":1,"n":2}}}`), class: jsonx.ErrDuplicateKey, path: "items", named: "items"},
		{name: "jsontext duplicate under a map ends before the key", err: v2Err(`{"by_name":{"k":{"n":1,"n":2}}}`), class: jsonx.ErrDuplicateKey, path: "by_name", named: "by_name"},
		{name: "jsontext under a name two embedded fields drop has no path", err: jsonv2.Unmarshal([]byte(`{"Ab":[{"n":1,"n":2}]}`), new(droppedName)), dst: reflect.TypeFor[droppedName](), class: jsonx.ErrDuplicateKey},
		{name: "jsontext under a name an index could be has no path", err: jsontextErr(`[{"n":1,"n":2}]`), dst: reflect.TypeFor[numericName](), class: jsonx.ErrDuplicateKey},
		{name: "jsontext under an interface ends the path", err: jsonv2.Unmarshal([]byte(`{"any":{"x":{"a":1,"a":2}}}`), new(faultMixed)), dst: faultMixedType, class: jsonx.ErrDuplicateKey, path: "any", named: "any"},
		{name: "jsontext under an undeclared member has no path", err: v2Err(`{"extra":{"a":1,"a":2}}`), class: jsonx.ErrDuplicateKey},
		{name: "jsontext malformed", err: v2Err(`{"name" 1}`), class: jsonx.ErrMalformed, path: "name", named: "name"},
		{name: "jsonx duplicate", err: jsonx.Unmarshal([]byte(`{"name":"a","name":"b"}`), new(faultDoc), jsonx.Limits{}), class: jsonx.ErrDuplicateKey, offset: 12, hasOffsetChecks: true},
		{name: "jsonx limit", err: jsonx.Unmarshal([]byte(`[[1]]`), new([][]int), jsonx.Limits{MaxDepth: 1}), class: jsonx.ErrLimit, offset: 2, hasOffsetChecks: true},
		{name: "jsonx passes encoding/json's fault through", err: jsonx.Unmarshal([]byte(`{"items":[{"n":"x"}]}`), new(faultDoc), jsonx.Limits{}), class: jsonx.ErrWrongKind, path: "items[0].n", named: "items[0].n", want: "number", got: "string"},
		{name: "wrapped", err: fmt.Errorf("load: %w", v1Err(`{"name":5}`)), class: jsonx.ErrWrongKind, path: "name", named: "name", want: "string", got: "number"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dst := c.dst
			if dst == nil {
				dst = faultDocType
			}
			f, ok := jsonx.Fault(c.err, dst)
			if !ok {
				t.Fatalf("Fault(%v) = false, want a DecodeFault", c.err)
			}
			if !errors.Is(f, c.class) || f.Class != c.class {
				t.Errorf("Class = %v, want %v", f.Class, c.class)
			}
			if got := f.Path(nil); got != c.path {
				t.Errorf("Path(nil) = %q, want %q", got, c.path)
			}
			if got := f.Path(nameKey); got != c.named {
				t.Errorf("Path(nameKey) = %q, want %q", got, c.named)
			}
			if f.Want != c.want || f.Got != c.got {
				t.Errorf("Want, Got = %q, %q, want %q, %q", f.Want, f.Got, c.want, c.got)
			}
			if c.hasOffsetChecks && f.Offset != c.offset {
				t.Errorf("Offset = %d, want %d", f.Offset, c.offset)
			}
		})
	}
}

func TestFaultError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"path and kinds", v1Err(`{"name":5}`), "jsonx: value does not fit its Go type at byte 9 in name: want string, got number"},
		{"map key as [*]", v2Err(`{"times":{"k":"nope"}}`), "jsonx: value does not fit its Go type at byte 14 in times[*]"},
		{"equal kinds are left out", v1Err(`{"items":[{"n":1.5}]}`), "jsonx: value does not fit its Go type at byte 18 in items[0].n"},
		{"no path", v1Err(`{"name":`), "jsonx: malformed JSON at byte 8"},
		{"no want for json.Number", v1Err(`{"num":"nope"}`), "jsonx: value does not fit its Go type at byte 0"},
		{"no want for []byte", v1Err(`{"raw":1}`), "jsonx: value does not fit its Go type at byte 8 in raw"},
		{"placed by Unmarshal", jsonx.Unmarshal([]byte(" \n"+`{"items":[{"n":1.5}]}`), new(faultDoc), jsonx.Limits{}), "jsonx: value does not fit its Go type at byte 20 in items[0].n"},
		{"unplaced has no offset", jsonx.Unmarshal([]byte(`{"own":{"n":"x"}}`), new(faultMixed), jsonx.Limits{}), "jsonx: value does not fit its Go type: want number, got string"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := mustFault(t, c.err).Error(); got != c.want {
				t.Errorf("Error() = %q, want %q", got, c.want)
			}
		})
	}
	t.Run("zero", func(t *testing.T) {
		if got := (&jsonx.DecodeFault{}).Error(); got != "jsonx: refused at byte 0" {
			t.Errorf("Error() = %q", got)
		}
	})
}

func TestFaultMapKeyHook(t *testing.T) {
	f := mustFault(t, v2Err(`{"by_name":{"a.n":{"tags":{"k":"x"}}}}`))
	t.Run("names each key in turn", func(t *testing.T) {
		var keys []string
		got := f.Path(func(key string) (string, bool) {
			keys = append(keys, key)
			return strings.ToUpper(key), true
		})
		if got != "by_name[A.N].tags[K]" || strings.Join(keys, ",") != "a.n,k" {
			t.Errorf("Path = %q, keys %q", got, keys)
		}
	})
	t.Run("false ends the path before the element", func(t *testing.T) {
		got := f.Path(func(key string) (string, bool) { return key, key != "k" })
		if got != "by_name[a.n].tags" {
			t.Errorf("Path = %q, want by_name[a.n].tags", got)
		}
	})
}

func TestFaultUnread(t *testing.T) {
	cases := map[string]error{
		"nil":    nil,
		"reader": io.ErrUnexpectedEOF,
		// encoding/json reports a time it cannot parse with no field and
		// no offset, so there is nothing to place.
		"v1 time.ParseError": v1Err(`{"at":"nope"}`),
		"config":             jsonx.Unmarshal([]byte(`1`), new(int), jsonx.Limits{MaxDepth: -1}),
	}
	for name, err := range cases {
		t.Run(name, func(t *testing.T) {
			if f, ok := jsonx.Fault(err, faultDocType); ok {
				t.Errorf("Fault(%v) = %v, true, want false", err, f)
			}
		})
	}
	t.Run("v2 time.ParseError is placed", func(t *testing.T) {
		if got := mustFault(t, v2Err(`{"at":"nope"}`)).Path(nil); got != "at" {
			t.Errorf("Path = %q, want at", got)
		}
	})
}

// TestFaultInputFree feeds secretText as member names, keys and values; no
// rendering but a hook's may hold it.
func TestFaultInputFree(t *testing.T) {
	s := secretText
	errs := []error{
		v1Err(`{"by_name":{"` + s + `":{"n":"` + s + `"}}}`),
		v1Err(`{"items":[{"tags":{"` + s + `.x":"` + s + `"}}]}`),
		v1Err(`{"items":{"` + s + `":1}}`),
		v1Err(`{"items":[{"n":"` + s + `"}],"` + s + `":`),
		v2Err(`{"times":{"` + s + `":"` + s + `"}}`),
		v2Err(`{"ptr":{"`+s+`":1}}`, jsonv2.RejectUnknownMembers(true)),
		v2Err(`{"` + s + `":{"a":1,"a":2}}`),
		v2Err(`{"by_name":{"` + s + `":{"n":1,"n":2}}}`),
		jsonx.Unmarshal([]byte(`{"`+s+`":1}`), new(faultDoc), jsonx.Limits{RefuseUnknownFields: true}),
	}
	for i, err := range errs {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			f := mustFault(t, err)
			assertInputFree(t, f)
			if strings.Contains(f.Path(nil), s) {
				t.Errorf("Path(nil) = %q holds the document's text", f.Path(nil))
			}
		})
	}
}

type splitLeaf struct {
	N int `json:"n"`
}

type splitRoot struct {
	M map[string]map[string]splitLeaf `json:"m"`
}

// TestFaultAmbiguousDottedKey: the Field m.a.n.n.n splits as m[a.n][n].n,
// the document's, and as m[a][n.n].n, so encoding/json's Field cannot say
// which key it was and the path ends at the map; v2's pointer can.
func TestFaultAmbiguousDottedKey(t *testing.T) {
	doc := []byte(`{"m":{"a.n":{"n":{"n":"x"}}}}`)
	rt := reflect.TypeFor[splitRoot]()
	f, ok := jsonx.Fault(json.Unmarshal(doc, new(splitRoot)), rt)
	if !ok || f.Path(nameKey) != "m" {
		t.Errorf("v1 Path = %v, want m", f)
	}
	g, ok := jsonx.Fault(jsonv2.Unmarshal(doc, new(splitRoot)), rt)
	if !ok || g.Path(nameKey) != "m[a.n][n].n" {
		t.Errorf("v2 Path = %v, want m[a.n][n].n", g)
	}
}
