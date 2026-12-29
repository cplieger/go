package callwire_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/callgate/callwire"
	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/httpclient/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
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
		{name: "destination_refused", err: callgate.RefusedError{Code: callgate.CodeDestinationRefused, Service: service}, service: service},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := answered(t, &tc.err, now)
			if w.Code != tc.err.Code || w.RetryAfter != tc.retry {
				t.Errorf("answer = code %q retry %v, want %q retry %v", w.Code, w.RetryAfter, tc.err.Code, tc.retry)
			}
			if (w.Upstream == nil) != (tc.service == "") {
				t.Errorf("answer's Upstream = %+v, want one only for service %q", w.Upstream, tc.service)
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
		rec, env := written(t, nil, answered(t, err, time.Now()))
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

func TestRefusalOutcome(t *testing.T) {
	held := &callgate.RefusedError{Code: callgate.CodeHeld, Service: service, Until: time.Now().Add(time.Minute)}
	redirect := &callgate.RefusedError{Code: callgate.CodeWriteRedirect, Service: service, Err: callgate.ErrWriteRedirect}
	cut := errors.New("connection reset")
	cooldown := &callgate.RefusedError{Code: callgate.CodeCooldownActive, Until: time.Now().Add(time.Minute)}
	redirectReread := callgate.Settle(t.Context(), callgate.Result{Outcome: callgate.OutcomeUnknown, Err: redirect},
		func(context.Context) (bool, error) { return false, cooldown })
	cases := []struct {
		name   string
		r      callgate.Result
		want   errcode.Code
		status int
	}{
		{name: "unknown_after_a_refused_read", r: callgate.Result{Outcome: callgate.OutcomeUnknown, Err: held}, want: "outcome_unknown", status: http.StatusBadGateway},
		{name: "unknown_upstream_error", r: callgate.Result{Outcome: callgate.OutcomeUnknown, Err: cut}, want: "outcome_unknown", status: http.StatusBadGateway},
		{name: "unknown_redirect", r: callgate.Result{Outcome: callgate.OutcomeUnknown, Err: redirect}, want: "write_redirect", status: http.StatusBadGateway},
		{name: "unknown_redirect_reread_refused", r: redirectReread, want: "write_redirect", status: http.StatusBadGateway},
		{name: "unknown_redirect_after_a_refusal_reduced", r: callgate.Result{Outcome: callgate.OutcomeUnknown, Err: httpclient.LogSafeError(&url.Error{Op: "Post", URL: "https://api.example.test/items", Err: fmt.Errorf("forge: %w", errors.Join(held, redirect))})}, want: "write_redirect", status: http.StatusBadGateway},
		{name: "unknown_redirect_sentinel_alone", r: callgate.Result{Outcome: callgate.OutcomeUnknown, Err: fmt.Errorf("forge: %w", callgate.ErrWriteRedirect)}, want: "write_redirect", status: http.StatusBadGateway},
		{name: "refused_by_the_gate", r: callgate.Result{Outcome: callgate.OutcomeRefused, Err: held}, want: "upstream_held", status: http.StatusServiceUnavailable},
		{name: "a_calls_refusal", r: callgate.Result{Err: held}, want: "upstream_held", status: http.StatusServiceUnavailable},
		{name: "refused_upstream_error", r: callgate.Result{Outcome: callgate.OutcomeRefused, Err: cut}, want: "internal_error", status: http.StatusInternalServerError},
		{name: "a_calls_error", r: callgate.Result{Err: cut}, want: "internal_error", status: http.StatusInternalServerError},
		{name: "ok", r: callgate.Result{Outcome: callgate.OutcomeOK}, status: http.StatusNoContent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := post(itemsAPI(t, nil, nil, func(context.Context) error { return tc.r.Error() }))
			if rec.Code != tc.status {
				t.Errorf("status = %d, want %d: %s", rec.Code, tc.status, rec.Body)
			}
			if tc.want == "" {
				return
			}
			env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
			if err != nil {
				t.Fatalf("DecodeEnvelope(%q): %v", rec.Body, err)
			}
			if env.Code != tc.want {
				t.Errorf("code = %q, want %q", env.Code, tc.want)
			}
		})
	}
	w := answered(t, callgate.Result{Outcome: callgate.OutcomeUnknown, Err: held}.Error(), time.Now())
	if w.Code != "outcome_unknown" || w.RetryAfter != 0 || w.Upstream != nil || w.Message != "" {
		t.Errorf("outcome_unknown = %+v, want no retry hint, upstream or message", w)
	}
	if w := answered(t, redirectReread.Error(), time.Now()); w.Code != "write_redirect" || w.RetryAfter != 0 {
		t.Errorf("write_redirect past a refused re-read = %+v, want write_redirect with no retry hint", w)
	}
}

func TestGateRefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := bind(t)
		_ = b.Call(t.Context(), callgate.Person, returns(&upErr{callgate.Answer{Kind: callgate.Limited, RetryAfter: 90 * time.Second}}))
		time.Sleep(30 * time.Second)
		err := b.Call(t.Context(), callgate.Person, returns(nil))
		refusal(t, err, callgate.CodeHeld)
		w := answered(t, err, time.Now())
		if w.Code != "upstream_held" || w.RetryAfter != time.Minute {
			t.Errorf("answer = %+v, want upstream_held retrying after the hold's last minute", w)
		}
		if w.Upstream == nil || w.Upstream.Service != service {
			t.Errorf("answer's Upstream = %+v, want the gate's service", w.Upstream)
		}
	})
}

// TestRefusalJoined: an error joining two refusals answers the earlier Owner
// entry's code with that refusal's own wait and service.
func TestRefusalJoined(t *testing.T) {
	now := time.Now()
	cooldown := &callgate.RefusedError{Code: callgate.CodeCooldownActive, Until: now.Add(time.Minute)}
	held := &callgate.RefusedError{Code: callgate.CodeHeld, Service: service, Until: now.Add(5 * time.Minute)}
	w := answered(t, errors.Join(cooldown, held), now)
	if w.Code != "upstream_held" || w.RetryAfter != 5*time.Minute || w.Upstream == nil || w.Upstream.Service != service {
		t.Errorf("errors.Join(cooldown, held) = %+v, want upstream_held retrying after 5m for %q", w, service)
	}
}

// TestRefusalReduced: a refusal that httpclient's LogSafeError reduced, as a
// GetBytes call returns it, answers its code with its own wait and service.
func TestRefusalReduced(t *testing.T) {
	now := time.Now()
	held := &callgate.RefusedError{Code: callgate.CodeHeld, Service: service, Until: now.Add(5 * time.Minute)}
	err := httpclient.LogSafeError(&url.Error{Op: "Get", URL: "https://api.example.test/items?token=cred-marker", Err: held})
	if w := answered(t, err, now); w.Code != "upstream_held" || w.RetryAfter != 5*time.Minute || w.Upstream == nil || w.Upstream.Service != service {
		t.Errorf("a reduced upstream_held refusal = %+v, want upstream_held retrying after 5m for %q", w, service)
	}
}

// TestRefusalAfterANilAnswer: an error whose As gives a nil *RefusedError
// is skipped while the answer looks for the refusal's wait.
func TestRefusalAfterANilAnswer(t *testing.T) {
	now := time.Now()
	held := &callgate.RefusedError{Code: callgate.CodeHeld, Service: service, Until: now.Add(time.Minute)}
	if w := answered(t, errors.Join(nilAs{}, held), now); w.Code != "upstream_held" || w.RetryAfter != time.Minute {
		t.Errorf("a held refusal after a nil As answer = %+v, want upstream_held retrying after 1m", w)
	}
}

// nilAs answers As for a *RefusedError with a nil one.
type nilAs struct{}

func (nilAs) Error() string { return "nil as" }

func (nilAs) As(target any) bool {
	p, ok := target.(**callgate.RefusedError)
	if ok {
		*p = nil
	}
	return ok
}

