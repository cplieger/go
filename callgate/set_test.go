package callgate_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
)

// add adds key's gate to s over st, its attempts naming their pool, and
// binds a credential.
func add(t *testing.T, s *callgate.Set, st *store, key string, mods []func(*callgate.Config), opts ...callgate.AddOption) (*callgate.Gate, *callgate.Binding) {
	t.Helper()
	cfg := config(st, append([]func(*callgate.Config){func(c *callgate.Config) { c.PoolOf = poolOf }}, mods...)...)
	g, err := s.Add(key, cfg, opts...)
	if err != nil {
		t.Fatalf("Add(%q): %v", key, err)
	}
	if g == nil {
		t.Fatalf("Add(%q) returned a nil gate and no error", key)
	}
	return g, g.Bind(t.Context(), secret("key-"+key))
}

func groupLimit(a callgate.Answer) error {
	a.Scope = callgate.ScopeGroup
	return limited(a)
}

// groupHeld fails t unless every class on b is refused upstream_held until
// until and g reads held by group until then.
func groupHeld(t *testing.T, g *callgate.Gate, b *callgate.Binding, group string, until time.Time) {
	t.Helper()
	for _, c := range []callgate.Class{callgate.Person, callgate.Background, callgate.Held} {
		called, err := ran(t, b, c)
		if called {
			t.Errorf("class %d ran during its group's hold", c)
		}
		refusedUntil(t, err, "upstream_held", until)
	}
	if s := g.State(); s.Health != callgate.HealthDegraded || s.Code != callgate.StateHeld || s.Group != group || !s.Until.Equal(until) || !strings.Contains(s.Reason, group) {
		t.Errorf("State = %+v, want degraded held by group %q until %v, its reason naming the group", s, group, until)
	}
}

func runs(t *testing.T, g *callgate.Gate, b *callgate.Binding) {
	t.Helper()
	if called, err := ran(t, b, callgate.Background); !called || err != nil {
		t.Errorf("a Background call: ran %v, err %v; want it run", called, err)
	}
	if s := g.State(); s.Health != callgate.HealthOK {
		t.Errorf("State = %+v, want ok", s)
	}
}

