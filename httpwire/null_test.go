package httpwire_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

// expiryMs is a Push API expirationTime: milliseconds within 2^53 - 1.
type expiryMs int64

func (expiryMs) Range() (lo, hi int64) { return 0, 1<<53 - 1 }

type nullBodyQ6 struct {
	Expires httpwire.Null[expiryMs]  `json:"expires"`
	Maybe   *httpwire.Null[expiryMs] `json:"maybe"`
}

// A library that does not import this one reads the type inside by the method alone.
func TestNullOf_isTheTypeInside(t *testing.T) {
	type limits struct {
		httpwire.Null[expiryMs]
	}
	for _, tc := range []struct {
		of   interface{ NullOf() reflect.Type }
		want reflect.Type
	}{
		{httpwire.Null[expiryMs]{}, reflect.TypeFor[expiryMs]()},
		{&httpwire.Null[[]string]{}, reflect.TypeFor[[]string]()},
		{limits{}, reflect.TypeFor[expiryMs]()},
	} {
		if got := tc.of.NullOf(); got != tc.want {
			t.Errorf("%T holds %v, want %v", tc.of, got, tc.want)
		}
	}
}

// Null[T]: as a request member it is required and may
// be null; through a pointer it may also be left out; bounds and kinds apply
// to V when Valid. An answer reads it the same way, a nil pointer written as
// null.
func TestNullMember(t *testing.T) {
	for name, tc := range map[string]struct {
		check func(reflect.Type, []byte) []errcode.Field
		body  string
		want  []string // path=code, nil for none
	}{
		"null":                         {httpwire.CheckBodyAs, `{"expires":null}`, nil},
		"a value":                      {httpwire.CheckBodyAs, `{"expires":5}`, nil},
		"a value at its bound":         {httpwire.CheckBodyAs, `{"expires":9007199254740991}`, nil},
		"a value past its bound":       {httpwire.CheckBodyAs, `{"expires":9007199254740992}`, []string{"expires=range"}},
		"a value of another kind":      {httpwire.CheckBodyAs, `{"expires":"5"}`, []string{"expires=malformed"}},
		"left out":                     {httpwire.CheckBodyAs, `{}`, []string{"expires=required"}},
		"a pointer null":               {httpwire.CheckBodyAs, `{"expires":null,"maybe":null}`, nil},
		"a pointer value":              {httpwire.CheckBodyAs, `{"expires":null,"maybe":7}`, nil},
		"a pointer value past bound":   {httpwire.CheckBodyAs, `{"expires":null,"maybe":-1}`, []string{"maybe=range"}},
		"an answer's null":             {httpwire.CheckAnswerAs, `{"expires":null,"maybe":null}`, nil},
		"an answer's value":            {httpwire.CheckAnswerAs, `{"expires":5,"maybe":6}`, nil},
		"an answer's value past bound": {httpwire.CheckAnswerAs, `{"expires":-1,"maybe":null}`, []string{"expires=range"}},
	} {
		t.Run(name, func(t *testing.T) {
			var got []string
			for _, f := range tc.check(reflect.TypeFor[nullBodyQ6](), []byte(tc.body)) {
				got = append(got, f.Path+"="+string(f.Code))
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("refused %v, want %v", got, tc.want)
			}
		})
	}
	t.Run("Derive takes it", func(t *testing.T) {
		if p := httpwire.RequestTypeProblems(reflect.TypeFor[nullBodyQ6]()); len(p) != 0 {
			t.Errorf("problems %v", p)
		}
	})
}

// Null decodes JSON null as Valid false and a T as V with Valid true, and
// encodes the same way back, as database/sql.Null[T] holds it.
func TestNullJSON(t *testing.T) {
	for name, tc := range map[string]struct {
		json string
		want httpwire.Null[expiryMs]
	}{
		"null":    {"null", httpwire.Null[expiryMs]{}},
		"a value": {"5", httpwire.Null[expiryMs]{V: 5, Valid: true}},
		"zero":    {"0", httpwire.Null[expiryMs]{V: 0, Valid: true}},
	} {
		t.Run(name, func(t *testing.T) {
			got := httpwire.Null[expiryMs]{V: 9, Valid: true}
			if err := json.Unmarshal([]byte(tc.json), &got); err != nil || got != tc.want {
				t.Errorf("decoded %+v, %v; want %+v", got, err, tc.want)
			}
			if b, err := json.Marshal(tc.want); err != nil || string(b) != tc.json {
				t.Errorf("encoded %s, %v; want %s", b, err, tc.json)
			}
		})
	}
}

