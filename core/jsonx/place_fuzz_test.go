package jsonx_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/core/jsonx"
)

// FuzzFaultPlacement pins what a placed refusal of Unmarshal promises: its
// offset lies in the document, and no member the document sent fills Own,
// the field whose own decode could have raised it.
func FuzzFaultPlacement(f *testing.F) {
	for _, seed := range []string{
		`{"items":[{"n":"x"}]}`, ` {"own":{"n":"x"}}`, `{"own":{"n":1},"items":[{"n":"x"}]}`, `{"OWN":5}`,
		`{"any":{"own":1},"items":[{"n":1.5}]}`, `{"raw":[1],"strs":[5]}`, `{"at":"x"}`, `{"items":{"0":{"n":1}}}`,
	} {
		f.Add([]byte(seed))
	}
	rt := reflect.TypeFor[provMixed]()
	f.Fuzz(func(t *testing.T, data []byte) {
		fault, ok := jsonx.Fault(jsonx.Unmarshal(data, new(provMixed), jsonx.Limits{}), rt)
		if !ok || !errors.Is(fault, jsonx.ErrWrongKind) || fault.Offset == -1 {
			return
		}
		if fault.Offset <= 0 || fault.Offset > int64(len(data)) {
			t.Fatalf("Offset = %d, want within (0, %d] (data=%q)", fault.Offset, len(data), data)
		}
		var members map[string]json.RawMessage
		if json.Unmarshal(data, &members) != nil {
			return
		}
		for name := range members {
			if strings.EqualFold(name, "own") {
				t.Fatalf("placed at %q though %q fills Own (data=%q)", fault.Path(nil), name, data)
			}
		}
	})
}