func TestGroupLimitHoldsItsGroup(t *testing.T) {
	inBubble(t, "group_and_none_outside", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		a, ba := add(t, &s, st, "user:1", nil, callgate.InGroup("app:1"))
		b, bb := add(t, &s, st, "user:2", nil, callgate.InGroup("app:1"))
		c, bc := add(t, &s, st, "broker:1", nil)
		d, bd := add(t, &s, st, "user:3", nil, callgate.InGroup("app:2"))
		start := time.Now()
		_ = ba.Call(t.Context(), callgate.Background, returns(groupLimit(callgate.Answer{Pool: "core", RetryAfter: 2 * time.Minute, Status: http.StatusForbidden})))
		groupHeld(t, a, ba, "app:1", start.Add(2*time.Minute))
		groupHeld(t, b, bb, "app:1", start.Add(2*time.Minute))
		runs(t, c, bc)
		runs(t, d, bd)
		time.Sleep(2 * time.Minute)
		runs(t, a, ba)
		runs(t, b, bb)
	})
	inBubble(t, "stated_reset", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		_, ba := add(t, &s, st, "user:1", nil, callgate.InGroup("app:1"))
		b, bb := add(t, &s, st, "user:2", nil, callgate.InGroup("app:1"))
		reset := time.Now().Add(20 * time.Minute)
		_ = ba.Call(t.Context(), callgate.Background, returns(groupLimit(callgate.Answer{Reset: reset})))
		groupHeld(t, b, bb, "app:1", reset)
	})
	inBubble(t, "held_for_days", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		_, ba := add(t, &s, st, "user:1", nil, callgate.InGroup("app:1"))
		b, bb := add(t, &s, st, "user:2", nil, callgate.InGroup("app:1"))
		start := time.Now()
		_ = ba.Call(t.Context(), callgate.Background, returns(groupLimit(callgate.Answer{RetryAfter: 3 * 24 * time.Hour})))
		groupHeld(t, b, bb, "app:1", start.Add(3*24*time.Hour))
	})
	inBubble(t, "probe_refused", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		_, ba := add(t, &s, st, "user:1", nil, callgate.InGroup("app:1"))
		b, _ := add(t, &s, st, "user:2", nil, callgate.InGroup("app:1"))
		start := time.Now()
		_ = ba.Call(t.Context(), callgate.Background, returns(groupLimit(callgate.Answer{RetryAfter: time.Minute})))
		called := false
		_, err := b.Probe(t.Context(), secret("key-user:2"), func(context.Context) error { called = true; return nil })
		if called {
			t.Error("Probe ran during its group's hold")
		}
		refusedUntil(t, err, "upstream_held", start.Add(time.Minute))
	})
	inBubble(t, "attempts_refused", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		_, ba := add(t, &s, st, "user:1", nil, callgate.InGroup("app:1"))
		b, err := s.Add("user:2", config(st, func(c *callgate.Config) { c.PoolOf = poolOf }), callgate.InGroup("app:1"))
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		bb := b.Bind(t.Context(), secret("key-user:2"))
		u := &upstream{}
		rt := b.Wrap(u)
		release := make(chan struct{})
		got := make(chan error, 1)
		// A call admitted before the hold sends its next attempt after it.
		go func() {
			got <- bb.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
				<-release
				return attempt(rt, "graphql", nil)(ctx)
			})
		}()
		synctest.Wait()
		start := time.Now()
		_ = ba.Call(t.Context(), callgate.Background, returns(groupLimit(callgate.Answer{RetryAfter: time.Minute})))
		close(release)
		refusedUntil(t, <-got, "upstream_held", start.Add(time.Minute))
		if sent := u.sends(); len(sent) != 0 {
			t.Errorf("sent %v during the group's hold", sent)
		}
	})
	inBubble(t, "no_group_holds_its_service", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		c, bc := add(t, &s, st, "broker:1", nil)
		o, bo := add(t, &s, st, "broker:2", nil)
		start := time.Now()
		_ = bc.Call(t.Context(), callgate.Background, returns(groupLimit(callgate.Answer{Pool: "core", RetryAfter: time.Minute})))
		_, err := ran(t, bc, callgate.Person)
		refusedUntil(t, err, "upstream_held", start.Add(time.Minute))
		if st := c.State(); st.Code != callgate.StateSlowed || st.Group != "" || !st.Until.Equal(start.Add(time.Minute)) {
			t.Errorf("State = %+v, want slowed with no group until the answer's end", st)
		}
		runs(t, o, bo)
	})
	inBubble(t, "standalone_gate_holds_its_service", func(t *testing.T) {
		g := newGate(t, newStore(), func(c *callgate.Config) { c.PoolOf = poolOf })
		b := g.Bind(t.Context(), secret("key-a"))
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Background, returns(groupLimit(callgate.Answer{Pool: "core", RetryAfter: time.Minute})))
		stateIs(t, g, callgate.StateSlowed, start.Add(time.Minute))
	})
	inBubble(t, "added_while_held", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		_, ba := add(t, &s, st, "user:1", nil, callgate.InGroup("app:1"))
		start := time.Now()
		_ = ba.Call(t.Context(), callgate.Background, returns(groupLimit(callgate.Answer{RetryAfter: 5 * time.Minute})))
		var (
			mu    sync.Mutex
			heard []callgate.State
		)
		heardNow := func() []callgate.State {
			mu.Lock()
			defer mu.Unlock()
			return append([]callgate.State(nil), heard...)
		}
		e, err := s.Add("user:9", config(st, func(c *callgate.Config) {
			c.Observer.State = func(_ string, s callgate.State) {
				mu.Lock()
				heard = append(heard, s)
				mu.Unlock()
			}
		}), callgate.InGroup("app:1"))
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		if h := heardNow(); len(h) != 1 || h[0].Group != "app:1" || !h[0].Until.Equal(start.Add(5*time.Minute)) {
			t.Errorf("the added gate's observer heard %+v before any Bind, want the group's running hold", h)
		}
		be := e.Bind(t.Context(), secret("key-user:9"))
		groupHeld(t, e, be, "app:1", start.Add(5*time.Minute))
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if h := heardNow(); len(h) != 2 || h[1].Health != callgate.HealthOK {
			t.Errorf("the added gate's observer heard %+v, want the hold's end too", h)
		}
	})
	inBubble(t, "observer_hears_hold_and_end", func(t *testing.T) {
		var (
			s   callgate.Set
			mu  sync.Mutex
			got []callgate.State
		)
		st := newStore()
		_, ba := add(t, &s, st, "user:1", nil, callgate.InGroup("app:1"))
		add(t, &s, st, "user:2", []func(*callgate.Config){func(c *callgate.Config) {
			c.Observer.State = func(_ string, s callgate.State) {
				mu.Lock()
				got = append(got, s)
				mu.Unlock()
			}
		}}, callgate.InGroup("app:1"))
		start := time.Now()
		_ = ba.Call(t.Context(), callgate.Background, returns(groupLimit(callgate.Answer{RetryAfter: 3 * time.Minute})))
		time.Sleep(3 * time.Minute)
		synctest.Wait()
		mu.Lock()
		defer mu.Unlock()
		if len(got) != 2 {
			t.Fatalf("Observer.State heard %+v, want the group's hold and its end", got)
		}
		if h := got[0]; h.Code != callgate.StateHeld || h.Group != "app:1" || !h.Until.Equal(start.Add(3*time.Minute)) {
			t.Errorf("first state %+v, want held by group app:1 until the answer's end", h)
		}
		if e := got[1]; e.Health != callgate.HealthOK || e.Group != "" {
			t.Errorf("second state %+v, want ok", e)
		}
	})
}

