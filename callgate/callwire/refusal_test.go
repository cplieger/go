package callwire_test

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/callgate/callwire"
	"github.com/cplieger/go/httpserver/v2"
)

func TestRefusal(t *testing.T) {
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		err     callgate.RefusedError
		retry   time.Duration
		service string
	}{
		{name: "whole_seconds", err: callgate.RefusedError{Code: callgate.CodeHeld, Service: service, Until: now.Add(90 * time.Second)}, retry: 90 * time.Second, service: service},
		{name: "rounded_up", err: callgate.RefusedError{Code: callgate.CodeWriteCapReached, Service: service, Until: now.Add(time.Millisecond + time.Nanosecond)}, retry: 2 * time.Millisecond, service: service},
		{name: "exact_millisecond", err: callgate.RefusedError{Code: callgate.CodePaced, Service: service, Until: now.Add(1500 * time.Millisecond)}, retry: 1500 * time.Millisecond, service: service},
		{name: "past_is_zero", err: callgate.RefusedError{Code: callgate.CodeCooling, Service: service, Until: now.Add(-time.Second)}, service: service},
		{name: "no_until", err: callgate.RefusedError{Code: callgate.CodeCredentialDisabled, Service: service}, service: service},
		{name: "no_service", err: callgate.RefusedError{Code: callgate.CodeCooldownActive, Until: now.Add(2 * time.Minute)}, retry: 2 * time.Minute},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := callwire.Refusal(&tc.err, now)
			if w == nil {
				t.Fatal("Refusal returned nil")
			}
			if w.Code != httpserver.ErrorCode(tc.err.Code) || w.RetryAfter != tc.retry {
				t.Errorf("Refusal = code %q retry %v, want %q retry %v", w.Code, w.RetryAfter, tc.err.Code, tc.retry)
			}
			switch {
			case tc.service == "" && w.Upstream != nil:
				t.Errorf("Refusal.Upstream = %+v, want none for a refusal naming no service", w.Upstream)
			case tc.service != "" && (w.Upstream == nil || w.Upstream.Service != tc.service):
				t.Errorf("Refusal.Upstream = %+v, want service %q", w.Upstream, tc.service)
			}
		})
	}
}

func TestGateRefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := bind(t)
		_ = b.Call(t.Context(), callgate.Person, returns(&upErr{callgate.Answer{Kind: callgate.Limited, RetryAfter: 90 * time.Second}}))
		time.Sleep(30 * time.Second)
		re := refusal(t, b.Call(t.Context(), callgate.Person, returns(nil)), callgate.CodeHeld)
		w := callwire.Refusal(re, time.Now())
		if w.Code != "upstream_held" || w.RetryAfter != time.Minute {
			t.Errorf("Refusal = %+v, want upstream_held retrying after the hold's last minute", w)
		}
		if w.Upstream == nil || w.Upstream.Service != service {
			t.Errorf("Refusal.Upstream = %+v, want the gate's service", w.Upstream)
		}
	})
}
