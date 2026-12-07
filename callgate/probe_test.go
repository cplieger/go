package callgate_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/httpclient/v2"
)

// probe reports whether Probe ran its fn.
func probe(t *testing.T, g *callgate.Gate, credential string, err error) (called, cleared bool, got error) {
	t.Helper()
	cleared, got = g.Probe(t.Context(), secret(credential), func(context.Context) error { called = true; return err })
	return called, cleared, got
}

func TestProbePassEndsWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(secret("key-a"))
		_ = b.Call(t.Context(), callgate.Background, returns(refused()))
		if called, cleared, err := probe(t, g, "key-a", nil); !called || cleared || err != nil {
			t.Fatalf("Probe: ran %v, cleared %v, err %v", called, cleared, err)
		}
		if called, err := ran(t, b, callgate.Background); !called || err != nil {
			t.Errorf("after a passing Probe: ran %v, err %v; want the wait ended", called, err)
		}
		_ = b.Call(t.Context(), callgate.Background, returns(refused()))
		if d := waitOf(t, b.Call(t.Context(), callgate.Person, returns(nil)), "upstream_credential_wait"); d != 5*time.Minute {
			t.Errorf("the next refusal waits %v, want 5m (count reset)", d)
		}
	})
}

func TestProbeReenablesCredential(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newStore()
		g := newGate(t, st)
		b := g.Bind(secret("key-a"))
		disable(t, b)
		if called, cleared, err := probe(t, g, "key-a", nil); !called || !cleared || err != nil {
			t.Fatalf("Probe of the disabled key: ran %v, cleared %v, err %v", called, cleared, err)
		}
		if _, found := st.record(t); found {
			t.Error("the record outlived a passing Probe")
		}
		if called, err := ran(t, b, callgate.Background); !called || err != nil {
			t.Errorf("the live binding after the Probe: ran %v, err %v", called, err)
		}
		if s := g.State(); s.Health != callgate.HealthOK {
			t.Errorf("State after the Probe = %+v, want ok", s)
		}
	})
}

func TestDraftProbeKeepsRecord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newStore()
		g := newGate(t, st)
		a := g.Bind(secret("key-a"))
		disable(t, a)
		if called, cleared, err := probe(t, g, "key-b", nil); !called || cleared || err != nil {
			t.Errorf("a draft Probe: ran %v, cleared %v, err %v", called, cleared, err)
		}
		if rec, found := st.record(t); !found || rec.Fingerprint != "fp:key-a" {
			t.Errorf("record after a draft Probe = %+v, %v", rec, found)
		}
		_, err := ran(t, a, callgate.Person)
		refusal(t, err, "upstream_credential_disabled")
	})
}

func TestProbeVerifyErrorIsErr(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newStore()
		g := newGate(t, st)
		b := g.Bind(secret("key-a"))
		disable(t, b)
		st.fault(&st.hashErr, errBusy)
		called, cleared, err := probe(t, g, "key-a", nil)
		st.fault(&st.hashErr, nil)
		if !called || cleared || !errors.Is(err, errBusy) {
			t.Errorf("Probe with a failing hasher: ran %v, cleared %v, err %v; want the hasher's error", called, cleared, err)
		}
		if _, found := st.record(t); !found {
			t.Error("the record went with a failing hasher")
		}
	})
}

func TestProbeAdmission(t *testing.T) {
	inBubble(t, "disabled_runs", func(t *testing.T) {
		g := newGate(t, newStore())
		disable(t, g.Bind(secret("key-a")))
		if called, _, _ := probe(t, g, "key-a", errBusy); !called {
			t.Error("Probe of a disabled credential did not run")
		}
	})
	inBubble(t, "credential_wait_runs", func(t *testing.T) {
		g := newGate(t, newStore())
		_ = g.Bind(secret("key-a")).Call(t.Context(), callgate.Person, returns(refused()))
		if called, _, err := probe(t, g, "key-a", nil); !called || err != nil {
			t.Errorf("Probe during a credential wait: ran %v, err %v", called, err)
		}
	})
	inBubble(t, "cooldown_runs", func(t *testing.T) {
		g := newGate(t, newStore())
		cool(t, g.Bind(secret("key-a")))
		if called, _, err := probe(t, g, "key-a", nil); !called || err != nil {
			t.Errorf("Probe during a cooldown: ran %v, err %v", called, err)
		}
	})
	inBubble(t, "hold_refuses", func(t *testing.T) {
		g := newGate(t, newStore())
		start := time.Now()
		_ = g.Bind(secret("key-a")).Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{RetryAfter: time.Hour})))
		called, _, err := probe(t, g, "key-a", nil)
		if called {
			t.Error("Probe ran during a whole-service hold")
		}
		refusedUntil(t, err, "upstream_held", start.Add(time.Hour))
	})
}

