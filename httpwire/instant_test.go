package httpwire_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
)

type (
	instants []time.Time
	// stamp is a time.Time by its promoted codec.
	stamp struct{ time.Time }
	// textStamp reads and writes its own text, stampLabel alone, and takes
	// time.Time's JSON methods.
	textStamp struct{ time.Time }
	// jsonStamp reads and writes its own JSON, stampLabel alone, and takes
	// time.Time's text methods.
	jsonStamp struct{ time.Time }
	// boundStamp takes time.Time's methods under Bytes and Values of its own.
	boundStamp struct{ time.Time }
	// wideStamp lists an instant its Bytes refuse.
	wideStamp struct{ time.Time }
	jsonAside struct{}
	// tiedStamp's two JSON methods tie, so neither is promoted and
	// encoding/json reads and writes time.Time's text.
	tiedStamp struct {
		time.Time
		jsonAside
	}
	// tiedLabel writes time.Time's text, as tiedStamp does, but reads and
	// lists stampLabel.
	tiedLabel struct {
		time.Time
		jsonAside
	}
	// instantBody holds a time.Time as a member, behind a pointer, in a
	// Null, as a list's item, as a map's key and value, as a nested member,
	// and by a promoted codec.
	instantBody struct {
		Maybe  *time.Time               `json:"maybe,omitempty"`
		Counts map[time.Time]int        `json:"counts,omitempty"`
		Values map[string]time.Time     `json:"values,omitempty"`
		At     time.Time                `json:"at"`
		Null   httpwire.Null[time.Time] `json:"null,omitzero"`
		Stamp  stamp                    `json:"stamp,omitzero"`
		JSON   jsonStamp                `json:"json,omitzero"`
		Tied   tiedStamp                `json:"tied,omitzero"`
		Labels map[textStamp]int        `json:"labels,omitempty"`
		Inner  instantInner             `json:"inner"`
		List   instants                 `json:"list,omitempty"`
	}
	instantInner struct {
		At time.Time `json:"at"`
	}
	instantParams struct {
		At time.Time `json:"at"`
	}
	stampParams struct {
		Text textStamp `json:"text"`
		JSON jsonStamp `json:"json"`
	}
	instantQuery struct {
		At    *time.Time  `json:"at,omitempty"`
		Text  *textStamp  `json:"text,omitempty"`
		JSON  *jsonStamp  `json:"json,omitempty"`
		Bound *boundStamp `json:"bound,omitempty"`
		Every instants    `json:"every,omitempty"`
	}
	instantHeaders struct {
		At    *time.Time  `header:"X-At"`
		Stamp *stamp      `header:"X-Stamp"`
		Text  *textStamp  `header:"X-Text"`
		JSON  *jsonStamp  `header:"X-Json"`
		Bound *boundStamp `header:"X-Bound"`
	}
)

func (instants) Count() (lo, hi int) { return 0, 4 }

const (
	stampLabel = "noon"
	// boundInstant is boundStamp's one value, within its Bytes.
	boundInstant = "2026-12-23T12:34:56Z"
)

var (
	noon         = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	errNotALabel = errors.New("not the label")
)

func (textStamp) MarshalText() ([]byte, error)        { return []byte(stampLabel), nil }
func (textStamp) AppendText(b []byte) ([]byte, error) { return append(b, stampLabel...), nil }
func (textStamp) Values() []string                    { return []string{stampLabel} }
func (jsonStamp) MarshalJSON() ([]byte, error)        { return []byte(`"` + stampLabel + `"`), nil }
func (jsonAside) MarshalJSON() ([]byte, error)        { return []byte("{}"), nil }
func (*jsonAside) UnmarshalJSON([]byte) error         { return nil }
func (boundStamp) Bytes() (lo, hi int)                { return 0, 30 }
func (boundStamp) Values() []string                   { return []string{boundInstant} }
func (wideStamp) Bytes() (lo, hi int)                 { return 0, 20 }
func (wideStamp) Values() []string                    { return []string{validInstant} }
func (tiedLabel) Values() []string                    { return []string{stampLabel} }

func (s *textStamp) UnmarshalText(b []byte) (err error) {
	s.Time, err = readLabel(string(b))
	return err
}

