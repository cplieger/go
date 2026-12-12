package jsonx_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/cplieger/go/jsonx"
)

// FuzzRefusalOffsetWithinInput pins that every positioned refusal, from
// Unmarshal under each option and from Preflight, is an *OffsetError pointing
// into the input.
func FuzzRefusalOffsetWithinInput(f *testing.F) {
	for _, seed := range []string{
		`[x]`, `x`, `[1,x]`, "[\"\xff\"]", `["\ufffe"]`, `{"a":1,"a":2}`, `{"Name":1,"name":2}`,
		`{"a":1} x`, `1x`, `{"a":1,"zz":2}`, `{"a":1, "A":2}`, `{} x`, `{} {}`, ``, `   `, `{"a":`,
		`["\ud800"]`, "{\"a\xff\":1}", `{"A":{"zz":1}}`, `[1,2] `,
	} {
		f.Add([]byte(seed))
	}
	positioned := []error{
		jsonx.ErrMalformed, jsonx.ErrInvalidUTF8, jsonx.ErrDuplicateKey, jsonx.ErrTrailingData, jsonx.ErrUnknownField,
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		check := func(where string, err error) {
			oe, ok := errors.AsType[*jsonx.OffsetError](err)
			if !ok {
				for _, s := range positioned {
					if errors.Is(err, s) {
						t.Fatalf("%s(%q) = %v (%T), matches %v but is no *OffsetError", where, data, err, err, s)
					}
				}
				return
			}
			if oe.Offset < 0 || oe.Offset > len(data) {
				t.Fatalf("%s(%q) Offset = %d, want within [0, %d]", where, data, oe.Offset, len(data))
			}
		}
		strict := jsonx.Limits{RefuseNoncharacters: true, RefuseUnknownFields: true}
		check("Unmarshal into any", jsonx.Unmarshal(data, new(any), jsonx.Limits{}))
		check("strict Unmarshal into any", jsonx.Unmarshal(data, new(any), strict))
		check("strict Unmarshal into a struct", jsonx.Unmarshal(data, new(struct{ A aField }), strict))
		check("Preflight", jsonx.Preflight(strings.NewReader(string(data))))
	})
}
