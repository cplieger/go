package httpwire

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire/jsonshape"
)

// A JavaScript number holds an integer exactly only within ±(2^53 - 1)
// (ECMA-262 Number.MAX_SAFE_INTEGER; RFC 7493 section 2.2).
const (
	maxSafe  = "9007199254740991"
	pastSafe = "9007199254740992"
)

// plainNumbers holds an integer with no Range at every place its value
// crosses as a number, and at each where it crosses as text.
type plainNumbers struct {
	Null   Null[int64]       `json:"null,omitzero"`
	Ptr    *int64            `json:"ptr,omitempty"`
	Values map[string]uint64 `json:"values,omitempty"`
	Keys   map[int64]bool    `json:"keys,omitempty"`
	List   []int64           `json:"list,omitempty"`
	I64    int64             `json:"i64,omitempty"`
	U64    uint64            `json:"u64,omitempty"`
	I      int               `json:"i,omitempty"`
	U      uint              `json:"u,omitempty"`
	P      uintptr           `json:"p,omitempty"`
	I32    int32             `json:"i32,omitempty"`
	U32    uint32            `json:"u32,omitempty"`
	Text   int64             `json:"text,string,omitempty"`
}

func TestAPlainWholeNumberInJSON(t *testing.T) {
	const safe = 1<<53 - 1
	signed, unsigned := span(-safe, safe, errcode.RangeValue), span(0, safe, errcode.RangeValue)
	for name, tc := range map[string]struct {
		body string
		path string         // the refused path, "" where the value is taken
		want *errcode.Range // the limits the refusal names
	}{
		"an int64 at its top":        {`{"i64":` + maxSafe + `}`, "", nil},
		"an int64 at its bottom":     {`{"i64":-` + maxSafe + `}`, "", nil},
		"an int64 past its top":      {`{"i64":` + pastSafe + `}`, "i64", signed},
		"an int64 past its bottom":   {`{"i64":-` + pastSafe + `}`, "i64", signed},
		"an int64 past its kind":     {`{"i64":9223372036854775808}`, "i64", signed},
		"a uint64 at its top":        {`{"u64":` + maxSafe + `}`, "", nil},
		"a uint64 past its top":      {`{"u64":` + pastSafe + `}`, "u64", unsigned},
		"a uint64 past an int64":     {`{"u64":18446744073709551615}`, "u64", unsigned},
		"a uint64 below zero":        {`{"u64":-1}`, "u64", unsigned},
		"an int past its top":        {`{"i":` + pastSafe + `}`, "i", signed},
		"a uint past its top":        {`{"u":` + pastSafe + `}`, "u", unsigned},
		"a uintptr past its top":     {`{"p":` + pastSafe + `}`, "p", unsigned},
		"a pointer's past its top":   {`{"ptr":` + pastSafe + `}`, "ptr", signed},
		"a Null's past its top":      {`{"null":` + pastSafe + `}`, "null", signed},
		"an item past its top":       {`{"list":[1,` + pastSafe + `]}`, "list[1]", signed},
		"a map's value past its top": {`{"values":{"a":` + pastSafe + `}}`, "values[#1]", unsigned},
		"an int32 keeps its kind's":  {`{"i32":2147483648}`, "i32", span(-1<<31, 1<<31-1, errcode.RangeValue)},
		"a uint32 keeps its kind's":  {`{"u32":4294967296}`, "u32", span(0, 1<<32-1, errcode.RangeValue)},
		"a string member past it":    {`{"text":"9223372036854775807"}`, "", nil},
		"a map's key past it":        {`{"keys":{"9223372036854775807":true}}`, "", nil},
	} {
		for side, on := range map[string]jsonshape.Side{"a request": jsonshape.SideRead, "an answer": jsonshape.SideWrite} {
			t.Run(name+" in "+side, func(t *testing.T) {
				var want []errcode.Field
				if tc.path != "" {
					want = []errcode.Field{{Path: tc.path, Code: errcode.FieldRange, Range: tc.want}}
				}
				if _, got := decodeAs(reflect.TypeFor[plainNumbers](), []byte(tc.body), on); !reflect.DeepEqual(got, want) {
					t.Errorf("%s: refused %+v, want %+v", tc.body, got, want)
				}
			})
		}
	}
}