func (s *tiedLabel) UnmarshalText(b []byte) (err error) {
	s.Time, err = readLabel(string(b))
	return err
}

func (s *jsonStamp) UnmarshalJSON(b []byte) (err error) {
	s.Time, err = readLabel(strings.Trim(string(b), `"`))
	return err
}

// readLabel reads stampLabel, the one text the label types take.
func readLabel(text string) (time.Time, error) {
	if text != stampLabel {
		return time.Time{}, errNotALabel
	}
	return noon, nil
}

// instantMaxBody is the body row's MaxBody.
const instantMaxBody = 512

// instantAPI serves one row per part of a request that carries a
// time.Time, keeping the last part each handler read; the tests call it
// from one goroutine.
type instantAPI struct {
	api     *httpwire.API
	body    instantBody
	params  instantParams
	stamps  stampParams
	query   instantQuery
	headers instantHeaders
	runs    int
}

func newInstantAPI(t *testing.T) *instantAPI {
	t.Helper()
	a := &instantAPI{}
	row := func(name, method, path string) httpwire.Endpoint {
		return httpwire.Endpoint{Name: name, Method: method, Path: path, Summary: "Read an instant", Description: "Reads one instant.", Access: public}
	}
	body, params, query, header := row("at.body", http.MethodPost, "/body"), row("at.path", http.MethodGet, "/at/{at}/path"),
		row("at.query", http.MethodGet, "/query"), row("at.header", http.MethodGet, "/header")
	stamps := row("at.stamps", http.MethodGet, "/at/{text}/{json}/stamps")
	body.Request, body.MaxBody, params.Params = reflect.TypeFor[instantBody](), instantMaxBody, reflect.TypeFor[instantParams]()
	query.Query, header.Headers, stamps.Params = reflect.TypeFor[instantQuery](), reflect.TypeFor[instantHeaders](), reflect.TypeFor[stampParams]()
	tb := &httpwire.Table{Prefix: "/api", Catalog: fixtureCatalog(t), Endpoints: []httpwire.Endpoint{body, params, query, header, stamps}}
	api, err := httpwire.New(described(tb), []httpwire.Binding{
		httpwire.Bind("at.body", func(_ context.Context, c httpwire.Call[noP, noQ, instantBody, noH]) (httpwire.None, error) {
			a.body, a.runs = c.Body, a.runs+1
			return httpwire.None{}, nil
		}),
		httpwire.Bind("at.path", func(_ context.Context, c httpwire.Call[instantParams, noQ, noB, noH]) (httpwire.None, error) {
			a.params, a.runs = c.Params, a.runs+1
			return httpwire.None{}, nil
		}),
		httpwire.Bind("at.query", func(_ context.Context, c httpwire.Call[noP, instantQuery, noB, noH]) (httpwire.None, error) {
			a.query, a.runs = c.Query, a.runs+1
			return httpwire.None{}, nil
		}),
		httpwire.Bind("at.header", func(_ context.Context, c httpwire.Call[noP, noQ, noB, instantHeaders]) (httpwire.None, error) {
			a.headers, a.runs = c.Headers, a.runs+1
			return httpwire.None{}, nil
		}),
		httpwire.Bind("at.stamps", func(_ context.Context, c httpwire.Call[stampParams, noQ, noB, noH]) (httpwire.None, error) {
			a.stamps, a.runs = c.Params, a.runs+1
			return httpwire.None{}, nil
		}),
	}, httpwire.WithSchema([]byte(`{"openapi":"3.1.0"}`)), httpwire.WithGuard(pageGuard{}))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	a.api = api
	return a
}

const validInstant = "2026-12-23T12:34:56.123456789+01:00"

// valid0 is validInstant as Go reads it.
var valid0 = time.Date(2026, 12, 23, 11, 34, 56, 123456789, time.UTC)

