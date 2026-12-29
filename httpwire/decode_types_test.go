package httpwire_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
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
	// readTag's tag reads every text but one.
	readTag struct {
		Kind pickyKind `json:"kind"`
	}
	pickyKind   string
	unnamedCase struct {
		Kind string `json:"kind"`
	}
	numberTag struct {
		Kind json.Number `json:"kind"`
	}
	casedQuery struct {
		httpwire.Page

		Kind casedKey `json:"kind,omitempty"`
	}
	casedListQuery struct {
		httpwire.Page

		Kinds casedKeys `json:"kinds,omitempty"`
	}
	casedKey  string
	casedKeys []casedKey
	// halfText is written as text and read as a struct with no tag.
	halfText struct{}
)

func (*pickyKind) UnmarshalText(b []byte) error {
	if string(b) == "blocked" {
		return errors.New("blocked")
	}
	return nil
}

func (readTag) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", namedCases("blocked")
}

func (unnamedCase) Cases() (tag string, cases map[string]reflect.Type) { return "kind", namedCases("") }

func (numberTag) Cases() (tag string, cases map[string]reflect.Type) { return "kind", namedCases("1") }

func (casedKey) Cases() (tag string, cases map[string]reflect.Type) { return "kind", namedCases("a") }

func (halfText) Cases() (tag string, cases map[string]reflect.Type) { return "kind", namedCases("a") }
func (casedKey) Bytes() (lo, hi int)                                { return 1, 8 }
func (casedKeys) Count() (lo, hi int)                               { return 1, 8 }
func (halfText) MarshalText() ([]byte, error)                       { return []byte("a"), nil }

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
		"on a list":                     {holderOf(reflect.TypeFor[casedList]()), "casedList has Cases where no struct's members are read"},
		"on a text":                     {holderOf(reflect.TypeFor[casedText]()), "casedText has Cases where no struct's members are read"},
		"one its tag does not list":     {holderOf(reflect.TypeFor[wordedTag]()), `case "box", which the Values of its tag "kind"`},
		"one with no name":              {holderOf(reflect.TypeFor[unnamedCase]()), `a case with no name for its tag "kind"`},
		"on a number written as one":    {holderOf(reflect.TypeFor[numberTag]()), `Cases tagged "kind", which is no string member`},
		"one longer than its tag takes": {holderOf(reflect.TypeFor[sizedShape]()), `case "abcd", whose 4 bytes are outside the 1 to 3 of its tag "kind"`},
	} {
		runRefusals(t, map[string]refusal{
			name + " in an answer": {edit("job.get", func(ep *httpwire.Endpoint) { ep.Response = c.body }), []string{`"job.get"`, c.want}},
			name + " in a request": {edit("settings.save", func(ep *httpwire.Endpoint) { ep.Request = c.body }), []string{`"settings.save"`, c.want}},
		})
	}
}

// No path, query or header field is a union, and a struct that one side alone
// reads as members is none without its tag.
func TestDeriveRefusesCasesOnAText(t *testing.T) {
	const want = "Cases where no struct's members are read"
	runRefusals(t, map[string]refusal{
		"on a query field":             {edit("jobs.list", func(ep *httpwire.Endpoint) { ep.Query = reflect.TypeFor[casedQuery]() }), []string{`"jobs.list"`, want}},
		"on a query list":              {edit("jobs.list", func(ep *httpwire.Endpoint) { ep.Query = reflect.TypeFor[casedListQuery]() }), []string{`"jobs.list"`, want}},
		"one its tag's reader refuses": {edit("settings.save", func(ep *httpwire.Endpoint) { ep.Request = holderOf(reflect.TypeFor[readTag]()) }), []string{`case "blocked", which the text reader of its tag "kind"`}},
		"on a tagless text":            {edit("job.get", func(ep *httpwire.Endpoint) { ep.Response = holderOf(reflect.TypeFor[[]halfText]()) }), []string{`"job.get"`, want}},
	})
}

