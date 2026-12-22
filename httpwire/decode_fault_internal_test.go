package httpwire

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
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

// faultDoc holds types that decode themselves (faultOwn, Null), so
// jsonx.Fault places none of encoding/json's refusals of it: jsonErrorPath
// is empty for each, and the walk names each field of the binder's 400
// itself, a number encoding/json refuses for its kind or size included.
func TestJSONErrorPathIsTheFaultPath(t *testing.T) {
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
		`{"by_name":{"k":{"n":"x"}}}`:   "by_name[k].n",
		`{"by_name":{"a.b":{"n":"x"}}}`: "by_name[a.b].n",
		`{"flat":{"a.b":"x"}}`:          "flat[a.b]",
		`{"ptr":{"n":"x"}}`:             "ptr.n",
		`{"arr":[{},{"n":"x"}]}`:        "arr[1].n",
		`{"own":{"x":"s"}}`:             "own",
		`{"nested":{"k":[{"n":"x"}]}}`:  "nested[k][0].n",
		`{"int_key":{"7":{"n":"x"}}}`:   "int_key[7].n",
		`{"null":{"n":"x"}}`:            "null.n",
		`"x"`:                           "",
	} {
		err := json.Unmarshal([]byte(body), new(faultDoc))
		if err == nil {
			t.Fatalf("%s: encoding/json accepted it", body)
		}
		if got := jsonErrorPath(err, ty); got != "" {
			t.Errorf("%s: jsonErrorPath %q, want none", body, got)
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
		if _, refused, _ := decodeAs(ty, []byte(body), jsonshape.SideRead); len(refused) != 0 {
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
	_, refused, _ := decodeAs(t, []byte(body), jsonshape.SideRead)
	var paths []string
	for _, f := range refused {
		if f.Code == errcode.FieldMalformed {
			paths = append(paths, f.Path)
		}
	}
	return paths
}

// jsonx.Fault places encoding/json's refusal of a type that holds no type
// decoding itself: declared members, indexes and a key holding "." whole,
// and a map whose values hold members ends the path.
func TestJSONErrorPathPlacesASelfContainedType(t *testing.T) {
	ty := reflect.TypeFor[faultPlain]()
	for body, want := range map[string]string{
		`{"n":"x"}`:                     "n",
		`{"n":1.5}`:                     "n",
		`{"leaf":{"n":"x"}}`:            "leaf.n",
		`{"list":[{},{"n":"x"}]}`:       "list[1].n",
		`{"by_name":{"a.b":{"n":"x"}}}`: "by_name",
		`{"flat":{"a.b":"x"}}`:          "flat[a.b]",
	} {
		if got := jsonErrorPath(json.Unmarshal([]byte(body), new(faultPlain)), ty); got != want {
			t.Errorf("%s: jsonErrorPath %q, want %q", body, got, want)
		}
	}
}

// faultPlain holds no type that decodes itself, so jsonx.Fault places
// encoding/json's refusal of it.
type faultPlain struct {
	ByName map[string]faultLeaf `json:"by_name"`
	Flat   map[string]int       `json:"flat"`
	List   []faultLeaf          `json:"list"`
	Leaf   faultLeaf            `json:"leaf"`
	N      int                  `json:"n"`
}

// A refusal under a map key of 4,000 dots, in a value with members, is
// placed within the bound: no split of the dotted key is tried. The path
// ends at the map, whose values hold the refused member.
func TestJSONErrorPathOfAManyDotKeyIsBounded(t *testing.T) {
	key := strings.Repeat("a.", 4000) + "a"
	err := json.Unmarshal([]byte(`{"by_name":{"`+key+`":{"n":"x"}}}`), new(faultPlain))
	done := make(chan string, 1)
	go func() { done <- jsonErrorPath(err, reflect.TypeFor[faultPlain]()) }()
	select {
	case got := <-done:
		if got != "by_name" {
			t.Errorf("jsonErrorPath %.80q, want by_name", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no path within 10 s")
	}
}
