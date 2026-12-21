package callgate_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/cplieger/go/callgate"
)

// endedContext is a context that has already ended.
func endedContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	return ctx
}

// TestCall_anEndedContextRunsNothing: a call of any class whose context has
// ended answers the context's error and never runs fn.
func TestCall_anEndedContextRunsNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		c    callgate.Class
	}{{"person", callgate.Person}, {"background", callgate.Background}, {"held", callgate.Held}} {
		t.Run(tc.name, func(t *testing.T) {
			b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
			called := false
			err := b.Call(endedContext(t), tc.c, func(context.Context) error { called = true; return nil })
			if called {
				t.Error("fn ran for a call whose context had ended")
			}
			if !errors.Is(err, context.Canceled) {
				t.Errorf("Call on an ended context = %v, want context.Canceled", err)
			}
		})
	}
}

// TestAttempt_anEndedContextIsAdmittedNowhere: Admit and Wrap admit no
// attempt whose context has ended, so nothing is sent.
func TestAttempt_anEndedContextIsAdmittedNowhere(t *testing.T) {
	t.Run("admit", func(t *testing.T) {
		g := newGate(t, newStore(), hookFed)
		adm, err := g.Admit(endedContext(t), read)
		if adm != nil || !errors.Is(err, context.Canceled) {
			t.Errorf("Admit on an ended context = (%v, %v), want (nil, context.Canceled)", adm, err)
		}
	})
	t.Run("write_cap", func(t *testing.T) {
		ws := &writeStore{}
		_, rt, u := capped(t, ws, callgate.WriteWindow{Limit: 2, Window: time.Hour})
		req, err := http.NewRequestWithContext(endedContext(t), http.MethodPost, "http://upstream.test/x", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := rt.RoundTrip(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		if !errors.Is(err, context.Canceled) {
			t.Errorf("RoundTrip of a write on an ended context = %v, want context.Canceled", err)
		}
		if n := len(ws.writes()); n != 0 {
			t.Errorf("writes counted for an ended attempt = %d, want 0", n)
		}
		if n := len(u.sends()); n != 0 {
			t.Errorf("upstream sends = %d, want 0", n)
		}
	})
	t.Run("wrap", func(t *testing.T) {
		sent := false
		rt := newGate(t, newStore()).Wrap(roundTripFunc(func(*http.Request) (*http.Response, error) {
			sent = true
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		}))
		req, err := http.NewRequestWithContext(endedContext(t), http.MethodGet, "http://upstream.test/x", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := rt.RoundTrip(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		if sent {
			t.Error("Wrap sent an attempt whose context had ended")
		}
		if !errors.Is(err, context.Canceled) {
			t.Errorf("RoundTrip on an ended context = %v, want context.Canceled", err)
		}
	})
}