func TestGroupBackoff(t *testing.T) {
	// holdOf answers a group limit with no stated end on ba and returns how
	// long bb is then refused for.
	holdOf := func(t *testing.T, ba, bb *callgate.Binding) time.Duration {
		t.Helper()
		_ = ba.Call(t.Context(), callgate.Background, returns(groupLimit(callgate.Answer{Status: http.StatusTooManyRequests})))
		_, err := ran(t, bb, callgate.Person)
		return waitOf(t, err, "upstream_held")
	}
	inBubble(t, "doubles_within_the_hour", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		_, ba := add(t, &s, st, "user:1", nil, callgate.InGroup("app:1"))
		_, bb := add(t, &s, st, "user:2", nil, callgate.InGroup("app:1"))
		for i, want := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute, time.Hour, time.Hour} {
			if got := holdOf(t, ba, bb); got != want {
				t.Errorf("repeat %d held %v, want %v", i+1, got, want)
			}
			time.Sleep(want)
			// A success between repeats keeps the group's step.
			if called, err := ran(t, ba, callgate.Person); !called || err != nil {
				t.Errorf("after repeat %d's hold: ran %v, err %v", i+1, called, err)
			}
		}
	})
	inBubble(t, "resets_after_an_hour", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		_, ba := add(t, &s, st, "user:1", nil, callgate.InGroup("app:1"))
		_, bb := add(t, &s, st, "user:2", nil, callgate.InGroup("app:1"))
		for i, step := range []struct {
			want, quiet time.Duration
		}{
			{time.Minute, 0},
			{2 * time.Minute, 59 * time.Minute},
			{4 * time.Minute, time.Hour},
			{time.Minute, 0},
		} {
			if got := holdOf(t, ba, bb); got != step.want {
				t.Errorf("limit %d held %v, want %v", i+1, got, step.want)
			}
			time.Sleep(step.want + step.quiet)
		}
	})
	inBubble(t, "running_hold_not_stepped", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		_, ba := add(t, &s, st, "user:1", nil, callgate.InGroup("app:1"))
		_, bb := add(t, &s, st, "user:2", nil, callgate.InGroup("app:1"))
		release := make(chan struct{})
		late := blocked(t, bb, callgate.Held, release, groupLimit(callgate.Answer{}))
		synctest.Wait()
		start := time.Now()
		if got := holdOf(t, ba, bb); got != time.Minute {
			t.Errorf("first held %v, want 1m", got)
		}
		time.Sleep(30 * time.Second)
		close(release)
		<-late
		_, err := ran(t, bb, callgate.Person)
		refusedUntil(t, err, "upstream_held", start.Add(time.Minute))
		time.Sleep(30 * time.Second)
		if got := holdOf(t, ba, bb); got != 2*time.Minute {
			t.Errorf("the next fresh hold %v, want 2m: a limit met during a hold is no fresh one", got)
		}
	})
	inBubble(t, "stated_end_keeps_the_step", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		_, ba := add(t, &s, st, "user:1", nil, callgate.InGroup("app:1"))
		_, bb := add(t, &s, st, "user:2", nil, callgate.InGroup("app:1"))
		if got := holdOf(t, ba, bb); got != time.Minute {
			t.Errorf("first held %v, want 1m", got)
		}
		time.Sleep(time.Minute)
		_ = ba.Call(t.Context(), callgate.Background, returns(groupLimit(callgate.Answer{RetryAfter: 30 * time.Second})))
		time.Sleep(30 * time.Second)
		if got := holdOf(t, ba, bb); got != 2*time.Minute {
			t.Errorf("after a stated end held %v, want 2m", got)
		}
	})
}

func TestRemoveKeepsGroupHold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		_, ba := add(t, &s, st, "user:1", nil, callgate.InGroup("app:1"))
		b, bb := add(t, &s, st, "user:2", nil, callgate.InGroup("app:1"))
		start := time.Now()
		_ = ba.Call(t.Context(), callgate.Background, returns(groupLimit(callgate.Answer{RetryAfter: 10 * time.Minute})))
		s.Remove("user:1")
		if g, ok := s.Get("user:1"); ok || g != nil {
			t.Errorf("Get after Remove = %v, %v; want none", g, ok)
		}
		groupHeld(t, b, bb, "app:1", start.Add(10*time.Minute))
		a2, ba2 := add(t, &s, st, "user:1", nil, callgate.InGroup("app:1"))
		groupHeld(t, a2, ba2, "app:1", start.Add(10*time.Minute))
		time.Sleep(10 * time.Minute)
		runs(t, b, bb)
		runs(t, a2, ba2)
	})
}

func TestPrimaryLimitHoldsOneGate(t *testing.T) {
	inBubble(t, "pool", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		one, err := s.Add("user:1", config(st, func(c *callgate.Config) { c.PoolOf = poolOf }), callgate.InGroup("app:1"))
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		two, err := s.Add("user:2", config(st, func(c *callgate.Config) { c.PoolOf = poolOf }), callgate.InGroup("app:1"))
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		b1, b2 := one.Bind(t.Context(), secret("key-1")), two.Bind(t.Context(), secret("key-2"))
		u1, u2 := &upstream{}, &upstream{}
		rt1, rt2 := one.Wrap(u1), two.Wrap(u2)
		reset := time.Now().Add(20 * time.Minute)
		_ = b1.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{Pool: "core", Reset: reset})))
		heldOn(t, b1, rt1, u1, "core", reset)
		runsOn(t, b1, rt1, u1, "graphql")
		runsOn(t, b2, rt2, u2, "core")
		stateIs(t, one, callgate.StateHeld, reset)
		if st := one.State(); st.Group != "" {
			t.Errorf("State = %+v, want the gate's own hold, no group", st)
		}
		if st := two.State(); st.Health != callgate.HealthOK {
			t.Errorf("the other gate's State = %+v, want ok", st)
		}
	})
	inBubble(t, "whole_service", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		one, b1 := add(t, &s, st, "user:1", nil, callgate.InGroup("app:1"))
		two, b2 := add(t, &s, st, "user:2", nil, callgate.InGroup("app:1"))
		start := time.Now()
		_ = b1.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{RetryAfter: time.Minute})))
		stateIs(t, one, callgate.StateSlowed, start.Add(time.Minute))
		runs(t, two, b2)
	})
}

// setWith is a Set holding a gate for each key, so a refusal it answers
// later is the refused value's, never Add's at large.
func setWith(t *testing.T, keys ...string) *callgate.Set {
	t.Helper()
	s := &callgate.Set{}
	for _, key := range keys {
		if _, err := s.Add(key, config(newStore()), callgate.InGroup("app:1")); err != nil {
			t.Fatalf("Add(%q): %v", key, err)
		}
	}
	return s
}

