package callgate_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/httpclient"
	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpserver/v2/httpservertest"
)

func TestStateShowsWorst(t *testing.T) {
	inBubble(t, "cooling_over_wait_and_hold", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(secret("key-a"))
		cool(t, b)
		_ = b.Call(t.Context(), callgate.Person, returns(refused()))
		_, _ = g.Probe(t.Context(), secret("key-draft"), returns(limited(callgate.Answer{RetryAfter: time.Hour})))
		if s := g.State(); s.Code != callgate.StateUnreachable {
			t.Errorf("State = %+v, want unreachable first", s)
		}
	})
	inBubble(t, "wait_over_hold", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(secret("key-a"))
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Person, returns(refused()))
		_, _ = g.Probe(t.Context(), secret("key-draft"), returns(limited(callgate.Answer{RetryAfter: time.Hour})))
		if s := g.State(); s.Code != callgate.StateCredentialWait || !s.Until.Equal(start.Add(5*time.Minute)) {
			t.Errorf("State = %+v, want credential_wait until the wait's end", s)
		}
	})
	inBubble(t, "disabled_over_all", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(secret("key-a"))
		cool(t, b)
		_ = b.Call(t.Context(), callgate.Person, returns(attributedRefused()))
		if s := g.State(); s.Health != callgate.HealthDisabled || s.Code != callgate.StateCredentialDisabled || s.Reason == "" {
			t.Errorf("State = %+v, want disabled credential_disabled with its reason", s)
		}
	})
	inBubble(t, "ok_after_hold_passes", func(t *testing.T) {
		g := newGate(t, newStore())
		_ = g.Bind(secret("key-a")).Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{RetryAfter: time.Minute})))
		time.Sleep(time.Minute)
		if s := g.State(); s.Health != callgate.HealthOK || s.Code != "" {
			t.Errorf("State after the hold passed = %+v, want ok", s)
		}
	})
}

func TestObserverState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var (
			mu  sync.Mutex
			got []callgate.StateCode
			g   *callgate.Gate
		)
		g = newGate(t, newStore(), func(c *callgate.Config) {
			c.Observer.State = func(svc string, s callgate.State) {
				if svc != service {
					t.Errorf("Observer.State service %q", svc)
				}
				if now := g.State(); now.Code != s.Code {
					t.Errorf("Observer.State %+v while State() reads %+v", s, now)
				}
				mu.Lock()
				got = append(got, s.Code)
				mu.Unlock()
			}
		})
		b := g.Bind(secret("key-a"))
		_ = b.Call(t.Context(), callgate.Person, returns(nil))
		_ = b.Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{RetryAfter: 2 * time.Minute})))
		_, _ = ran(t, b, callgate.Person)
		time.Sleep(2 * time.Minute)
		_ = b.Call(t.Context(), callgate.Person, returns(nil))
		_ = b.Call(t.Context(), callgate.Person, returns(nil))
		mu.Lock()
		defer mu.Unlock()
		if want := []callgate.StateCode{callgate.StateSlowed, ""}; !slices.Equal(got, want) {
			t.Errorf("Observer.State codes = %q, want %q (one per change)", got, want)
		}
	})
}

func TestObserverCall(t *testing.T) {
	type call struct {
		class  callgate.Class
		result string
		took   time.Duration
	}
	synctest.Test(t, func(t *testing.T) {
		var (
			mu  sync.Mutex
			got []call
		)
		g := newGate(t, newStore(), func(c *callgate.Config) {
			c.Observer.Call = func(svc string, cl callgate.Class, result string, took time.Duration) {
				if svc != service {
					t.Errorf("Observer.Call service %q", svc)
				}
				mu.Lock()
				got = append(got, call{cl, result, took})
				mu.Unlock()
			}
		})
		b := g.Bind(secret("key-a"))
		slow := func(err error) func(context.Context) error {
			return func(context.Context) error { time.Sleep(3 * time.Second); return err }
		}
		_ = b.Call(t.Context(), callgate.Person, slow(nil))
		_ = b.Call(t.Context(), callgate.Background, returns(okErr(http.StatusNotFound)))
		_ = b.Call(t.Context(), callgate.Person, returns(transient(httpclient.CauseReset)))
		_ = b.Call(t.Context(), callgate.Person, returns(answer(callgate.Answer{Kind: callgate.Deferred})))
		_ = b.Call(t.Context(), callgate.Person, returns(refused()))
		time.Sleep(5 * time.Minute)
		_ = b.Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{RetryAfter: time.Minute})))
		_ = b.Call(t.Context(), callgate.Held, returns(nil))
		time.Sleep(time.Minute)
		ctx, cancel := context.WithCancel(t.Context())
		_ = b.Call(ctx, callgate.Person, func(context.Context) error { cancel(); return transient(httpclient.CauseReset) })
		b.Release()
		_ = b.Call(t.Context(), callgate.Person, returns(nil))
		mu.Lock()
		defer mu.Unlock()
		want := []call{
			{callgate.Person, "ok", 3 * time.Second},
			{callgate.Background, "error", 0},
			{callgate.Person, "transient", 0},
			{callgate.Person, "deferred", 0},
			{callgate.Person, "refused", 0},
			{callgate.Person, "limited", 0},
			{callgate.Held, "upstream_held", 0},
			{callgate.Person, "canceled", 0},
			{callgate.Person, "released", 0},
		}
		if !slices.Equal(got, want) {
			t.Errorf("Observer.Call =\n%v\nwant\n%v", got, want)
		}
	})
}

