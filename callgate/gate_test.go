package callgate_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/httpclient"
	"github.com/cplieger/go/masked"
)

func TestNewRefusesBadConfig(t *testing.T) {
	st := newStore()
	ws := &writeStore{}
	cases := map[string]func(*callgate.Config){
		"no_classify":       func(c *callgate.Config) { c.Classify = nil },
		"no_disables":       func(c *callgate.Config) { c.Disables = nil },
		"no_service":        func(c *callgate.Config) { c.Service = "" },
		"service_uppercase": func(c *callgate.Config) { c.Service = "Sonarr" },
		"service_space":     func(c *callgate.Config) { c.Service = "son arr" },
		"service_colon":     func(c *callgate.Config) { c.Service = "prowlarr:nyaa" },
		"write_cap_no_store": func(c *callgate.Config) {
			c.WriteCap = &callgate.WriteCap{Windows: []callgate.WriteWindow{{Limit: 1, Window: time.Hour}}}
		},
		"write_cap_no_window": func(c *callgate.Config) {
			c.WriteCap = &callgate.WriteCap{Store: ws}
		},
		"write_window_zero_limit": func(c *callgate.Config) {
			c.WriteCap = &callgate.WriteCap{Store: ws, Windows: []callgate.WriteWindow{{Limit: 0, Window: time.Hour}}}
		},
		"write_window_zero_window": func(c *callgate.Config) {
			c.WriteCap = &callgate.WriteCap{Store: ws, Windows: []callgate.WriteWindow{{Limit: 400, Window: time.Hour}, {Limit: 60}}}
		},
		"write_window_negative": func(c *callgate.Config) {
			c.WriteCap = &callgate.WriteCap{Store: ws, Windows: []callgate.WriteWindow{{Limit: -1, Window: time.Hour}}}
		},
		"time_cap_no_window": func(c *callgate.Config) {
			c.TimeCap = &callgate.TimeCap{Cap: 30 * time.Second}
		},
		"time_cap_negative": func(c *callgate.Config) {
			c.TimeCap = &callgate.TimeCap{Window: time.Minute, Cap: -time.Second}
		},
		"pool_cap_zero": func(c *callgate.Config) {
			c.TimeCap = &callgate.TimeCap{Window: time.Minute, PoolCap: map[string]time.Duration{"graphql": 0}}
		},
	}
	for name, mod := range cases {
		t.Run(name, func(t *testing.T) {
			if g, err := callgate.New(config(st, mod)); err == nil || g != nil {
				t.Errorf("New = %v, %v; want a refusal and no gate", g, err)
			}
		})
	}
	t.Run("valid", func(t *testing.T) {
		if _, err := callgate.New(config(st, func(c *callgate.Config) {
			c.Service = "prowlarr_nyaa2"
			c.WriteCap = &callgate.WriteCap{Store: ws, Windows: []callgate.WriteWindow{{Limit: 400, Window: time.Hour}, {Limit: 60, Window: time.Minute}}}
		})); err != nil {
			t.Errorf("New refused a valid Config: %v", err)
		}
	})
	t.Run("service_grammar_bounds", func(t *testing.T) {
		for _, svc := range []string{"a", "z", "0", "9", "_"} {
			if _, err := callgate.New(config(st, func(c *callgate.Config) { c.Service = svc })); err != nil {
				t.Errorf("New refused Service %q: %v", svc, err)
			}
		}
	})
}