func TestSetAdd(t *testing.T) {
	long := strings.Repeat("k", 128)
	for name, tc := range map[string]struct {
		mod   func(*callgate.Config)
		key   string
		group string
	}{
		"empty_key":       {key: ""},
		"key_uppercase":   {key: "User:1"},
		"key_space":       {key: "user 1"},
		"key_too_long":    {key: long + "k"},
		"group_space":     {key: "user:1", group: "git hub"},
		"group_uppercase": {key: "user:1", group: "App:1"},
		"config_invalid":  {key: "user:1", mod: func(c *callgate.Config) { c.Classify = nil }},
	} {
		t.Run(name, func(t *testing.T) {
			s := setWith(t, "ok:0")
			var opts []callgate.AddOption
			if tc.group != "" {
				opts = append(opts, callgate.InGroup(tc.group))
			}
			mods := []func(*callgate.Config){}
			if tc.mod != nil {
				mods = append(mods, tc.mod)
			}
			g, err := s.Add(tc.key, config(newStore(), mods...), opts...)
			if err == nil || g != nil {
				t.Errorf("Add = %v, %v; want an error and no gate", g, err)
			}
			if g, ok := s.Get(tc.key); ok || g != nil {
				t.Errorf("Get after a refused Add = %v, %v; want none", g, ok)
			}
		})
	}
	t.Run("empty_group", func(t *testing.T) {
		s := setWith(t, "ok:0")
		if _, err := s.Add("user:1", config(newStore()), callgate.InGroup("")); err == nil {
			t.Error("Add with InGroup(\"\") answered no error")
		}
	})
	t.Run("duplicate_key", func(t *testing.T) {
		var s callgate.Set
		first, err := s.Add("user:1", config(newStore()))
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		if g, err := s.Add("user:1", config(newStore())); err == nil || g != nil {
			t.Errorf("a second Add of one key = %v, %v; want an error", g, err)
		}
		if g, ok := s.Get("user:1"); !ok || g != first {
			t.Errorf("Get = %p, %v; want the first gate kept", g, ok)
		}
	})
	t.Run("grammar_accepted", func(t *testing.T) {
		var s callgate.Set
		for _, key := range []string{"user:1", "org/repo:2", "a_b9", "z0", long} {
			g, err := s.Add(key, config(newStore()), callgate.InGroup("app:12/b_2"))
			if err != nil {
				t.Errorf("Add(%q): %v", key, err)
				continue
			}
			if got, ok := s.Get(key); !ok || got != g {
				t.Errorf("Get(%q) = %p, %v; want %p", key, got, ok, g)
			}
		}
		if g, ok := s.Get("missing"); ok || g != nil {
			t.Errorf("Get(missing) = %v, %v; want none", g, ok)
		}
	})
}

func TestSetGatesIsolated(t *testing.T) {
	inBubble(t, "record_per_gate", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		one, b1 := add(t, &s, st, "user:1", nil, callgate.InGroup("app:1"))
		two, b2 := add(t, &s, st, "user:2", nil, callgate.InGroup("app:1"))
		_ = b1.Call(t.Context(), callgate.Person, returns(attributedRefused()))
		if st := one.State(); st.Health != callgate.HealthDisabled {
			t.Errorf("State = %+v, want disabled", st)
		}
		runs(t, two, b2)
		rec, ok := st.named(service + "/user:1")
		if !ok || rec.Fingerprint != "fp:key-user:1" {
			t.Errorf("record = %+v, %v; want user:1's record under its Service and key", rec, ok)
		}
		if _, ok := st.named(service); ok {
			t.Error("a Set gate wrote its record under its Service alone")
		}
	})
	inBubble(t, "record_survives_restart", func(t *testing.T) {
		st := newStore()
		var s callgate.Set
		_, b1 := add(t, &s, st, "user:1", nil)
		_ = b1.Call(t.Context(), callgate.Person, returns(attributedRefused()))
		s.Close()
		var again callgate.Set
		one, b := add(t, &again, st, "user:1", nil)
		_, err := ran(t, b, callgate.Person)
		refusal(t, err, "upstream_credential_disabled")
		if st := one.State(); st.Health != callgate.HealthDisabled {
			t.Errorf("State = %+v, want disabled from the stored record", st)
		}
	})
	inBubble(t, "cooldown_per_gate", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		_, b1 := add(t, &s, st, "user:1", nil, callgate.InGroup("app:1"))
		two, b2 := add(t, &s, st, "user:2", nil, callgate.InGroup("app:1"))
		cool(t, b1)
		if _, err := ran(t, b1, callgate.Background); err == nil {
			t.Error("a Background call ran during its gate's cooldown")
		}
		runs(t, two, b2)
	})
}

// blocked starts a call of class c on b whose fn waits for release, and
// returns its result channel.
func blocked(t *testing.T, b *callgate.Binding, c callgate.Class, release <-chan struct{}, then error) <-chan error {
	t.Helper()
	got := make(chan error, 1)
	go func() {
		got <- b.Call(t.Context(), c, func(context.Context) error {
			<-release
			return then
		})
	}()
	return got
}

