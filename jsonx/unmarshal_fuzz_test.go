package jsonx_test

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"reflect"
	"strings"
	"testing"
	"unicode"

	"github.com/cplieger/go/jsonx"
)

// FuzzUnmarshalNeverLooserThanUnmarshal pins the containment that makes
// Unmarshal safe as a replacement for json.Unmarshal on an untrusted body:
// anything it accepts is valid whole-input JSON, valid UTF-8 with no lone
// surrogate as encoding/json/v2's default options read it, and decodes to the
// value a stdlib UseNumber decoder produces; RefuseNoncharacters refuses it
// exactly when that value holds a noncharacter; anything it refuses leaves
// the destination untouched.
func FuzzUnmarshalNeverLooserThanUnmarshal(f *testing.F) {
	for _, seed := range []string{
		`null`, `1`, `"s"`, `{}`, `[]`, `true`,
		`{"a":1}`, `{"a":1,"b":2}`, `[1,2,3]`, `[{},{}]`, `{"items":[{},{}]}`,
		`{"a":{"b":{"c":[1,2]}}}`, `{"id":9007199254740993}`, `{"big":1e1000}`,
		`{"a":1,"A":2}`, `{"a":1} {"b":2}`, `{"a":1}[]`, `{"a":1}x`, `{"a":1,`,
		`[[[[[[1]]]]]]`, "{\"a\xff\":1}", ` {"a":1} `, ``, `   `,
		"[\"a\xffb\"]", `["\ud800"]`, `["\udc00"]`, `["\ud800\u0041"]`, `["\ud83d\ude00"]`,
		`["\ufffe"]`, `{"\ufdd0":1}`, `["\ud83f\udfff"]`, "[\"\uFFFF\"]", "[\"\U0010FFFE\"]",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		lim := jsonx.Limits{MaxBytes: 1 << 20, MaxElements: 1 << 16, MaxDepth: 256}

		var got any
		if err := jsonx.Unmarshal(data, &got, lim); err != nil {
			dst := pair{A: 9, B: 9}
			if jsonx.Unmarshal(data, &dst, lim) == nil {
				t.Fatalf("Unmarshal refused %q once and accepted it again", data)
			}
			if dst != (pair{A: 9, B: 9}) {
				t.Fatalf("a refusal of %q left the destination %+v, want {A:9 B:9}", data, dst)
			}
			return
		}

		if !json.Valid(data) {
			t.Fatalf("Unmarshal accepted %q but json.Valid rejects it", data)
		}
		if !jsontext.Value(data).IsValid() {
			t.Fatalf("Unmarshal accepted %q but jsontext's default options refuse it", data)
		}
		strict := lim
		strict.RefuseNoncharacters = true
		err := jsonx.Unmarshal(data, new(any), strict)
		if s, has := noncharacterIn(got); has != errors.Is(err, jsonx.ErrInvalidUTF8) || !has && err != nil {
			t.Fatalf("RefuseNoncharacters on %q = %v, which decodes to %q", data, err, s)
		}
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		var want any
		if err := dec.Decode(&want); err != nil {
			t.Fatalf("reference decode of accepted %q = %v, want nil", data, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("Unmarshal(%q) = %#v, want the stdlib UseNumber value %#v", data, got, want)
		}
	})
}

// noncharacterIn returns the first string or object name in v carrying a
// Unicode noncharacter.
func noncharacterIn(v any) (string, bool) {
	has := func(s string) bool {
		return strings.ContainsFunc(s, func(r rune) bool { return unicode.Is(unicode.Noncharacter_Code_Point, r) })
	}
	switch v := v.(type) {
	case string:
		return v, has(v)
	case []any:
		for _, e := range v {
			if s, ok := noncharacterIn(e); ok {
				return s, true
			}
		}
	case map[string]any:
		for k, e := range v {
			if has(k) {
				return k, true
			}
			if s, ok := noncharacterIn(e); ok {
				return s, true
			}
		}
	}
	return "", false
}

// fuzzForm is the destination FuzzRefuseUnknownFieldsAsEncodingJSON decodes
// into: struct members at several depths, through every container a struct
// can sit in, beside a map and an any whose members are never unknown.
type fuzzForm struct {
	embeddedBase
	Name  string                  `json:"name"`
	Inner struct{ B, C int }      `json:"inner"`
	Ptr   *pair                   `json:"ptr"`
	List  []pair                  `json:"list"`
	Two   [2]pair                 `json:"two"`
	ByKey map[string]pair         `json:"by_key"`
	Free  map[string]any          `json:"free"`
	Any   any                     `json:"any"`
	Raw   json.RawMessage         `json:"raw"`
	Deep  struct{ Pairs []*pair } `json:"deep"`
	Dot   int                     `json:"a·b"`
}

// FuzzRefuseUnknownFieldsAsEncodingJSON pins RefuseUnknownFields to
// encoding/json's DisallowUnknownFields on one destination: a body Unmarshal
// accepts without the field, it accepts with the field exactly when the
// stdlib decoder accepts it, and a refusal is ErrUnknownField.
func FuzzRefuseUnknownFieldsAsEncodingJSON(f *testing.F) {
	for _, seed := range []string{
		`{}`, `{"name":"a"}`, `{"intall":"a"}`, `{"NAME":"a"}`, `{"ID":1}`, `{"id":1}`,
		`{"inner":{"B":1,"zz":2}}`, `{"ptr":{"a":1,"zz":2}}`, `{"list":[{"a":1},{"zz":1}]}`,
		`{"two":[{},{},{"zz":1}]}`, `{"two":[{},{"zz":1}]}`, `{"by_key":{"k":{"zz":1}}}`,
		`{"free":{"zz":{"yy":1}}}`, `{"any":{"zz":1}}`, `{"raw":{"zz":1}}`,
		`{"deep":{"Pairs":[null,{"zz":1}]}}`, `{"zz":null}`, `{"name":"a","inner":{"c":1}}`,
		`{"a·b":1}`, `{"A·B":1}`, `{"Dot":1}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		lim := jsonx.Limits{MaxBytes: 1 << 20, MaxElements: 1 << 16, MaxDepth: 256}
		if jsonx.Unmarshal(data, new(fuzzForm), lim) != nil {
			return
		}
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		dec.DisallowUnknownFields()
		stdErr := dec.Decode(new(fuzzForm))
		lim.RefuseUnknownFields = true
		err := jsonx.Unmarshal(data, new(fuzzForm), lim)
		if (err == nil) != (stdErr == nil) {
			t.Fatalf("Unmarshal(%q) under RefuseUnknownFields = %v, encoding/json DisallowUnknownFields = %v", data, err, stdErr)
		}
		if err != nil && !errors.Is(err, jsonx.ErrUnknownField) {
			t.Fatalf("Unmarshal(%q) under RefuseUnknownFields = %v, want ErrUnknownField", data, err)
		}
	})
}
