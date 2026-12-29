package jsonx_test

import (
	jsonv2 "encoding/json/v2"
	"errors"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/cplieger/go/core/jsonx"
)

var itemPath = regexp.MustCompile(`^(\[[0-9]+\])*$`)

// FuzzUnmarshal holds Unmarshal to encoding/json/v2 within the limits: it reads
// what that reads, to the same value, and refuses what that refuses, with a place
// inside the document and a text that repeats nothing of it.
func FuzzUnmarshal(f *testing.F) {
	for _, s := range []string{
		`{"items":[{"n":1,"tags":["a"],"map":{"k":1}}],"deep":"x"}`, `{"items":[{"n":"x"}]}`, `{"a":1,"a":2}`, "\"\xff\"", `"\ud800"`,
		`[1,2`, `{} {}`, `[[1],{"secret":1,"secret":2}]`, `["{\"secret\":\"x\"}"]`, `["{\"7\":1,\"7\":2}"]`, `{"items":[{"hosts":{"k":{"ports":[1,300]}}}]}`, `{"items":[{"addr":"::1%x"}]}`, `null`, ` `, `[[[[[[[[[[1]]]]]]]]]]`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		// Lists declare no name, so whatever else stands in a path is the document's.
		for _, lists := range []any{new([1][]int), new([]carrier)} {
			refused, _ := errors.AsType[*jsonx.Error](jsonx.Unmarshal([]byte(in), lists, jsonx.Limits{}))
			if refused != nil && !itemPath.MatchString(refused.Path(func(key string) (string, bool) { return "KEY " + key, true })) {
				t.Fatalf("%q fails in %q, want items alone", in, refused.Path(nil))
			}
		}
		var got, want doc
		err := jsonx.Unmarshal([]byte(in), &got, jsonx.Limits{})
		// The number in an any differs on purpose.
		wantErr := jsonv2.Unmarshal([]byte(in), &want)
		for i := range got.Items {
			got.Items[i].Any = nil
		}
		for i := range want.Items {
			want.Items[i].Any = nil
		}
		refused, ok := errors.AsType[*jsonx.Error](err)
		switch {
		case err == nil && wantErr == nil:
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("%q reads as %+v, encoding/json/v2 reads %+v", in, got, want)
			}
			return
		case err == nil:
			t.Fatalf("%q is read, encoding/json/v2 refuses it: %v", in, wantErr)
		case !ok:
			t.Fatalf("%q fails with a %T, want an *Error", in, err)
		case wantErr == nil && !strings.HasPrefix(string(refused.Kind), "too_"):
			t.Fatalf("%q fails with %v, encoding/json/v2 reads it", in, err)
		case refused.Offset < 0 || refused.Offset > int64(len(in)):
			t.Fatalf("%q fails at byte %d, outside its %d bytes", in, refused.Offset, len(in))
		}
		for _, r := range refused.Path(nil) {
			if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzN0123456789[].*", r) {
				t.Fatalf("%q fails in %q, which no type declares", in, refused.Path(nil))
			}
		}
	})
}