// instantCases are texts against the one grammar, with what every part of
// a request answers for each: a field code, or "" for an instant.
var instantCases = []struct{ name, text, code string }{
	{"35 bytes: nine digits and an offset", validInstant, ""},
	{"no fraction and Z", "2026-12-23T12:34:56Z", ""},
	{"a negative zero offset", "2026-12-23T12:34:56.5-00:00", ""},
	{"a leap day", "2024-02-29T00:00:00Z", ""},
	{"the first instant", "0000-01-01T00:00:00Z", ""},
	{"36 bytes: ten digits and an offset", "2026-12-23T12:34:56.1234567891+01:00", "range"},
	{"ten digits and Z, 31 bytes", "2026-12-23T12:34:56.1234567891Z", "pattern"},
	{"a one-digit hour", "2026-12-23T1:34:56Z", "pattern"},
	{"a comma before the fraction", "2026-12-23T12:34:56,5Z", "pattern"},
	{"a lowercase t", "2026-12-23t12:34:56Z", "pattern"},
	{"a lowercase z", "2026-12-23T12:34:56z", "pattern"},
	{"no seconds", "2026-12-23T12:34Z", "pattern"},
	{"a point and no digit", "2026-12-23T12:34:56.Z", "pattern"},
	{"no zone", "2026-12-23T12:34:56", "pattern"},
	{"an offset with no colon", "2026-12-23T12:34:56+0100", "pattern"},
	{"empty", "", "pattern"},
	{"an offset hour of 24", "2026-12-23T12:34:56+24:00", "malformed"},
	{"an offset minute of 60", "2026-12-23T12:34:56+01:60", "malformed"},
	{"a 30th of February", "2026-02-30T12:34:56Z", "malformed"},
	{"a 29th of February outside a leap year", "2023-02-29T00:00:00Z", "malformed"},
	{"a 13th month", "2026-13-01T00:00:00Z", "malformed"},
	{"an hour of 24", "2026-12-23T24:00:00Z", "malformed"},
	{"a second of 60", "2026-12-23T23:59:60Z", "malformed"},
}

// wantInstantField is the field a refused text gives at path.
func wantInstantField(path, code string) errcode.Field {
	f := errcode.Field{Path: path, Code: errcode.Code(code)}
	if code == "range" {
		hi := int64(httpwire.MaxInstantBytes)
		f.Range = &errcode.Range{Max: &hi, Of: errcode.RangeBytes}
	}
	return f
}

func sameFields(got []httpwire.EnvelopeField, want errcode.Field) bool {
	if len(got) != 1 || got[0].Path != want.Path || got[0].Code != want.Code {
		return false
	}
	r, w := got[0].Range, want.Range
	if r == nil || w == nil {
		return r == nil && w == nil
	}
	return r.Of == w.Of && sameBound(r.Min, w.Min) && sameBound(r.Max, w.Max)
}

func sameBound(a, b *int64) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

// instantPart is one place a request carries a time.Time: the request
// sending text there, where a refusal of it answers, and the instant the
// handler read there.
type instantPart struct {
	name   string
	send   func(text string) *http.Request
	status int
	code   string
	path   func(text string) string // the refused field's path, nil for none
	read   func(a *instantAPI) time.Time
}

func fixedPath(p string) func(string) string { return func(string) string { return p } }

