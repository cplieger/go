package httpwire_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

type (
	quotedName struct {
		Size label `json:"size's"` //nolint:staticcheck // the malformed name is the case
	}
	hiddenName struct {
		quotedName
		Other label `json:"other"`
	}
	// MisnamedOne and MisnamedTwo give one malformed name each, which
	// misnamedCase embeds at one depth, where encoding/json drops both.
	MisnamedOne struct {
		Size label `json:"size's"` //nolint:staticcheck // the malformed name is the case
	}
	MisnamedTwo struct {
		Length label `json:"size's"` //nolint:staticcheck // the malformed name is the case
	}
	misnamedUnion struct {
		Kind  label  `json:"kind"`
		Other *label `json:"other,omitempty"`
	}
	ownForm struct {
		Size label `json:"size's"` //nolint:staticcheck // the malformed name is the case
	}
)

// misnamedCase is built here, since go vet refuses its source.
func misnamedCase() reflect.Type {
	return reflect.StructOf([]reflect.StructField{
		{Name: "MisnamedOne", Type: reflect.TypeFor[MisnamedOne](), Anonymous: true},
		{Name: "MisnamedTwo", Type: reflect.TypeFor[MisnamedTwo](), Anonymous: true},
		{Name: "Other", Type: reflect.TypeFor[label](), Tag: `json:"other"`},
	})
}

func (misnamedUnion) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": misnamedCase()}
}

func (ownForm) MarshalJSON() ([]byte, error) { return []byte("{}"), nil }

func (*ownForm) UnmarshalJSON([]byte) error { return nil }

// A json name that one build of Go reads in part and another ignores would
// send the field under a name nobody declared.
func TestDeriveRefusesAJSONNameGoIgnores(t *testing.T) {
	const want = `type httpwire_test.quotedName has field Size with the json name "size's", which encoding/json ignores or reads in part`
	request := func(t reflect.Type) func(*httpwire.Table) {
		return edit("jobs.start", func(ep *httpwire.Endpoint) { ep.Request = t })
	}
	runRefusals(t, map[string]refusal{
		"in a request":          {request(reflect.TypeFor[quotedName]()), []string{`row "jobs.start": ` + want}},
		"in an answer":          {edit("job.get", func(ep *httpwire.Endpoint) { ep.Response = reflect.TypeFor[quotedName]() }), []string{`row "job.get": ` + want}},
		"in an embedded struct": {request(reflect.TypeFor[hiddenName]()), []string{want}},
		"in an event":           {edit("live.stream", func(ep *httpwire.Endpoint) { ep.Events[0].Data = reflect.TypeFor[quotedName]() }), []string{want}},
		"twice in a union case, which drops both": {request(reflect.TypeFor[misnamedUnion]()), []string{`type httpwire_test.MisnamedOne has field Size with the json name "size's"`}},
	})
	tb := fixtureTable(t)
	row(tb, "job.get").Response = reflect.TypeFor[ownForm]()
	if _, err := httpwire.Derive(described(tb), guardCodes); err != nil {
		t.Errorf("Derive = %v, want a type that writes itself taken, whatever its tags", err)
	}
}

// A publisher's nil pointer would send null, which no document allows.
func TestDeriveRefusesAPointerEvent(t *testing.T) {
	runRefusals(t, map[string]refusal{
		"a pointer":       {edit("live.stream", func(ep *httpwire.Endpoint) { ep.Events[0].Data = reflect.TypeFor[*job]() }), []string{`Data *httpwire_test.job is a pointer`}},
		"a named pointer": {edit("live.stream", func(ep *httpwire.Endpoint) { ep.Events[0].Data = reflect.TypeFor[namedJob]() }), []string{`Data httpwire_test.namedJob is a pointer`}},
	})
}

type exportQuery struct {
	Since jobID `json:"since"`
	Full  bool  `json:"full,omitempty"`
}

type exportParams struct {
	ID jobID `json:"id"`
}

type (
	ruledPart struct {
		Since jobID `json:"since"`
	}
	embedsRuled struct {
		ruledPart
		Full bool `json:"full,omitempty"`
	}
	Kindly      string
	embedsField struct {
		Kindly
	}
)

func (ruledPart) Values() []string { return []string{"a"} }

func (Kindly) Bytes() (lo, hi int) { return 1, 8 }

func (Kindly) Values() []string { return []string{"scan"} }

type (
	boundPart  struct{ exportParams }
	casedPart  struct{ exportParams }
	setPart    struct{ exportParams }
	refusePart struct{ exportParams }
	// Pass is one header value, though a struct.
	Pass       struct{ text string }
	passHeader struct {
		Pass `header:"X-Pass"`
	}
)

func (boundPart) Bytes() (lo, hi int) { return 1, 2 }

func (casedPart) Cases() (tag string, cases map[string]reflect.Type) { return "id", nil }

func (setPart) Set() bool { return true }

func (refusePart) Refusal() string { return "odd" }

func (p *Pass) UnmarshalText(b []byte) error { p.text = string(b); return nil }

func (Pass) Values() []string { return []string{"a", "b"} }

