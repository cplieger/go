package callgate_test

import (
	"context"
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
	inBubble(t, "success_starts_the_count_over", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		fail := func(times int) {
			for range times {
				_ = b.Call(t.Context(), callgate.Person, returns(transient(httpclient.CauseReset)))
			}
		}
		fail(4)
		_ = b.Call(t.Context(), callgate.Person, returns(nil))
		fail(4)
		if called, err := ran(t, b, callgate.Background); !called || err != nil { // it succeeds
			t.Errorf("eight transients with a success after the fourth: ran %v, err %v; want no cooldown", called, err)
		}
		fail(5)
		_, err := ran(t, b, callgate.Background)
		refusal(t, err, "upstream_cooling")
	})
	inBubble(t, "a_long_read_with_a_fault_now_and_then", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		n, failed := 0, 0
		for range 2000 {
			_, err := httpclient.Do(t.Context(), func(ctx context.Context) (int, error) {
				return 0, b.Call(ctx, callgate.Background, func(context.Context) error {
					if n++; n%200 == 0 {
						return httpclient.MarkTransient(transient(httpclient.CauseReset))
					}
					return nil
				})
			})
			if err != nil {
				failed++
			}
		}
		if failed != 0 {
			t.Errorf("%d of 2,000 reads failed at a server that answers 199 of 200, want none", failed)
		}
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