// TestRefusalAnswersItsOwnCode: a refusal whose cause holds an earlier
// Owner entry's sentinel answers its own code, the reserve with its wait.
func TestRefusalAnswersItsOwnCode(t *testing.T) {
	t.Run("upstream_reserve", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			reset := time.Now().Add(7 * time.Minute)
			b := gate(t, &callgate.Config{
				Budget: func() []callgate.Pool { return []callgate.Pool{{Name: "core", Remaining: 1, Limit: 100, Reset: reset}} },
			}).Bind(t.Context(), masked.Secret{})
			deferred := &upErr{callgate.Answer{Kind: callgate.Deferred, Pool: "core"}}
			err := b.Call(t.Context(), callgate.Person, returns(errors.Join(deferred, callgate.ErrHeld)))
			if w := answered(t, err, time.Now()); w.Code != "upstream_reserve" || w.RetryAfter != 7*time.Minute {
				t.Errorf("a reserve holding ErrHeld = %+v, want upstream_reserve retrying after 7m", w)
			}
		})
	})
	extras := map[string]error{"ErrOutcomeUnknown": callgate.ErrOutcomeUnknown, "ErrRemoved": callgate.ErrRemoved, "ErrClosed": callgate.ErrClosed, "ErrActionClass": callgate.ErrActionClass}
	for name, extra := range extras {
		t.Run("upstream_reserve_holding_"+name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := gate(t, &callgate.Config{
					Budget: func() []callgate.Pool { return []callgate.Pool{{Name: "core", Remaining: 1, Limit: 100}} },
				}).Bind(t.Context(), masked.Secret{})
				deferred := &upErr{callgate.Answer{Kind: callgate.Deferred, Pool: "core"}}
				err := b.Call(t.Context(), callgate.Person, returns(errors.Join(deferred, extra)))
				if errors.Is(err, extra) {
					t.Errorf("errors.Is(%v, %s) = true, want the reserve's cause hidden", err, name)
				}
				if w := answered(t, err, time.Now()); w.Code != "upstream_reserve" {
					t.Errorf("a reserve holding %s = %+v, want upstream_reserve", name, w)
				}
			})
		})
	}
	stores := map[string]*failingWrites{
		"store_unavailable_reading":    {err: fmt.Errorf("%w: %w", errNoStore, callgate.ErrPaced)},
		"store_unavailable_committing": {err: fmt.Errorf("%w: %w", errNoStore, callgate.ErrPaced), readable: true},
	}
	for name, store := range stores {
		t.Run(name, func(t *testing.T) {
			storeRefusal(t, store)
		})
	}
}

// storeRefusal: a write past store, whose error holds ErrPaced, is never
// sent and answers store_unavailable.
func storeRefusal(t *testing.T, store *failingWrites) {
	t.Helper()
	g := gate(t, &callgate.Config{
		WriteOf:  func(*http.Request) (write, known bool) { return true, true },
		WriteCap: &callgate.WriteCap{Store: store, Windows: []callgate.WriteWindow{{Limit: 1, Window: time.Hour}}},
	})
	rt := g.Wrap(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		t.Error("a write past a failed store was sent")
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, nil
	}))
	err := g.Bind(t.Context(), masked.Secret{}).Call(t.Context(), callgate.Person, func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://upstream.test/items", http.NoBody)
		if err != nil {
			return err
		}
		resp, err := rt.RoundTrip(req)
		if err != nil {
			return err
		}
		return resp.Body.Close()
	})
	if w := answered(t, err, time.Now()); w.Code != "store_unavailable" {
		t.Errorf("a store error holding ErrPaced = %+v, want store_unavailable", w)
	}
}

// failingWrites is a WriteStore whose writes fail with err, and its reads
// too unless readable.
type failingWrites struct {
	err      error
	readable bool
}

var _ callgate.WriteStore = (*failingWrites)(nil)

func (s *failingWrites) CountSince(context.Context, time.Time) (int, time.Time, error) {
	if s.readable {
		return 0, time.Time{}, nil
	}
	return 0, time.Time{}, s.err
}
func (s *failingWrites) AddWrite(context.Context, time.Time) error    { return s.err }
func (s *failingWrites) PruneBefore(context.Context, time.Time) error { return s.err }

// answered is the answer of the first Owner entry err matches, as httpwire
// tries them; it fails t when none matches.
func answered(t *testing.T, err error, now time.Time) *httpwire.Error {
	t.Helper()
	for _, oc := range callwire.Owner().Codes {
		if errors.Is(err, oc.Err) {
			return oc.Answer(err, now)
		}
	}
	t.Fatalf("no Owner entry matches %v", err)
	return nil
}

