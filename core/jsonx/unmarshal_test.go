package jsonx_test

import (
	"encoding"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/jsonx"
)

var errOwn = errors.New("the type's own refusal of \"secret\"")

// own decodes itself.
type own struct{ N int }

func (o *own) UnmarshalJSON(b []byte) error {
	switch string(b) {
	case `"bad"`:
		return errOwn
	case "null":
		o.N = -1
		return nil
	}
	return json.Unmarshal(b, &o.N)
}

type inner struct {
	Deep string `json:"deep"`
}

type item struct {
	Raw   jsontext.Value `json:"raw"`
	Any   any            `json:"any"`
	Map   map[string]int `json:"map"`
	Keys  map[int]string `json:"keys"`
	Hosts map[string]struct {
		Ports []int8 `json:"ports"`
	} `json:"hosts"`
	Addr   *netip.Addr           `json:"addr"`
	Tags   []string              `json:"tags"`
	Bytes  []byte                `json:"bytes"`
	Count  jsonx.TolerantZeroInt `json:"count"`
	Strict jsonx.StrictInt       `json:"strict"`
	Own    own                   `json:"own"`
	N      int                   `json:"n"`
	OK     bool                  `json:"ok"`
}

type doc struct {
	inner
	Items []item `json:"items"`
}

// The place, the kind and the text of every refusal. The offsets are counted in
// the document by hand.
func TestARefusalSaysWhatAndWhere(t *testing.T) {
	t.Parallel()
	lim := jsonx.Limits{MaxElements: 20, MaxDepth: 8, RefuseUnknownFields: true}
	for in, want := range map[string]string{
		`{"items":[{"n":"x"}]}`:                              "wrong type at byte 15 in items[0].n: want number, got string",
		`{"items":[{"n":1.5}]}`:                              "wrong type at byte 15 in items[0].n",
		`{"items":[{"ok":0}]}`:                               "wrong type at byte 16 in items[0].ok: want boolean, got number",
		`{"items":[{"n":1},{"tags":["a",true]}]}`:            "wrong type at byte 31 in items[1].tags[1]: want string, got boolean",
		`{"items":[{"tags":{}}]}`:                            "wrong type at byte 18 in items[0].tags: want array, got object",
		`{"items":[{"bytes":[1]}]}`:                          "wrong type at byte 19 in items[0].bytes: want string, got array",
		`{"items":[[]]}`:                                     "wrong type at byte 10 in items[0]: want object, got array",
		`{"items":[{"own":"bad"}]}`:                          "wrong type at byte 17 in items[0].own",
		`{"items":[{"strict":"x"}]}`:                         "wrong type at byte 20 in items[0].strict",
		`{"items":[{"addr":"x"}]}`:                           "wrong type at byte 18 in items[0].addr",
		`{"items":[{"map":{"secret":"x"}}]}`:                 "wrong type at byte 27 in items[0].map[*]: want number, got string",
		`{"items":[{"keys":{"secret":"y"}}]}`:                "wrong type at byte 19 in items[0].keys[*]: want number, got string",
		`{"items":[{"hosts":{"secret":{"ports":[1,300]}}}]}`: "wrong type at byte 41 in items[0].hosts[*].ports[1]",
		`{"deep":5}`:                                         "wrong type at byte 8 in deep: want string, got number",
		`[]`:                                                 "wrong type at byte 0: want object, got array",

		`{"items":[{"n":1,"n":2}]}`:                   "duplicate name at byte 17 in items[0].n",
		`{"items":[{"map":{"secret":1,"secret":2}}]}`: "duplicate name at byte 29 in items[0].map[*]",
		`{"items":[{"any":{"secret":1,"secret":2}}]}`: "duplicate name at byte 29 in items[0].any",
		`{"items":[{"raw":{"secret":1,"secret":2}}]}`: "duplicate name at byte 29 in items[0].raw",

		`{"secret":5}`:              "unknown field at byte 1",
		`{"items":[{"n":1,"N":2}]}`: "unknown field at byte 17 in items[0]",

		"{\"deep\":\"secret\xff\"}":         "invalid utf8 at byte 15 in deep",
		`{"deep":"secret\ud800"}`:           "invalid utf8 at byte 15 in deep",
		"{\"deep\":\"a\",\"secret\xff\":1}": "invalid utf8 at byte 19",

		``:                        "malformed at byte 0",
		`{"deep":"secret}`:        "malformed at byte 16 in deep",
		`{"deep":secret}`:         "malformed at byte 8 in deep",
		`{"deep":"\ud83d`:         "malformed at byte 9 in deep", // cut off in an emoji
		"{\"deep\":\"\xf0\x9f":    "malformed at byte 9 in deep",
		"{\"deep\":\"a\xff\tb\"}": "invalid utf8 at byte 10 in deep", // the tab comes after it
		`{"deep":"a",}`:           "malformed at byte 11",            // the comma
		"{\"deep\":\"a\tb\"}":     "malformed at byte 10 in deep",
		`{"deep":5,"items":}`:     "malformed at byte 18 in items", // before the wrong type

		`{"deep":"a"} secret`: "trailing data at byte 13",
		`{"deep":"a"}{}`:      "trailing data at byte 12",

		`[[[[[[[[[1]]]]]]]]]`: "too deep, over 8 at byte 8",
		`{"items":[{"raw":[` + strings.Repeat("1,", 20) + `1]}]}`: "too many elements, over 20 at byte 52",
	} {
		err := jsonx.Unmarshal([]byte(in), new(doc), lim)
		refused, ok := errors.AsType[*jsonx.Error](err)
		if !ok || err.Error() != "jsonx: "+want {
			t.Errorf("%s\n got  %v\n want jsonx: %s", in, err, want)
			continue
		}
		if words := strings.ReplaceAll(string(refused.Kind), "_", " "); !strings.HasPrefix(want, words) {
			t.Errorf("%s: Kind = %q, want the kind its text names", in, refused.Kind)
		}
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%d", "%x"} {
			for _, printed := range []string{fmt.Sprintf(verb, err), fmt.Sprintf(verb, *refused), fmt.Sprintf(verb, struct{ e jsonx.Error }{*refused})} {
				if strings.Contains(printed, "secret") {
					t.Errorf("%s prints document text under %s: %s", in, verb, printed)
				}
			}
		}
	}
}