func TestAdmissionOrder(t *testing.T) {
	inBubble(t, "released_first", func(t *testing.T) {
		st := newStore()
		g := newGate(t, st)
		b := g.Bind(secret("key-a"))
		_ = b.Call(t.Context(), callgate.Person, returns(attributedRefused()))
		b.Release()
		if called, err := ran(t, b, callgate.Person); called || !errors.Is(err, callgate.ErrReleased) {
			t.Errorf("a released disabled binding: ran %v, err %v; want ErrReleased", called, err)
		}
	})
	inBubble(t, "unreadable_record_refuses_5s", func(t *testing.T) {
		st := newStore()
		disable(t, newGate(t, st).Bind(secret("key-a")))
		b := newGate(t, st).Bind(secret("key-a"))
		st.fault(&st.readErr, errBusy)
		start := time.Now()
		called, err := ran(t, b, callgate.Person)
		if called {
			t.Error("a call ran while its record was unreadable")
		}
		refusedUntil(t, err, "upstream_credential_wait", start.Add(5*time.Second))
		st.fault(&st.readErr, nil)
		time.Sleep(5 * time.Second)
		called, err = ran(t, b, callgate.Person)
		if called {
			t.Error("the disabled key ran once its record was readable")
		}
		refusal(t, err, "upstream_credential_disabled")
	})
	inBubble(t, "disabled_before_hold", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(secret("key-a"))
		_ = b.Call(t.Context(), callgate.Person, returns(attributedRefused()))
		holdByProbe(t, g)
		called, err := ran(t, b, callgate.Person)
		if called {
			t.Error("a disabled credential ran")
		}
		refusal(t, err, "upstream_credential_disabled")
	})
	inBubble(t, "hold_every_class", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(secret("key-a"))
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{RetryAfter: 2 * time.Minute})))
		for _, c := range []callgate.Class{callgate.Person, callgate.Background, callgate.Held} {
			called, err := ran(t, b, c)
			if called {
				t.Errorf("class %d ran during a whole-service hold", c)
			}
			refusedUntil(t, err, "upstream_held", start.Add(2*time.Minute))
		}
	})
	inBubble(t, "hold_before_credential_wait", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(secret("key-a"))
		_ = b.Call(t.Context(), callgate.Person, returns(refused()))
		start := time.Now()
		holdByProbe(t, g)
		_, err := ran(t, b, callgate.Person)
		refusedUntil(t, err, "upstream_held", start.Add(time.Hour))
	})
	inBubble(t, "credential_wait_every_class", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(secret("key-a"))
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Person, returns(refused()))
		for _, c := range []callgate.Class{callgate.Person, callgate.Background, callgate.Held} {
			called, err := ran(t, b, c)
			if called {
				t.Errorf("class %d ran during the credential wait", c)
			}
			refusedUntil(t, err, "upstream_credential_wait", start.Add(5*time.Minute))
		}
	})
	inBubble(t, "credential_wait_before_cooling", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(secret("key-a"))
		cool(t, b)
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Person, returns(refused()))
		_, err := ran(t, b, callgate.Background)
		refusedUntil(t, err, "upstream_credential_wait", start.Add(5*time.Minute))
	})
	inBubble(t, "cooling_background_only", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(secret("key-a"))
		start := time.Now()
		cool(t, b)
		called, err := ran(t, b, callgate.Background)
		if called {
			t.Error("a Background call ran during a cooldown")
		}
		refusedUntil(t, err, "upstream_cooling", start.Add(time.Minute))
		for _, c := range []callgate.Class{callgate.Person, callgate.Held} {
			if called, err := ran(t, b, c); !called || err != nil {
				t.Errorf("class %d during a cooldown: ran %v, err %v; want it run", c, called, err)
			}
		}
	})
	inBubble(t, "cooling_before_paced", func(t *testing.T) {
		u := &upstream{took: 30 * time.Second}
		g := newGate(t, newStore(), func(c *callgate.Config) {
			c.TimeCap = &callgate.TimeCap{Window: time.Minute, Cap: 30 * time.Second}
		})
		rt := g.Wrap(u)
		b := g.Bind(secret("key-a"))
		_ = b.Call(t.Context(), callgate.Person, attempt(rt, "", nil))
		cool(t, b)
		_, err := ran(t, b, callgate.Background)
		refusal(t, err, "upstream_cooling")
	})
	inBubble(t, "second_admission_after_slot_wait", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(secret("key-a"))
		release := make(chan struct{})
		limitedDone := make(chan struct{})
		var wg sync.WaitGroup
		start := time.Now()
		wg.Go(func() {
			_ = b.Call(t.Context(), callgate.Person, func(context.Context) error {
				<-release
				return limited(callgate.Answer{RetryAfter: 3 * time.Minute})
			})
			close(limitedDone)
		})
		// The second slot frees only after the hold is learned, so the
		// waiter's slot is the limited call's.
		wg.Go(func() {
			_ = b.Call(t.Context(), callgate.Person, func(context.Context) error { <-limitedDone; return nil })
		})
		synctest.Wait()
		var called bool
		var err error
		wg.Go(func() { called, err = ran(t, b, callgate.Person) })
		synctest.Wait()
		close(release)
		wg.Wait()
		if called {
			t.Error("a call admitted before a hold ran after its slot wait")
		}
		refusedUntil(t, err, "upstream_held", start.Add(3*time.Minute))
	})
}