// queuedStates holds a State observer in its first delivery, a limit on
// pool a, while limits on pools b and c queue two more, and in its second;
// with remove set, the gate is removed while the second runs. It returns the
// held pools each delivery named, joined in order.
func queuedStates(t *testing.T, remove bool) []string {
	t.Helper()
	var (
		s     callgate.Set
		mu    sync.Mutex
		heard []string
		armed atomic.Bool
	)
	entered := make(chan struct{}, 2)
	release := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
	var released [2]sync.Once
	free := func(i int) { released[i].Do(func() { close(release[i]) }) }
	t.Cleanup(func() { free(0); free(1) })
	_, b := add(t, &s, newStore(), "user:1", []func(*callgate.Config){func(c *callgate.Config) {
		c.Observer.State = func(_ string, st callgate.State) {
			if !armed.Load() {
				return
			}
			var pools []string
			for _, p := range st.Pools {
				if p.Until.After(time.Now()) {
					pools = append(pools, p.Name)
				}
			}
			mu.Lock()
			n := len(heard)
			heard = append(heard, strings.Join(pools, ","))
			mu.Unlock()
			if n < len(release) {
				entered <- struct{}{}
				<-release[n]
			}
		}
	}})
	armed.Store(true)
	limit := func(pool string, d time.Duration) <-chan error {
		got := make(chan error, 1)
		go func() {
			got <- b.Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{Pool: pool, RetryAfter: d})))
		}()
		return got
	}
	first := limit("a", time.Minute)
	<-entered
	<-limit("b", 2*time.Minute)
	<-limit("c", 3*time.Minute)
	free(0)
	<-entered // the second delivery, dequeued with the third
	removed := make(chan struct{})
	if remove {
		go func() {
			s.Remove("user:1")
			close(removed)
		}()
		synctest.Wait()
	}
	free(1)
	if remove {
		<-removed
	}
	<-first
	mu.Lock()
	defer mu.Unlock()
	return slices.Clone(heard)
}

