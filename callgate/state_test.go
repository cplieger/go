package callgate_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/httpclient/v2"
)

func TestStateShowsWorst(t *testing.T) {
	inBubble(t, "cooling_over_wait_and_hold", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(t.Context(), secret("key-a"))
		cool(t, b)
		_ = b.Call(t.Context(), callgate.Person, returns(refused()))
		_, _ = g.Probe(t.Context(), secret("key-draft"), returns(limited(callgate.Answer{RetryAfter: time.Hour})))
		if s := g.State(); s.Code != callgate.StateUnreachable {
			t.Errorf("State = %+v, want unreachable first", s)
		}
	})
	inBubble(t, "wait_over_hold", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(t.Context(), secret("key-a"))
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Person, returns(refused()))
		_, _ = g.Probe(t.Context(), secret("key-draft"), returns(limited(callgate.Answer{RetryAfter: time.Hour})))
		if s := g.State(); s.Code != callgate.StateCredentialWait || !s.Until.Equal(start.Add(5*time.Minute)) {
			t.Errorf("State = %+v, want credential_wait until the wait's end", s)
		}
	})
	inBubble(t, "disabled_over_all", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(t.Context(), secret("key-a"))
		cool(t, b)
		_ = b.Call(t.Context(), callgate.Person, returns(attributedRefused()))
		if s := g.State(); s.Health != callgate.HealthDisabled || s.Code != callgate.StateCredentialDisabled || s.Reason == "" {
			t.Errorf("State = %+v, want disabled credential_disabled with its reason", s)
		}
	})
	inBubble(t, "ok_after_hold_passes", func(t *testing.T) {
		g := newGate(t, newStore())
		_ = g.Bind(t.Context(), secret("key-a")).Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{RetryAfter: time.Minute})))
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
		b := g.Bind(t.Context(), secret("key-a"))
		_ = b.Call(t.Context(), callgate.Person, returns(nil))
		_ = b.Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{RetryAfter: 2 * time.Minute})))
		_, _ = ran(t, b, callgate.Person)
		time.Sleep(2 * time.Minute)
		// The hold's end timer delivers "" from its own goroutine once it
		// has released g.mu, so a call made now could return before it.
		synctest.Wait()
		_ = b.Call(t.Context(), callgate.Person, returns(nil))
		_ = b.Call(t.Context(), callgate.Person, returns(nil))
		mu.Lock()
		defer mu.Unlock()
		if want := []callgate.StateCode{callgate.StateSlowed, ""}; !slices.Equal(got, want) {
			t.Errorf("Observer.State codes = %q, want %q (one per change)", got, want)
		}
	})
}

// TestObserverStateAtUntil: a state that ends because its time passed is a
// change, so the observer hears it at its Until with no call made.
func TestObserverStateAtUntil(t *testing.T) {
	type seen struct {
		code callgate.StateCode
		at   time.Duration
	}
	watch := func(t *testing.T, mods ...func(*callgate.Config)) (*callgate.Gate, func() []seen) {
		t.Helper()
		var (
			mu  sync.Mutex
			got []seen
		)
		start := time.Now()
		g := newGate(t, newStore(), append(mods, func(c *callgate.Config) {
			c.Observer.State = func(_ string, s callgate.State) {
				mu.Lock()
				got = append(got, seen{s.Code, time.Since(start)})
				mu.Unlock()
			}
		})...)
		return g, func() []seen {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(got)
		}
	}
	inBubble(t, "hold_ends", func(t *testing.T) {
		g, got := watch(t)
		_ = g.Bind(t.Context(), secret("key-a")).Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{RetryAfter: time.Minute})))
		time.Sleep(time.Hour)
		if want := []seen{{callgate.StateSlowed, 0}, {"", time.Minute}}; !slices.Equal(got(), want) {
			t.Errorf("Observer.State = %v, want %v", got(), want)
		}
		if s := g.State(); s.Health != callgate.HealthOK {
			t.Errorf("State after the hold = %+v, want ok", s)
		}
	})
	inBubble(t, "cooldown_ends_on_a_running_hold", func(t *testing.T) {
		g, got := watch(t, func(c *callgate.Config) { c.PoolOf = poolOf })
		b := g.Bind(t.Context(), secret("key-a"))
		cool(t, b)
		_ = b.Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{Pool: "search", RetryAfter: 10 * time.Minute})))
		time.Sleep(time.Hour)
		// The search hold changes its pool's row under the cooldown, so it
		// is heard as a second unreachable state.
		want := []seen{{callgate.StateUnreachable, 0}, {callgate.StateUnreachable, 0}, {callgate.StateHeld, time.Minute}, {"", 10 * time.Minute}}
		if !slices.Equal(got(), want) {
			t.Errorf("Observer.State = %v, want %v", got(), want)
		}
	})
	inBubble(t, "credential_wait_ends", func(t *testing.T) {
		g, got := watch(t)
		_ = g.Bind(t.Context(), secret("key-a")).Call(t.Context(), callgate.Person, returns(refused()))
		time.Sleep(time.Hour)
		if want := []seen{{callgate.StateCredentialWait, 0}, {"", 5 * time.Minute}}; !slices.Equal(got(), want) {
			t.Errorf("Observer.State = %v, want %v", got(), want)
		}
	})
	inBubble(t, "time_cap_ends", func(t *testing.T) {
		g, got := watch(t, func(c *callgate.Config) {
			c.TimeCap = &callgate.TimeCap{Window: time.Minute, Cap: 30 * time.Second}
		})
		rt := g.Wrap(&upstream{took: 30 * time.Second})
		_ = g.Bind(t.Context(), secret("key-a")).Call(t.Context(), callgate.Background, attempt(rt, "", nil))
		time.Sleep(time.Hour)
		if want := []seen{{callgate.StatePaced, 30 * time.Second}, {"", 90 * time.Second}}; !slices.Equal(got(), want) {
			t.Errorf("Observer.State = %v, want %v", got(), want)
		}
	})
	inBubble(t, "disabled_has_no_end", func(t *testing.T) {
		g, got := watch(t)
		_ = g.Bind(t.Context(), secret("key-a")).Call(t.Context(), callgate.Person, returns(attributedRefused()))
		time.Sleep(48 * time.Hour)
		if want := []seen{{callgate.StateCredentialDisabled, 0}}; !slices.Equal(got(), want) {
			t.Errorf("Observer.State = %v, want %v", got(), want)
		}
	})
}

