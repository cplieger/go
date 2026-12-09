package callwire_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/callwire"
	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/masked"
)

// TestRefusal: each refusal's wire answer carries the remaining wait rounded
// up, saturating at the maximum Duration, its service and nothing else.
func TestRefusal(t *testing.T) {
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		err     callgate.RefusedError
		retry   time.Duration
		ms      int64
		header  string
		service string
	}{
		{name: "whole_seconds", err: callgate.RefusedError{Code: callgate.CodeHeld, Service: service, Until: now.Add(90 * time.Second)}, retry: 90 * time.Second, ms: 90000, header: "90", service: service},
		{name: "one_nanosecond", err: callgate.RefusedError{Code: callgate.CodeCooling, Service: service, Until: now.Add(time.Nanosecond)}, retry: time.Nanosecond, ms: 1, header: "1", service: service},
		{name: "sub_millisecond", err: callgate.RefusedError{Code: callgate.CodeWriteCapReached, Service: service, Until: now.Add(time.Millisecond + time.Nanosecond)}, retry: time.Millisecond + time.Nanosecond, ms: 2, header: "1", service: service},
		{name: "exact_millisecond", err: callgate.RefusedError{Code: callgate.CodePaced, Service: service, Until: now.Add(1500 * time.Millisecond)}, retry: 1500 * time.Millisecond, ms: 1500, header: "2", service: service},
		{name: "max_duration", err: callgate.RefusedError{Code: callgate.CodeHeld, Service: service, Until: now.Add(math.MaxInt64)}, retry: math.MaxInt64, ms: 9223372036855, header: "9223372037", service: service},
		{name: "beyond_max_saturates", err: callgate.RefusedError{Code: callgate.CodeReserve, Service: service, Until: time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)}, retry: math.MaxInt64, ms: 9223372036855, header: "9223372037", service: service},
		{name: "until_now", err: callgate.RefusedError{Code: callgate.CodeCredentialWait, Service: service, Until: now}, service: service},
		{name: "expired", err: callgate.RefusedError{Code: callgate.CodeCooling, Service: service, Until: now.Add(-time.Second)}, service: service},
		{name: "no_until", err: callgate.RefusedError{Code: callgate.CodeCredentialDisabled, Service: service}, service: service},
		{name: "no_service", err: callgate.RefusedError{Code: callgate.CodeCooldownActive, Until: now.Add(2 * time.Minute)}, retry: 2 * time.Minute, ms: 120000, header: "120"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, ok := callwire.Refusal(callgate.Result{Err: &tc.err, Outcome: callgate.OutcomeRefused}, now)
			if !ok {
				t.Fatal("Refusal answered no refusal")
			}
			if w.Code != httpserver.ErrorCode(tc.err.Code) || w.RetryAfter != tc.retry {
				t.Errorf("Refusal = code %q retry %v, want %q retry %v", w.Code, w.RetryAfter, tc.err.Code, tc.retry)
			}
			rec, env := written(t, nil, w)
			if env.RetryAfterMS != tc.ms || rec.Header().Get("Retry-After") != tc.header {
				t.Errorf("retry_after_ms %d Retry-After %q, want %d %q", env.RetryAfterMS, rec.Header().Get("Retry-After"), tc.ms, tc.header)
			}
			if env.Message != "" || env.Reason != "" || env.Fields != nil {
				t.Errorf("envelope = %+v, want no message, reason or fields", env)
			}
			switch {
			case tc.service == "" && env.Upstream != nil:
				t.Errorf("upstream = %+v, want none for a refusal naming no service", env.Upstream)
			case tc.service != "" && (env.Upstream == nil || *env.Upstream != httpwire.Upstream{Service: tc.service}):
				t.Errorf("upstream = %+v, want only service %q", env.Upstream, tc.service)
			}
		})
	}
}

// TestRefusalHidesCause: a real gate's reserve refusal, wrapping an upstream
// error that names a URL, a credential and a body, answers its code, the
// reset's wait and service, and none of the cause.
func TestRefusalHidesCause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reset := time.Now().Add(30 * time.Second)
		b := gate(t, &callgate.Config{Budget: func() []callgate.Pool { return []callgate.Pool{{Name: "core", Reset: reset}} }}).Bind(t.Context(), masked.Secret{})
		markers := []string{"url-marker.test", "cred-marker", "body-marker"}
		cause := fmt.Errorf("POST https://url-marker.test/items?token=cred-marker: 429 {\"error\":\"body-marker\"}: %w", &upErr{callgate.Answer{Kind: callgate.Deferred, Pool: "core"}})
		err := b.Call(t.Context(), callgate.Person, returns(cause))
		refusal(t, err, callgate.CodeReserve)
		w, ok := callwire.Refusal(callgate.Result{Err: err}, time.Now())
		if !ok {
			t.Fatal("Refusal answered no refusal")
		}
		rec, env := written(t, nil, w)
		if rec.Code != http.StatusTooManyRequests || env.Code != "upstream_reserve" || env.RetryAfterMS != 30000 || rec.Header().Get("Retry-After") != "30" {
			t.Errorf("answer = %d %s retry_after_ms %d Retry-After %q, want 429 upstream_reserve 30000 30", rec.Code, env.Code, env.RetryAfterMS, rec.Header().Get("Retry-After"))
		}
		if env.Message != "" || env.Reason != "" || env.Fields != nil || env.Upstream == nil || *env.Upstream != (httpwire.Upstream{Service: service}) {
			t.Errorf("envelope = %+v, want no message, reason or fields and only the upstream service", env)
		}
		for _, m := range markers {
			if strings.Contains(rec.Body.String(), m) || strings.Contains(fmt.Sprint(rec.Header()), m) {
				t.Errorf("the response holds %q: %v %s", m, rec.Header(), rec.Body)
			}
		}
	})
}

