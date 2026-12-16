package httpwire

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/cplieger/go/errcode"
)

type faultLeaf struct {
	N int `json:"n"`
}

// faultOwn decodes its own JSON through an inner type, so encoding/json's
// refusal names the inner type's field.
type faultOwn struct{ V int }

func (o *faultOwn) UnmarshalJSON(b []byte) error {
	var inner struct {
		X int `json:"x"`
	}
	if err := json.Unmarshal(b, &inner); err != nil {
		return err
	}
	o.V = inner.X
	return nil
}

type faultDoc struct {
	N      int                    `json:"n"`
	Leaf   faultLeaf              `json:"leaf"`
	List   []faultLeaf            `json:"list"`
	ByName map[string]faultLeaf   `json:"by_name"`
	Flat   map[string]int         `json:"flat"`
	Ptr    *faultLeaf             `json:"ptr"`
	Arr    [2]faultLeaf           `json:"arr"`
	Own    faultOwn               `json:"own"`
	Nested map[string][]faultLeaf `json:"nested"`
	IntKey map[int]faultLeaf      `json:"int_key"`
	Null   Null[faultLeaf]        `json:"null"`
}

// jsonErrorPath renders encoding/json's refusal through jsonx.Fault:
// declared members, indexes and map keys, a key holding "." whole, and no
// token a type decoding its own JSON read, where the old rendering named the
// inner type's field ("x" for own, "n" for null) and split a dotted key. The
// binder's 400 for each body is the one it answered before the move.
func TestJSONErrorPathIsTheFaultPath(t *testing.T) {
	ty := reflect.TypeFor[faultDoc]()
	for body, want := range map[string]struct{ path, field string }{
		`{"n":"x"}`:                     {"n", "n"},
		`{"leaf":{"n":"x"}}`:            {"leaf.n", "leaf.n"},
		`{"list":[{},{"n":"x"}]}`:       {"list[1].n", "list[1].n"},
		`{"list":{"n":1}}`:              {"list", "list"},
		`{"by_name":{"k":{"n":"x"}}}`:   {"by_name[k].n", "by_name[k].n"},
		`{"by_name":{"a.b":{"n":"x"}}}`: {"by_name[a.b].n", "by_name[a.b].n"},
		`{"flat":{"a.b":"x"}}`:          {"flat[a.b]", "flat[a.b]"},
		`{"ptr":{"n":"x"}}`:             {"ptr.n", "ptr.n"},
		`{"arr":[{},{"n":"x"}]}`:        {"arr[1].n", "arr[1].n"},
		`{"own":{"x":"s"}}`:             {"", "own"},
		`{"nested":{"k":[{"n":"x"}]}}`:  {"nested[k][0].n", "nested[k][0].n"},
		`{"int_key":{"7":{"n":"x"}}}`:   {"int_key[7].n", "int_key[7].n"},
		`{"null":{"n":"x"}}`:            {"", "null.n"},
		`"x"`:                           {"", ""},
	} {
		err := json.Unmarshal([]byte(body), new(faultDoc))
		if te, ok := errors.AsType[*json.UnmarshalTypeError](err); want.path != "" && !ok {
			t.Fatalf("%s: encoding/json answered %v (%T), not a type refusal", body, err, te)
		}
		if got := jsonErrorPath(err, ty); got != want.path {
			t.Errorf("%s: jsonErrorPath %q, want %q", body, got, want.path)
		}
		_, refused, _ := decodeAs(ty, []byte(body), SideRead)
		malformed := slices.IndexFunc(refused, func(f errcode.Field) bool { return f.Code == errcode.FieldMalformed })
		if malformed < 0 || refused[malformed].Path != want.field {
			t.Errorf("%s: refused %v, want %q malformed", body, refused, want.field)
		}
	}
}