// TestObserverMayForget: a state change met while the records lock is held
// reaches the observer after that lock is released, so it may call Forget.
func TestObserverMayForget(t *testing.T) {
	watch := func(t *testing.T, st *store) (*callgate.Gate, func() []error) {
		t.Helper()
		var (
			mu   sync.Mutex
			errs []error
			g    *callgate.Gate
		)
		g = newGate(t, st, func(c *callgate.Config) {
			c.Observer.State = func(string, callgate.State) {
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				defer cancel()
				err := g.Forget(ctx, secret("key-other"))
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		})
		return g, func() []error {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(errs)
		}
	}
	check := func(t *testing.T, errs []error) {
		t.Helper()
		if len(errs) == 0 {
			t.Error("the observer heard no state change")
		}
		for _, err := range errs {
			if err != nil {
				t.Errorf("Forget from the observer: %v", err)
			}
		}
	}
	inBubble(t, "record_read_after_restart", func(t *testing.T) {
		st := newStore()
		disable(t, newGate(t, st).Bind(t.Context(), secret("key-a")))
		g, errs := watch(t, st)
		_, _ = ran(t, g.Bind(t.Context(), secret("key-a")), callgate.Person)
		check(t, errs())
	})
	inBubble(t, "record_write_fails", func(t *testing.T) {
		st := newStore()
		st.fault(&st.putErr, errBusy)
		g, errs := watch(t, st)
		_ = g.Bind(t.Context(), secret("key-a")).Call(t.Context(), callgate.Person, returns(attributedRefused()))
		check(t, errs())
	})
	inBubble(t, "probe_clears_record", func(t *testing.T) {
		g, errs := watch(t, newStore())
		_ = g.Bind(t.Context(), secret("key-a")).Call(t.Context(), callgate.Person, returns(attributedRefused()))
		if _, err := g.Probe(t.Context(), secret("key-a"), returns(nil)); err != nil {
			t.Fatalf("Probe: %v", err)
		}
		check(t, errs())
	})
	inBubble(t, "forget_clears_record", func(t *testing.T) {
		g, errs := watch(t, newStore())
		_ = g.Bind(t.Context(), secret("key-a")).Call(t.Context(), callgate.Person, returns(attributedRefused()))
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		if err := g.Forget(ctx, secret("key-a")); err != nil {
			t.Fatalf("Forget: %v", err)
		}
		check(t, errs())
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
		b := g.Bind(t.Context(), secret("key-a"))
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
			{callgate.Person, "binding_released", 0},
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
		b := g.Bind(t.Context(), secret("key-a"))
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
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		refusedUntil(t, b.Call(t.Context(), callgate.Background, returns(wrapped())), "upstream_reserve", time.Time{})
	})
	inBubble(t, "pool_not_in_budget", func(t *testing.T) {
		b := newGate(t, newStore(), func(c *callgate.Config) {
			c.Budget = func() []callgate.Pool { return []callgate.Pool{{Name: "graphql", Reset: time.Now().Add(time.Hour)}} }
		}).Bind(t.Context(), secret("key-a"))
		refusedUntil(t, b.Call(t.Context(), callgate.Background, returns(wrapped())), "upstream_reserve", time.Time{})
	})
	inBubble(t, "cause_holding_a_sentinel", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		err := b.Call(t.Context(), callgate.Background, returns(errors.Join(deferred, clientErr, callgate.ErrHeld)))
		refusal(t, err, "upstream_reserve")
		if !errors.Is(err, callgate.ErrReserve) || !errors.Is(err, clientErr) || errors.Is(err, callgate.ErrHeld) {
			t.Errorf("err = %v, want it to match ErrReserve and the client's error, never the ErrHeld inside it", err)
		}
		if _, ok := errors.AsType[*upErr](err); !ok {
			t.Errorf("err = %v, want the client's error still found by errors.As", err)
		}
	})
}