// holdByProbe holds the whole service for an hour through a draft
// credential's connection test, which a disable or a wait never refuses.
func holdByProbe(t *testing.T, g *callgate.Gate) {
	t.Helper()
	if _, err := g.Probe(t.Context(), secret("key-draft"), returns(limited(callgate.Answer{RetryAfter: time.Hour}))); err == nil {
		t.Fatal("a rate-limited Probe returned nil")
	}
}

func TestFirstCallReadsRecord(t *testing.T) {
	// restarted disables key-a, then answers a gate over the same store,
	// as after a restart.
	restarted := func(t *testing.T) (*store, *callgate.Gate) {
		st := newStore()
		disable(t, newGate(t, st).Bind(secret("key-a")))
		return st, newGate(t, st)
	}
	inBubble(t, "matching", func(t *testing.T) {
		_, g := restarted(t)
		called, err := ran(t, g.Bind(secret("key-a")), callgate.Person)
		if called {
			t.Error("the disabled key ran after a restart")
		}
		refusal(t, err, "upstream_credential_disabled")
		if s := g.State(); s.Health != callgate.HealthDisabled || s.Code != callgate.StateCredentialDisabled {
			t.Errorf("State = %+v, want disabled credential_disabled", s)
		}
	})
	inBubble(t, "verify_fails", func(t *testing.T) {
		st, g := restarted(t)
		b := g.Bind(secret("key-a"))
		st.fault(&st.hashErr, errBusy)
		start := time.Now()
		called, err := ran(t, b, callgate.Person)
		st.fault(&st.hashErr, nil)
		if called {
			t.Error("a call ran while its record could not be checked")
		}
		refusedUntil(t, err, "upstream_credential_wait", start.Add(5*time.Second))
	})
	inBubble(t, "old_key_leaves_record", func(t *testing.T) {
		st, g := restarted(t)
		old := g.Bind(secret("key-old"))
		g.Bind(secret("key-a"))
		if called, err := ran(t, old, callgate.Person); !called || err != nil {
			t.Errorf("an old key's first call: ran %v, err %v; want it run", called, err)
		}
		if _, found := st.record(t); !found {
			t.Error("an old key's first call deleted the newest key's record")
		}
	})
	inBubble(t, "new_key_deletes_record", func(t *testing.T) {
		st, g := restarted(t)
		if called, err := ran(t, g.Bind(secret("key-b")), callgate.Person); !called || err != nil {
			t.Errorf("a new key's first call: ran %v, err %v; want it run", called, err)
		}
		if _, found := st.record(t); found {
			t.Error("the record outlived the new key's first call")
		}
	})
	inBubble(t, "new_key_delete_logs_nothing", func(t *testing.T) {
		st := newStore()
		disable(t, newGate(t, st).Bind(secret("key-a")))
		logs, buf := logTo()
		g := newGate(t, st, logs)
		if called, err := ran(t, g.Bind(secret("key-b")), callgate.Person); !called || err != nil {
			t.Errorf("a new key's first call: ran %v, err %v; want it run", called, err)
		}
		if strings.Contains(buf.String(), "level=ERROR") {
			t.Errorf("a record deleted as asked logged an error:\n%s", buf.String())
		}
	})
	inBubble(t, "no_credential", func(t *testing.T) {
		g := newGate(t, newStore())
		if called, err := ran(t, g.Bind(masked.Secret{}), callgate.Background); !called || err != nil {
			t.Errorf("a service with no credential: ran %v, err %v", called, err)
		}
	})
}