// A rule on a struct the binder reads field by field would check nothing,
// also where the struct is embedded; one of an embedded field is the field's.
func TestDeriveRefusesARuleOnAPart(t *testing.T) {
	query := func(t reflect.Type) func(*httpwire.Table) {
		return edit("job.get", func(ep *httpwire.Endpoint) { ep.Query = t })
	}
	const want = "type httpwire_test.ruledPart has Values, which the binder never reads on a Params, Query or Headers struct"
	runRefusals(t, map[string]refusal{
		"on the query":          {query(reflect.TypeFor[ruledPart]()), []string{want}},
		"on a struct it embeds": {query(reflect.TypeFor[embedsRuled]()), []string{want}},
		"Bytes":                 {query(reflect.TypeFor[boundPart]()), []string{onPart("boundPart", "Bytes")}},
		"Cases":                 {query(reflect.TypeFor[casedPart]()), []string{onPart("casedPart", "Cases")}},
		"Set":                   {query(reflect.TypeFor[setPart]()), []string{onPart("setPart", "Set")}},
		"Refusal":               {query(reflect.TypeFor[refusePart]()), []string{onPart("refusePart", "Refusal")}},
	})
	if err := httpwire.CheckHeaders(reflect.TypeFor[passHeader]()); err != nil {
		t.Errorf("CheckHeaders = %v, want the rule of a struct that is one header taken", err)
	}
	tb := fixtureTable(t)
	row(tb, "job.get").Query = reflect.TypeFor[embedsField]()
	if _, err := httpwire.Derive(described(tb), guardCodes); err != nil {
		t.Errorf("Derive = %v, want an embedded field's own rule taken", err)
	}
}

// A producer gets its row's parts read and checked, and never runs on a
// value outside their types.
func TestAProducerGetsItsRowsParts(t *testing.T) {
	c := newCase(t)
	ep := row(c.tb, "archive.export")
	ep.Path, ep.Params, ep.Query, ep.PersonActions = "/archive/{id}/export", reflect.TypeFor[exportParams](), reflect.TypeFor[exportQuery](), nil
	ran := 0
	c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, _ *http.Request, c httpwire.Call[exportParams, exportQuery, httpwire.None, httpwire.None]) error {
		ran++
		w.Header().Set("Content-Type", "application/zip")
		_, err := io.WriteString(w, string(c.Params.ID)+" since "+string(c.Query.Since))
		return err
	})
	api := c.mustBuild(t)
	if rec := serveSession(api, http.MethodPost, "/api/archive/a1/export?since=b2", ""); rec.Code != http.StatusOK || rec.Body.String() != "a1 since b2" {
		t.Errorf("answered %d %q, want the parts as sent", rec.Code, rec.Body)
	}
	if rec := serveSession(api, http.MethodPost, "/api/archive/a1/export?since=b2&full=maybe", ""); codeOf(t, rec) != "bad_query" || ran != 1 {
		t.Errorf("answered %d %s after %d runs, want bad_query and one run", rec.Code, rec.Body, ran)
	}
}

type exportHeaders struct {
	Mode jobState `header:"X-Mode"`
}

func TestAProducerGetsItsRowsBodyAndHeaders(t *testing.T) {
	c := newCase(t)
	ep := row(c.tb, "archive.export")
	ep.Request, ep.Headers, ep.PersonActions = reflect.TypeFor[otherBody](), reflect.TypeFor[exportHeaders](), nil
	ran := 0
	c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request, c httpwire.Call[httpwire.None, httpwire.None, otherBody, exportHeaders]) error {
		ran++
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", "application/zip")
		_, err = io.WriteString(w, c.Body.Name+" "+string(c.Headers.Mode)+" "+string(raw))
		return err
	})
	api := c.mustBuild(t)
	send := func(body, mode string) *httptest.ResponseRecorder {
		return answer(api, request(http.MethodPost, "/api/archive/export", body, "X-Mode", mode))
	}
	if rec := send(`{"name":"x"}`, "ready"); rec.Code != http.StatusOK || rec.Body.String() != `x ready {"name":"x"}` {
		t.Errorf("answered %d %q, want the parts as sent and the body still to read", rec.Code, rec.Body)
	}
	if rec := send(`{"name":1}`, "ready"); codeOf(t, rec) != "invalid_body" || ran != 1 {
		t.Errorf("answered %d %s after %d runs, want invalid_body and one run", rec.Code, rec.Body, ran)
	}
	if rec := send(`{"name":"x"}`, strings.Repeat("m", 17)); codeOf(t, rec) != "bad_header" || ran != 1 {
		t.Errorf("answered %d %s after %d runs, want bad_header and one run", rec.Code, rec.Body, ran)
	}
}

// The document takes no parts, so a row edited to ask for one would refuse
// every reader without it.
func TestNewRefusesADescriptionRowWithParts(t *testing.T) {
	tb := documentTable("/api")
	descriptionRow(t, tb, httpwire.DocumentRow).Query = reflect.TypeFor[exportQuery]()
	_, err := httpwire.New(described(tb), documentBindings(), httpwire.WithSchema([]byte(`{}`)))
	if want := `row "document.get": the binding's Q is httpwire.None, but the row's Query is httpwire_test.exportQuery`; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("New = %v, want a refusal holding %q", err, want)
	}
}

// New refuses a producer whose parts are not its row's.
func TestNewHoldsAProducerToItsRowsParts(t *testing.T) {
	c := newCase(t)
	row(c.tb, "archive.export").Query = reflect.TypeFor[exportQuery]()
	_, err := c.build()
	if want := `row "archive.export": the binding's Q is httpwire.None, but the row's Query is httpwire_test.exportQuery`; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("New = %v, want a refusal holding %q", err, want)
	}
}
