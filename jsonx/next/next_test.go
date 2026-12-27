package next

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

type own struct{ N int }

var errOwn = errors.New("own refusal")

func (o *own) UnmarshalJSON(b []byte) error {
	if string(b) == `"bad"` {
		return errOwn
	}
	return json.Unmarshal(b, &o.N)
}

type item struct {
	N    int             `json:"n"`
	Tags []string        `json:"tags"`
	Own  own             `json:"own"`
	Map  map[string]int  `json:"map"`
	Keys map[int]string  `json:"keys"`
	Any  any             `json:"any"`
	Raw  json.RawMessage `json:"raw"`
	Sub  map[string]struct {
		V []int8 `json:"v"`
	} `json:"sub"`
}
type doc struct {
	Items []item `json:"items"`
	item2
}
type item2 struct {
	Deep string `json:"deep"`
}

func TestNext(t *testing.T) {
	lim := Limits{MaxBytes: 1 << 20, MaxElements: 50, MaxDepth: 8, RefuseUnknownFields: true}
	for in, want := range map[string]string{
		`{"items":[{"n":"x"}]}`:                   "jsonx: wrong type at byte 15 in items[0].n",
		`{"items":[{"n":1},{"tags":["a",2]}]}`:    "jsonx: wrong type at byte 31 in items[1].tags[1]",
		`{"items":[{"own":"bad"}]}`:               "jsonx: wrong type at byte 17 in items[0].own",
		`{"items":[{"own":"worse"}]}`:             "jsonx: wrong type at byte 17 in items[0].own",
		`{"items":[{"map":{"secret":"x"}}]}`:      "jsonx: wrong type at byte 27 in items[0].map[*]",
		`{"items":[{"keys":{"x":"y"}}]}`:          "jsonx: wrong type at byte 19 in items[0].keys[*]",
		`{"items":[{"keys":{"1":"y","01":"z"}}]}`: "jsonx: wrong type",
		`{"items":[{"keys":{"1":"y","1":"z"}}]}`:  "jsonx: duplicate name at byte 27 in items[0].keys[*]",
		`{"items":[{"sub":{"k":{"v":[1,300]}}}]}`: "jsonx: wrong type at byte 30 in items[0].sub[*].v[1]",
		`{"items":[{"n":1,"n":2}]}`:               "jsonx: duplicate name at byte 17 in items[0].n",
		`{"items":[{"n":1,"N":2}]}`:               "jsonx: unknown field at byte 17 in items[0]",
		`{"items":[{"any":{"a":1,"a":2}}]}`:       "jsonx: duplicate name at byte 24 in items[0].any",
		`{"items":[{"raw":{"a":1,"a":2}}]}`:       "jsonx: duplicate name at byte 24 in items[0].raw",
		`{"deep":5}`:                              "jsonx: wrong type at byte 8 in deep",
		`{"nobody":5}`:                            "jsonx: unknown field at byte 1",
		"{\"deep\":\"\xff\"}":                     "jsonx: invalid utf8 at byte",
		`{"deep":"\ud800"}`:                       "jsonx: invalid utf8 at byte",
		`{"deep":"a}`:                             "jsonx: malformed at byte",
		`{"deep":"a"`:                             "jsonx: malformed at byte",
		`{"deep":"a"} x`:                          "jsonx: trailing data at byte 13",
		`{"deep":"a"} {}`:                         "jsonx: trailing data at byte 13",
		``:                                        "jsonx: malformed at byte 0",
		`{"items":[{"n":1.5}]}`:                   "jsonx: wrong type at byte 15 in items[0].n",
		`[[[[[[[[[1]]]]]]]]]`:                     "jsonx: too deep at byte 9",
		`{"items":[{"tags":[` + strings.Repeat(`"a",`, 60) + `"a"]}]}`: "jsonx: too many elements at byte",
	} {
		err := Unmarshal([]byte(in), new(doc), lim)
		if err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%.60s\n  got  %v\n  want %s", in, err, want)
		}
		if strings.Contains(in, `"bad"`) && !errors.Is(err, errOwn) {
			t.Errorf("the app's own error is lost: %v", err)
		}
	}
	var d doc
	if err := Unmarshal([]byte(`{"items":[{"any":{"a":[1,9007199254740993]},"own":4}],"deep":"x"}`), &d, lim); err != nil || d.Items[0].Any.(map[string]any)["a"].([]any)[1] != json.Number("9007199254740993") || d.Items[0].Own.N != 4 {
		t.Errorf("%+v %v", d, err)
	}
}

func BenchmarkNext(b *testing.B) {
	data := []byte(`{"items":[` + strings.TrimSuffix(strings.Repeat(`{"n":1,"tags":["a","b"],"map":{"x":1,"y":2},"any":[1,2,3]},`, 2000), ",") + `]}`)
	lim := Limits{MaxBytes: 1 << 24, MaxElements: 1 << 20, MaxDepth: 64}
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		if err := Unmarshal(data, new(doc), lim); err != nil {
			b.Fatal(err)
		}
	}
}