// written is w as httpwire's writer answers it from a catalog holding the
// Adapter's Specs and own.
func written(t *testing.T, own map[errcode.Code]httpwire.Spec, w *httpwire.Error) (*httptest.ResponseRecorder, httpwire.Envelope) {
	t.Helper()
	catalog, err := httpwire.NewCatalog(callwire.Adapter().Specs, own)
	if err != nil {
		t.Fatalf("NewCatalog(Adapter().Specs, %v): %v", own, err)
	}
	rec := httptest.NewRecorder()
	catalog.WriteError(rec, httptest.NewRequest(http.MethodGet, "/", http.NoBody), w)
	env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
	if err != nil {
		t.Fatalf("DecodeEnvelope(%q): %v", rec.Body, err)
	}
	return rec, env
}

func TestRefusalNoDeadline(t *testing.T) {
	now := time.Now()
	b := bind(t)
	reserve := b.Call(t.Context(), callgate.Person, returns(&upErr{callgate.Answer{Kind: callgate.Deferred, Pool: "core"}}))
	refusal(t, reserve, callgate.CodeReserve)
	cases := map[string]error{"reserve_with_no_reset": reserve}
	for _, code := range []errcode.Code{callgate.CodeReserve, callgate.CodePaced, callgate.CodeWriteCapReached, callgate.CodeCooldownActive} {
		cases[string(code)+"_no_until"] = &callgate.RefusedError{Code: code, Service: service}
		cases[string(code)+"_until_passed"] = &callgate.RefusedError{Code: code, Service: service, Until: now.Add(-time.Second)}
	}
	for name, err := range cases {
		t.Run(name, func(t *testing.T) {
			w := answered(t, err, now)
			if w.RetryAfter != 0 {
				t.Errorf("Owner's answer RetryAfter = %v, want 0: the catalog's default answers", w.RetryAfter)
			}
			rec, env := written(t, nil, w)
			if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "1" || env.RetryAfterMS != 1000 {
				t.Errorf("%d %s Retry-After %q retry_after_ms %d, want 429 with Retry-After 1 and 1000", rec.Code, env.Code, rec.Header().Get("Retry-After"), env.RetryAfterMS)
			}
			if !strings.HasPrefix(env.Remediation, "Wait for the Retry-After delay") {
				t.Errorf("remediation = %q, want one that says to wait for the Retry-After delay", env.Remediation)
			}
		})
	}
}

