package httpwire_test

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

// readsItself reads its own JSON, but writes its members, a map among them.
type readsItself struct {
	Items map[string]int `json:"items"`
}

func (*readsItself) UnmarshalJSON([]byte) error { return nil }

// A strict fault in an answer names the path its written form gives, here
// a map's element, though the type's reader takes the body whole.
func TestAStrictAnswerFaultNamesTheWrittenPath(t *testing.T) {
	got := httpwire.CheckAnswerAs(reflect.TypeFor[readsItself](), []byte(`{"items":{"k":1,"k":2}}`))
	if want := []errcode.Field{{Path: "items[#2]", Code: errcode.FieldMalformed}}; !slices.EqualFunc(got, want, func(a, b errcode.Field) bool { return a.Path == b.Path && a.Code == b.Code }) {
		t.Errorf("the answer check refused %+v, want %+v", got, want)
	}
}

// pickyJSON writes one object and reads none.
type pickyJSON struct{}

func (pickyJSON) MarshalJSON() ([]byte, error) { return []byte(`{"a":1}`), nil }

func (*pickyJSON) UnmarshalJSON([]byte) error { return errors.New("reads nothing") }

// The answer check holds a form a type's own JSON writer writes to the
// JSON grammar alone and runs no reader on it: the writer defines the form.
// A time.Time's is held to PatternInstant
// (TestTheAnswerCheckHoldsAnInstantToTheGrammar).
func TestTheAnswerCheckHoldsAnOwnJSONFormToTheGrammar(t *testing.T) {
	for name, tc := range map[string]struct {
		typ  reflect.Type
		body string
		want int
	}{
		"a form its own reader refuses":    {reflect.TypeFor[pickyJSON](), `{"a":1}`, 0},
		"a body that is no one JSON value": {reflect.TypeFor[pickyJSON](), `{"a":`, 1},
		"a member it names twice":          {reflect.TypeFor[pickyJSON](), `{"a":1,"a":2}`, 1},
	} {
		t.Run(name, func(t *testing.T) {
			if got := httpwire.CheckAnswerAs(tc.typ, []byte(tc.body)); len(got) != tc.want {
				t.Errorf("the answer check refused %v in %s, want %d refusals", got, tc.body, tc.want)
			}
		})
	}
}

// strictText reads only the text "ok".
type strictText string

func (s *strictText) UnmarshalText(b []byte) error {
	if string(b) != "ok" {
		return errors.New("not ok")
	}
	*s = strictText(b)
	return nil
}

// loudText writes its own text, and reads text as the strictText it
// embeds does.
type loudText struct {
	strictText
}

func (loudText) MarshalText() ([]byte, error) { return []byte("LOUD"), nil }

// The answer check holds a text a type's own writer writes, as a value or
// as a map key's name, to a JSON string alone: a reader the type has, here
// another type's, says nothing of what it writes.
func TestTheAnswerCheckAcceptsItsWritersText(t *testing.T) {
	type keyedByLoud struct {
		M map[loudText]int `json:"m"`
	}
	for name, tc := range map[string]struct {
		typ  reflect.Type
		body string
	}{
		"a value": {reflect.TypeFor[loudText](), `"LOUD"`},
		"a key":   {reflect.TypeFor[keyedByLoud](), `{"m":{"LOUD":1}}`},
	} {
		t.Run(name, func(t *testing.T) {
			if got := httpwire.CheckAnswerAs(tc.typ, []byte(tc.body)); len(got) != 0 {
				t.Errorf("the answer check refused loudText's own text %s: %v", tc.body, got)
			}
		})
	}
}