func TestADocumentOverMaxBytesIsNotRead(t *testing.T) {
	t.Parallel()
	in := []byte(`"12345678"`)
	if err := jsonx.Unmarshal(in, new(string), jsonx.Limits{MaxBytes: len(in)}); err != nil {
		t.Errorf("%d bytes under a limit of %d = %v, want them read", len(in), len(in), err)
	}
	err := jsonx.Unmarshal(in, new(string), jsonx.Limits{MaxBytes: len(in) - 1})
	refused, ok := errors.AsType[*jsonx.Error](err)
	if !ok || refused.Kind != jsonx.TooLong || refused.Limit != 9 || refused.Offset != 9 || err.Error() != "jsonx: too long, over 9" {
		t.Errorf("10 bytes under a limit of 9 = %v, want too long, over 9", err)
	}
}

// An app shows a map's key only where it says so.
func TestAPathShowsAKeyWhereAsked(t *testing.T) {
	t.Parallel()
	err := jsonx.Unmarshal([]byte(`{"items":[{"hosts":{"nas":{"ports":["x"]}}}]}`), new(doc), jsonx.Limits{})
	refused, ok := errors.AsType[*jsonx.Error](err)
	if !ok {
		t.Fatalf("%v is no *jsonx.Error", err)
	}
	if got := refused.Path(func(key string) (string, bool) { return key, true }); got != "items[0].hosts[nas].ports[0]" {
		t.Errorf("Path with the key shown = %q", got)
	}
	if got := refused.Path(func(string) (string, bool) { return "", false }); got != "items[0].hosts" {
		t.Errorf("Path ended at the key = %q", got)
	}
}

func TestATypesOwnErrorIsFound(t *testing.T) {
	t.Parallel()
	if err := jsonx.Unmarshal([]byte(`{"items":[{"own":"bad"}]}`), new(doc), jsonx.Limits{}); !errors.Is(err, errOwn) {
		t.Errorf("%v hides the type's own error", err)
	}
	err := jsonx.Unmarshal([]byte(`{"items":[{"strict":1.5}]}`), new(doc), jsonx.Limits{})
	if own, ok := errors.AsType[*jsonx.ParseError](err); !ok || own.Reason != jsonx.ReasonFloatForm {
		t.Errorf("%v hides the *ParseError of a StrictInt", err)
	}
}

