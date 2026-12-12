package httpwire_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
)

// expiryMs is a Push API expirationTime: milliseconds within 2^53 - 1.
type expiryMs int64

func (expiryMs) Range() (lo, hi int64) { return 0, 1<<53 - 1 }

type nullBodyQ6 struct {
	Expires httpwire.Null[expiryMs]  `json:"expires"`
	Maybe   *httpwire.Null[expiryMs] `json:"maybe"`
}

// Null[T] (ballot 11431, A): as a request member it is required and may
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
