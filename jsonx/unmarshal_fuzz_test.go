package jsonx_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/cplieger/go/jsonx"
)

// FuzzUnmarshalNeverLooserThanUnmarshal pins the containment that makes
// Unmarshal safe as a replacement for json.Unmarshal on an untrusted body:
// anything it accepts is valid whole-input JSON and decodes to the value a
// stdlib UseNumber decoder produces, and anything it refuses leaves the
// destination untouched.
func FuzzUnmarshalNeverLooserThanUnmarshal(f *testing.F) {
	for _, seed := range []string{
		`null`, `1`, `"s"`, `{}`, `[]`, `true`,
		`{"a":1}`, `{"a":1,"b":2}`, `[1,2,3]`, `[{},{}]`, `{"items":[{},{}]}`,
		`{"a":{"b":{"c":[1,2]}}}`, `{"id":9007199254740993}`, `{"big":1e1000}`,
		`{"a":1,"A":2}`, `{"a":1} {"b":2}`, `{"a":1}[]`, `{"a":1}x`, `{"a":1,`,
		`[[[[[[1]]]]]]`, "{\"a\xff\":1}", ` {"a":1} `, ``, `   `,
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