func TestRefusalLadder(t *testing.T) {
	inBubble(t, "unattributed_three_in_a_row", func(t *testing.T) {
		st := newStore()
		g := newGate(t, st)
		b := g.Bind(secret("key-a"))
		_ = b.Call(t.Context(), callgate.Background, returns(refused()))
		if got := waitOf(t, b.Call(t.Context(), callgate.Person, returns(nil)), "upstream_credential_wait"); got != 5*time.Minute {
			t.Errorf("after one refusal the wait is %v, want 5m", got)
		}
		if s := g.State(); s.Code != callgate.StateCredentialWait || s.Health != callgate.HealthDegraded {
			t.Errorf("State after one refusal = %+v, want degraded credential_wait", s)
		}
		time.Sleep(5 * time.Minute)
		_ = b.Call(t.Context(), callgate.Background, returns(refused()))
		if got := waitOf(t, b.Call(t.Context(), callgate.Person, returns(nil)), "upstream_credential_wait"); got != 30*time.Minute {
			t.Errorf("after two refusals the wait is %v, want 30m", got)
		}
		if _, found := st.record(t); found {
			t.Error("a record exists after two refusals")
		}
		time.Sleep(30 * time.Minute)
		_ = b.Call(t.Context(), callgate.Background, returns(refused()))
		rec, found := st.record(t)
		if !found || rec.Fingerprint != "fp:key-a" || rec.Gate != service || !rec.At.Equal(time.Now()) {
			t.Errorf("record = %+v, %v; want key-a's fingerprint, the service and now", rec, found)
		}
		called, err := ran(t, b, callgate.Person)
		if called {
			t.Error("a disabled credential ran")
		}
		refusal(t, err, "upstream_credential_disabled")
	})
	inBubble(t, "attributed_disables_at_once", func(t *testing.T) {
		st := newStore()
		g := newGate(t, st)
		b := g.Bind(secret("key-a"))
		_ = b.Call(t.Context(), callgate.Person, returns(attributedRefused()))
		if _, found := st.record(t); !found {
			t.Error("an attributed refusal wrote no record")
		}
		_, err := ran(t, b, callgate.Person)
		refusal(t, err, "upstream_credential_disabled")
	})
	inBubble(t, "success_between_resets", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(secret("key-a"))
		for range 4 {
			_ = b.Call(t.Context(), callgate.Background, returns(refused()))
			time.Sleep(5 * time.Minute)
			_ = b.Call(t.Context(), callgate.Background, returns(nil))
		}
		_ = b.Call(t.Context(), callgate.Background, returns(refused()))
		if got := waitOf(t, b.Call(t.Context(), callgate.Person, returns(nil)), "upstream_credential_wait"); got != 5*time.Minute {
			t.Errorf("a refusal after a success waits %v, want 5m (count reset)", got)
		}
	})
	inBubble(t, "reason_names_cause", func(t *testing.T) {
		st := newStore()
		b := newGate(t, st).Bind(secret("key-a"))
		body := &upErr{msg: `401 {"error":"bad key key-a in header"}`, a: callgate.Answer{Kind: callgate.Refused, Attributed: true, Status: http.StatusUnauthorized}}
		_ = b.Call(t.Context(), callgate.Person, returns(body))
		rec, _ := st.record(t)
		if !strings.Contains(rec.Reason, "401") {
			t.Errorf("reason %q names no status", rec.Reason)
		}
		if strings.Contains(rec.Reason, "key-a") || strings.Contains(rec.Reason, "header") || len(rec.Reason) > 256 {
			t.Errorf("reason %q carries the upstream's text or passes 256 bytes", rec.Reason)
		}
	})
}