// poolRow is the part of a PoolState a test compares.
type poolRow struct {
	until     time.Time
	reset     time.Time
	name      string
	code      callgate.StateCode
	group     string
	remaining int
	limit     int
	reported  bool
}

func rows(s callgate.State) []poolRow {
	var got []poolRow
	for _, p := range s.Pools {
		if (p.Code == "") != (p.Health == callgate.HealthOK) || (p.Code == "") != (p.Reason == "") {
			got = append(got, poolRow{name: "health or reason disagrees with code: " + p.Name + " " + string(p.Health) + " " + p.Reason})
			continue
		}
		got = append(got, poolRow{until: p.Until, reset: p.Reset, name: p.Name, code: p.Code, group: p.Group, remaining: p.Remaining, limit: p.Limit, reported: p.Reported})
	}
	return got
}

func samePools(t *testing.T, s callgate.State, want []poolRow) {
	t.Helper()
	got := rows(s)
	if !slices.EqualFunc(got, want, func(a, b poolRow) bool {
		return a.name == b.name && a.code == b.code && a.group == b.group && a.until.Equal(b.until) && a.reset.Equal(b.reset) && a.remaining == b.remaining && a.limit == b.limit && a.reported == b.reported
	}) {
		t.Errorf("State().Pools =\n%+v\nwant\n%+v", got, want)
	}
}

// TestStateCallsBudgetUnlocked: both State reads call Config.Budget with no
// gate lock held, so a call runs while Budget does.
func TestStateCallsBudgetUnlocked(t *testing.T) {
	for name, read := range map[string]func(*callgate.Gate, *callgate.Binding) callgate.State{
		"gate":    func(g *callgate.Gate, _ *callgate.Binding) callgate.State { return g.State() },
		"binding": func(_ *callgate.Gate, b *callgate.Binding) callgate.State { return b.State() },
	} {
		t.Run(name, func(t *testing.T) {
			var armed atomic.Bool
			entered, release := make(chan struct{}), make(chan struct{})
			g := newGate(t, newStore(), func(c *callgate.Config) {
				c.Budget = func() []callgate.Pool {
					if armed.CompareAndSwap(true, false) {
						close(entered)
						<-release
					}
					return nil
				}
			})
			b := g.Bind(t.Context(), secret("key-x"))
			armed.Store(true)
			readDone := make(chan struct{})
			go func() { read(g, b); close(readDone) }()
			<-entered
			called := make(chan error, 1)
			go func() { called <- b.Call(t.Context(), callgate.Person, returns(nil)) }()
			timedOut := false
			select {
			case err := <-called:
				if err != nil {
					t.Errorf("a call while Budget ran: %v", err)
				}
			case <-time.After(10 * time.Second):
				timedOut = true
				t.Error("a call waited for Budget to return, so State held the gate lock")
			}
			close(release)
			<-readDone
			if timedOut {
				<-called
			}
		})
	}
}