func instantParts() []instantPart {
	valid := `"` + validInstant + `"`
	inBody := func(member string) func(string) *http.Request {
		return func(text string) *http.Request {
			b := strings.Replace(`{"at":`+valid+`,"inner":{"at":`+valid+`}}`, "}}", "},"+member+"}", 1)
			b = strings.Replace(b, "%s", `"`+text+`"`, 1)
			return request(http.MethodPost, "/api/body", b)
		}
	}
	body := func(name, member, path string, read func(b *instantBody) time.Time) instantPart {
		return instantPart{name, inBody(member), http.StatusBadRequest, "invalid_body", fixedPath(path), func(a *instantAPI) time.Time { return read(&a.body) }}
	}
	return []instantPart{
		{"body member", func(text string) *http.Request {
			return request(http.MethodPost, "/api/body", `{"at":"`+text+`","inner":{"at":`+valid+`}}`)
		}, http.StatusBadRequest, "invalid_body", fixedPath("at"), func(a *instantAPI) time.Time { return a.body.At }},
		{"nested body member", func(text string) *http.Request {
			return request(http.MethodPost, "/api/body", `{"at":`+valid+`,"inner":{"at":"`+text+`"}}`)
		}, http.StatusBadRequest, "invalid_body", fixedPath("inner.at"), func(a *instantAPI) time.Time { return a.body.Inner.At }},
		body("pointer member", `"maybe":%s`, "maybe", func(b *instantBody) time.Time { return *b.Maybe }),
		body("Null member", `"null":%s`, "null", func(b *instantBody) time.Time {
			if !b.Null.Valid {
				return time.Time{}
			}
			return b.Null.V
		}),
		body("promoted codec", `"stamp":%s`, "stamp", func(b *instantBody) time.Time { return b.Stamp.Time }),
		body("promoted text codec", `"tied":%s`, "tied", func(b *instantBody) time.Time { return b.Tied.Time }),
		body("list item", `"list":[`+valid+`,%s]`, "list[1]", func(b *instantBody) time.Time { return b.List[1] }),
		body("map value", `"values":{"k":%s}`, "values[k]", func(b *instantBody) time.Time { return b.Values["k"] }),
		{"map key", func(text string) *http.Request {
			return request(http.MethodPost, "/api/body", `{"at":`+valid+`,"counts":{"`+text+`":7},"inner":{"at":`+valid+`}}`)
		}, http.StatusBadRequest, "invalid_body", func(text string) string {
			if text == "" {
				// An empty name is no element in errcode's path grammar.
				return "counts"
			}
			return "counts[" + text + "]"
		}, func(a *instantAPI) time.Time {
			for k, n := range a.body.Counts {
				if n == 7 {
					return k
				}
			}
			return time.Time{}
		}},
		{"query value", func(text string) *http.Request {
			return request(http.MethodGet, "/api/query?at="+url.QueryEscape(text), "")
		}, http.StatusBadRequest, "bad_query", fixedPath("at"), func(a *instantAPI) time.Time { return *a.query.At }},
		{"query list item", func(text string) *http.Request {
			return request(http.MethodGet, "/api/query?every="+url.QueryEscape(validInstant)+"&every="+url.QueryEscape(text), "")
		}, http.StatusBadRequest, "bad_query", fixedPath("every[1]"), func(a *instantAPI) time.Time { return a.query.Every[1] }},
		{"path value", func(text string) *http.Request {
			return request(http.MethodGet, "/api/at/"+url.PathEscape(text)+"/path", "")
		}, http.StatusNotFound, "invalid_path", nil, func(a *instantAPI) time.Time { return a.params.At }},
		{"header", func(text string) *http.Request {
			return request(http.MethodGet, "/api/header", "", "X-At", text)
		}, http.StatusBadRequest, "bad_header", nil, func(a *instantAPI) time.Time { return *a.headers.At }},
		{"header by a promoted codec", func(text string) *http.Request {
			return request(http.MethodGet, "/api/header", "", "X-Stamp", text)
		}, http.StatusBadRequest, "bad_header", nil, func(a *instantAPI) time.Time { return a.headers.Stamp.Time }},
	}
}

// Every time.Time a request carries meets one grammar wherever it is: a
// body's refusal answers invalid_body and a query's bad_query, each with
// the field, a path's invalid_path and a header's bad_header with none. No
// handler runs on a refusal, and an instant reaches the handler where it
// was sent, as Go reads it.
func TestEveryRequestInstantHoldsTheGrammar(t *testing.T) {
	for _, tc := range instantCases {
		t.Run(tc.name, func(t *testing.T) {
			want, _ := time.Parse(time.RFC3339Nano, tc.text)
			for _, p := range instantParts() {
				t.Run(p.name, func(t *testing.T) {
					if tc.text == "" && p.code == "invalid_path" {
						t.Skip("an empty segment matches no route")
					}
					a := newInstantAPI(t)
					rec := answer(a.api, p.send(tc.text))
					if tc.code == "" {
						if rec.Code != http.StatusNoContent || a.runs != 1 || !p.read(a).Equal(want) {
							t.Errorf("answer %d %q after %d runs, read %v; want 204 reading %v", rec.Code, rec.Body.String(), a.runs, p.read(a), want)
						}
						return
					}
					env := envelopeOf(t, rec)
					switch {
					case rec.Code != p.status || env.Code != errcode.Code(p.code) || a.runs != 0:
						t.Errorf("answer %d %s after %d runs, want %d %s and no run", rec.Code, env.Code, a.runs, p.status, p.code)
					case p.path == nil && len(env.Fields) != 0:
						t.Errorf("fields %+v, want none", env.Fields)
					case p.path != nil && !sameFields(env.Fields, wantInstantField(p.path(tc.text), tc.code)):
						t.Errorf("fields %+v, want %+v", env.Fields, wantInstantField(p.path(tc.text), tc.code))
					}
				})
			}
		})
	}
}