// hangingStore is a store whose PutDisable waits for its context to end and
// records when and why it ended.
type hangingStore struct {
	*store
	ended time.Time
	why   error
}

func (h *hangingStore) PutDisable(ctx context.Context, _ callgate.Record) error {
	<-ctx.Done()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ended, h.why = time.Now(), ctx.Err()
	return ctx.Err()
}

// TestRecordWriteBounded: a record write gets 10 seconds, kept when the
// caller leaves during it.
func TestRecordWriteBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := &hangingStore{store: newStore()}
		g, err := callgate.New(config(st.store, func(c *callgate.Config) { c.Disables = st }))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		b := g.Bind(secret("key-a"))
		ctx, cancel := context.WithCancel(t.Context())
		start := time.Now()
		_ = b.Call(ctx, callgate.Background, func(context.Context) error {
			time.AfterFunc(time.Second, cancel)
			return attributedRefused()
		})
		cancel()
		st.mu.Lock()
		ended, why := st.ended, st.why
		st.mu.Unlock()
		if got := ended.Sub(start); got != 10*time.Second || !errors.Is(why, context.DeadlineExceeded) {
			t.Errorf("the record write ended after %v with %v, want 10s and its own deadline", got, why)
		}
	})
}

func TestOKWithErrorTeachesNothing(t *testing.T) {
	// waitedRefusalAndCooling leaves one unattributed refusal whose wait has
	// passed and a running cooldown, then sends three errors classified OK.
	waitedRefusalAndCooling := func(t *testing.T) (*callgate.Gate, *callgate.Binding) {
		g := newGate(t, newStore())
		b := g.Bind(secret("key-a"))
		_ = b.Call(t.Context(), callgate.Person, returns(refused()))
		time.Sleep(5 * time.Minute)
		cool(t, b)
		for _, status := range []int{http.StatusForbidden, http.StatusNotFound, http.StatusForbidden} {
			_ = b.Call(t.Context(), callgate.Person, returns(okErr(status)))
		}
		return g, b
	}
	inBubble(t, "cooldown_and_state_kept", func(t *testing.T) {
		g, b := waitedRefusalAndCooling(t)
		refusal(t, b.Call(t.Context(), callgate.Background, returns(nil)), "upstream_cooling")
		if s := g.State(); s.Code != callgate.StateUnreachable {
			t.Errorf("State after OK errors = %+v, want unreachable", s)
		}
	})
	inBubble(t, "count_kept", func(t *testing.T) {
		_, b := waitedRefusalAndCooling(t)
		_ = b.Call(t.Context(), callgate.Person, returns(refused()))
		if got := waitOf(t, b.Call(t.Context(), callgate.Person, returns(nil)), "upstream_credential_wait"); got != 30*time.Minute {
			t.Errorf("the refusal after OK errors waits %v, want 30m (count 1 kept)", got)
		}
	})
	inBubble(t, "success_resets_both", func(t *testing.T) {
		g, b := waitedRefusalAndCooling(t)
		_ = b.Call(t.Context(), callgate.Person, returns(nil))
		if called, err := ran(t, b, callgate.Background); !called || err != nil {
			t.Errorf("Background after a success: ran %v, err %v; want the cooldown ended", called, err)
		}
		if s := g.State(); s.Health != callgate.HealthOK || s.Code != "" {
			t.Errorf("State after a success = %+v, want ok", s)
		}
		_ = b.Call(t.Context(), callgate.Person, returns(refused()))
		if got := waitOf(t, b.Call(t.Context(), callgate.Person, returns(nil)), "upstream_credential_wait"); got != 5*time.Minute {
			t.Errorf("the refusal after a success waits %v, want 5m (count reset)", got)
		}
	})
	inBubble(t, "401_404_401_401", func(t *testing.T) {
		st := newStore()
		b := newGate(t, st).Bind(secret("key-a"))
		for _, step := range []struct {
			err  error
			wait time.Duration
		}{{refused(), 5 * time.Minute}, {okErr(http.StatusNotFound), 0}, {refused(), 30 * time.Minute}, {refused(), 0}} {
			_ = b.Call(t.Context(), callgate.Person, returns(step.err))
			time.Sleep(step.wait)
		}
		if _, found := st.record(t); !found {
			t.Error("401, 404, 401, 401 left the credential enabled")
		}
	})
	inBubble(t, "four_transients_and_ok_do_not_cool", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(secret("key-a"))
		for range 4 {
			_ = b.Call(t.Context(), callgate.Person, returns(transient(httpclient.CauseReset)))
		}
		_ = b.Call(t.Context(), callgate.Person, returns(okErr(http.StatusNotFound)))
		if called, err := ran(t, b, callgate.Background); !called || err != nil {
			t.Errorf("after four transients and an OK error: ran %v, err %v; want no cooldown", called, err)
		}
	})
}

