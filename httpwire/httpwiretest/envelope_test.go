package httpwiretest_test

import (
	"bytes"
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
	"github.com/cplieger/go/httpwire/internal/wirelink"
)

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
	refuse    errcode.Code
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

// slotAPI serves slot.get through slotMount's script and slot.take, which
// takes a slot, through the binder.
func slotAPI(t *testing.T) (*httpwire.API, *slotMount) {
	t.Helper()
	c := newCatalog(t, map[errcode.Code]httpwire.Spec{
		"slot_taken": {Status: http.StatusConflict, Remediation: "Pick another slot."},
		"slot_full":  {Status: http.StatusUnprocessableEntity, Remediation: "Pick another slot.", Detail: reflect.TypeFor[slotFull]()},
		"slot_bad":   {Status: http.StatusUnprocessableEntity, Remediation: "Pick another slot."},
	})
	public := httpwire.Access{Class: httpwire.Public}
	get := httpwire.Endpoint{
		Name: "slot.get", Method: http.MethodGet, Path: "/slot", Summary: "Read the slot", Description: "Read the slot.",
		Access: public, Response: reflect.TypeFor[slot](), Codes: []errcode.Code{"slot_taken", "slot_full", "slot_bad"},
	}
	put := httpwire.Endpoint{
		Name: "slot.take", Method: http.MethodPost, Path: "/slot/take", Summary: "Take the slot", Description: "Take the slot.",
		Access: public, Request: reflect.TypeFor[slot](),
	}
	m := &slotMount{catalog: c}
	tb := &httpwire.Table{Catalog: c, Prefix: "/api", Endpoints: []httpwire.Endpoint{put, get}}
	api, err := httpwire.New(described(tb), append(scripted(tb, "slot.get"),
		httpwire.Bind("slot.take", func(context.Context, httpwire.Call[httpwire.None, httpwire.None, slot, httpwire.None]) (httpwire.None, error) {
			return httpwire.None{}, nil
		}),
	), httpwire.WithSchema([]byte(`{"openapi":"3.1.0"}`)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	wirelink.Script(api, m, "slot.get")
	return api, m
}

func slotGet(t *testing.T) httpwiretest.Case {
	t.Helper()
	return httpwiretest.Case{Row: "slot.get", Request: request(t, http.MethodGet, "/api/slot", "")}
}

// An answer is open (JSON Schema 2020-12 section 10.3.2.3: the document
// writes additionalProperties true on a response), while the binder still
// refuses a request member its type lacks.
func TestContractOpenSuccess(t *testing.T) {
	api, m := slotAPI(t)
	m.body = `{"id":"a","more":1}`
	r := record(t, func(tb testing.TB) { httpwiretest.Contract(tb, api, []httpwiretest.Case{slotGet(t)}) })
	for _, s := range r.failures {
		t.Errorf("Contract failed an answer with an extra member: %s", s)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/slot/take", strings.NewReader(`{"id":"a","more":1}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, req)
	env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
	if rec.Code != http.StatusBadRequest || err != nil || env.Code != "invalid_body" || len(env.Fields) != 1 || env.Fields[0].Path != "more" || env.Fields[0].Code != errcode.FieldUnknown {
		t.Errorf("a request with an extra member answered %d %s; want 400 invalid_body with more=unknown", rec.Code, rec.Body)
	}
}

// Contract holds a success body to the row's Response type and a refusal's
// detail to its code's Detail type, by a strict decode and the bound walk.
func TestContractChecksAnswersByType(t *testing.T) {
	for name, tc := range map[string]struct {
		body      string
		refuse    errcode.Code
		detail    any
		old, repl string
		want      []string // the failure's fragments; none passes
	}{
		"a body of its type":            {body: `{"id":"a"}`},
		"a detail of its code's type":   {refuse: "slot_full", detail: slotFull{Holder: "a", Limit: 2}},
		"a code of no detail":           {refuse: "slot_bad"},
		"a body member of another type": {body: `{"id":1}`, want: []string{`"id"`, "malformed"}},
		"a body missing a member":       {body: `{}`, want: []string{`"id"`, "required"}},
		"data after the body":           {body: `{"id":"a"} {}`, want: []string{"malformed"}},
		"a member named twice":          {body: `{"id":"a","id":"b"}`, want: []string{`"id"`, "malformed"}},
		"a detail member of the wrong type": {
			refuse: "slot_full", detail: slotFull{Holder: "a", Limit: 2}, old: `"limit":2`, repl: `"limit":"2"`,
			want: []string{`"detail.limit"`, "malformed"},
		},
		"a detail missing a required member": {
			refuse: "slot_full", detail: slotFull{Holder: "a", Limit: 2}, old: `"holder":"a",`, repl: ``,
			want: []string{`"detail.holder"`, "required"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			api, m := slotAPI(t)
			m.body, m.refuse, m.detail, m.old, m.repl = tc.body, tc.refuse, tc.detail, tc.old, tc.repl
			r := record(t, func(tb testing.TB) { httpwiretest.Contract(tb, api, []httpwiretest.Case{slotGet(t)}) })
			switch {
			case tc.want == nil && len(r.failures) > 0:
				t.Errorf("Contract failed an answer of its type: %q", r.failures)
			case tc.want != nil && !r.failed(append([]string{`row "slot.get"`}, tc.want...)...):
				t.Errorf("failures %q; want one naming %q", r.failures, tc.want)
			}
		})
	}
}

// A code answered at another status than its catalog entry's fails,
// whatever else Contract finds wrong with it.
func TestContractFailsACodeOffItsStatus(t *testing.T) {
	api, m := slotAPI(t)
	m.refuse, m.old, m.repl = "slot_taken", `"code":"slot_taken"`, `"code":"slot_full"`
	r := record(t, func(tb testing.TB) { httpwiretest.Contract(tb, api, []httpwiretest.Case{slotGet(t)}) })
	if !r.failed(`row "slot.get"`, `code "slot_full" is answered at 422 by the catalog`) {
		t.Errorf("failures %q; want one naming the code off its status", r.failures)
	}
}