func TestDeferredAnswersReserve(t *testing.T) {
	clientErr := errors.New("forge: read deferred at the reserve")
	deferred := &upErr{msg: clientErr.Error(), a: callgate.Answer{Kind: callgate.Deferred, Pool: "core"}}
	wrapped := func() error { return errors.Join(deferred, clientErr) }
	inBubble(t, "until_from_budget", func(t *testing.T) {
		reset := time.Now().Add(7 * time.Minute)
		g := newGate(t, newStore(), func(c *callgate.Config) {
			c.Budget = func() []callgate.Pool {
				return []callgate.Pool{{Name: "graphql", Reset: reset.Add(time.Hour)}, {Name: "core", Remaining: 50, Limit: 5000, Reset: reset}}
			}
		})
		b := g.Bind(secret("key-a"))
		err := b.Call(t.Context(), callgate.Background, returns(wrapped()))
		refusedUntil(t, err, "upstream_reserve", reset)
		if !errors.Is(err, clientErr) {
			t.Errorf("the reserve refusal %v does not wrap the client's error", err)
		}
		for range 5 {
			_ = b.Call(t.Context(), callgate.Background, returns(wrapped()))
		}
		if s := g.State(); s.Health != callgate.HealthOK {
			t.Errorf("State after deferrals = %+v, want ok", s)
		}
		if called, err := ran(t, b, callgate.Background); !called || err != nil {
			t.Errorf("after deferrals: ran %v, err %v; want no state changed", called, err)
		}
	})
	inBubble(t, "no_budget", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(secret("key-a"))
		refusedUntil(t, b.Call(t.Context(), callgate.Background, returns(wrapped())), "upstream_reserve", time.Time{})
	})
	inBubble(t, "pool_not_in_budget", func(t *testing.T) {
		b := newGate(t, newStore(), func(c *callgate.Config) {
			c.Budget = func() []callgate.Pool { return []callgate.Pool{{Name: "graphql", Reset: time.Now().Add(time.Hour)}} }
		}).Bind(secret("key-a"))
		refusedUntil(t, b.Call(t.Context(), callgate.Background, returns(wrapped())), "upstream_reserve", time.Time{})
	})
}

func TestRefusedErrorWire(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newGate(t, newStore()).Bind(secret("key-a"))
		_ = b.Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{RetryAfter: 90 * time.Second})))
		re := refusal(t, b.Call(t.Context(), callgate.Person, returns(nil)), "upstream_held")
		w := re.Wire()
		if w.Code != "upstream_held" || w.RetryAfter != 90*time.Second {
			t.Errorf("Wire = %+v, want upstream_held retrying after 90s", w)
		}
		if w.Upstream == nil || w.Upstream.Service != service {
			t.Errorf("Wire.Upstream = %+v, want the service", w.Upstream)
		}
	})
}

func TestCodeSpecs(t *testing.T) {
	specs := callgate.CodeSpecs()
	want := map[httpserver.ErrorCode]int{
		"upstream_held":                http.StatusServiceUnavailable,
		"upstream_cooling":             http.StatusServiceUnavailable,
		"upstream_credential_wait":     http.StatusServiceUnavailable,
		"upstream_credential_disabled": http.StatusServiceUnavailable,
		"upstream_reserve":             http.StatusTooManyRequests,
		"upstream_paced":               http.StatusTooManyRequests,
		"write_cap_reached":            http.StatusTooManyRequests,
		"cooldown_active":              http.StatusTooManyRequests,
	}
	if len(specs) != len(want) {
		t.Errorf("CodeSpecs holds %d codes, want %d: %v", len(specs), len(want), specs)
	}
	for code, status := range want {
		s, ok := specs[code]
		if !ok {
			t.Errorf("CodeSpecs lacks %s", code)
			continue
		}
		if s.Status != status || !s.NoEffect || s.Remediation == "" {
			t.Errorf("%s = %+v, want status %d, NoEffect and a remediation", code, s, status)
		}
	}
	// store_unavailable is the first wave's own code and write_unreserved
	// never reaches the wire: the source writes both, CodeSpecs declares
	// neither.
	for _, code := range []httpserver.ErrorCode{"store_unavailable", "write_unreserved"} {
		if _, ok := specs[code]; ok {
			t.Errorf("CodeSpecs declares %s", code)
		}
		specs[code] = httpserver.CodeSpec{}
	}
	httpservertest.CheckCodeSpecs(t, ".", specs)
	specs["upstream_held"] = httpserver.CodeSpec{Status: 1}
	if again := callgate.CodeSpecs(); again["upstream_held"].Status != http.StatusServiceUnavailable {
		t.Error("CodeSpecs returned its own map, not a copy")
	}
}