// TestGateRefusalNeverClassified: an attempt Wrap refused sent nothing, so
// its error is the gate's own refusal and never reaches Classify.
func TestGateRefusalNeverClassified(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var classified int
		var mu sync.Mutex
		g, b, rt, u := pooled(t, func(c *callgate.Config) {
			c.Classify = func(err error) callgate.Answer {
				mu.Lock()
				classified++
				mu.Unlock()
				return classify(err)
			}
		})
		_ = sendOn(t, b, rt, "search")
		_ = b.Call(t.Context(), callgate.Person, attempt(rt, "search", limited(callgate.Answer{Pool: "search", RetryAfter: time.Hour})))
		mu.Lock()
		before := classified
		mu.Unlock()
		for range 5 {
			refusal(t, b.Call(t.Context(), callgate.Background, attempt(rt, "search", nil)), callgate.CodeHeld)
		}
		mu.Lock()
		defer mu.Unlock()
		if classified != before {
			t.Errorf("Classify read %d refused attempts, want none", classified-before)
		}
		if s := g.State(); s.Code != callgate.StateHeld {
			t.Errorf("State after refused attempts = %+v, want held, never cooling", s)
		}
		if n := len(u.sends()); n != 2 {
			t.Errorf("the upstream saw %d attempts, want the 2 sent before the hold", n)
		}
	})
}

func TestRecordWriteFailureLeavesMemory(t *testing.T) {
	for name, fault := range map[string]func(*store){
		"put_fails":  func(s *store) { s.fault(&s.putErr, errBusy) },
		"hash_fails": func(s *store) { s.fault(&s.hashErr, errBusy) },
	} {
		inBubble(t, name, func(t *testing.T) {
			st := newStore()
			logs, buf := logTo()
			g := newGate(t, st, logs)
			b := g.Bind(secret("key-a"))
			_ = b.Call(t.Context(), callgate.Person, returns(nil))
			fault(st)
			err := b.Call(t.Context(), callgate.Person, returns(attributedRefused()))
			if e, ok := errors.AsType[*upErr](err); !ok || e.a.Kind != callgate.Refused {
				t.Errorf("the call returned %v, want its own refusal", err)
			}
			if !strings.Contains(buf.String(), "level=ERROR") {
				t.Errorf("no ERROR logged; logs: %q", buf.String())
			}
			if s := g.State(); s.Health == callgate.HealthDisabled {
				t.Errorf("State %+v after a failed record write", s)
			}
			st.fault(&st.putErr, nil)
			st.fault(&st.hashErr, nil)
			if _, found := st.record(t); found {
				t.Error("a record exists after its write failed")
			}
			if called, err := ran(t, b, callgate.Background); !called || err != nil {
				t.Errorf("after the failed write: ran %v, err %v; want memory as it was", called, err)
			}
		})
	}
}

func TestCancelledCallsTeachNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(secret("key-a"))
		for _, fail := range []error{transient(httpclient.CauseReset), transient(httpclient.CauseReset), transient(httpclient.CauseReset), transient(httpclient.CauseReset), transient(httpclient.CauseReset), attributedRefused()} {
			ctx, cancel := context.WithCancel(t.Context())
			err := b.Call(ctx, callgate.Person, func(context.Context) error { cancel(); return fail })
			if !errors.Is(err, context.Canceled) {
				t.Errorf("a call whose caller left returned %v, want context.Canceled", err)
			}
		}
		if called, err := ran(t, b, callgate.Background); !called || err != nil {
			t.Errorf("after cancelled calls: ran %v, err %v; want nothing learned", called, err)
		}
	})
}

func TestCredentialLRU(t *testing.T) {
	inBubble(t, "fifth_evicts_oldest", func(t *testing.T) {
		g := newGate(t, newStore())
		a := g.Bind(secret("key-a"))
		_ = a.Call(t.Context(), callgate.Background, returns(refused()))
		for _, k := range []string{"key-b", "key-c", "key-d", "key-e"} {
			g.Bind(secret(k))
		}
		if called, err := ran(t, a, callgate.Background); !called || err != nil {
			t.Errorf("the least recently used key kept its wait: ran %v, err %v", called, err)
		}
	})
	inBubble(t, "four_kept", func(t *testing.T) {
		g := newGate(t, newStore())
		a := g.Bind(secret("key-a"))
		_ = a.Call(t.Context(), callgate.Background, returns(refused()))
		for _, k := range []string{"key-b", "key-c", "key-d"} {
			g.Bind(secret(k))
		}
		_, err := ran(t, a, callgate.Background)
		refusal(t, err, "upstream_credential_wait")
	})
}

func TestOldCredentialNeverDisablesNewest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newStore()
		g := newGate(t, st)
		old := g.Bind(secret("key-a"))
		for _, wait := range []time.Duration{5 * time.Minute, 30 * time.Minute} {
			_ = old.Call(t.Context(), callgate.Background, returns(refused()))
			time.Sleep(wait)
		}
		newest := g.Bind(secret("key-b"))
		_ = old.Call(t.Context(), callgate.Background, returns(refused()))
		if _, found := st.record(t); found {
			t.Error("a refusal under an old key wrote a record")
		}
		if got := waitOf(t, old.Call(t.Context(), callgate.Person, returns(nil)), "upstream_credential_wait"); got != 30*time.Minute {
			t.Errorf("the old key waits %v, want 30m", got)
		}
		if called, err := ran(t, newest, callgate.Background); !called || err != nil {
			t.Errorf("the newest key: ran %v, err %v", called, err)
		}
		if s := g.State(); s.Health != callgate.HealthOK {
			t.Errorf("State = %+v; an old key's wait changed the newest key's state", s)
		}
	})
}