// TestRefusalOutcome: a write that may have run answers outcome_unknown
// whatever its error, except a write_redirect, and an answer with no gate
// refusal and a known outcome is the app's own.
func TestRefusalOutcome(t *testing.T) {
	held := &callgate.RefusedError{Code: callgate.CodeHeld, Service: service, Until: time.Now().Add(time.Minute)}
	redirect := &callgate.RefusedError{Code: callgate.CodeWriteRedirect, Service: service}
	cut := errors.New("connection reset")
	cases := []struct {
		name string
		r    callgate.Result
		want httpserver.ErrorCode
	}{
		{name: "unknown_after_a_refused_read", r: callgate.Result{Outcome: callgate.OutcomeUnknown, Err: held}, want: "outcome_unknown"},
		{name: "unknown_upstream_error", r: callgate.Result{Outcome: callgate.OutcomeUnknown, Err: cut}, want: "outcome_unknown"},
		{name: "unknown_redirect", r: callgate.Result{Outcome: callgate.OutcomeUnknown, Err: redirect}, want: "write_redirect"},
		{name: "refused_by_the_gate", r: callgate.Result{Outcome: callgate.OutcomeRefused, Err: held}, want: "upstream_held"},
		{name: "a_calls_refusal", r: callgate.Result{Err: held}, want: "upstream_held"},
		{name: "refused_upstream_error", r: callgate.Result{Outcome: callgate.OutcomeRefused, Err: cut}},
		{name: "a_calls_error", r: callgate.Result{Err: cut}},
		{name: "ok", r: callgate.Result{Outcome: callgate.OutcomeOK}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, ok := callwire.Refusal(tc.r, time.Now())
			switch {
			case tc.want == "" && (ok || w != nil):
				t.Errorf("Refusal = %+v, %v, want no answer", w, ok)
			case tc.want != "" && (!ok || w == nil || w.Code != tc.want):
				t.Errorf("Refusal = %+v, %v, want %q", w, ok, tc.want)
			}
		})
	}
	if w, _ := callwire.Refusal(callgate.Result{Outcome: callgate.OutcomeUnknown, Err: held}, time.Now()); w.RetryAfter != 0 || w.Upstream != nil || w.Message != "" {
		t.Errorf("outcome_unknown = %+v, want no retry hint, upstream or message", w)
	}
}

func TestGateRefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := bind(t)
		_ = b.Call(t.Context(), callgate.Person, returns(&upErr{callgate.Answer{Kind: callgate.Limited, RetryAfter: 90 * time.Second}}))
		time.Sleep(30 * time.Second)
		err := b.Call(t.Context(), callgate.Person, returns(nil))
		refusal(t, err, callgate.CodeHeld)
		w, _ := callwire.Refusal(callgate.Result{Err: err}, time.Now())
		if w.Code != "upstream_held" || w.RetryAfter != time.Minute {
			t.Errorf("Refusal = %+v, want upstream_held retrying after the hold's last minute", w)
		}
		if w.Upstream == nil || w.Upstream.Service != service {
			t.Errorf("Refusal.Upstream = %+v, want the gate's service", w.Upstream)
		}
	})
}

// written is w as httpwire's writer answers it from a catalog holding
// CodeSpecs and own.
func written(t *testing.T, own map[httpserver.ErrorCode]httpserver.CodeSpec, w *httpwire.Error) (*httptest.ResponseRecorder, httpwire.Envelope) {
	t.Helper()
	catalog := httpwire.NewCatalog()
	if err := catalog.AddOwned(callwire.CodeSpecs()); err != nil {
		t.Fatalf("AddOwned(CodeSpecs()): %v", err)
	}
	if err := catalog.AddOwned(own); err != nil {
		t.Fatalf("AddOwned(%v): %v", own, err)
	}
	rec := httptest.NewRecorder()
	catalog.WriteError(rec, httptest.NewRequest(http.MethodGet, "/", http.NoBody), w)
	env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
	if err != nil {
		t.Fatalf("DecodeEnvelope(%q): %v", rec.Body, err)
	}
	return rec, env
}

