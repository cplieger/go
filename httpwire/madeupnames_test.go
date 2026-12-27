package httpwire_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

const madeUp = "hunter2-sk_live_51H"

// No answer and no log line repeats a name the sender made up: it may be a
// secret in the wrong place. Each request below puts one where a member, a
// map key or a query parameter belongs.
func TestNoAnswerRepeatsAMadeUpName(t *testing.T) {
	for name, tc := range map[string]struct {
		method, target, body string
		code                 string
		want                 []string
		message              string
	}{
		"a member":                {http.MethodPost, "/api/items/put", withItem(t, madeUp, "1"), "invalid_body", nil, "it takes alias, code, copies,"},
		"a member of a union":     {http.MethodPost, "/api/items/put", withItem(t, "shape", `{"type":"circle","radius":2,"`+madeUp+`":1}`), "invalid_body", []string{"shape=unknown"}, "at shape it takes radius and type"},
		"a map key":               {http.MethodPost, "/api/items/put", withItem(t, "notes", `{"fine":"a","`+madeUp+`":"abcdefghi"}`), "invalid_body", []string{"notes[#2]=range"}, ""},
		"a key that is no number": {http.MethodPost, "/api/items/put", withItem(t, "slots", `{"`+madeUp+`":"s"}`), "invalid_body", []string{"slots[#1]=malformed"}, ""},
		"a member of an object where a list belongs": {
			http.MethodPost, "/api/items/put", withItem(t, "tags", `{"`+madeUp+`":1,"`+madeUp+`":2}`), "bad_body", []string{"tags=malformed"}, "",
		},
		"a member named twice":  {http.MethodPost, "/api/items/put", `{"` + madeUp + `":1,"` + madeUp + `":2}`, "bad_body", nil, ""},
		"a map key named twice": {http.MethodPost, "/api/items/put", withItem(t, "notes", `{"`+madeUp+`":"a","`+madeUp+`":"b"}`), "bad_body", []string{"notes[#2]=malformed"}, ""},
		"a query parameter":     {http.MethodGet, "/api/items/all?limit=5&" + url.QueryEscape(madeUp) + "=1", "", "bad_query", nil, "it takes "},
	} {
		t.Run(name, func(t *testing.T) {
			var log bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
			rec := serve(newDecodeAPI(t, openItemDoc(t), httpwire.WithLogger(logger)).api, tc.method, tc.target, tc.body)
			env := envelopeOf(t, rec)
			if rec.Code != http.StatusBadRequest || string(env.Code) != tc.code || !slices.Equal(fieldCodes(env), tc.want) {
				t.Errorf("answer %d %s %v, want 400 %s %v", rec.Code, env.Code, fieldCodes(env), tc.code, tc.want)
			}
			if !strings.Contains(env.Message, tc.message) {
				t.Errorf("the message is %q, want it to hold %q", env.Message, tc.message)
			}
			for part, text := range map[string]string{"answer": rec.Body.String(), "log": log.String()} {
				if strings.Contains(text, "hunter2") {
					t.Errorf("the %s repeats the name: %s", part, text)
				}
			}
		})
	}
}

// signKey is a key type one of whose words reads as an entry's place.
type signKey string

func (signKey) Values() []string { return []string{"#2"} }

// A key the app has understood names its entry: a number, a word of its
// Values, and a text its own reader took. Any other key is the sender's, and
// its place in the body names the entry, counted from 1.
func TestARefusalNamesAnEntryByAKeyTheAppUnderstood(t *testing.T) {
	type body struct {
		ByNumber map[int]label       `json:"by_number,omitempty"`
		ByKind   map[itemKind]label  `json:"by_kind,omitempty"`
		ByReader map[keyPaired]label `json:"by_reader,omitempty"`
		ByText   map[string]label    `json:"by_text,omitempty"`
		ByLabel  map[label]label     `json:"by_label,omitempty"`
		BySign   map[signKey]label   `json:"by_sign,omitempty"`
	}
	for name, tc := range map[string]struct{ body, want string }{
		"a number":                     {`{"by_number":{"1":"a","7":"abcdefghi"}}`, "by_number[7]=range"},
		"a word of its Values":         {`{"by_kind":{"book":"abcdefghi"}}`, "by_kind[book]=range"},
		"a text its reader took":       {`{"by_reader":{"k3":"abcdefghi"}}`, "by_reader[k3]=range"},
		"a text its reader threw":      {`{"by_reader":{"k1":"a","zz":"a"}}`, "by_reader[#2]=malformed"},
		"free text":                    {`{"by_text":{"b":"a","a":"abcdefghi"}}`, "by_text[#2]=range"},
		"a word that reads as a place": {`{"by_sign":{"#2":"abcdefghi","zz":"a"}}`, "by_sign[#1]=range by_sign[#2]=enum"},
		"a text under a limit":         {`{"by_label":{"b":"abcdefghi"}}`, "by_label[#1]=range"},
	} {
		if got := refusedCodes(httpwire.CheckBodyAs(reflect.TypeFor[body](), []byte(tc.body))); strings.Join(got, " ") != tc.want {
			t.Errorf("%s: refused %v, want [%s]", name, got, tc.want)
		}
	}
}

