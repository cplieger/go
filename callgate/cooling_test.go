package callgate_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/httpclient/v2"
)

func TestTransientCooldown(t *testing.T) {
	inBubble(t, "five_in_window_curve", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(t.Context(), secret("key-a"))
		var got []time.Duration
		for range 6 {
			cool(t, b)
			d := waitOf(t, b.Call(t.Context(), callgate.Background, returns(nil)), "upstream_cooling")
			got = append(got, d)
			time.Sleep(d)
		}
		if want := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute, 15 * time.Minute}; !slices.Equal(got, want) {
			t.Errorf("cooldowns = %v, want %v", got, want)
		}
		_ = b.Call(t.Context(), callgate.Person, returns(nil))
		cool(t, b)
		if d := waitOf(t, b.Call(t.Context(), callgate.Background, returns(nil)), "upstream_cooling"); d != time.Minute {
			t.Errorf("the cooldown after a success is %v, want 1m", d)
		}
	})
	inBubble(t, "success_keeps_the_window", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		for range 4 {
			_ = b.Call(t.Context(), callgate.Person, returns(transient(httpclient.CauseReset)))
			time.Sleep(time.Minute)
		}
		_ = b.Call(t.Context(), callgate.Person, returns(nil))
		time.Sleep(time.Minute)
		_ = b.Call(t.Context(), callgate.Person, returns(transient(httpclient.CauseReset)))
		called, err := ran(t, b, callgate.Background)
		if called {
			t.Fatal("four transients, a success and a fifth transient inside ten minutes: Background ran, want a cooldown")
		}
		refusal(t, err, "upstream_cooling")
	})
	inBubble(t, "four_do_not_cool", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		for range 4 {
			_ = b.Call(t.Context(), callgate.Person, returns(transient(httpclient.CauseTimeout)))
		}
		if called, err := ran(t, b, callgate.Background); !called || err != nil {
			t.Errorf("after four transients: ran %v, err %v", called, err)
		}
	})
	inBubble(t, "window_slides", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		for range 4 {
			_ = b.Call(t.Context(), callgate.Person, returns(transient(httpclient.CauseReset)))
		}
		time.Sleep(10 * time.Minute)
		_ = b.Call(t.Context(), callgate.Person, returns(transient(httpclient.CauseReset)))
		if called, err := ran(t, b, callgate.Background); !called || err != nil {
			t.Errorf("five transients over more than ten minutes: ran %v, err %v", called, err)
		}
	})
	inBubble(t, "success_ends_running_cooldown", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(t.Context(), secret("key-a"))
		cool(t, b)
		_ = b.Call(t.Context(), callgate.Person, returns(nil))
		if called, err := ran(t, b, callgate.Background); !called || err != nil {
			t.Errorf("Background after a success: ran %v, err %v", called, err)
		}
	})
	inBubble(t, "reason_names_cause", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(t.Context(), secret("key-a"))
		for range 5 {
			_ = b.Call(t.Context(), callgate.Person, returns(transient(httpclient.CauseDNS)))
		}
		if s := g.State(); s.Code != callgate.StateUnreachable || !strings.Contains(s.Reason, "does not resolve") {
			t.Errorf("State = %+v, want unreachable naming the DNS cause", s)
		}
	})
	for cause, want := range map[httpclient.Cause]string{
		httpclient.CauseRefused:  "refused the connection",
		httpclient.CauseTLS:      "failed the TLS handshake",
		httpclient.CauseReset:    "reset the connection",
		httpclient.CauseTooLarge: "sent a body over the limit",
		httpclient.CauseUnknown:  service + " failed",
	} {
		inBubble(t, "reason_"+strings.ReplaceAll(want, " ", "_"), func(t *testing.T) {
			g := newGate(t, newStore())
			b := g.Bind(t.Context(), secret("key-a"))
			for range 5 {
				_ = b.Call(t.Context(), callgate.Person, returns(transient(cause)))
			}
			if s := g.State(); s.Code != callgate.StateUnreachable || !strings.Contains(s.Reason, want) {
				t.Errorf("State = %+v, want unreachable with a reason containing %q", s, want)
			}
		})
	}
	inBubble(t, "reason_names_status", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(t.Context(), secret("key-a"))
		for range 5 {
			_ = b.Call(t.Context(), callgate.Person, returns(answer(callgate.Answer{Kind: callgate.Transient, Status: http.StatusServiceUnavailable})))
		}
		if s := g.State(); !strings.Contains(s.Reason, "503") {
			t.Errorf("State = %+v, want the reason naming 503", s)
		}
	})
}