// nullName is a map key that embeds a Null and writes its own text as a
// name, which differs from the Null's V.
type nullName struct {
	httpwire.Null[string]
}

func (n nullName) MarshalText() ([]byte, error) { return []byte("k-" + n.V), nil }

// An answer writes a Null-embedding map value as its V or null, and its key
// as the key's text: the binder's Null writer leaves an object member's
// name to encoding/json.
func TestANullKeyWritesItsText(t *testing.T) {
	c := newCase(t)
	c.tb.Endpoints = append(c.tb.Endpoints, httpwire.Endpoint{
		Name: "notes.names", Method: http.MethodGet, Path: "/notes/names", Summary: "Read the names", Description: "Reads the names.",
		Response: reflect.TypeFor[map[nullName]nullName](), Access: public,
	})
	c.extra = append(c.extra, httpwire.Bind("notes.names", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (map[nullName]nullName, error) {
		return map[nullName]nullName{
			{httpwire.Null[string]{V: "a", Valid: true}}: {httpwire.Null[string]{V: "x", Valid: true}},
			{httpwire.Null[string]{V: "b", Valid: true}}: {},
		}, nil
	}))
	rec := answer(c.mustBuild(t), request(http.MethodGet, "/api/notes/names", ""))
	if want := `{"k-a":"x","k-b":null}`; rec.Code != http.StatusOK || !jsonSame(t, rec.Body.Bytes(), []byte(want)) {
		t.Errorf("answered %d %s, want 200 %s", rec.Code, rec.Body, want)
	}
}

// nullSetRef is a named pointer to a Null of a set.
type nullSetRef *httpwire.Null[tagSet]

// nestedNulls holds Nulls behind Nulls and behind pointers of each kind.
type nestedNulls struct {
	Deep httpwire.Null[*httpwire.Null[int]]     `json:"deep"`
	Gone httpwire.Null[*httpwire.Null[int]]     `json:"gone"`
	Nil  httpwire.Null[*httpwire.Null[int]]     `json:"nil"`
	Ref  httpwire.Null[nullSetRef]              `json:"ref"`
	Two  httpwire.Null[**httpwire.Null[tagSet]] `json:"two"`
	Tags httpwire.Null[*httpwire.Null[tagSet]]  `json:"tags"`
}

// An answer writes each Null's V through Nulls behind Nulls, a named
// pointer and a double pointer, null at an invalid Null or a nil pointer
// on the way, and sorts the set at the end of each chain.
func TestAnAnswerWritesNullsBehindNullsAndPointers(t *testing.T) {
	seven := &httpwire.Null[int]{V: 7, Valid: true}
	tags := &httpwire.Null[tagSet]{V: tagSet{"b", "a", "b"}, Valid: true}
	given := nestedNulls{
		Deep: httpwire.Null[*httpwire.Null[int]]{V: seven, Valid: true},
		Gone: httpwire.Null[*httpwire.Null[int]]{V: &httpwire.Null[int]{V: 9}, Valid: true},
		Nil:  httpwire.Null[*httpwire.Null[int]]{Valid: true},
		Ref:  httpwire.Null[nullSetRef]{V: tags, Valid: true},
		Two:  httpwire.Null[**httpwire.Null[tagSet]]{V: &tags, Valid: true},
		Tags: httpwire.Null[*httpwire.Null[tagSet]]{V: &httpwire.Null[tagSet]{V: tagSet{"b", "a", "b"}, Valid: true}, Valid: true},
	}
	c := newCase(t)
	c.tb.Endpoints = append(c.tb.Endpoints, httpwire.Endpoint{
		Name: "notes.nested", Method: http.MethodGet, Path: "/notes/nested", Summary: "Read the nested values", Description: "Reads the nested values.",
		Response: reflect.TypeFor[nestedNulls](), Access: public,
	})
	c.extra = append(c.extra, httpwire.Bind("notes.nested", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (nestedNulls, error) {
		return given, nil
	}))
	rec := answer(c.mustBuild(t), request(http.MethodGet, "/api/notes/nested", ""))
	if want := `{"deep":7,"gone":null,"nil":null,"ref":["a","b"],"two":["a","b"],"tags":["a","b"]}`; rec.Code != http.StatusOK || !jsonSame(t, rec.Body.Bytes(), []byte(want)) {
		t.Errorf("answered %d %s, want 200 %s", rec.Code, rec.Body, want)
	}
}