func TestRemove(t *testing.T) {
	inBubble(t, "cancels_waiters", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		g, b := add(t, &s, st, "user:1", []func(*callgate.Config){func(c *callgate.Config) { c.Spacing = time.Minute }})
		if called, err := ran(t, b, callgate.Background); !called || err != nil {
			t.Fatalf("first Background call: ran %v, err %v", called, err)
		}
		release := make(chan struct{})
		running := []<-chan error{blocked(t, b, callgate.Person, release, nil), blocked(t, b, callgate.Person, release, nil)}
		synctest.Wait()
		slotWaiter := blocked(t, b, callgate.Person, release, nil)
		paceWaiter := blocked(t, b, callgate.Background, release, nil)
		synctest.Wait()
		start := time.Now()
		s.Remove("user:1")
		for name, ch := range map[string]<-chan error{"slot": slotWaiter, "spacing": paceWaiter} {
			if err := <-ch; !errors.Is(err, callgate.ErrRemoved) {
				t.Errorf("the %s waiter answered %v, want ErrRemoved", name, err)
			}
		}
		if !time.Now().Equal(start) {
			t.Errorf("the waiters answered after %v, want at once", time.Since(start))
		}
		close(release)
		for i, ch := range running {
			if err := <-ch; err != nil {
				t.Errorf("running call %d answered %v, want it to finish", i, err)
			}
		}
		if called, err := ran(t, b, callgate.Person); called || !errors.Is(err, callgate.ErrRemoved) {
			t.Errorf("a call after Remove: ran %v, err %v; want ErrRemoved", called, err)
		}
		probed := false
		if _, err := g.Probe(t.Context(), secret("key-user:1"), func(context.Context) error { probed = true; return nil }); probed || !errors.Is(err, callgate.ErrRemoved) {
			t.Errorf("Probe after Remove: ran %v, err %v; want ErrRemoved", probed, err)
		}
	})
	inBubble(t, "keeps_its_records", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		_, b := add(t, &s, st, "user:1", nil)
		_ = b.Call(t.Context(), callgate.Person, returns(attributedRefused()))
		s.Remove("user:1")
		if fps := st.fingerprints(service + "/user:1"); !slices.Equal(fps, []string{"fp:key-user:1"}) {
			t.Errorf("records after Remove = %v, want the refused key's kept", fps)
		}
		_, again := add(t, &s, st, "user:1", nil)
		if called, err := ran(t, again, callgate.Person); called {
			t.Error("a removed and added again key sent its refused credential")
		} else {
			refusal(t, err, "upstream_credential_disabled")
		}
	})
	inBubble(t, "silences_observer", func(t *testing.T) {
		var (
			s      callgate.Set
			mu     sync.Mutex
			heard  []string
			remove bool
		)
		note := func(what string) {
			mu.Lock()
			defer mu.Unlock()
			if remove {
				heard = append(heard, what)
			}
		}
		st := newStore()
		_, b := add(t, &s, st, "user:1", []func(*callgate.Config){func(c *callgate.Config) {
			c.Observer.Call = func(string, callgate.Class, string, time.Duration) { note("call") }
			c.Observer.State = func(string, callgate.State) { note("state") }
		}})
		_ = b.Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{Pool: "core", RetryAfter: time.Minute})))
		release := make(chan struct{})
		running := blocked(t, b, callgate.Person, release, limited(callgate.Answer{RetryAfter: 2 * time.Minute}))
		synctest.Wait()
		s.Remove("user:1")
		mu.Lock()
		remove = true
		mu.Unlock()
		close(release)
		<-running
		time.Sleep(3 * time.Minute)
		synctest.Wait()
		mu.Lock()
		defer mu.Unlock()
		if len(heard) != 0 {
			t.Errorf("the observer heard %v after Remove returned, want nothing", heard)
		}
	})
	inBubble(t, "observer_calling_its_gate_while_removed", func(t *testing.T) {
		// A State observer that calls its gate while Remove waits for it: the
		// nested call is not heard, and neither waits for the other.
		var (
			s     callgate.Set
			b     *callgate.Binding
			once  sync.Once
			mu    sync.Mutex
			heard int
		)
		entered, release, nested := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		var released sync.Once
		t.Cleanup(func() { released.Do(func() { close(release) }) })
		st := newStore()
		_, b = add(t, &s, st, "user:1", []func(*callgate.Config){func(c *callgate.Config) {
			c.Observer.Call = func(string, callgate.Class, string, time.Duration) {
				mu.Lock()
				defer mu.Unlock()
				heard++
			}
			c.Observer.State = func(string, callgate.State) {
				once.Do(func() {
					close(entered)
					<-release
					nested <- b.Call(t.Context(), callgate.Person, returns(nil))
				})
			}
		}})
		limiting := make(chan error, 1)
		go func() {
			limiting <- b.Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{Pool: "core", RetryAfter: time.Minute})))
		}()
		<-entered
		removed := make(chan struct{})
		go func() {
			s.Remove("user:1")
			close(removed)
		}()
		synctest.Wait()
		select {
		case <-removed:
			t.Fatal("Remove returned while an observer call was running")
		default:
		}
		released.Do(func() { close(release) })
		<-removed
		<-nested
		<-limiting
		mu.Lock()
		defer mu.Unlock()
		if heard != 0 {
			t.Errorf("Observer.Call heard %d calls made after Remove began, want none", heard)
		}
	})
	inBubble(t, "observer_waiting_on_a_slot_while_removed", func(t *testing.T) {
		// A Call observer whose own call waits for a slot when Remove starts:
		// Remove wakes the waiter before it waits for the observer, so both
		// return while the slots are still held.
		var (
			s    callgate.Set
			b    *callgate.Binding
			once sync.Once
		)
		entered, release, nested := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		var released sync.Once
		t.Cleanup(func() { released.Do(func() { close(release) }) })
		st := newStore()
		_, b = add(t, &s, st, "user:1", []func(*callgate.Config){func(c *callgate.Config) {
			c.Observer.Call = func(string, callgate.Class, string, time.Duration) {
				once.Do(func() {
					close(entered)
					<-release
					nested <- b.Call(t.Context(), callgate.Person, returns(nil))
				})
			}
		}})
		first := make(chan error, 1)
		go func() { first <- b.Call(t.Context(), callgate.Person, returns(nil)) }()
		<-entered
		hold := make(chan struct{})
		running := []<-chan error{blocked(t, b, callgate.Person, hold, nil), blocked(t, b, callgate.Person, hold, nil)}
		synctest.Wait()
		released.Do(func() { close(release) })
		synctest.Wait() // the observer's call now waits for a slot
		select {
		case err := <-nested:
			t.Fatalf("the observer's call answered %v before Remove, want it waiting for a slot", err)
		default:
		}
		removed := make(chan struct{})
		go func() {
			s.Remove("user:1")
			close(removed)
		}()
		synctest.Wait()
		select {
		case err := <-nested:
			if !errors.Is(err, callgate.ErrRemoved) {
				t.Errorf("the observer's call waiting for a slot answered %v, want ErrRemoved", err)
			}
		default:
			t.Fatal("Remove left the observer's call waiting for a slot")
		}
		<-removed
		<-first
		close(hold)
		for _, ch := range running {
			<-ch
		}
	})
	inBubble(t, "dequeued_state_deliveries_while_live", func(t *testing.T) {
		if got, want := queuedStates(t, false), []string{"a", "a,b", "a,b,c"}; !slices.Equal(got, want) {
			t.Errorf("Observer.State heard pools %q, want %q", got, want)
		}
	})
	inBubble(t, "dequeued_state_deliveries_after_removal", func(t *testing.T) {
		// The third delivery, dequeued with the second, is never made once
		// Remove starts while the second runs.
		if got, want := queuedStates(t, true), []string{"a", "a,b"}; !slices.Equal(got, want) {
			t.Errorf("Observer.State heard pools %q, want %q", got, want)
		}
	})
	inBubble(t, "running_refusal_writes_no_record", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		_, b := add(t, &s, st, "user:1", nil)
		release := make(chan struct{})
		running := blocked(t, b, callgate.Person, release, attributedRefused())
		synctest.Wait()
		s.Remove("user:1")
		close(release)
		<-running
		if rec, ok := st.named(service + "/user:1"); ok {
			t.Errorf("a refusal after Remove wrote %+v", rec)
		}
	})
	inBubble(t, "running_group_limit_holds_the_group", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		_, ba := add(t, &s, st, "user:1", nil, callgate.InGroup("app:1"))
		b, bb := add(t, &s, st, "user:2", nil, callgate.InGroup("app:1"))
		release := make(chan struct{})
		running := blocked(t, ba, callgate.Person, release, groupLimit(callgate.Answer{RetryAfter: time.Minute}))
		synctest.Wait()
		s.Remove("user:1")
		start := time.Now()
		close(release)
		<-running
		groupHeld(t, b, bb, "app:1", start.Add(time.Minute))
	})
}

func TestClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		_, b := add(t, &s, st, "user:1", nil)
		_, bd := add(t, &s, st, "user:2", nil)
		_ = bd.Call(t.Context(), callgate.Person, returns(attributedRefused()))
		release := make(chan struct{})
		running := []<-chan error{blocked(t, b, callgate.Person, release, nil), blocked(t, b, callgate.Person, release, nil)}
		synctest.Wait()
		waiter := blocked(t, b, callgate.Person, release, nil)
		synctest.Wait()
		s.Close()
		if err := <-waiter; !errors.Is(err, callgate.ErrClosed) {
			t.Errorf("the slot waiter answered %v, want ErrClosed", err)
		}
		close(release)
		for _, ch := range running {
			<-ch
		}
		if called, err := ran(t, b, callgate.Person); called || !errors.Is(err, callgate.ErrClosed) {
			t.Errorf("a call after Close: ran %v, err %v; want ErrClosed", called, err)
		}
		if _, ok := st.named(service + "/user:2"); !ok {
			t.Error("Close deleted a record, which must outlive the process")
		}
		if g, err := s.Add("user:3", config(st)); !errors.Is(err, callgate.ErrClosed) || g != nil {
			t.Errorf("Add after Close = %v, %v; want ErrClosed", g, err)
		}
		if g, ok := s.Get("user:1"); ok || g != nil {
			t.Errorf("Get after Close = %v, %v; want none", g, ok)
		}
	})
}

// TestClose_stopsEveryGateBeforeItWaitsForObservers: Close stops both gates
// before it waits for their observer calls in progress, waits while either
// runs, and returns once both end.
func TestClose_stopsEveryGateBeforeItWaitsForObservers(t *testing.T) {
	for _, order := range [][2]int{{0, 1}, {1, 0}} {
		inBubble(t, fmt.Sprintf("gate_%d_first", order[0]+1), func(t *testing.T) { closeWaits(t, order) })
	}
}

// closeWaits is TestClose_stopsEveryGateBeforeItWaitsForObservers with the
// observers released in order.
func closeWaits(t *testing.T, order [2]int) {
	t.Helper()
	var s callgate.Set
	st := newStore()
	var (
		gates    [2]*callgate.Gate
		bindings [2]*callgate.Binding
		entered  [2]chan struct{}
		release  [2]chan struct{}
		released [2]sync.Once
	)
	free := func(i int) { released[i].Do(func() { close(release[i]) }) }
	t.Cleanup(func() { free(0); free(1) })
	for i := range gates {
		entered[i], release[i] = make(chan struct{}), make(chan struct{})
		var once sync.Once
		gates[i], bindings[i] = add(t, &s, st, fmt.Sprintf("user:%d", i+1), []func(*callgate.Config){func(c *callgate.Config) {
			c.Observer.Call = func(string, callgate.Class, string, time.Duration) {
				once.Do(func() {
					close(entered[i])
					<-release[i]
				})
			}
		}})
	}
	var calls [2]chan error
	for i, b := range bindings {
		calls[i] = make(chan error, 1)
		go func() { calls[i] <- b.Call(t.Context(), callgate.Person, returns(nil)) }()
		<-entered[i]
	}
	closed := make(chan struct{})
	go func() {
		s.Close()
		close(closed)
	}()
	synctest.Wait()
	for i, g := range gates {
		if adm, err := g.Admit(t.Context(), callgate.Attempt{Known: true}); adm != nil || !errors.Is(err, callgate.ErrClosed) {
			t.Errorf("an attempt on gate %d while Close waits for observers = %v, %v; want ErrClosed", i+1, adm, err)
		}
	}
	for _, i := range order {
		select {
		case <-closed:
			t.Fatalf("Close returned while gate %d's observer was still running", i+1)
		default:
		}
		free(i)
		synctest.Wait()
	}
	select {
	case <-closed:
	default:
		t.Fatal("Close still waits after both observers ended")
	}
	for _, got := range calls {
		<-got
	}
}

// secondary is a limit on the whole gate with no stated end, a secondary
// limit as a GitHub classifier answers it.
func secondary() error {
	return limited(callgate.Answer{Status: http.StatusForbidden})
}

func TestSecondaryHoldsItsGateOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		one, b1 := add(t, &s, st, "installation:1", nil, callgate.InGroup("app:1"))
		two, b2 := add(t, &s, st, "installation:2", nil, callgate.InGroup("app:1"))
		start := time.Now()
		_ = b1.Call(t.Context(), callgate.Background, returns(secondary()))
		_, err := ran(t, b1, callgate.Person)
		refusedUntil(t, err, "upstream_held", start.Add(time.Minute))
		stateIs(t, one, callgate.StateSlowed, start.Add(time.Minute))
		if st := one.State(); st.Group != "" {
			t.Errorf("State = %+v, want the gate's own hold", st)
		}
		runs(t, two, b2)
	})
}

