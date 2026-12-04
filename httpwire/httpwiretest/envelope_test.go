package httpwiretest_test

import (
	"bytes"
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
	"github.com/cplieger/go/httpwire/internal/wirelink"
)

// envelopeDoc declares slot.get's 409 with an inline code enum and its 422
// as a oneOf over a plain variant and slot_full's variant with its detail.
const envelopeDoc = "../testdata/openapi/envelope.json"

type slot struct {
	ID string `json:"id"`
}

type slotFull struct {
	Holder string `json:"holder"`
	Limit  int    `json:"limit"`
}

// slotMount, scripted in for slot.get, answers it with body, or, when refuse is set, with the
// catalog's refusal carrying detail, its first old replaced by repl.
type slotMount struct {
	catalog   *httpwire.Catalog
	detail    any
	refuse    httpserver.ErrorCode
	body      string
	old, repl string
}

func (m *slotMount) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if m.refuse == "" {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(m.body))
		return
	}
	rec := httptest.NewRecorder()
	m.catalog.WriteError(rec, r, &httpwire.Error{Code: m.refuse, Message: "refused", Detail: m.detail})
	rec.Header().Del(httpserver.HeaderRequestID)
	maps.Copy(w.Header(), rec.Header())
	w.WriteHeader(rec.Code)
	body := rec.Body.Bytes()
	if m.old != "" {
		body = bytes.Replace(body, []byte(m.old), []byte(m.repl), 1)
	}
	_, _ = w.Write(body)
}

// slotAPI serves slot.get through slotMount's script and slot.put, which takes a slot,
// through the binder, with envelopeDoc as the document.
func slotAPI(t *testing.T) (*httpwire.API, *slotMount, []byte) {
	t.Helper()
	doc, err := os.ReadFile(envelopeDoc)
	if err != nil {
		t.Fatal(err)
	}
	c := httpwire.NewCatalog()
	for code, status := range map[httpserver.ErrorCode]int{
		"slot_taken": http.StatusConflict, "slot_full": http.StatusUnprocessableEntity, "slot_bad": http.StatusUnprocessableEntity,
	} {
		if err := c.Add(code, httpserver.CodeSpec{Status: status, Remediation: "Pick another slot."}); err != nil {
			t.Fatal(err)
		}
	}
	if err := httpwire.SetDetail[slotFull](c, "slot_full"); err != nil {
		t.Fatal(err)
	}
	public := httpwire.Access{Class: httpwire.Public}
	get := httpwire.Endpoint{
		Name: "slot.get", Method: http.MethodGet, Path: "/slot", Summary: "Read the slot", Description: "Read the slot.",
		Access: public, Response: reflect.TypeFor[slot](), Codes: []httpserver.ErrorCode{"slot_taken", "slot_full", "slot_bad"},
	}
	put := httpwire.Endpoint{
		Name: "slot.put", Method: http.MethodPut, Path: "/slot", Summary: "Take the slot", Description: "Take the slot.",
		Access: public, Request: reflect.TypeFor[slot](),
	}
	m := &slotMount{catalog: c}
	tb := &httpwire.Table{Catalog: c, Prefix: "/api", Endpoints: []httpwire.Endpoint{put, get}}
	api, err := httpwire.New(tb, append(scripted(tb, "slot.get"),
		httpwire.Bind("slot.put", func(context.Context, httpwire.Call[httpwire.None, httpwire.None, slot, httpwire.None]) (httpwire.None, error) {
			return httpwire.None{}, nil
		}),
	), httpwire.WithSchema(doc))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	wirelink.Script(api, m, "slot.get")
	return api, m, doc
}

func slotGet(t *testing.T) httpwiretest.Case {
	t.Helper()
	return httpwiretest.Case{Row: "slot.get", Request: request(t, http.MethodGet, "/api/slot", "")}
}

