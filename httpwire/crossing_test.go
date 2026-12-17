package httpwire_test

import (
	"reflect"
	"strconv"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// dupMode is a header's text whose Values list one value twice.
type dupMode string

func (dupMode) Bytes() (lo, hi int) { return 1, 8 }
func (dupMode) Values() []string    { return []string{"a", "a"} }

// ownJSONQuery is a Query struct with a JSON reader of its own, which the
// binder never calls: it reads a query from text. Its field's type,
// badRefusal, answers a Refusal off the code grammar.
type ownJSONQuery struct {
	R badRefusal `json:"r"`
}

func (*ownJSONQuery) UnmarshalJSON([]byte) error { return nil }

// customCode is a query value's text whose Refusal is a code of the
// grammar that no row's union holds.
type customCode string

func (customCode) Bytes() (lo, hi int) { return 1, 8 }
func (customCode) Refusal() string     { return "fixture_custom" }

// ownJSONCodeQuery is a Query struct with a JSON reader of its own over a
// customCode field.
type ownJSONCodeQuery struct {
	C customCode `json:"c"`
}

func (*ownJSONCodeQuery) UnmarshalJSON([]byte) error { return nil }

// nullCode is a query value read from its text that a JSON body reads as
// a Null of customCode.
type nullCode struct{ httpwire.Null[customCode] }

func (*nullCode) UnmarshalText([]byte) error { return nil }

// textList is a slice that crosses JSON as text, so a Count never bounds
// it.
type textList []string

func (textList) Count() (lo, hi int)          { return 1, 4 }
func (textList) MarshalText() ([]byte, error) { return []byte("a"), nil }
func (*textList) UnmarshalText([]byte) error  { return nil }

// readTextInt reads its text but writes as a number.
type readTextInt int

func (readTextInt) Bytes() (lo, hi int)         { return 1, 4 }
func (*readTextInt) UnmarshalText([]byte) error { return nil }

// textRangeInt is an integer a query reads through its UnmarshalText, as
// text, so a Range never bounds it.
type textRangeInt int

func (textRangeInt) Range() (lo, hi int64)       { return 0, 9 }
func (*textRangeInt) UnmarshalText([]byte) error { return nil }

// wireCode is an integer an answer writes as its text alone.
type wireCode int

func (wireCode) Bytes() (lo, hi int) { return 1, 8 }
func (c wireCode) AppendText(b []byte) ([]byte, error) {
	return strconv.AppendInt(append(b, 'c'), int64(c), 10), nil
}

// Derive holds each rule a type declares to the form its value crosses in
// at that position: Bytes and Values a text, Count and Set a list, Range a
// number. A path, query or header field crosses as text whatever JSON
// method its type or its struct has, and a JSON value as its codec on that
// side writes or reads it.
func TestDeriveHoldsARuleToTheFormItCrossesIn(t *testing.T) {
	runRefusals(t, map[string]refusal{
		"a header field json:\"-\" with a Values list": {headers(reflect.TypeFor[struct {
			Mode dupMode `header:"X-Mode" json:"-"`
		}]()), []string{`type httpwire_test.dupMode has Values listing "a" twice`}},
		"a Query struct with its own JSON reader": {
			query(reflect.TypeFor[ownJSONQuery]()),
			[]string{`type httpwire_test.badRefusal answers Refusal "Not-A-Code", which is not in the code grammar`},
		},
		"a Query field's Refusal outside the union, behind the struct's own JSON reader": {
			query(reflect.TypeFor[ownJSONCodeQuery]()),
			[]string{`type httpwire_test.customCode answers Refusal "fixture_custom", which is neither a field code nor in the row's union`},
		},
		"a JSON member's Refusal outside the union, of a type a Query field also uses": {edit("jobs.start", func(ep *httpwire.Endpoint) {
			ep.Query = reflect.TypeFor[struct {
				N nullCode `json:"n"`
			}]()
			ep.Request = reflect.TypeFor[struct {
				N nullCode `json:"n"`
			}]()
		}), []string{`type httpwire_test.customCode answers Refusal "fixture_custom", which is neither a field code nor in the row's union`}},
		"Count on a slice crossing as text": {edit("jobs.start", func(ep *httpwire.Endpoint) {
			ep.Request = reflect.TypeFor[struct {
				L textList `json:"l"`
			}]()
		}), []string{`type httpwire_test.textList has Count, which only a value crossing as a list takes; it crosses as text here`}},
		"Bytes on an answer's number that reads text": {edit("jobs.get", func(ep *httpwire.Endpoint) {
			ep.Response = reflect.TypeFor[struct {
				N readTextInt `json:"n"`
			}]()
		}), []string{`type httpwire_test.readTextInt has Bytes, which only a value crossing as text takes; it crosses as a number here`}},
		"Range on a query integer read as text": {query(reflect.TypeFor[struct {
			N textRangeInt `json:"n"`
		}]()), []string{`type httpwire_test.textRangeInt has Range, which only a value crossing as a number takes; it crosses as text here`}},
	})
}

// An answer's integer that writes its text alone crosses as text, so its
// Bytes bound it.
func TestDeriveTakesBytesOnAnAnswersTextInteger(t *testing.T) {
	tb := fixtureTable(t)
	edit("jobs.get", func(ep *httpwire.Endpoint) {
		ep.Response = reflect.TypeFor[struct {
			C wireCode `json:"c"`
		}]()
	})(tb)
	if _, err := httpwire.Derive(described(tb), guardCodes); err != nil {
		t.Errorf("Derive = %v, want the answer's text integer with Bytes taken", err)
	}
}