func TestCorroboratedSecondaryHoldsGroup(t *testing.T) {
	inBubble(t, "two_members_inside_a_minute", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		one, b1 := add(t, &s, st, "installation:1", nil, callgate.InGroup("app:1"))
		two, b2 := add(t, &s, st, "installation:2", nil, callgate.InGroup("app:1"))
		three, b3 := add(t, &s, st, "installation:3", nil, callgate.InGroup("app:1"))
		_ = b1.Call(t.Context(), callgate.Background, returns(secondary()))
		time.Sleep(59 * time.Second)
		start := time.Now()
		_ = b2.Call(t.Context(), callgate.Background, returns(secondary()))
		groupHeld(t, three, b3, "app:1", start.Add(time.Minute))
		groupHeld(t, one, b1, "app:1", start.Add(time.Minute))
		groupHeld(t, two, b2, "app:1", start.Add(time.Minute))
	})
	inBubble(t, "a_minute_apart", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		_, b1 := add(t, &s, st, "installation:1", nil, callgate.InGroup("app:1"))
		_, b2 := add(t, &s, st, "installation:2", nil, callgate.InGroup("app:1"))
		three, b3 := add(t, &s, st, "installation:3", nil, callgate.InGroup("app:1"))
		_ = b1.Call(t.Context(), callgate.Background, returns(secondary()))
		time.Sleep(time.Minute)
		_ = b2.Call(t.Context(), callgate.Background, returns(secondary()))
		runs(t, three, b3)
	})
	inBubble(t, "stated_end", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		_, b1 := add(t, &s, st, "installation:1", nil, callgate.InGroup("app:1"))
		_, b2 := add(t, &s, st, "installation:2", nil, callgate.InGroup("app:1"))
		three, b3 := add(t, &s, st, "installation:3", nil, callgate.InGroup("app:1"))
		_ = b1.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{RetryAfter: 2 * time.Minute})))
		time.Sleep(10 * time.Second)
		start := time.Now()
		_ = b2.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{RetryAfter: 5 * time.Minute})))
		groupHeld(t, three, b3, "app:1", start.Add(5*time.Minute))
	})
	inBubble(t, "pool_limits_never_corroborate", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		_, b1 := add(t, &s, st, "installation:1", nil, callgate.InGroup("app:1"))
		_, b2 := add(t, &s, st, "installation:2", nil, callgate.InGroup("app:1"))
		three, b3 := add(t, &s, st, "installation:3", nil, callgate.InGroup("app:1"))
		reset := time.Now().Add(20 * time.Minute)
		_ = b1.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{Pool: "core", Reset: reset})))
		_ = b2.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{Pool: "core", Reset: reset})))
		runs(t, three, b3)
	})
	inBubble(t, "removed_member_never_corroborates", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		_, b1 := add(t, &s, st, "installation:1", nil, callgate.InGroup("app:1"))
		_, b2 := add(t, &s, st, "installation:2", nil, callgate.InGroup("app:1"))
		three, b3 := add(t, &s, st, "installation:3", nil, callgate.InGroup("app:1"))
		_ = b1.Call(t.Context(), callgate.Background, returns(secondary()))
		s.Remove("installation:1")
		_ = b2.Call(t.Context(), callgate.Background, returns(secondary()))
		runs(t, three, b3)
	})
}

func TestBurstCountsOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		_, b1 := add(t, &s, st, "installation:1", nil, callgate.InGroup("app:1"))
		two, b2 := add(t, &s, st, "installation:2", nil, callgate.InGroup("app:1"))
		release := make(chan struct{})
		burst := make([]<-chan error, 3)
		for i := range burst {
			burst[i] = blocked(t, b1, callgate.Held, release, secondary())
		}
		synctest.Wait()
		start := time.Now()
		close(release)
		for _, ch := range burst {
			<-ch
		}
		runs(t, two, b2)
		_, err := ran(t, b1, callgate.Person)
		refusedUntil(t, err, "upstream_held", start.Add(time.Minute))
	})
}

func TestUserGateNeverHeldByAppGroup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		user, bu := add(t, &s, st, "user:7", nil)
		_, b1 := add(t, &s, st, "installation:1", nil, callgate.InGroup("app:1"))
		three, b3 := add(t, &s, st, "installation:3", nil, callgate.InGroup("app:1"))
		_ = bu.Call(t.Context(), callgate.Background, returns(secondary()))
		_ = b1.Call(t.Context(), callgate.Background, returns(secondary()))
		runs(t, three, b3)
		time.Sleep(time.Minute)
		_, b2 := add(t, &s, st, "installation:2", nil, callgate.InGroup("app:1"))
		_ = b1.Call(t.Context(), callgate.Background, returns(secondary()))
		start := time.Now()
		_ = b2.Call(t.Context(), callgate.Background, returns(secondary()))
		groupHeld(t, three, b3, "app:1", start.Add(time.Minute))
		runs(t, user, bu)
	})
}

func TestStatedEndHoldsExactly(t *testing.T) {
	inBubble(t, "gate", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(t.Context(), secret("key-a"))
		for i := range 3 {
			start := time.Now()
			_ = b.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{RetryAfter: 90 * time.Second})))
			_, err := ran(t, b, callgate.Person)
			refusedUntil(t, err, "upstream_held", start.Add(90*time.Second))
			time.Sleep(90*time.Second - time.Nanosecond)
			if _, err := ran(t, b, callgate.Person); err == nil {
				t.Errorf("repeat %d: a call ran before the stated end", i+1)
			}
			time.Sleep(time.Nanosecond)
			if called, err := ran(t, b, callgate.Person); !called || err != nil {
				t.Errorf("repeat %d at the stated end: ran %v, err %v", i+1, called, err)
			}
		}
	})
	inBubble(t, "group", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		_, b1 := add(t, &s, st, "installation:1", nil, callgate.InGroup("app:1"))
		two, b2 := add(t, &s, st, "installation:2", nil, callgate.InGroup("app:1"))
		for i := range 2 {
			reset := time.Now().Add(7 * time.Minute)
			_ = b1.Call(t.Context(), callgate.Background, returns(groupLimit(callgate.Answer{Reset: reset})))
			groupHeld(t, two, b2, "app:1", reset)
			time.Sleep(7 * time.Minute)
			if called, err := ran(t, b2, callgate.Person); !called || err != nil {
				t.Errorf("repeat %d at the stated end: ran %v, err %v", i+1, called, err)
			}
		}
	})
}
