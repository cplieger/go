package httpwire_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

type (
	nullSettings struct {
		Name string `json:"name"`
	}
	nullBody struct {
		Settings nullSettings   `json:"settings"`
		Counts   []int          `json:"counts,omitempty"`
		ByName   map[string]int `json:"by_name,omitempty"`
		Maybe    *nullSettings  `json:"maybe,omitempty"`
	}
	rawCase struct {
		Type    string     `json:"type"`
		Payload rawPayload `json:"payload"`
	}
	rawUnion struct {
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}
	ptrRawUnion struct {
		Type    string           `json:"type"`
		Payload *json.RawMessage `json:"payload,omitempty"`
	}
	ptrRawCase struct {
		Payload *rawPayload `json:"payload,omitempty"`
	}
	rawPayload struct {
		Size itemNum `json:"size"`
	}
	quotedBody struct {
		Kind  itemKind `json:"kind,string"`
		Count *int     `json:"count,string,omitempty"`
	}
	unsignedBody struct {
		Big uint64 `json:"big,string"`
	}
	arrayBody struct {
		Digest [2]byte `json:"digest"`
	}
	// selfBody's members decode themselves, so each is handed its null.
	selfBody struct {
		Even parity          `json:"even"`
		Raw  json.RawMessage `json:"raw"`
	}
	rankedKeys  map[itemNum]string
	kindKeys    map[itemKind]int
	ownJSONKind string
)

func (rawUnion) Cases() (string, map[string]reflect.Type) {
	return "type", map[string]reflect.Type{"sized": reflect.TypeFor[rawCase]()}
}

func (ptrRawUnion) Cases() (string, map[string]reflect.Type) {
	return "type", map[string]reflect.Type{"sized": reflect.TypeFor[ptrRawCase]()}
}

func (o *ownJSONKind) UnmarshalJSON(b []byte) error { return json.Unmarshal(b, (*string)(o)) }
func (ownJSONKind) Values() []string                { return []string{"a"} }

// ownJSONUnion declares Cases and decodes its own JSON, so the binder
// would check no case.
type ownJSONUnion struct {
	Kind string `json:"kind"`
}

func (o *ownJSONUnion) UnmarshalJSON(b []byte) error {
	type plain ownJSONUnion
	return json.Unmarshal(b, (*plain)(o))
}

func (ownJSONUnion) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[struct{}]()}
}

