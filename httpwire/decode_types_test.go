package httpwire_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
)

type (
	formattedAt struct {
		At time.Time `json:"at,format:RFC3339"`
	}
	quotedTag struct {
		Kind string `json:"kind,string"`
		Name *label `json:"name,omitempty"`
	}
	quotedTagCase struct {
		Name label `json:"name"`
	}
)

func (quotedTag) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[quotedTagCase]()}
}

// A type encoding/json refuses every value of is a mistake of the table, in
// a request and in an answer.
func TestDeriveRefusesTypesNoJSONCarries(t *testing.T) {
	for name, c := range map[string]struct {
		body reflect.Type
		want string
	}{
		"a format option":       {holderOf(reflect.TypeFor[formattedAt]()), "field At with a format option"},
		"a quoted union tag":    {holderOf(reflect.TypeFor[quotedTag]()), `Cases tagged "kind" under a ,string option`},
		"a channel":             {holderOf(reflect.TypeFor[chan int]()), "is a chan, which JSON has no form for"},
		"a function below more": {holderOf(reflect.TypeFor[[]func()]()), "is a func, which JSON has no form for"},
		"a complex number":      {holderOf(reflect.TypeFor[complex128]()), "is a complex128, which JSON has no form for"},
	} {
		runRefusals(t, map[string]refusal{
			name + " in an answer": {edit("job.get", func(ep *httpwire.Endpoint) { ep.Response = c.body }), []string{`"job.get"`, c.want}},
			name + " in a request": {edit("settings.save", func(ep *httpwire.Endpoint) { ep.Request = c.body }), []string{`"settings.save"`, c.want}},
		})
	}
}

// Any JSON value fits an interface, so a number past a float64 is refused
// with no field to name.
func TestANumberPastAFloatInAnyNamesNoField(t *testing.T) {
	got := httpwire.CheckBodyAs(holderOf(reflect.TypeFor[any]()), []byte(`{"v":1e400}`))
	if len(got) != 1 || got[0].Code != errcode.FieldMalformed || got[0].Path != "" {
		t.Errorf("refused with %+v, want malformed and no path", got)
	}
}

type (
	// casedList and casedText have Cases where no struct's member is a tag.
	casedList []string
	casedText struct{ label }
	// wordedTag lists the words of its tag.
	wordedTag struct {
		Kind tagWord `json:"kind"`
		Name *label  `json:"name,omitempty"`
	}
	tagWord string
	// sizedShape's tag takes fewer bytes than its longest case.
	sizedShape struct {
		Kind sizedKind `json:"kind"`
		Name *label    `json:"name,omitempty"`
	}
	sizedKind string
)

func namedCases(values ...string) map[string]reflect.Type {
	cases := map[string]reflect.Type{}
	for _, v := range values {
		cases[v] = reflect.TypeFor[quotedTagCase]()
	}
	return cases
}

func (casedList) Cases() (tag string, cases map[string]reflect.Type) { return "kind", namedCases("a") }

func (casedText) Cases() (tag string, cases map[string]reflect.Type) { return "kind", namedCases("a") }
func (casedText) MarshalText() ([]byte, error)                       { return []byte("a"), nil }
func (*casedText) UnmarshalText([]byte) error                        { return nil }
func (wordedTag) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", namedCases("dot", "box")
}

func (tagWord) Values() []string { return []string{"dot", "line"} }

func (sizedShape) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", namedCases("a", "abcd")
}
func (sizedKind) Bytes() (lo, hi int) { return 1, 3 }

func TestDeriveRefusesCasesThatNothingReads(t *testing.T) {
	for name, c := range map[string]struct {
		body reflect.Type
		want string
	}{
		"on a list":                     {holderOf(reflect.TypeFor[casedList]()), "casedList has Cases and is no struct with members"},
		"on a text":                     {holderOf(reflect.TypeFor[casedText]()), "casedText has Cases and is no struct with members"},
		"one its tag does not list":     {holderOf(reflect.TypeFor[wordedTag]()), `case "box", which the Values of its tag "kind"`},
		"one longer than its tag takes": {holderOf(reflect.TypeFor[sizedShape]()), `case "abcd", whose 4 bytes are outside the 1 to 3 of its tag "kind"`},
	} {
		runRefusals(t, map[string]refusal{
			name + " in an answer": {edit("job.get", func(ep *httpwire.Endpoint) { ep.Response = c.body }), []string{`"job.get"`, c.want}},
			name + " in a request": {edit("settings.save", func(ep *httpwire.Endpoint) { ep.Request = c.body }), []string{`"settings.save"`, c.want}},
		})
	}
}

// A union with no tag is missing a member, and one with another tag names no
// case.
func TestAMissingTagIsNoUnknownCase(t *testing.T) {
	body := reflect.TypeFor[quotedTagPlain]()
	for sent, want := range map[string]errcode.Code{`{}`: errcode.FieldRequired, `{"kind":""}`: errcode.FieldUnion, `{"kind":"b"}`: errcode.FieldUnion, `{"kind":7}`: errcode.FieldUnion} {
		if got := httpwire.CheckBodyAs(body, []byte(sent)); len(got) != 1 || got[0].Path != "kind" || got[0].Code != want {
			t.Errorf("%s is refused with %+v, want %s at kind", sent, got, want)
		}
	}
}

type quotedTagPlain struct {
	Kind string `json:"kind"`
	Name *label `json:"name,omitempty"`
}

func (quotedTagPlain) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", namedCases("a")
}

// No address of an API names a version.
func TestDeriveRefusesAVersionInAnAddress(t *testing.T) {
	runRefusals(t, map[string]refusal{
		"in the prefix": {func(tb *httpwire.Table) { tb.Prefix = "/api/v1" }, []string{"Prefix segment 2 is a version"}},
		"in a path":     {edit("jobs.list", func(ep *httpwire.Endpoint) { ep.Path = "/V2/jobs" }), []string{`"jobs.list"`, "Path segment 1 is a version", "Wire-Version"}},
	})
	tb := fixtureTable(t)
	row(tb, "jobs.list").Path = "/v1x/vv1/v"
	if _, err := httpwire.Derive(described(tb), guardCodes); err != nil {
		t.Errorf("Derive of a path that only resembles a version = %v", err)
	}
}