// The body cap comes first: a body at MaxBody holding an instant runs and
// one holding a refused instant answers invalid_body, and one a byte over
// answers body_too_large, whatever its instant.
func TestTheBodyCapComesBeforeTheInstantRule(t *testing.T) {
	for name, tc := range map[string]struct {
		at, pad string
		status  int
	}{
		"a valid body at MaxBody":           {validInstant, "", http.StatusNoContent},
		"a refused instant at MaxBody":      {"2026-12-23T12:34:56,5Z", "", http.StatusBadRequest},
		"a body a byte over MaxBody":        {validInstant, " ", http.StatusRequestEntityTooLarge},
		"a refused instant a byte over cap": {"2026-12-23T12:34:56,5Z", " ", http.StatusRequestEntityTooLarge},
	} {
		t.Run(name, func(t *testing.T) {
			b := `{"at":"` + tc.at + `","inner":{"at":"` + validInstant + `"}}`
			b += strings.Repeat(" ", instantMaxBody-len(b)) + tc.pad
			a := newInstantAPI(t)
			rec := answer(a.api, request(http.MethodPost, "/api/body", b))
			if tc.status == http.StatusNoContent {
				if rec.Code != tc.status || a.runs != 1 {
					t.Errorf("answer %d %q after %d runs, want 204 after one", rec.Code, rec.Body.String(), a.runs)
				}
				return
			}
			if rec.Code != tc.status || a.runs != 0 {
				t.Fatalf("answer %d %q after %d runs, want %d and no run", rec.Code, rec.Body.String(), a.runs, tc.status)
			}
			switch env := envelopeOf(t, rec); {
			case tc.status == http.StatusBadRequest && (env.Code != "invalid_body" || !sameFields(env.Fields, errcode.Field{Path: "at", Code: errcode.FieldPattern})):
				t.Errorf("answer %q, want invalid_body with at refused as pattern", rec.Body.String())
			case tc.status == http.StatusRequestEntityTooLarge && env.Code != "body_too_large":
				t.Errorf("answer %q, want body_too_large", rec.Body.String())
			}
		})
	}
}

// A body's time.Time sent as any JSON value but a string is malformed, as
// time.Time's reader refuses it; its text is the one between the quotes,
// so an escape is another spelling. null is the presence rules', which
// leave a plain time.Time zero.
func TestARequestInstantIsAJSONString(t *testing.T) {
	valid := `"` + validInstant + `"`
	for name, tc := range map[string]struct {
		at   string
		want *errcode.Field
	}{
		"a number":    {"20261223", &errcode.Field{Path: "at", Code: errcode.FieldMalformed}},
		"an object":   {`{}`, &errcode.Field{Path: "at", Code: errcode.FieldMalformed}},
		"an escape":   {`"2026-12-23T12:34:56\u005A"`, &errcode.Field{Path: "at", Code: errcode.FieldPattern}},
		"null is one": {"null", nil},
	} {
		t.Run(name, func(t *testing.T) {
			a := newInstantAPI(t)
			rec := answer(a.api, request(http.MethodPost, "/api/body", `{"at":`+tc.at+`,"inner":{"at":`+valid+`}}`))
			if tc.want == nil {
				if rec.Code != http.StatusNoContent || !a.body.At.IsZero() {
					t.Errorf("answer %d %q, read %v; want 204 and the zero time", rec.Code, rec.Body.String(), a.body.At)
				}
				return
			}
			env := envelopeOf(t, rec)
			if rec.Code != http.StatusBadRequest || env.Code != "invalid_body" || !sameFields(env.Fields, *tc.want) || a.runs != 0 {
				t.Errorf("answer %d %s %+v after %d runs, want invalid_body %+v", rec.Code, env.Code, env.Fields, a.runs, *tc.want)
			}
		})
	}
}