// The members of a union are held to its Cases only where the struct that has
// them has the Cases too.
func TestDeriveRefusesAUnionTakenApart(t *testing.T) {
	const want = "takes the members of httpwire_test.quotedTagPlain for its own and has no Cases"
	for name, body := range map[string]reflect.Type{"by an option": reflect.TypeFor[optionUnion](), "beside another": reflect.TypeFor[twoUnions]()} {
		runRefusals(t, map[string]refusal{
			name + " in an answer": {edit("job.get", func(ep *httpwire.Endpoint) { ep.Response = holderOf(body) }), []string{want}},
			name + " in a request": {edit("settings.save", func(ep *httpwire.Endpoint) { ep.Request = holderOf(body) }), []string{want}},
		})
	}
}

// A type that a query reads as text and an answer writes as a union is held to
// its Cases there.
func TestDeriveTakesAUnionThatIsATextElsewhere(t *testing.T) {
	tb := fixtureTable(t)
	list := row(tb, "jobs.list")
	list.Query = reflect.TypeFor[queriedUnionQuery]()
	row(tb, "job.get").Response = holderOf(reflect.TypeFor[queriedUnion]())
	if _, err := httpwire.Derive(described(tb), guardCodes); err != nil {
		t.Errorf("Derive = %v", err)
	}
}

// A tag refuses with the code of its own type.
func TestATagAnswersItsRefusal(t *testing.T) {
	for _, sent := range []string{`{}`, `{"kind":"b"}`} {
		if got := httpwire.CheckBodyAs(reflect.TypeFor[refusingTag](), []byte(sent)); len(got) != 1 || got[0].Path != "kind" || got[0].Code != errcode.FieldPattern {
			t.Errorf("%s is refused with %+v, want pattern at kind", sent, got)
		}
	}
}

// A union with no tag is missing a member, and one with another tag names no
// case.
func TestAMissingTagIsNoUnknownCase(t *testing.T) {
	body := reflect.TypeFor[quotedTagPlain]()
	for sent, want := range map[string]errcode.Code{`{}`: errcode.FieldRequired, `{"kind":""}`: errcode.FieldUnion, `{"kind":"b"}`: errcode.FieldUnion, `{"kind":7}`: errcode.FieldUnion, `{"kind":null}`: errcode.FieldRequired} {
		if got := httpwire.CheckBodyAs(body, []byte(sent)); len(got) != 1 || got[0].Path != "kind" || got[0].Code != want {
			t.Errorf("%s is refused with %+v, want %s at kind", sent, got, want)
		}
	}
}

type (
	optionUnion struct {
		Shape quotedTagPlain `json:",embed"`
		Note  string         `json:"note"`
	}
	twoUnions struct {
		quotedTagPlain
		wordedShape
	}
	wordedShape struct {
		Word string `json:"word"`
	}
	// queriedUnion is read from a query as a text and written as a union.
	queriedUnion struct {
		Kind string `json:"kind"`
		Name *label `json:"name,omitempty"`
	}
	queriedUnionQuery struct {
		httpwire.Page

		At queriedUnion `json:"at,omitzero"`
	}
	refusingTag struct {
		Kind patternKind `json:"kind"`
	}
	patternKind string
)

func (wordedShape) Cases() (tag string, cases map[string]reflect.Type) {
	return "word", namedCases("a")
}

func (queriedUnion) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", namedCases("a")
}
func (*queriedUnion) UnmarshalText([]byte) error { return nil }
func (refusingTag) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", namedCases("a")
}
func (patternKind) Refusal() string { return "pattern" }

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
		"in the prefix":  {func(tb *httpwire.Table) { tb.Prefix = "/api/v1" }, []string{"Prefix segment 2 is a version"}},
		"one with a dot": {edit("jobs.list", func(ep *httpwire.Endpoint) { ep.Path = "/v1.2/jobs" }), []string{"Path segment 1 is a version"}},
		"one in code":    {edit("jobs.list", func(ep *httpwire.Endpoint) { ep.Path = "/%76%31/jobs" }), []string{"Path segment 1 is a version"}},
		"in a path":      {edit("jobs.list", func(ep *httpwire.Endpoint) { ep.Path = "/V2/jobs" }), []string{`"jobs.list"`, "Path segment 1 is a version", "Wire-Version"}},
	})
	tb := fixtureTable(t)
	row(tb, "jobs.list").Path = "/v1x/vv1/v/v.1"
	if _, err := httpwire.Derive(described(tb), guardCodes); err != nil {
		t.Errorf("Derive of a path that only resembles a version = %v", err)
	}
}