// oneKey is a key type whose reader reads every name as one key.
type oneKey struct{ read bool }

func (k *oneKey) UnmarshalText([]byte) error { k.read = true; return nil }

func (oneKey) MarshalText() ([]byte, error) { return []byte("one"), nil }

func (oneKey) MaxLength() int { return 200 }

// Names a reader takes as one key are refused but for the first, each where
// its entry stands: by the name, or by its place where the name reads as one
// or cannot stand in a path.
func TestALaterNameOfOneKeyIsNamedByItsEntry(t *testing.T) {
	type body struct {
		Notes map[oneKey]label `json:"notes,omitempty"`
	}
	for name, tc := range map[string]struct{ body, want string }{
		"names":                 {`{"notes":{"b":"x","a":"x"}}`, "notes[b]=malformed"},
		"names that are places": {`{"notes":{"#2":"x","#1":"x"}}`, "notes[#1]=malformed"},
		"no path element":       {`{"notes":{"a":"x","b]":"x"}}`, "notes[#2]=malformed"},
	} {
		if got := refusedCodes(httpwire.CheckBodyAs(reflect.TypeFor[body](), []byte(tc.body))); strings.Join(got, " ") != tc.want {
			t.Errorf("%s: refused %v, want [%s]", name, got, tc.want)
		}
	}
}

// refusingObject is an object type whose Refusal names the values it refuses.
type refusingObject struct {
	Name label `json:"name"`
}

func (refusingObject) Refusal() string { return "object_refused" }

// An unknown member stands at the object that holds it, once however many
// there are, and keeps its code where the object's type names a Refusal.
func TestAnUnknownMemberStandsAtItsObject(t *testing.T) {
	type inner struct {
		Name label `json:"name"`
	}
	type body struct {
		Items []inner          `json:"items"`
		Named map[string]inner `json:"named,omitempty"`
		Own   *refusingObject  `json:"own,omitempty"`
	}
	for name, tc := range map[string]struct {
		body string
		want []string
	}{
		"in a list's item":        {`{"items":[{"name":"a"},{"name":"b","x":1,"y":2}]}`, []string{"items[1]=unknown"}},
		"in one with a Refusal":   {`{"items":[],"own":{"name":"a","x":1}}`, []string{"own=unknown"}},
		"in a map's value":        {`{"items":[],"named":{"k":{"name":"b","x":1}}}`, []string{"named[#1]=unknown"}},
		"in an item and the body": {`{"items":[{"name":"a","x":1}],"y":2}`, []string{"=unknown", "items[0]=unknown"}},
		"beside a missing":        {`{"items":[{"size":"a"}]}`, []string{"items[0].name=required", "items[0]=unknown"}},
	} {
		if got := refusedCodes(httpwire.CheckBodyAs(reflect.TypeFor[body](), []byte(tc.body))); !slices.Equal(got, tc.want) {
			t.Errorf("%s: refused %v, want %v", name, got, tc.want)
		}
	}
}

// A body the wire stage refuses, for a name sent twice or text that is not
// Unicode, names its place by the same rule at every depth.
func TestAStrictRefusalNamesPlacesNotNames(t *testing.T) {
	type inner struct {
		Name label `json:"name"`
	}
	type body struct {
		Named  map[string]inner    `json:"named,omitempty"`
		ByPair map[keyPaired]label `json:"by_pair,omitempty"`
		Tags   []label             `json:"tags,omitempty"`
		Slots  map[int]label       `json:"slots,omitempty"`
	}
	for name, tc := range map[string]struct{ body, want string }{
		"inside an entry's value":          {`{"named":{"a":{"name":"x"},"` + madeUp + `":{"name":"x","name":"y"}}}`, "named[#2].name=malformed"},
		"an entry's name twice":            {`{"named":{"a":{"name":"x"},"b":{"name":"x"},"a":{"name":"y"}}}`, "named[#3]=malformed"},
		"under a key its reader took":      {`{"by_pair":{"k1":{"` + madeUp + `":1,"` + madeUp + `":2}}}`, "by_pair[k1]=malformed"},
		"an object where a list belongs":   {`{"tags":{"` + madeUp + `":"\ud800"}}`, "tags=malformed"},
		"a list where a map belongs":       {`{"slots":["a","\ud800"]}`, "slots[1]=malformed"},
		"an unknown member's own contents": {`{"` + madeUp + `":{"x":1,"x":2}}`, "=malformed"},
		"an entry's name that is no text":  {`{"named":{"a":{"name":"x"},"` + madeUp + `\ud800":{"name":"y"}}}`, "named[#2]=malformed"},
		"a member's name that is no text":  {`{"named":{"a":{"name":"x","` + madeUp + `\ud800":1}}}`, "named[#1]=malformed"},
	} {
		if got := refusedCodes(httpwire.StrictFaultAs(reflect.TypeFor[body](), []byte(tc.body))); !slices.Equal(got, []string{tc.want}) {
			t.Errorf("%s: refused %v, want [%s]", name, got, tc.want)
		}
	}
}