// The walk refuses what encoding/json lets through with no rule run: a
// null where Go keeps a zero value (RFC 8259 null is no object or number)
// or on a pointer member, which is omit-only, a union payload of another
// JSON kind than its case's member, a map key past its type's Range or off
// its Values, and it reads a ",string" member as encoding/json does.
func TestTheWalkRefusesWhatTheDecoderLetsThrough(t *testing.T) {
	for name, tc := range map[string]struct {
		t    reflect.Type
		body string
		want []string // path=code, nil for none
	}{
		"a null object member":          {reflect.TypeFor[nullBody](), `{"settings":null}`, []string{"settings=required"}},
		"a null root":                   {reflect.TypeFor[nullBody](), `null`, []string{"=required"}},
		"a null list item":              {reflect.TypeFor[nullBody](), `{"settings":{"name":"a"},"counts":[1,null]}`, []string{"counts[1]=required"}},
		"a null map value":              {reflect.TypeFor[nullBody](), `{"settings":{"name":"a"},"by_name":{"a":null}}`, []string{"by_name[a]=required"}},
		"a null pointer member":         {reflect.TypeFor[nullBody](), `{"settings":{"name":"a"},"maybe":null}`, []string{"maybe=malformed"}},
		"a self-decoding member's null": {reflect.TypeFor[selfBody](), `{"even":null,"raw":null}`, nil},
		"a null pointer union payload": {
			reflect.TypeFor[ptrRawUnion](), `{"type":"sized","payload":null}`, []string{"payload=malformed"},
		},
		"a union payload of another kind": {
			reflect.TypeFor[rawUnion](), `{"type":"sized","payload":"big"}`, []string{"payload=malformed"},
		},
		"a union payload past its range": {
			reflect.TypeFor[rawUnion](), `{"type":"sized","payload":{"size":101}}`, []string{"payload.size=range"},
		},
		"a union payload of its case": {reflect.TypeFor[rawUnion](), `{"type":"sized","payload":{"size":7}}`, nil},
		"a pointer union payload past its range": {
			reflect.TypeFor[ptrRawUnion](), `{"type":"sized","payload":{"size":101}}`, []string{"payload.size=range"},
		},
		"a map key past its Range":     {reflect.TypeFor[rankedKeys](), `{"101":"x"}`, []string{"[101]=range"}},
		"a map key in its Range":       {reflect.TypeFor[rankedKeys](), `{"100":"x"}`, nil},
		"a map key off its Values":     {reflect.TypeFor[kindKeys](), `{"tape":1}`, []string{"[tape]=enum"}},
		"a quoted enum as Go sends it": {reflect.TypeFor[quotedBody](), `{"kind":"\"book\""}`, nil},
		"a quoted enum off its Values": {reflect.TypeFor[quotedBody](), `{"kind":"\"tape\""}`, []string{"kind=enum"}},
		"a quoted null pointer":        {reflect.TypeFor[quotedBody](), `{"kind":"\"book\"","count":null}`, []string{"count=malformed"}},
		"a quoted uint64 at its top":   {reflect.TypeFor[unsignedBody](), `{"big":"18446744073709551615"}`, nil},
		"a quoted uint64 past its top": {reflect.TypeFor[unsignedBody](), `{"big":"18446744073709551616"}`, []string{"big=range"}},
		"a quoted negative uint64":     {reflect.TypeFor[unsignedBody](), `{"big":"-1"}`, []string{"big=range"}},
		"a byte array as numbers":      {reflect.TypeFor[arrayBody](), `{"digest":[1,2]}`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			var got []string
			for _, f := range httpwire.CheckBodyAs(tc.t, []byte(tc.body)) {
				got = append(got, f.Path+"="+string(f.Code))
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("refused %v, want %v", got, tc.want)
			}
		})
	}
}

// An answer's null pointer member is nil, as encoding/json writes a nil
// one with no omit option; only a request's is omit-only.
func TestAnAnswersNullPointerMemberIsNil(t *testing.T) {
	if refused := httpwire.CheckAnswerAs(reflect.TypeFor[nullBody](), []byte(`{"settings":{"name":"a"},"maybe":null}`)); len(refused) != 0 {
		t.Errorf("refused %v, want none", refused)
	}
}

// A type that decodes its own JSON is handed to its UnmarshalJSON whole,
// so Derive refuses it a rule the walk would never check.
func TestCheckTypeRefusesARuleBesideOwnJSON(t *testing.T) {
	for name, tc := range map[string]struct {
		t    reflect.Type
		rule string
	}{
		"Values": {reflect.TypeFor[map[string]ownJSONKind](), "its Values"},
		"Cases":  {reflect.TypeFor[ownJSONUnion](), "its Cases"},
	} {
		problems := httpwire.RequestTypeProblems(tc.t)
		if !slices.ContainsFunc(problems, func(p string) bool {
			return strings.Contains(p, "decodes its own JSON") && strings.Contains(p, tc.rule)
		}) {
			t.Errorf("%s: problems %v, want one naming its own JSON and %s", name, problems, tc.rule)
		}
	}
}

// A union member held as a pointer to json.RawMessage takes its case's type,
// as a json.RawMessage one does: the pointer only lets the member be left out.
func TestAPointerRawMemberTakesItsCaseType(t *testing.T) {
	if problems := httpwire.RequestTypeProblems(reflect.TypeFor[ptrRawUnion]()); len(problems) != 0 {
		t.Errorf("problems %v, want none", problems)
	}
}
