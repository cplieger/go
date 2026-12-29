package httpwire

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire/jsonshape"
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
	F      float32                `json:"f"`
	U      uint                   `json:"u"`
}

// The walk names the field of a body encoding/json refuses, below a type
// that decodes itself too, a number refused for its kind or size included.
// Below an interface nothing names one: any JSON value fits it, and only
// encoding/json sees a number past a float64.
func TestTheWalkNamesWhatEncodingJSONRefuses(t *testing.T) {
	ty := reflect.TypeFor[faultDoc]()
	for body, field := range map[string]string{
		`{"n":"x"}`:                     "n",
		`{"n":1.5}`:                     "n",
		`{"n":1e2}`:                     "n",
		`{"f":1e40}`:                    "f",
		`{"u":-0}`:                      "u",
		`{"leaf":{"n":"x"}}`:            "leaf.n",
		`{"list":[{},{"n":"x"}]}`:       "list[1].n",
		`{"list":{"n":1}}`:              "list",
		`{"by_name":{"k":{"n":"x"}}}`:   "by_name[#1].n",
		`{"by_name":{"a.b":{"n":"x"}}}`: "by_name[#1].n",
		`{"flat":{"a.b":"x"}}`:          "flat[#1]",
		`{"ptr":{"n":"x"}}`:             "ptr.n",
		`{"arr":[{},{"n":"x"}]}`:        "arr[1].n",
		`{"own":{"x":"s"}}`:             "own",
		`{"nested":{"k":[{"n":"x"}]}}`:  "nested[#1][0].n",
		`{"int_key":{"7":{"n":"x"}}}`:   "int_key[7].n",
		`{"null":{"n":"x"}}`:            "null.n",
		`"x"`:                           "",
	} {
		err := json.Unmarshal([]byte(body), new(faultDoc))
		if err == nil {
			t.Fatalf("%s: encoding/json accepted it", body)
		}
		if got := malformedPaths(ty, body); !slices.Equal(got, []string{field}) {
			t.Errorf("%s: malformed %q, want [%q]", body, got, field)
		}
	}
}

// faultNums holds, each optional, the numbers encoding/json reads by its own
// rules, beside a type that decodes itself, so the walk must place each
// refusal and accept what encoding/json accepts.
type faultNums struct {
	Arr *[2]faultLeaf `json:"arr,omitempty"`
	N   *int          `json:"n,omitempty"`
	F   *float32      `json:"f,omitempty"`
	P   *uintptr      `json:"p,omitempty"`
	Own *faultOwn     `json:"own,omitempty"`
}

func TestTheWalkReadsNumbersAsEncodingJSON(t *testing.T) {
	ty := reflect.TypeFor[faultNums]()
	for _, body := range []string{`{"n":-0}`, `{"f":1e-60}`, `{"p":7}`, `{"arr":[{"n":1},{"n":2},{"n":1.5}]}`, `{"arr":[{"n":1},{"n":2},{"n":"x"}]}`} {
		if err := json.Unmarshal([]byte(body), new(faultNums)); err != nil {
			t.Fatalf("%s: encoding/json answered %v", body, err)
		}
		if _, refused := decodeAs(ty, []byte(body), jsonshape.SideRead); len(refused) != 0 {
			t.Errorf("%s: refused %v, want none: encoding/json reads it", body, refused)
		}
	}
	for body, field := range map[string]string{`{"p":1e2}`: "p", `{"p":-0}`: "p", `{"n":1.5}`: "n"} {
		if got := malformedPaths(ty, body); !slices.Equal(got, []string{field}) {
			t.Errorf("%s: malformed %q, want [%q]", body, got, field)
		}
	}
}

// malformedPaths are the paths decodeAs refuses as malformed in body, read
// as a t.
func malformedPaths(t reflect.Type, body string) []string {
	_, refused := decodeAs(t, []byte(body), jsonshape.SideRead)
	var paths []string
	for _, f := range refused {
		if f.Code == errcode.FieldMalformed {
			paths = append(paths, f.Path)
		}
	}
	return paths
}

// faultPlain holds no type that decodes itself.
type faultPlain struct {
	ByName map[string]faultLeaf `json:"by_name"`
	Flat   map[string]int       `json:"flat"`
	List   []faultLeaf          `json:"list"`
	Leaf   faultLeaf            `json:"leaf"`
	N      int                  `json:"n"`
}

// A map's key is the sender's text, so the path names the entry by its
// place, however many dots the key holds.
func TestTheWalkNamesWhatEncodingJSONRefusesInAPlainType(t *testing.T) {
	ty := reflect.TypeFor[faultPlain]()
	key := strings.Repeat("a.", 4000) + "a"
	for body, want := range map[string]string{
		`{"n":"x"}`:                             "n",
		`{"n":1.5}`:                             "n",
		`{"leaf":{"n":"x"}}`:                    "leaf.n",
		`{"list":[{},{"n":"x"}]}`:               "list[1].n",
		`{"by_name":{"a.b":{"n":"x"}}}`:         "by_name[#1].n",
		`{"by_name":{"` + key + `":{"n":"x"}}}`: "by_name[#1].n",
		`{"flat":{"a.b":"x"}}`:                  "flat[#1]",
	} {
		// The walk's own members are optional here: only the refusals count.
		if err := json.Unmarshal([]byte(body), new(faultPlain)); err == nil {
			t.Fatalf("%.60s: encoding/json accepted it", body)
		}
		if got := malformedPaths(ty, body); !slices.Equal(got, []string{want}) {
			t.Errorf("%.60s: malformed %q, want [%q]", body, got, want)
		}
	}
}