// An answer is open (JSON Schema 2020-12 section 10.3.2.3: the document
// writes additionalProperties true on a response), while the binder still
// refuses a request member its type lacks.
func TestContractOpenSuccess(t *testing.T) {
	api, m, _ := slotAPI(t)
	m.body = `{"id":"a","more":1}`
	r := record(t, func(tb testing.TB) { httpwiretest.Contract(tb, api, []httpwiretest.Case{slotGet(t)}) })
	for _, s := range r.failures {
		t.Errorf("Contract failed an answer with an extra member: %s", s)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/api/slot", strings.NewReader(`{"id":"a","more":1}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, req)
	env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
	if rec.Code != http.StatusBadRequest || err != nil || env.Code != "invalid_body" || len(env.Fields) != 1 || env.Fields[0].Path != "more" || env.Fields[0].Code != httpwire.FieldCodeUnknown {
		t.Errorf("a request with an extra member answered %d %s; want 400 invalid_body with more=unknown", rec.Code, rec.Body)
	}
}

// Contract's refusal path and Schema.CheckBody hold one envelope to the
// document's schema for its status: the same payload refused by both, and
// the right one accepted.
func TestContractChecksTheEnvelopeSchema(t *testing.T) {
	for name, tc := range map[string]struct {
		refuse    httpserver.ErrorCode
		detail    any
		old, repl string
		want      []string // the failure's fragments; none passes
		field     string   // CheckBody's path=code; "" passes
	}{
		"a detail of its code's schema": {refuse: "slot_full", detail: slotFull{Holder: "a", Limit: 2}},
		"a code of no detail":           {refuse: "slot_bad"},
		"a code at its status's enum":   {refuse: "slot_taken"},
		"a detail member of the wrong type": {
			refuse: "slot_full", detail: slotFull{Holder: "a", Limit: 2}, old: `"limit":2`, repl: `"limit":"2"`,
			want: []string{"detail.limit", "malformed"}, field: "detail.limit=malformed",
		},
		"a detail missing a required member": {
			refuse: "slot_full", detail: slotFull{Holder: "a", Limit: 2}, old: `"holder":"a",`, repl: ``,
			want: []string{"detail.holder", "required"}, field: "detail.holder=required",
		},
	} {
		t.Run(name, func(t *testing.T) {
			api, m, doc := slotAPI(t)
			m.refuse, m.detail, m.old, m.repl = tc.refuse, tc.detail, tc.old, tc.repl
			r := record(t, func(tb testing.TB) { httpwiretest.Contract(tb, api, []httpwiretest.Case{slotGet(t)}) })
			switch {
			case tc.want == nil && len(r.failures) > 0:
				t.Errorf("Contract failed a refusal inside the document: %q", r.failures)
			case tc.want != nil && !r.failed(append([]string{`row "slot.get"`}, tc.want...)...):
				t.Errorf("failures %q; want one naming %q", r.failures, tc.want)
			}
			rec := httptest.NewRecorder()
			m.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/slot", nil))
			s, err := httpwire.ParseSchema(doc)
			if err != nil {
				t.Fatalf("ParseSchema: %v", err)
			}
			var got []string
			for _, fe := range s.CheckBody("slot.get", rec.Code, rec.Body.Bytes()) {
				got = append(got, fe.Path+"="+fe.Code)
			}
			if want := []string{tc.field}; tc.field == "" && len(got) > 0 || tc.field != "" && !reflect.DeepEqual(got, want) {
				t.Errorf("CheckBody(%s) = %v, want %q", rec.Body, got, tc.field)
			}
		})
	}
}

// A code outside its status's enum breaks the document, whatever else
// Contract finds wrong with it.
func TestContractFailsACodeOffItsStatusEnum(t *testing.T) {
	api, m, _ := slotAPI(t)
	m.refuse, m.old, m.repl = "slot_taken", `"code":"slot_taken"`, `"code":"slot_full"`
	r := record(t, func(tb testing.TB) { httpwiretest.Contract(tb, api, []httpwiretest.Case{slotGet(t)}) })
	if !r.failed(`row "slot.get"`, `"code"`, "enum") {
		t.Errorf("failures %q; want one naming the code off its status's enum", r.failures)
	}
}