// The answer check holds a time.Time an answer carries to the same grammar,
// as a value, by a promoted codec and as a map key's name, and refuses a
// null Go's writer never writes for one that is no pointer. A wrapper is
// held wherever the writer encoding/json runs is time.Time's.
func TestTheAnswerCheckHoldsAnInstantToTheGrammar(t *testing.T) {
	type answerTimes struct {
		Maybe *time.Time `json:"maybe"`
		At    time.Time  `json:"at"`
	}
	for name, tc := range map[string]struct {
		typ  reflect.Type
		body string
		want []errcode.Field
	}{
		"Go's longest form":         {reflect.TypeFor[time.Time](), `"` + validInstant + `"`, nil},
		"a text no reader takes":    {reflect.TypeFor[time.Time](), `"yesterday"`, []errcode.Field{{Code: errcode.FieldPattern}}},
		"ten fraction digits":       {reflect.TypeFor[time.Time](), `"2026-12-23T12:34:56.1234567891Z"`, []errcode.Field{{Code: errcode.FieldPattern}}},
		"a promoted codec's text":   {reflect.TypeFor[stamp](), `"2026-12-23T1:34:56Z"`, []errcode.Field{{Code: errcode.FieldPattern}}},
		"a key Go's writer writes":  {reflect.TypeFor[map[time.Time]int](), `{"` + validInstant + `":1}`, nil},
		"a key in another spelling": {reflect.TypeFor[map[time.Time]int](), `{"2026-12-23T12:34:56,5Z":1}`, []errcode.Field{{Path: "[2026-12-23T12:34:56,5Z]", Code: errcode.FieldPattern}}},
		"a null pointer":            {reflect.TypeFor[answerTimes](), `{"maybe":null,"at":"` + validInstant + `"}`, nil},
		"a null plain time.Time":    {reflect.TypeFor[answerTimes](), `{"maybe":null,"at":null}`, []errcode.Field{{Path: "at", Code: errcode.FieldRequired}}},
		"a key time.Time's writer names beside a JSON writer of its own": {
			reflect.TypeFor[map[jsonStamp]int](), `{"2026-12-23T12:34:56,5Z":1}`, []errcode.Field{{Path: "[2026-12-23T12:34:56,5Z]", Code: errcode.FieldPattern}},
		},
		"a key a text writer of its own names":     {reflect.TypeFor[map[textStamp]int](), `{"` + stampLabel + `":1}`, nil},
		"a JSON writer of its own":                 {reflect.TypeFor[jsonStamp](), `"` + stampLabel + `"`, nil},
		"time.Time's text beside two tied writers": {reflect.TypeFor[tiedStamp](), `"2026-12-23T1:34:56Z"`, []errcode.Field{{Code: errcode.FieldPattern}}},
		"Go's form beside two tied writers":        {reflect.TypeFor[tiedStamp](), `"` + validInstant + `"`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			got := httpwire.CheckAnswerAs(tc.typ, []byte(tc.body))
			if !slices.EqualFunc(got, tc.want, func(a, b errcode.Field) bool { return a.Path == b.Path && a.Code == b.Code }) {
				t.Errorf("the answer check refused %+v in %s, want %+v", got, tc.body, tc.want)
			}
		})
	}
}

// A declared header read through time.Time's text reader, by its own type
// or a promoted one, publishes the date-time schema a body or query value
// does, with its own Bytes and Values; one whose reader is its own
// publishes a printable string.
func TestAnInstantHeaderPublishesTheDateTimeSchema(t *testing.T) {
	got, err := httpwire.HeaderFields(reflect.TypeFor[instantHeaders]())
	if err != nil {
		t.Fatal(err)
	}
	instant := func(rules ...any) map[string]any {
		s := map[string]any{"type": "string", "format": "date-time", "maxLength": httpwire.MaxInstantBytes, "pattern": httpwire.PatternInstant}
		for i := 0; i+1 < len(rules); i += 2 {
			s[rules[i].(string)] = rules[i+1]
		}
		return s
	}
	want := map[string]map[string]any{
		"X-At": instant(), "X-Stamp": instant(), "X-Json": instant(),
		"X-Bound": instant("enum", []string{boundInstant}, "x-max-bytes", 30),
		"X-Text":  {"type": "string", "pattern": httpwire.PatternHeader, "enum": []string{stampLabel}},
	}
	if len(got) != len(want) {
		t.Fatalf("HeaderFields = %+v, want one field each of %v", got, want)
	}
	for _, f := range got {
		w, ok := want[f.Name]
		delete(want, f.Name)
		if !ok || f.Required || !reflect.DeepEqual(f.Schema, w) {
			t.Errorf("%s: required %v, schema %v; want one optional field with %v", f.Name, f.Required, f.Schema, w)
		}
	}
}