// TestRefusalInternal: the gate's codes for a fault in the app's code have
// no Owner entry, so httpwire logs one ERROR and answers internal_error,
// even where the app's catalog owns the same name; a write that may have run
// answers outcome_unknown first, and store_unavailable answers its own code.
func TestRefusalInternal(t *testing.T) {
	var errs atomic.Int32
	prev := slog.Default()
	slog.SetDefault(slog.New(errorLog{&errs}))
	t.Cleanup(func() { slog.SetDefault(prev) })

	b := bind(t)
	b.Release()
	released := b.Call(t.Context(), callgate.Person, returns(nil))
	refusal(t, released, callgate.CodeBindingReleased)
	set := &callgate.Set{}
	g, err := set.Add("items", callgate.Config{Service: service, Destinations: upstream(t), Classify: classify, Disables: &unusedStore{t}})
	if err != nil {
		t.Fatalf("Set.Add: %v", err)
	}
	removed := g.Bind(t.Context(), masked.Secret{})
	set.Remove("items")
	cause := errors.New("cause-marker")
	own := map[errcode.Code]httpwire.Spec{"gate_removed": {Status: http.StatusConflict, NoEffect: true, Remediation: "The app's own gate_removed."}}
	cases := []struct {
		name   string
		act    func(context.Context) callgate.Result
		want   errcode.Code
		status int
		errors int32
	}{
		{name: "binding_released", act: func(context.Context) callgate.Result { return callgate.Result{Err: released} }, want: "internal_error", status: http.StatusInternalServerError, errors: 1},
		{name: "gate_removed", act: func(ctx context.Context) callgate.Result {
			res := removed.Act(ctx, callgate.Person, returns(cause))
			refusal(t, res.Err, callgate.CodeGateRemoved)
			return res
		}, want: "internal_error", status: http.StatusInternalServerError, errors: 1},
		{name: "write_unclassified", act: func(context.Context) callgate.Result {
			return callgate.Result{Err: &callgate.RefusedError{Code: callgate.CodeWriteUnclassified, Service: service, Err: callgate.ErrWriteUnclassified}}
		}, want: "internal_error", status: http.StatusInternalServerError, errors: 1},
		{name: "unknown_released", act: func(context.Context) callgate.Result {
			return callgate.Result{Outcome: callgate.OutcomeUnknown, Err: released}
		}, want: "outcome_unknown", status: http.StatusBadGateway},
		{name: "unknown_unclassified", act: func(context.Context) callgate.Result {
			return callgate.Result{Outcome: callgate.OutcomeUnknown, Err: &callgate.RefusedError{Code: callgate.CodeWriteUnclassified, Service: service, Err: cause}}
		}, want: "outcome_unknown", status: http.StatusBadGateway},
		{name: "store_unavailable", act: func(context.Context) callgate.Result {
			return callgate.Result{Err: &callgate.RefusedError{Code: callgate.CodeStoreUnavailable, Service: service, Err: cause}}
		}, want: "store_unavailable", status: http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errs.Store(0)
			rec := post(itemsAPI(t, own, []errcode.Code{"gate_removed"}, func(ctx context.Context) error { return tc.act(ctx).Error() }))
			env, err := httpwire.DecodeEnvelope(rec.Body.Bytes())
			if err != nil {
				t.Fatalf("DecodeEnvelope(%q): %v", rec.Body, err)
			}
			if rec.Code != tc.status || env.Code != tc.want || strings.Contains(rec.Body.String(), "cause-marker") {
				t.Errorf("answered %d %s, want %d %s with no cause: %s", rec.Code, env.Code, tc.status, tc.want, rec.Body)
			}
			if n := errs.Load(); n != tc.errors {
				t.Errorf("httpwire logged %d ERROR records, want %d", n, tc.errors)
			}
		})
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

// TestSentinels holds Owner to callgate's source: every exported Err* and
// error type has an entry or a reason.
func TestSentinels(t *testing.T) {
	t.Chdir("..")
	httpwiretest.Sentinels(t, callwire.Owner())
}

// TestSentinelsCatchUnmapped: the source check fails an Owner that leaves a
// sentinel with neither an entry nor an Outside reason, or misses one.
func TestSentinelsCatchUnmapped(t *testing.T) {
	t.Chdir("..")
	cases := []struct {
		name string
		edit func(*httpwire.Owner)
	}{
		{name: "no_outside_reason", edit: func(o *httpwire.Owner) { delete(o.Outside, "ErrActionClass") }},
		{name: "sentinel_missing", edit: func(o *httpwire.Owner) { delete(o.Sentinels, "ErrHeld") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := callwire.Owner()
			tc.edit(o)
			rec := &recordingTB{TB: t}
			httpwiretest.Sentinels(rec, o)
			if len(rec.failures) == 0 {
				t.Error("Sentinels passed an Owner it should fail")
			}
		})
	}
}

// recordingTB records the failures a check reports instead of failing the
// test.
type recordingTB struct {
	testing.TB
	failures []string
}

func (*recordingTB) Helper()             {}
func (r *recordingTB) Error(args ...any) { r.failures = append(r.failures, fmt.Sprint(args...)) }
func (r *recordingTB) Errorf(f string, a ...any) {
	r.failures = append(r.failures, fmt.Sprintf(f, a...))
}
func (r *recordingTB) Fatal(args ...any)         { r.Error(args...) }
func (r *recordingTB) Fatalf(f string, a ...any) { r.Errorf(f, a...) }

// TestOwnerOrder: outcome_unknown leads the twelve entries, so a refusal
// that followed a write answers it before the refusal's own code.
func TestOwnerOrder(t *testing.T) {
	codes := callwire.Owner().Codes
	if len(codes) != 12 {
		t.Fatalf("Owner holds %d entries, want 12", len(codes))
	}
	if codes[0].Code != "outcome_unknown" || codes[0].Err != callgate.ErrOutcomeUnknown {
		t.Errorf("Codes[0] = %s %v, want outcome_unknown on ErrOutcomeUnknown", codes[0].Code, codes[0].Err)
	}
	if a, b := callwire.Owner(), callwire.Owner(); a == b || &a.Codes[0] == &b.Codes[0] {
		t.Error("Owner returned shared state, not a fresh Owner")
	}
}