func TestWhatIsRead(t *testing.T) {
	t.Parallel()
	var got doc
	in := ` {"deep":"\u2028\ud83d\ude00","ID":1,"items":[{"n":-5,"any":{"id":9007199254740993,"x":[1.50]},"map":{"A":1,"a":2},
		"count":"12","own":7,"addr":"192.0.2.1","bytes":"AQI=","raw":{"k":[ 1 ]}},{"map":null,"tags":[null]}]}` + "\n"
	if err := jsonx.Unmarshal([]byte(in), &got, jsonx.Limits{}); err != nil {
		t.Fatal(err)
	}
	addr := netip.MustParseAddr("192.0.2.1")
	want := doc{Deep: "\u2028😀", Items: []item{
		{
			N: -5, Any: map[string]any{"id": json.Number("9007199254740993"), "x": []any{json.Number("1.50")}},
			Map: map[string]int{"A": 1, "a": 2}, Count: 12, Own: own{7}, Addr: &addr, Bytes: []byte{1, 2}, Raw: jsontext.Value(`{"k":[ 1 ]}`),
		},
		{Tags: []string{""}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	if err := jsonx.Unmarshal([]byte(`null`), &got, jsonx.Limits{}); err != nil || !reflect.DeepEqual(got, doc{}) {
		t.Errorf("null over a value = %+v, %v, want it replaced", got, err)
	}
}

// Go makes a 0 of a null in a list: a season 0, a tag "".
func TestANullInAList(t *testing.T) {
	t.Parallel()
	lim := jsonx.Limits{RefuseNullItems: true}
	for in, want := range map[string]string{
		`{"items":[{"tags":["a",null]}]}`:                   "jsonx: null item at byte 23 in items[0].tags[1]",
		`{"items":[null]}`:                                  "jsonx: null item at byte 10 in items[0]",
		`{"items":[{"hosts":{"secret":{"ports":[null]}}}]}`: "jsonx: null item at byte 39 in items[0].hosts[*].ports[0]",
	} {
		if err := jsonx.Unmarshal([]byte(in), new(doc), lim); err == nil || err.Error() != want {
			t.Errorf("%s\n got  %v\n want %s", in, err, want)
		}
		if err := jsonx.Unmarshal([]byte(in), new(doc), jsonx.Limits{}); err != nil {
			t.Errorf("%s with the limit off = %v, want it read", in, err)
		}
	}
	var got struct {
		Pointers []*int         `json:"pointers"`
		Lists    [][]int        `json:"lists"`
		Anys     []any          `json:"anys"`
		Own      []own          `json:"own"`
		List     []int          `json:"list"`
		N        int            `json:"n"`
		Map      map[string]int `json:"map"`
	}
	in := `{"pointers":[null],"lists":[null],"anys":[null,5],"own":[null],"list":null,"n":null,"map":{"a":null},"other":[null]}`
	if err := jsonx.Unmarshal([]byte(in), &got, lim); err != nil || got.Own[0].N != -1 || got.Anys[1] != json.Number("5") {
		t.Errorf("a null where it means something = %+v, %v, want it read", got, err)
	}
}

func TestAFailureLeavesTheValueAsItWas(t *testing.T) {
	t.Parallel()
	was := map[string]int{"a": 1}
	got := was
	for _, in := range []string{`{"b":2,"c":"x"}`, `{"b":2`, `{"b":2,"b":3}`, `{"b":2} {}`} {
		if err := jsonx.Unmarshal([]byte(in), &got, jsonx.Limits{}); err == nil || !reflect.DeepEqual(got, map[string]int{"a": 1}) {
			t.Errorf("%s = %v and left %v, want an error and the old value", in, err, got)
		}
	}
	if err := jsonx.Unmarshal([]byte(`{"b":2}`), &got, jsonx.Limits{}); err != nil || len(got) != 1 || len(was) != 1 || was["a"] != 1 {
		t.Errorf("after a success the value is %v and the map it was %v, %v, want one replaced and the other untouched", got, was, err)
	}
}

// A zero limit is the default and never "none".
func TestTheDefaultLimits(t *testing.T) {
	t.Parallel()
	def := jsonx.DefaultLimits()
	list := func(n int) []byte { return []byte("[" + strings.TrimSuffix(strings.Repeat("0,", n), ",") + "]") }
	nest := func(n int) []byte { return []byte(strings.Repeat("[", n) + strings.Repeat("]", n)) }
	text := func(n int) []byte { return []byte(`"` + strings.Repeat("a", n-2) + `"`) }
	for kind, at := range map[jsonx.Kind]func(over int) []byte{
		jsonx.TooManyElements: func(over int) []byte { return list(def.MaxElements + over) },
		jsonx.TooDeep:         func(over int) []byte { return nest(def.MaxDepth + over) },
		jsonx.TooLong:         func(over int) []byte { return text(def.MaxBytes + over) },
	} {
		if err := jsonx.Unmarshal(at(0), new(any), jsonx.Limits{}); err != nil {
			t.Errorf("at the default limit: %v, want it read", err)
		}
		if e, ok := errors.AsType[*jsonx.Error](jsonx.Unmarshal(at(1), new(any), jsonx.Limits{})); !ok || e.Kind != kind {
			t.Errorf("one over the default limit = %v, want %s", e, kind)
		}
	}
}

func TestAWrongCallIsNoFaultOfTheDocument(t *testing.T) {
	t.Parallel()
	for name, err := range map[string]error{
		"no pointer":     jsonx.Unmarshal([]byte(`{}`), doc{}, jsonx.Limits{}),
		"a nil pointer":  jsonx.Unmarshal([]byte(`{}`), (*doc)(nil), jsonx.Limits{}),
		"nothing":        jsonx.Unmarshal([]byte(`{}`), nil, jsonx.Limits{}),
		"negative bytes": jsonx.Unmarshal([]byte(`{}`), new(doc), jsonx.Limits{MaxBytes: -1}),
		"negative count": jsonx.Unmarshal([]byte(`{}`), new(doc), jsonx.Limits{MaxElements: -1}),
		"negative depth": jsonx.Unmarshal([]byte(`{}`), new(doc), jsonx.Limits{MaxDepth: -1}),
	} {
		if _, refused := errors.AsType[*jsonx.Error](err); refused || !errors.Is(err, jsonx.ErrConfig) {
			t.Errorf("%s = %v, want ErrConfig", name, err)
		}
	}
}

type listed struct {
	X []int
}

type mapped struct {
	Y map[string]int `json:"X"`
}

type (
	viaOne struct{ listed }
	viaTwo struct{ listed }
)

type listedToo struct {
	X map[string]int
}

type foreign struct{}

func (*foreign) UnmarshalJSON([]byte) error { return json.Unmarshal([]byte(`{"secret`), new(any)) }

// carrier is a text that holds a document of its own.
type carrier struct{}

func (*carrier) UnmarshalText(b []byte) error { return jsonv2.Unmarshal(b, new(map[string]int)) }

var _ encoding.TextUnmarshaler = (*carrier)(nil)

// A text method hands out the error of its own document with a place in there,
// which is no place in ours and can be made of its text.
func TestAnotherDocumentsErrorHasNoPlace(t *testing.T) {
	t.Parallel()
	for _, other := range []string{`{"secret":"x"}`, `{"12345":"x"}`, `{"secret":`, `{"secret":1,"secret":2}`, `{"0":1,"0":2}`} {
		text, err := json.Marshal([]string{other})
		if err != nil {
			t.Fatal(err)
		}
		err = jsonx.Unmarshal(text, new([]carrier), jsonx.Limits{})
		refused, ok := errors.AsType[*jsonx.Error](err)
		if !ok || refused.Kind != jsonx.WrongType || refused.Offset != -1 || refused.Unwrap() == nil || err.Error() != "jsonx: wrong type" {
			t.Errorf("%s = %#v, %v, want a wrong type without a place, over the method's error", text, refused, err)
			continue
		}
		refused.Path(func(key string) (string, bool) {
			t.Errorf("%s shows %q as a key of ours", text, key)
			return "", false
		})
	}
	// Where our document is broken as well, that is the fault.
	err := jsonx.Unmarshal([]byte(`["{\"secret\":\"x\"}",]`), new([]carrier), jsonx.Limits{})
	if refused, ok := errors.AsType[*jsonx.Error](err); !ok || refused.Kind != jsonx.Malformed || refused.Offset != 21 {
		t.Errorf("a broken document around it = %v, want malformed at byte 21", err)
	}
}

// strictPart reads its own part and refuses an unknown name in there.
type strictPart struct{}

func (*strictPart) UnmarshalJSON(b []byte) error {
	return jsonv2.Unmarshal(b, new(struct{}), jsonv2.RejectUnknownMembers(true))
}

// Go joins the place in such a part with the place of the part.
func TestAFaultInAPartThatReadsItselfHasItsPlaceInTheWhole(t *testing.T) {
	t.Parallel()
	err := jsonx.Unmarshal([]byte(`[{"secret":1}]`), new([]strictPart), jsonx.Limits{})
	if want := "jsonx: unknown field at byte 2 in [0]"; err == nil || err.Error() != want {
		t.Errorf("a method that refuses a name = %v, want %s", err, want)
	}
}

type (
	quotedText struct {
		A string `json:"a,string"`
	}
	quotedBool struct {
		A bool `json:"a,string"`
	}
)

// Written out, since only reflection reads these fields.
var (
	_ = quotedText{A: ""}
	_ = quotedBool{A: false}
)

// withFields is a new struct of int fields, for the tags go vet refuses in a type.
func withFields(fields ...reflect.StructField) any {
	for i := range fields {
		fields[i].Type = reflect.TypeFor[int]()
	}
	return reflect.New(reflect.StructOf(fields)).Interface()
}

// What the pages say Go refuses, or makes a zero of.
func TestWhatThePagesWarnOf(t *testing.T) {
	t.Parallel()
	for in, into := range map[string]any{
		`{"a":5}`: new(struct {
			A time.Duration `json:"a"`
		}),
		`{"a":"AQI=\n"}`: new(struct {
			A []byte `json:"a"`
		}),
		`{"a":[1]}`: new(struct {
			A [2]int `json:"a"`
		}),
		`{"a":[1,2]}`: new(struct {
			A [2]byte `json:"a"`
		}),
		`{"01":1}`:     new(map[int]int),
		`{"a":"true"}`: new(quotedBool),
		`{"a":"x"}`:    new(quotedText),
		`{"b":1}`:      withFields(reflect.StructField{Name: "a", PkgPath: "x", Tag: `json:"a"`}),
		`{"b":2}`:      withFields(reflect.StructField{Name: "A", Tag: `json:"a"`}, reflect.StructField{Name: "B", Tag: `json:"a"`}),
	} {
		if err := jsonx.Unmarshal([]byte(in), into, jsonx.Limits{}); err == nil {
			t.Errorf("%s is read into %T, want it refused", in, into)
		}
	}
	for _, into := range []any{new([]time.Time), new([]json.Number), new([]netip.Addr)} {
		if err := jsonx.Unmarshal([]byte(`[null]`), into, jsonx.Limits{}); err != nil {
			t.Errorf("[null] into %T = %v, want a zero", into, err)
		}
		if err := jsonx.Unmarshal([]byte(`[null]`), into, jsonx.Limits{RefuseNullItems: true}); err == nil {
			t.Errorf("[null] into %T is read under RefuseNullItems", into)
		}
	}
}

// The path follows the fields Go fills: a wrong guess would take a map's key for
// the number of an item, or for a name.
func TestAPathFollowsGosRuleForFields(t *testing.T) {
	t.Parallel()
	type extra struct {
		N int `json:"n"`
	}
	for name, c := range map[string]struct {
		into     any
		in, want string
	}{
		"a tag wins over a plain name at one depth": {new(struct {
			listed
			mapped
		}), `{"X":{"secret":"x"}}`, "jsonx: wrong type at byte 15 in X[*]: want number, got string"},
		"two of a name at one depth name nothing": {new(struct {
			listed
			listedToo
		}), `{"X":{"secret":1,"secret":2}}`, "jsonx: duplicate name at byte 17"},
		"one type embedded twice names nothing": {new(struct {
			viaOne
			viaTwo
		}), `{"X":{"secret":1,"secret":2}}`, "jsonx: duplicate name at byte 17"},
		"a field Go leaves out takes no member": {new(struct {
			X []int `json:"-"`
		}), `{"-":{"secret":1,"secret":2}}`, "jsonx: duplicate name at byte 17"},
		"a shallower field hides a deeper one": {new(struct {
			listed
			X map[string]int
		}), `{"X":{"secret":"x"}}`, "jsonx: wrong type at byte 15 in X[*]: want number, got string"},
		"an embed option": {new(struct {
			Extra extra `json:",embed"`
		}), `{"n":"x"}`, "jsonx: wrong type at byte 5 in n: want number, got string"},
		"the syntax error of another document": {new([]foreign), `[{}]`, "jsonx: wrong type at byte 1 in [0]"},
		"a list with an object past its end":   {new([1][]int), `[[1],{"secret":1,"secret":2}]`, "jsonx: duplicate name at byte 17 in [1]"},
		"two names one map takes for one key":  {new([]map[float64]int), `[{"1":1,"1.0":2}]`, "jsonx: duplicate name at byte 8 in [0][*]"},
	} {
		if err := jsonx.Unmarshal([]byte(c.in), c.into, jsonx.Limits{}); err == nil || err.Error() != c.want {
			t.Errorf("%s: %s\n got  %v\n want %s", name, c.in, err, c.want)
		}
	}
}