// Another type is held to the grammar wherever the method that carries it
// is time.Time's, and to its own Bytes and Values after: a reader of its
// own takes its own text, at a path, a query, a header, a body member and
// a map key's name.
func TestTheMethodAPositionRunsDecidesTheInstantRule(t *testing.T) {
	query := func(name, text string) *http.Request {
		return request(http.MethodGet, "/api/query?"+name+"="+url.QueryEscape(text), "")
	}
	header := func(name, text string) *http.Request { return request(http.MethodGet, "/api/header", "", name, text) }
	path := func(text, json string) *http.Request {
		return request(http.MethodGet, "/api/at/"+url.PathEscape(text)+"/"+url.PathEscape(json)+"/stamps", "")
	}
	body := func(member string) *http.Request {
		return request(http.MethodPost, "/api/body", `{"at":"`+validInstant+`","inner":{"at":"`+validInstant+`"},`+member+`}`)
	}
	firstLabel := func(a *instantAPI) time.Time {
		for k := range a.body.Labels {
			return k.Time
		}
		return time.Time{}
	}
	lo, hi := int64(0), int64(30)
	for name, tc := range map[string]struct {
		req   *http.Request
		code  errcode.Code
		field *errcode.Field                // the refused field, for a body or a query
		read  func(a *instantAPI) time.Time // where the handler read the instant, for no code
		want  time.Time
	}{
		"its own text reader at a path":        {req: path(stampLabel, validInstant), read: func(a *instantAPI) time.Time { return a.stamps.Text.Time }, want: noon},
		"its own text reader at a query":       {req: query("text", stampLabel), read: func(a *instantAPI) time.Time { return a.query.Text.Time }, want: noon},
		"its own text reader at a header":      {req: header("X-Text", stampLabel), read: func(a *instantAPI) time.Time { return a.headers.Text.Time }, want: noon},
		"its own JSON reader at a member":      {req: body(`"json":"` + stampLabel + `"`), read: func(a *instantAPI) time.Time { return a.body.JSON.Time }, want: noon},
		"its own key reader at a key":          {req: body(`"labels":{"` + stampLabel + `":1}`), read: firstLabel, want: noon},
		"time.Time's text reader at a path":    {req: path(stampLabel, "2026-12-23T1:34:56Z"), code: "invalid_path"},
		"time.Time's text reader at a query":   {req: query("json", "2026-12-23T1:34:56Z"), code: "bad_query", field: &errcode.Field{Path: "json", Code: errcode.FieldPattern}},
		"time.Time's text reader at a header":  {req: header("X-Json", "2026-12-23T1:34:56Z"), code: "bad_header"},
		"time.Time's text reader, an instant":  {req: header("X-Json", validInstant), read: func(a *instantAPI) time.Time { return a.headers.JSON.Time }, want: valid0},
		"an instant past the type's Bytes":     {req: query("bound", validInstant), code: "bad_query", field: &errcode.Field{Path: "bound", Code: errcode.FieldRange, Range: &errcode.Range{Min: &lo, Max: &hi, Of: errcode.RangeBytes}}},
		"an instant outside its Values":        {req: query("bound", "2026-12-23T12:34:57Z"), code: "bad_query", field: &errcode.Field{Path: "bound", Code: errcode.FieldEnum}},
		"an instant outside a header's Values": {req: header("X-Bound", "2026-12-23T12:34:57Z"), code: "bad_header"},
		"the instant its Values list": {
			req: query("bound", boundInstant), read: func(a *instantAPI) time.Time { return a.query.Bound.Time }, want: time.Date(2026, 12, 23, 12, 34, 56, 0, time.UTC),
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := newInstantAPI(t)
			rec := answer(a.api, tc.req)
			if tc.code == "" {
				if rec.Code != http.StatusNoContent || a.runs != 1 {
					t.Fatalf("answer %d %q after %d runs, want 204", rec.Code, rec.Body.String(), a.runs)
				}
				if got := tc.read(a); !got.Equal(tc.want) {
					t.Errorf("read %v, want %v", got, tc.want)
				}
				return
			}
			env := envelopeOf(t, rec)
			fields := len(env.Fields) == 0
			if tc.field != nil {
				fields = sameFields(env.Fields, *tc.field)
			}
			if env.Code != tc.code || a.runs != 0 || !fields {
				t.Errorf("answer %s %+v after %d runs, want %s %+v and no run", env.Code, env.Fields, a.runs, tc.code, tc.field)
			}
		})
	}
}