func TestAPlainWholeNumberInAPathQueryOrHeader(t *testing.T) {
	type part struct {
		N int64  `json:"n" header:"X-N"`
		U uint64 `json:"u" header:"X-U"`
	}
	ep := &Endpoint{Params: reflect.TypeFor[part](), Query: reflect.TypeFor[part](), Headers: reflect.TypeFor[part]()}
	for name, tc := range map[string]struct {
		n, u  string
		want  part
		field string // the query field refused, "" where both are taken
	}{
		"at the top":        {maxSafe, maxSafe, part{1<<53 - 1, 1<<53 - 1}, ""},
		"at the bottom":     {"-" + maxSafe, "0", part{-(1<<53 - 1), 0}, ""},
		"signed past it":    {pastSafe, "0", part{}, "n"},
		"signed below it":   {"-" + pastSafe, "0", part{}, "n"},
		"unsigned past it":  {"0", pastSafe, part{}, "u"},
		"unsigned negative": {"0", "-1", part{}, "u"},
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/?"+url.Values{"n": {tc.n}, "u": {tc.u}}.Encode(), nil)
			r.SetPathValue("n", tc.n)
			r.SetPathValue("u", tc.u)
			r.Header.Set("X-N", tc.n)
			r.Header.Set("X-U", tc.u)
			path, pathOK := decodePath(r, ep)
			query, refused := decodeQuery(r, ep)
			header, headerOK := decodeHeaders(r, ep)
			if tc.field != "" {
				lo := map[string]int64{"n": -(1<<53 - 1), "u": 0}[tc.field]
				want := []errcode.Field{{Path: tc.field, Code: errcode.FieldRange, Range: span(lo, 1<<53-1, errcode.RangeValue)}}
				if pathOK || headerOK || !reflect.DeepEqual(refused, want) {
					t.Errorf("path taken %v, header taken %v, query refused %+v, want %+v", pathOK, headerOK, refused, want)
				}
				return
			}
			if !pathOK || !headerOK || refused != nil || path != any(tc.want) || query != any(tc.want) || header != any(tc.want) {
				t.Errorf("path %+v, query %+v (refused %v), header %+v, want %+v", path, query, refused, header, tc.want)
			}
		})
	}
	fields, err := HeaderFields(ep.Headers)
	if err != nil {
		t.Fatal(err)
	}
	for i, lo := range []int64{-(1<<53 - 1), 0} {
		if want := (map[string]any{"type": "integer", "minimum": lo, "maximum": int64(1<<53 - 1)}); !reflect.DeepEqual(fields[i].Schema, want) {
			t.Errorf("%s schema = %v, want %v", fields[i].Name, fields[i].Schema, want)
		}
	}
}

// A small integer kind's own range (Go spec, Numeric types) is its limit.
func TestASmallWholeNumberInAPathQueryOrHeader(t *testing.T) {
	type part struct {
		N int16 `json:"n" header:"X-N"`
		U uint8 `json:"u" header:"X-U"`
	}
	ep := &Endpoint{Params: reflect.TypeFor[part](), Query: reflect.TypeFor[part](), Headers: reflect.TypeFor[part]()}
	signed, unsigned := span(-32768, 32767, errcode.RangeValue), span(0, 255, errcode.RangeValue)
	for name, tc := range map[string]struct {
		n, u    string
		want    part
		refused []errcode.Field
	}{
		"at the top":    {"32767", "255", part{32767, 255}, nil},
		"at the bottom": {"-32768", "0", part{-32768, 0}, nil},
		"past the top":  {"32768", "256", part{}, []errcode.Field{{Path: "n", Code: errcode.FieldRange, Range: signed}, {Path: "u", Code: errcode.FieldRange, Range: unsigned}}},
		"below it":      {"-32769", "-1", part{}, []errcode.Field{{Path: "n", Code: errcode.FieldRange, Range: signed}, {Path: "u", Code: errcode.FieldRange, Range: unsigned}}},
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/?"+url.Values{"n": {tc.n}, "u": {tc.u}}.Encode(), nil)
			r.SetPathValue("n", tc.n)
			r.SetPathValue("u", tc.u)
			r.Header.Set("X-N", tc.n)
			r.Header.Set("X-U", tc.u)
			path, pathOK := decodePath(r, ep)
			query, refused := decodeQuery(r, ep)
			header, headerOK := decodeHeaders(r, ep)
			taken := tc.refused == nil
			if pathOK != taken || headerOK != taken || !reflect.DeepEqual(refused, tc.refused) {
				t.Errorf("path taken %v, header taken %v, query refused %+v, want %v and %+v", pathOK, headerOK, refused, taken, tc.refused)
			}
			if taken && (path != any(tc.want) || query != any(tc.want) || header != any(tc.want)) {
				t.Errorf("path %+v, query %+v, header %+v, want %+v", path, query, header, tc.want)
			}
		})
	}
}