// TestRefusalNoDeadline: a reserve refusal with no reset, and a write cap
// whose window has no known end, answer 429 with no retry hint and a
// remediation that holds without one.
func TestRefusalNoDeadline(t *testing.T) {
	b := bind(t)
	reserve := b.Call(t.Context(), callgate.Person, returns(&upErr{callgate.Answer{Kind: callgate.Deferred, Pool: "core"}}))
	refusal(t, reserve, callgate.CodeReserve)
	capped := &callgate.RefusedError{Code: callgate.CodeWriteCapReached, Service: service}
	for _, err := range []error{reserve, capped} {
		w, ok := callwire.Refusal(callgate.Result{Err: err}, time.Now())
		if !ok {
			t.Fatalf("Refusal(%v) answered no refusal", err)
		}
		rec, env := written(t, nil, w)
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "" || env.RetryAfterMS != 0 {
			t.Errorf("%s = %d Retry-After %q retry_after_ms %d, want 429 with no retry hint", env.Code, rec.Code, rec.Header().Get("Retry-After"), env.RetryAfterMS)
		}
		if !strings.Contains(env.Remediation, "If Retry-After is present") {
			t.Errorf("%s remediation = %q, want one that holds with no Retry-After", env.Code, env.Remediation)
		}
	}
}

// TestRefusalInternal: the gate's codes for a fault in the app's code are no
// answer of Refusal's, so the README handler returns the error, which
// httpwire logs at ERROR and answers as internal_error even where the app's
// catalog owns the same name. store_unavailable answers its own code, and a
// write that may have run answers outcome_unknown first.
func TestRefusalInternal(t *testing.T) {
	b := bind(t)
	b.Release()
	released := b.Call(t.Context(), callgate.Person, returns(nil))
	refusal(t, released, callgate.CodeBindingReleased)
	cause := errors.New("cause-marker")
	for _, err := range []error{
		released,
		&callgate.RefusedError{Code: callgate.CodeGateRemoved, Service: service, Err: cause},
		&callgate.RefusedError{Code: callgate.CodeWriteUnclassified, Service: service, Err: cause},
	} {
		if w, ok := callwire.Refusal(callgate.Result{Err: err}, time.Now()); ok || w != nil {
			t.Errorf("Refusal(%v) = %+v, %v, want no answer", err, w, ok)
		}
		if w, ok := callwire.Refusal(callgate.Result{Outcome: callgate.OutcomeUnknown, Err: err}, time.Now()); !ok || w.Code != "outcome_unknown" {
			t.Errorf("Refusal(OutcomeUnknown, %v) = %+v, %v, want outcome_unknown", err, w, ok)
		}
	}
	store := &callgate.RefusedError{Code: callgate.CodeStoreUnavailable, Service: service, Err: cause}
	w, ok := callwire.Refusal(callgate.Result{Err: store}, time.Now())
	if !ok || w.Code != "store_unavailable" {
		t.Fatalf("Refusal(%v) = %+v, %v, want store_unavailable", store, w, ok)
	}
	if rec, env := written(t, nil, w); rec.Code != http.StatusServiceUnavailable || env.Code != "store_unavailable" || strings.Contains(rec.Body.String(), "cause-marker") {
		t.Errorf("store_unavailable answered %d %s, want 503 store_unavailable with no cause: %s", rec.Code, env.Code, rec.Body)
	}

	var errs atomic.Int32
	prev := slog.Default()
	slog.SetDefault(slog.New(errorLog{&errs}))
	t.Cleanup(func() { slog.SetDefault(prev) })
	set := &callgate.Set{}
	g, err := set.Add("items", callgate.Config{Service: service, Destinations: []string{"http://upstream.test/"}, Classify: classify, Disables: &unusedStore{t}})
	if err != nil {
		t.Fatalf("Set.Add: %v", err)
	}
	removed := g.Bind(t.Context(), masked.Secret{})
	set.Remove("items")
	own := map[httpserver.ErrorCode]httpserver.CodeSpec{"gate_removed": {Status: http.StatusConflict, NoEffect: true, Remediation: "The app's own gate_removed."}}
	codes := append(slices.Sorted(maps.Keys(callwire.CodeSpecs())), "outcome_unknown", "gate_removed")
	api := itemsAPI(t, own, codes, func(ctx context.Context) error {
		res := removed.Act(ctx, callgate.Person, returns(cause))
		refusal(t, res.Err, callgate.CodeGateRemoved)
		if w, ok := callwire.Refusal(res, time.Now()); ok {
			return w
		}
		return res.Err
	})
	rec := post(api)
	env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
	if err != nil {
		t.Fatalf("DecodeEnvelope(%q): %v", rec.Body, err)
	}
	if rec.Code != http.StatusInternalServerError || env.Code != "internal_error" || strings.Contains(rec.Body.String(), "cause-marker") {
		t.Errorf("a removed gate answered %d %s, want 500 internal_error with no cause: %s", rec.Code, env.Code, rec.Body)
	}
	if n := errs.Load(); n != 1 {
		t.Errorf("httpwire logged %d ERROR records, want 1", n)
	}
}

// errorLog counts the ERROR records it handles.
type errorLog struct{ n *atomic.Int32 }

func (errorLog) Enabled(context.Context, slog.Level) bool { return true }

func (h errorLog) Handle(_ context.Context, r slog.Record) error {
	if r.Level >= slog.LevelError {
		h.n.Add(1)
	}
	return nil
}

func (h errorLog) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h errorLog) WithGroup(string) slog.Handler      { return h }
