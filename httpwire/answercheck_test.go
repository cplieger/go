package httpwire_test

import (
	"encoding/json"
	"errors"
	"net"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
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
	if want := []errcode.Field{{Path: "items[k]", Code: errcode.FieldMalformed}}; !slices.EqualFunc(got, want, func(a, b errcode.Field) bool { return a.Path == b.Path && a.Code == b.Code }) {
		t.Errorf("the answer check refused %+v, want %+v", got, want)
	}
}

// stampRef carries time.Time's JSON methods, writer and reader, through an
// embedded pointer.
type stampRef struct {
	*time.Time
}

// ipRef carries net.IP's text methods, writer and reader, through an
// embedded pointer.
type ipRef struct {
	*net.IP
}

// timeCodec is a JSON codec interface, which a *time.Time satisfies.
type timeCodec interface {
	json.Marshaler
	json.Unmarshaler
}

// codecWrap carries its JSON methods through an embedded interface.
type codecWrap struct {
	timeCodec
}

// The answer check holds a written form to the reader its writer's
// concrete type declares, run on a value of that type, so a JSON or text
// reader reached through an embedded pointer is never called through a nil
// one; an embedded interface's methods leave the form to the JSON grammar.
func TestTheAnswerCheckRunsAPairedReaderOnItsOwnType(t *testing.T) {
	for name, tc := range map[string]struct {
		typ  reflect.Type
		body string
		want int
	}{
		"a time it reads":        {reflect.TypeFor[stampRef](), `"2026-12-18T15:00:00Z"`, 0},
		"a time it refuses":      {reflect.TypeFor[stampRef](), `"yesterday"`, 1},
		"an address it reads":    {reflect.TypeFor[ipRef](), `"192.0.2.1"`, 0},
		"an address it refuses":  {reflect.TypeFor[ipRef](), `"not an address"`, 1},
		"an interface's methods": {reflect.TypeFor[codecWrap](), `"2026-12-18T15:00:00Z"`, 0},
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

// The answer check holds a text writer beside another type's text reader to
// a JSON string alone: the embedded reader says nothing of what the outer
// type writes.
func TestTheAnswerCheckHoldsTextOnlyToItsWritersReader(t *testing.T) {
	if got := httpwire.CheckAnswerAs(reflect.TypeFor[loudText](), []byte(`"LOUD"`)); len(got) != 0 {
		t.Errorf("the answer check refused loudText's own answer: %v", got)
	}
}