func TestProbeLearnsOnlyLimited(t *testing.T) {
	inBubble(t, "failures_feed_nothing", func(t *testing.T) {
		st := newStore()
		g := newGate(t, st)
		b := g.Bind(secret("key-a"))
		for range 3 {
			_, _, _ = probe(t, g, "key-a", attributedRefused())
		}
		for range 5 {
			_, _, _ = probe(t, g, "key-a", transient(httpclient.CauseDNS))
		}
		if called, err := ran(t, b, callgate.Background); !called || err != nil {
			t.Errorf("after failing Probes: ran %v, err %v; want nothing learned", called, err)
		}
		if _, found := st.record(t); found {
			t.Error("failing Probes wrote a record")
		}
	})
	inBubble(t, "limited_holds", func(t *testing.T) {
		g := newGate(t, newStore())
		start := time.Now()
		_, _, _ = probe(t, g, "key-a", limited(callgate.Answer{RetryAfter: 10 * time.Minute}))
		_, err := ran(t, g.Bind(secret("key-a")), callgate.Person)
		refusedUntil(t, err, "upstream_held", start.Add(10*time.Minute))
	})
	inBubble(t, "caller_left", func(t *testing.T) {
		g := newGate(t, newStore())
		ctx, cancel := context.WithCancel(t.Context())
		_, err := g.Probe(ctx, secret("key-a"), func(context.Context) error {
			cancel()
			return limited(callgate.Answer{RetryAfter: time.Hour})
		})
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Probe whose caller left returned %v", err)
		}
		if called, _, err := probe(t, g, "key-a", nil); !called || err != nil {
			t.Errorf("after a left Probe: ran %v, err %v; want no hold", called, err)
		}
	})
}

func TestProbePassEndsCooldown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(secret("key-a"))
		for i := range 5 {
			if i > 0 {
				time.Sleep(2 * time.Minute)
			}
			_ = b.Call(t.Context(), callgate.Person, returns(transient(httpclient.CauseReset)))
		}
		_, err := ran(t, b, callgate.Background)
		refusal(t, err, "upstream_cooling")
		called := false
		_ = b.Call(t.Context(), callgate.Person, func(context.Context) error { called = true; return okErr(403) })
		if !called {
			t.Error("a Person call during the cooldown did not run")
		}
		if s := g.State(); s.Code != callgate.StateUnreachable {
			t.Errorf("State after an OK error = %+v, want unreachable", s)
		}
		refusal(t, b.Call(t.Context(), callgate.Background, returns(nil)), "upstream_cooling")
		if called, _, err := probe(t, g, "key-a", nil); !called || err != nil {
			t.Fatalf("Probe: ran %v, err %v", called, err)
		}
		if called, err := ran(t, b, callgate.Background); !called || err != nil {
			t.Errorf("Background after a passing Probe: ran %v, err %v; want the cooldown ended", called, err)
		}
		cool(t, b)
		if d := waitOf(t, b.Call(t.Context(), callgate.Background, returns(nil)), "upstream_cooling"); d != time.Minute {
			t.Errorf("the next cooldown is %v, want 1m", d)
		}
	})
}

// TestProbeWaitsForSlot: a Probe is a Person call and takes a slot, so it
// waits while both are held.
func TestProbeWaitsForSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(secret("key-a"))
		var wg sync.WaitGroup
		free1 := hold(t, t.Context(), b, callgate.Person, &wg)
		free2 := hold(t, t.Context(), b, callgate.Person, &wg)
		var called atomic.Bool
		wg.Go(func() {
			_, _ = g.Probe(t.Context(), secret("key-a"), func(context.Context) error { called.Store(true); return nil })
		})
		synctest.Wait()
		if called.Load() {
			t.Error("Probe ran past two held slots")
		}
		free1()
		synctest.Wait()
		if !called.Load() {
			t.Error("Probe did not run once a slot was freed")
		}
		free2()
		wg.Wait()
	})
}