// TestStatePerPool: State reports each pool's figures and hold beside the
// worst state, so a page shows which pool is held and until when.
func TestStatePerPool(t *testing.T) {
	inBubble(t, "two_pools_one_held", func(t *testing.T) {
		reset := time.Now().Add(50 * time.Minute)
		g, b, rt, u := pooled(t, func(c *callgate.Config) {
			c.Budget = func() []callgate.Pool {
				return []callgate.Pool{{Name: "core", Remaining: 4000, Limit: 5000, Reset: reset}}
			}
		})
		samePools(t, g.State(), []poolRow{{name: "core", remaining: 4000, limit: 5000, reset: reset, reported: true}})
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{Pool: "search", RetryAfter: 10 * time.Minute})))
		s := g.State()
		stateIs(t, g, callgate.StateHeld, start.Add(10*time.Minute))
		samePools(t, s, []poolRow{
			{name: "core", remaining: 4000, limit: 5000, reset: reset, reported: true},
			{name: "search", code: callgate.StateHeld, until: start.Add(10 * time.Minute)},
		})
		if i := slices.IndexFunc(s.Pools, func(p callgate.PoolState) bool { return p.Name == "search" }); i < 0 || !strings.Contains(s.Pools[i].Reason, "search") {
			t.Errorf("the held pool's reason does not name it: %+v", s.Pools)
		}
		runsOn(t, b, rt, u, "core")
		time.Sleep(10 * time.Minute)
		samePools(t, g.State(), []poolRow{{name: "core", remaining: 4000, limit: 5000, reset: reset, reported: true}})
	})
	inBubble(t, "service_hold_on_every_pool", func(t *testing.T) {
		g, b, _, _ := pooled(t, func(c *callgate.Config) {
			c.Budget = func() []callgate.Pool { return []callgate.Pool{{Name: "core"}, {Name: "graphql"}} }
		})
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{RetryAfter: 2 * time.Minute})))
		samePools(t, g.State(), []poolRow{
			{name: "core", code: callgate.StateSlowed, until: start.Add(2 * time.Minute), reported: true},
			{name: "graphql", code: callgate.StateSlowed, until: start.Add(2 * time.Minute), reported: true},
		})
	})
	inBubble(t, "group_hold_names_its_group", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		g, b := add(t, &s, st, "user:1", []func(*callgate.Config){func(c *callgate.Config) {
			c.Budget = func() []callgate.Pool { return []callgate.Pool{{Name: "core"}} }
		}}, callgate.InGroup("app:1"))
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Background, returns(groupLimit(callgate.Answer{RetryAfter: 3 * time.Minute})))
		samePools(t, g.State(), []poolRow{{name: "core", code: callgate.StateHeld, group: "app:1", until: start.Add(3 * time.Minute), reported: true}})
	})
	inBubble(t, "pool_at_its_time_cap", func(t *testing.T) {
		g := newGate(t, newStore(), func(c *callgate.Config) {
			c.PoolOf = poolOf
			c.TimeCap = &callgate.TimeCap{Window: time.Minute, PoolCap: map[string]time.Duration{"search": 30 * time.Second}}
		})
		rt := g.Wrap(&upstream{took: 30 * time.Second})
		start := time.Now()
		_ = g.Bind(t.Context(), secret("key-a")).Call(t.Context(), callgate.Background, attempt(rt, "search", nil))
		samePools(t, g.State(), []poolRow{{name: "search", code: callgate.StatePaced, until: start.Add(90 * time.Second)}})
	})
	inBubble(t, "observer_hears_each_pool", func(t *testing.T) {
		var (
			mu  sync.Mutex
			got [][]poolRow
		)
		_, b, _, _ := pooled(t, func(c *callgate.Config) {
			c.Observer.State = func(_ string, s callgate.State) {
				mu.Lock()
				got = append(got, rows(s))
				mu.Unlock()
				if len(s.Pools) > 0 {
					s.Pools[0].Name = "changed by the observer"
				}
			}
		})
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{Pool: "search", RetryAfter: 10 * time.Minute})))
		_ = b.Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{Pool: "core", RetryAfter: 5 * time.Minute})))
		// A success changes no hold, so it publishes nothing, whatever the
		// observer did to the slice it was handed.
		time.Sleep(time.Minute)
		_ = b.Call(t.Context(), callgate.Person, returns(nil))
		time.Sleep(time.Hour)
		search := poolRow{name: "search", code: callgate.StateHeld, until: start.Add(10 * time.Minute)}
		want := [][]poolRow{
			{search},
			{{name: "core", code: callgate.StateHeld, until: start.Add(5 * time.Minute)}, search},
			{search},
			nil,
		}
		mu.Lock()
		defer mu.Unlock()
		if len(got) != len(want) {
			t.Fatalf("Observer.State heard %d states %+v, want %d %+v", len(got), got, len(want), want)
		}
		for i := range want {
			if !slices.EqualFunc(got[i], want[i], func(a, b poolRow) bool { return a.name == b.name && a.code == b.code && a.until.Equal(b.until) }) {
				t.Errorf("state %d pools = %+v, want %+v", i, got[i], want[i])
			}
		}
	})
}