func TestReleasedBindingRefusesAndIgnores(t *testing.T) {
	inBubble(t, "ignored_answers", func(t *testing.T) {
		g := newGate(t, newStore())
		inFlight := func(err error) {
			b := g.Bind(secret("key-a"))
			_ = b.Call(t.Context(), callgate.Person, func(context.Context) error { b.Release(); return err })
		}
		inFlight(attributedRefused())
		for range 5 {
			inFlight(transient(httpclient.CauseDNS))
		}
		live := g.Bind(secret("key-a"))
		if called, err := ran(t, live, callgate.Background); !called || err != nil {
			t.Errorf("after released refusals and transients: ran %v, err %v", called, err)
		}
		_ = live.Call(t.Context(), callgate.Background, returns(refused()))
		time.Sleep(5 * time.Minute)
		inFlight(nil)
		_ = live.Call(t.Context(), callgate.Background, returns(refused()))
		if got := waitOf(t, live.Call(t.Context(), callgate.Person, returns(nil)), "upstream_credential_wait"); got != 30*time.Minute {
			t.Errorf("a released success reset the count: wait %v, want 30m", got)
		}
	})
	inBubble(t, "limited_learned", func(t *testing.T) {
		g := newGate(t, newStore())
		old := g.Bind(secret("key-a"))
		start := time.Now()
		_ = old.Call(t.Context(), callgate.Person, func(context.Context) error {
			old.Release()
			return limited(callgate.Answer{RetryAfter: 2 * time.Minute})
		})
		_, err := ran(t, g.Bind(secret("key-b")), callgate.Person)
		refusedUntil(t, err, "upstream_held", start.Add(2*time.Minute))
	})
	inBubble(t, "limited_pool_learned", func(t *testing.T) {
		u := &upstream{}
		g := newGate(t, newStore(), func(c *callgate.Config) { c.PoolOf = poolOf })
		rt := g.Wrap(u)
		old := g.Bind(secret("key-a"))
		start := time.Now()
		_ = old.Call(t.Context(), callgate.Person, func(context.Context) error {
			old.Release()
			return limited(callgate.Answer{Pool: "search", RetryAfter: 2 * time.Minute})
		})
		b := g.Bind(secret("key-b"))
		heldOn(t, b, rt, u, "search", start.Add(2*time.Minute))
		runsOn(t, b, rt, u, "download")
	})
}

func TestLimitedNeverCountsTowardDisable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newStore()
		b := newGate(t, st).Bind(secret("key-a"))
		for range 5 {
			_ = b.Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{Status: http.StatusForbidden})))
			time.Sleep(15 * time.Minute)
		}
		if _, found := st.record(t); found {
			t.Error("Limited answers disabled the credential")
		}
		_ = b.Call(t.Context(), callgate.Person, returns(refused()))
		if got := waitOf(t, b.Call(t.Context(), callgate.Person, returns(nil)), "upstream_credential_wait"); got != 5*time.Minute {
			t.Errorf("the first refusal after Limited answers waits %v, want 5m", got)
		}
	})
}

func TestUnknownClassRefused(t *testing.T) {
	b := newGate(t, newStore()).Bind(secret("key-a"))
	if called, err := ran(t, b, callgate.Class(0)); called || err == nil {
		t.Errorf("a call of class 0: ran %v, err %v; want a refusal", called, err)
	}
}

func TestOwnDeadlineIsTransient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(secret("key-a"))
		for range 5 {
			err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
				ctx, cancel := context.WithTimeout(ctx, time.Second)
				defer cancel()
				<-ctx.Done()
				return ctx.Err()
			})
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("a call past its own deadline returned %v", err)
			}
		}
		if s := g.State(); s.Code != callgate.StateUnreachable || !strings.Contains(s.Reason, "timed out") {
			t.Errorf("State = %+v, want unreachable naming the timeout", s)
		}
	})
}

func TestConfigCopiedAtNew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		caps := map[string]time.Duration{"graphql": 20 * time.Second}
		g := newGate(t, newStore(), func(c *callgate.Config) {
			c.PoolOf = poolOf
			c.TimeCap = &callgate.TimeCap{Window: time.Minute, PoolCap: caps}
		})
		caps["graphql"] = time.Hour
		rt := g.Wrap(&upstream{took: 20 * time.Second})
		b := g.Bind(secret("key-a"))
		_ = b.Call(t.Context(), callgate.Background, attempt(rt, "graphql", nil))
		refusal(t, b.Call(t.Context(), callgate.Background, attempt(rt, "graphql", nil)), "upstream_paced")
	})
}