// Derive judges a listed value through the method its position runs: an
// answer's key whose writer is its own may list its label, an answer whose
// writer is time.Time's may not, and a header listing an instant its Bytes
// refuse is refused.
func TestAListedValueMeetsThePositionsRules(t *testing.T) {
	labels := reflect.TypeFor[map[textStamp]int]()
	if p := httpwire.AnswerTypeProblems(labels); len(p) != 0 {
		t.Errorf("AnswerTypeProblems(%s) = %q, want none", labels, p)
	}
	if p := httpwire.RequestTypeProblems(labels); len(p) != 0 {
		t.Errorf("RequestTypeProblems(%s) = %q, want none", labels, p)
	}
	tied := reflect.TypeFor[tiedLabel]()
	if p := httpwire.AnswerTypeProblems(tied); len(p) != 1 || !strings.Contains(p[0], strconv.Quote(stampLabel)) {
		t.Errorf("AnswerTypeProblems(%s) = %q, want the refusal of %q", tied, p, stampLabel)
	}
	type wideHeaders struct {
		Wide *wideStamp `header:"X-Wide"`
	}
	if err := httpwire.CheckHeaders(reflect.TypeFor[wideHeaders]()); err == nil || !strings.Contains(err.Error(), validInstant) {
		t.Errorf("CheckHeaders = %v, want the refusal of %q", err, validInstant)
	}
}

// MaxInstantBytes is the length of Go's longest form, nine fraction digits
// and an offset.
func TestMaxInstantBytesIsGosLongestForm(t *testing.T) {
	if n := len(validInstant); n != httpwire.MaxInstantBytes {
		t.Errorf("Go's longest form is %d bytes, MaxInstantBytes %d", n, httpwire.MaxInstantBytes)
	}
	if got := time.Date(2026, 12, 23, 12, 34, 56, 123456789, time.FixedZone("", 3600)).Format(time.RFC3339Nano); got != validInstant {
		t.Errorf("Go writes %q, want %q", got, validInstant)
	}
}

// The shared corpus's PatternInstant cases each say whether the text is an
// instant; the binder admits exactly those at a query value, refusing a
// text the pattern refuses with range past MaxInstantBytes, else pattern,
// and one it matches with malformed. The TS half holds parseInstant to the
// same verdicts.
func TestTheBinderAdmitsTheCorpusInstants(t *testing.T) {
	entry := readWirePatterns(t)["PatternInstant"]
	a := newInstantAPI(t)
	var admitted, refused int
	for _, c := range entry.Cases {
		if c.Instant == nil {
			t.Fatalf("case %q says nothing of whether it is an instant", c.Input)
		}
		want := ""
		switch {
		case *c.Instant:
			admitted++
		case !c.Match && len(c.Input) > httpwire.MaxInstantBytes:
			want = "range"
		case !c.Match:
			want = "pattern"
		default:
			want = "malformed"
		}
		if !*c.Instant {
			refused++
		}
		rec := answer(a.api, request(http.MethodGet, "/api/query?at="+url.QueryEscape(c.Input), ""))
		got := ""
		if rec.Code != http.StatusNoContent {
			env := envelopeOf(t, rec)
			got = string(env.Code)
			if len(env.Fields) == 1 && env.Code == "bad_query" && env.Fields[0].Path == "at" {
				got = string(env.Fields[0].Code)
			}
		}
		if got != want || (*c.Instant && !c.Match) {
			t.Errorf("query at=%q answers %q, want %q (match %v, instant %v)", c.Input, got, want, c.Match, *c.Instant)
		}
	}
	if admitted == 0 || refused == 0 {
		t.Errorf("the corpus admits %d and refuses %d instants, want both", admitted, refused)
	}
}
