package httpwire_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
)

// action_unresolved is a built-in code apps answer from their handlers: 409,
// NoEffect, not PreLookup, no fixed delay, its detail {action_id, since}
// (fleet K-6 A, owner 8 Dec; app-api-layer.md 4.7).
func TestActionUnresolvedIsBuiltIn(t *testing.T) {
	c := newCatalog(t)
	got, ok := c.Lookup("action_unresolved")
	if !ok || got.Status != http.StatusConflict || !got.NoEffect || got.Remediation == "" {
		t.Fatalf("Lookup = %+v, %v; want 409, NoEffect, with a remediation", got, ok)
	}
	if c.PreLookup("action_unresolved") {
		t.Errorf("action_unresolved is PreLookup; it is decided after the row reads its state")
	}
	if d, ok := c.Detail("action_unresolved"); !ok || d != reflect.TypeFor[httpwire.ActionUnresolved]() {
		t.Errorf("Detail = %v, %v; want httpwire.ActionUnresolved", d, ok)
	}
}

func TestActionUnresolvedAnswers(t *testing.T) {
	since := time.Date(2026, 12, 13, 9, 30, 0, 0, time.UTC)
	detail := httpwire.ActionUnresolved{ActionID: "imports.run", Since: since}
	cases := []struct {
		name       string
		err        *httpwire.Error
		status     int
		code       errcode.Code
		retryAfter string
		detail     string
	}{
		{"with_its_bound", &httpwire.Error{Code: "action_unresolved", Detail: detail, RetryAfter: 30 * time.Second}, http.StatusConflict, "action_unresolved", "30", `{"action_id":"imports.run","since":"2026-12-13T09:30:00Z"}`},
		{"no_fixed_delay", &httpwire.Error{Code: "action_unresolved", Detail: detail}, http.StatusConflict, "action_unresolved", "", `{"action_id":"imports.run","since":"2026-12-13T09:30:00Z"}`},
		{"wrong_detail_type", &httpwire.Error{Code: "action_unresolved", Detail: otherDetail{Queue: "q"}}, http.StatusInternalServerError, "internal_error", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			newCatalog(t).WriteError(rec, httptest.NewRequest(http.MethodPost, "/api/imports/run", nil), tc.err)
			env := envelopeOf(t, rec)
			if rec.Code != tc.status || env.Code != tc.code {
				t.Fatalf("answered %d %q, want %d %q", rec.Code, env.Code, tc.status, tc.code)
			}
			if got := rec.Header().Get("Retry-After"); got != tc.retryAfter {
				t.Errorf("Retry-After = %q, want %q", got, tc.retryAfter)
			}
			if got := string(env.Detail); got != tc.detail {
				t.Errorf("detail = %s, want %s", got, tc.detail)
			}
		})
	}
}

// An app gives the code its own words but never another detail type, since
// every client decodes the built-in one.
func TestActionUnresolvedKeepsItsDetailType(t *testing.T) {
	words := httpwire.Spec{Status: http.StatusConflict, Remediation: "Wait for the import to finish.", NoEffect: true}
	c := newCatalog(t, map[errcode.Code]httpwire.Spec{"action_unresolved": words})
	if d, ok := c.Detail("action_unresolved"); !ok || d != reflect.TypeFor[httpwire.ActionUnresolved]() {
		t.Errorf("Detail after new words = %v, %v; want httpwire.ActionUnresolved", d, ok)
	}
	words.Detail = reflect.TypeFor[otherDetail]()
	if _, err := httpwire.NewCatalog(map[errcode.Code]httpwire.Spec{"action_unresolved": words}); err == nil {
		t.Errorf("NewCatalog took another detail type for action_unresolved")
	}
}

// A Keyed handler's action_unresolved is kept like its own refusals: it
// decided nothing ran, so a resend under the key replays it (replay-record
// "The kept answer"), never settling as outcome_unknown.
func TestAKeyedActionUnresolvedIsKept(t *testing.T) {
	s := newMemStore()
	edit := func(tb *httpwire.Table) {
		for i := range tb.Endpoints {
			if tb.Endpoints[i].Name == "jobs.quick" {
				tb.Endpoints[i].Codes = append(slices.Clone(tb.Endpoints[i].Codes), "action_unresolved")
			}
		}
	}
	kf := newKeyed(t, httpwire.IdempotencyOptions{Store: s}, edit)
	kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
		return jobAnswer{}, &httpwire.Error{Code: "action_unresolved", Detail: httpwire.ActionUnresolved{ActionID: "jobs.start", Since: time.Unix(0, 0).UTC()}}
	}
	first := kf.do(http.MethodPost, "/api/jobs/quick", `{"kind":"a","size":1}`, testKey("u"))
	if first.Code != http.StatusConflict || codeOf(t, first) != "action_unresolved" {
		t.Fatalf("the run answered %d %s, want 409 action_unresolved", first.Code, first.Body)
	}
	if ans, ok := s.lastConfirm(); !ok || ans.Code != "action_unresolved" {
		t.Errorf("Confirm was handed %+v, want the action_unresolved refusal to insert", ans)
	}
	again := kf.do(http.MethodPost, "/api/jobs/quick", `{"kind":"a","size":1}`, testKey("u"))
	var a, b map[string]any
	_ = json.Unmarshal(first.Body.Bytes(), &a)
	_ = json.Unmarshal(again.Body.Bytes(), &b)
	if again.Code != first.Code || !reflect.DeepEqual(a, b) || kf.runsOf("jobs.quick") != 1 {
		t.Errorf("the resend answered %d %s after %d runs, want %s replayed after 1", again.Code, again.Body, kf.runsOf("jobs.quick"), first.Body)
	}
}
