package callgate_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
)

// hold starts a call of class c that holds its slot until the returned
// func is called.
func hold(t *testing.T, ctx context.Context, b *callgate.Binding, c callgate.Class, wg *sync.WaitGroup) func() {
	t.Helper()
	release := make(chan struct{})
	wg.Go(func() {
		_ = b.Call(ctx, c, func(context.Context) error { <-release; return nil })
	})
	synctest.Wait()
	return func() { close(release) }
}

func TestPersonFirstInSlots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		var wg sync.WaitGroup
		free1 := hold(t, t.Context(), b, callgate.Background, &wg)
		free2 := hold(t, t.Context(), b, callgate.Background, &wg)
		var mu sync.Mutex
		var order []string
		for _, w := range []struct {
			name string
			ctx  context.Context
			c    callgate.Class
		}{
			{"background", t.Context(), callgate.Background},
			{"priority", callgate.WithPriority(t.Context()), callgate.Background},
			{"person", t.Context(), callgate.Person},
		} {
			wg.Go(func() {
				_ = b.Call(w.ctx, w.c, func(context.Context) error {
					mu.Lock()
					order = append(order, w.name)
					mu.Unlock()
					return nil
				})
			})
			synctest.Wait()
		}
		if len(order) != 0 {
			t.Fatalf("a call ran past two held slots: %v", order)
		}
		free1()
		synctest.Wait()
		free2()
		wg.Wait()
		if want := []string{"priority", "person", "background"}; !slices.Equal(order, want) {
			t.Errorf("order = %v, want %v (Person order, oldest first, then Background)", order, want)
		}
	})
}

func TestSlotsBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		var inFlight, peak atomic.Int32
		release := make(chan struct{})
		var wg sync.WaitGroup
		for range 5 {
			wg.Go(func() {
				_ = b.Call(t.Context(), callgate.Person, func(context.Context) error {
					n := inFlight.Add(1)
					for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
					}
					<-release
					inFlight.Add(-1)
					return nil
				})
			})
		}
		synctest.Wait()
		close(release)
		wg.Wait()
		if got := peak.Load(); got != 2 {
			t.Errorf("peak in flight = %d, want 2", got)
		}
	})
}

func TestHeldTakesNoSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		var wg sync.WaitGroup
		free1 := hold(t, t.Context(), b, callgate.Person, &wg)
		free2 := hold(t, t.Context(), b, callgate.Person, &wg)
		if called, err := ran(t, b, callgate.Held); !called || err != nil {
			t.Errorf("Held with both slots taken: ran %v, err %v; want it run", called, err)
		}
		free1()
		free2()
		wg.Wait()
	})
}

func TestSlotWaitCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		var wg sync.WaitGroup
		free1 := hold(t, t.Context(), b, callgate.Person, &wg)
		free2 := hold(t, t.Context(), b, callgate.Person, &wg)
		ctx, cancel := context.WithCancel(t.Context())
		var err error
		wg.Go(func() { err = b.Call(ctx, callgate.Person, returns(nil)) })
		synctest.Wait()
		cancel()
		synctest.Wait()
		if !errors.Is(err, context.Canceled) {
			t.Errorf("a waiter whose caller left returned %v", err)
		}
		free1()
		free2()
		wg.Wait()
		// Both slots came back: two calls hold them and a third waits.
		var wg2 sync.WaitGroup
		f1 := hold(t, t.Context(), b, callgate.Person, &wg2)
		f2 := hold(t, t.Context(), b, callgate.Person, &wg2)
		var third atomic.Bool
		wg2.Go(func() {
			_ = b.Call(t.Context(), callgate.Person, func(context.Context) error { third.Store(true); return nil })
		})
		synctest.Wait()
		if third.Load() {
			t.Error("a third call ran: a slot leaked")
		}
		f1()
		f2()
		wg2.Wait()
	})
}

// TestSlotWaitCancelledFirstInLine: the waiter at the head of the queue
// that leaves takes its place with it, so the next freed slot reaches a
// live caller.
func TestSlotWaitCancelledFirstInLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		var wg sync.WaitGroup
		free1 := hold(t, t.Context(), b, callgate.Person, &wg)
		free2 := hold(t, t.Context(), b, callgate.Person, &wg)
		ctx, cancel := context.WithCancel(t.Context())
		wg.Go(func() { _ = b.Call(ctx, callgate.Person, returns(nil)) })
		synctest.Wait()
		var later atomic.Bool
		wg.Go(func() {
			_ = b.Call(t.Context(), callgate.Person, func(context.Context) error { later.Store(true); return nil })
		})
		synctest.Wait()
		cancel()
		synctest.Wait()
		free1()
		synctest.Wait()
		if !later.Load() {
			t.Error("a freed slot went to the waiter that left, not the live one behind it")
		}
		free2()
		wg.Wait()
	})
}

func TestSpacingPacesBackground(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newGate(t, newStore(), func(c *callgate.Config) { c.Spacing = 5 * time.Second }).Bind(t.Context(), secret("key-a"))
		start := time.Now()
		var mu sync.Mutex
		var auto []time.Duration
		var person atomic.Int64
		person.Store(-1)
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				_ = b.Call(t.Context(), callgate.Background, func(context.Context) error {
					mu.Lock()
					auto = append(auto, time.Since(start))
					mu.Unlock()
					return nil
				})
			})
		}
		synctest.Wait()
		wg.Go(func() {
			_ = b.Call(t.Context(), callgate.Person, func(context.Context) error { person.Store(int64(time.Since(start))); return nil })
		})
		wg.Wait()
		slices.Sort(auto)
		if want := []time.Duration{0, 5 * time.Second, 10 * time.Second, 15 * time.Second}; !slices.Equal(auto, want) {
			t.Errorf("Background starts = %v, want %v", auto, want)
		}
		if got := person.Load(); got != 0 {
			t.Errorf("Person started at %v, want undelayed", time.Duration(got))
		}
	})
}

func TestPaceCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newGate(t, newStore(), func(c *callgate.Config) { c.Spacing = time.Minute }).Bind(t.Context(), secret("key-a"))
		_ = b.Call(t.Context(), callgate.Background, returns(nil))
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		called := false
		err := b.Call(ctx, callgate.Background, func(context.Context) error { called = true; return nil })
		if called || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a paced call whose caller left: ran %v, err %v", called, err)
		}
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Background, returns(nil))
		if got := time.Since(start); got != time.Minute-time.Second {
			t.Errorf("the next paced call waited %v, want 59s (the left call's start given back)", got)
		}
	})
}

// TestPaceStartTakenWithSlot: a Background call that waits for a slot past
// its paced start takes its start when it holds the slot, so the next one
// waits Spacing from the call's real start.
func TestPaceStartTakenWithSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newGate(t, newStore(), func(c *callgate.Config) { c.Spacing = 5 * time.Second }).Bind(t.Context(), secret("key-a"))
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Background, returns(nil))
		var wg sync.WaitGroup
		free1 := hold(t, t.Context(), b, callgate.Person, &wg)
		free2 := hold(t, t.Context(), b, callgate.Person, &wg)
		var second time.Duration
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = b.Call(t.Context(), callgate.Background, func(context.Context) error { second = time.Since(start); return nil })
		}()
		time.Sleep(30 * time.Second)
		free1()
		free2()
		wg.Wait()
		<-done
		var third time.Duration
		_ = b.Call(t.Context(), callgate.Background, func(context.Context) error { third = time.Since(start); return nil })
		if second != 30*time.Second || third != 35*time.Second {
			t.Errorf("Background starts at %v then %v, want 30s then 35s (Spacing from the real start)", second, third)
		}
	})
}

// TestPaceStartGivenBackOnRefusal: a Background call refused after its
// paced wait gives its start back, so the next one is not paced from a start
// that never ran.
func TestPaceStartGivenBackOnRefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newGate(t, newStore(), func(c *callgate.Config) { c.Spacing = 10 * time.Minute }).Bind(t.Context(), secret("key-a"))
		_ = b.Call(t.Context(), callgate.Background, returns(nil))
		paced := make(chan error, 1)
		go func() { paced <- b.Call(t.Context(), callgate.Background, returns(nil)) }()
		synctest.Wait()
		time.Sleep(time.Minute)
		_ = b.Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{RetryAfter: 9*time.Minute + 30*time.Second})))
		refusal(t, <-paced, "upstream_held")
		time.Sleep(30 * time.Second)
		start := time.Now()
		if called, err := ran(t, b, callgate.Background); !called || err != nil {
			t.Fatalf("the next Background call: ran %v, err %v", called, err)
		}
		if waited := time.Since(start); waited != 0 {
			t.Errorf("the next Background call waited %v, want none (the refused call's start given back)", waited)
		}
	})
}

// TestPaceFromRealStart: the next Background start is Spacing after the
// last real start, under the Spacing current at that start.
func TestPaceFromRealStart(t *testing.T) {
	inBubble(t, "two_queued_behind_busy_slots", func(t *testing.T) {
		b := newGate(t, newStore(), func(c *callgate.Config) { c.Spacing = 10 * time.Second }).Bind(t.Context(), secret("key-a"))
		start := time.Now()
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() {
				_ = b.Call(t.Context(), callgate.Person, func(context.Context) error { time.Sleep(12 * time.Second); return nil })
			})
		}
		synctest.Wait()
		var mu sync.Mutex
		var starts []time.Duration
		for range 2 {
			wg.Go(func() {
				_ = b.Call(t.Context(), callgate.Background, func(context.Context) error {
					mu.Lock()
					starts = append(starts, time.Since(start))
					mu.Unlock()
					return nil
				})
			})
			synctest.Wait()
		}
		wg.Wait()
		if want := []time.Duration{12 * time.Second, 22 * time.Second}; !slices.Equal(starts, want) {
			t.Errorf("Background starts = %v, want %v (slots free at 12s, Spacing 10s)", starts, want)
		}
	})
	inBubble(t, "queued_in_order", func(t *testing.T) {
		b := newGate(t, newStore(), func(c *callgate.Config) { c.Spacing = 10 * time.Second }).Bind(t.Context(), secret("key-a"))
		start := time.Now()
		var mu sync.Mutex
		var order []int
		var at []time.Duration
		var wg sync.WaitGroup
		for i := range 6 {
			wg.Go(func() {
				_ = b.Call(t.Context(), callgate.Background, func(context.Context) error {
					mu.Lock()
					order, at = append(order, i), append(at, time.Since(start))
					mu.Unlock()
					return nil
				})
			})
			time.Sleep(time.Second)
		}
		wg.Wait()
		if want := []int{0, 1, 2, 3, 4, 5}; !slices.Equal(order, want) {
			t.Errorf("Background calls started in order %v, want %v (arrival order)", order, want)
		}
		if want := []time.Duration{0, 10 * time.Second, 20 * time.Second, 30 * time.Second, 40 * time.Second, 50 * time.Second}; !slices.Equal(at, want) {
			t.Errorf("Background starts = %v, want %v", at, want)
		}
	})
	respaced := func(t *testing.T, from, to time.Duration, waiter bool) time.Duration {
		st := newStore()
		g := newGate(t, st, func(c *callgate.Config) { c.Spacing = from })
		b := g.Bind(t.Context(), secret("key-a"))
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Background, returns(nil))
		var at time.Duration
		next := func() {
			_ = b.Call(t.Context(), callgate.Background, func(context.Context) error { at = time.Since(start); return nil })
		}
		var wg sync.WaitGroup
		time.Sleep(time.Second)
		if waiter {
			wg.Go(next)
		}
		time.Sleep(4 * time.Second)
		if err := g.Reconfigure(config(st, func(c *callgate.Config) { c.Spacing = to })); err != nil {
			t.Fatal(err)
		}
		if !waiter {
			next()
		}
		wg.Wait()
		return at
	}
	for _, tc := range []struct {
		name     string
		from, to time.Duration
		waiter   bool
	}{
		{"raised_with_no_waiter", 10 * time.Second, time.Minute, false},
		{"raised_with_a_waiter", 10 * time.Second, time.Minute, true},
		{"lowered_with_a_waiter", time.Minute, 10 * time.Second, true},
	} {
		inBubble(t, tc.name, func(t *testing.T) {
			if at := respaced(t, tc.from, tc.to, tc.waiter); at != tc.to {
				t.Errorf("after Spacing went from %v to %v at 5s, the next Background start is at %v, want %v", tc.from, tc.to, at, tc.to)
			}
		})
	}
}

// TestStartTakenWhenFnRuns: a Background call's start is the moment its fn
// runs, after a wait for another call's trial, and a start never taken
// wakes the call paced behind it.
func TestStartTakenWhenFnRuns(t *testing.T) {
	inBubble(t, "after_a_trial_wait", func(t *testing.T) {
		b := newGate(t, newStore(), func(c *callgate.Config) { c.Spacing = 65 * time.Second }).Bind(t.Context(), secret("key-a"))
		curveHeld(t, b)
		start := time.Now()
		var mu sync.Mutex
		at := map[string]time.Duration{}
		mark := func(name string) func(context.Context) error {
			return func(context.Context) error {
				mu.Lock()
				at[name] = time.Since(start)
				mu.Unlock()
				return nil
			}
		}
		var wg sync.WaitGroup
		wg.Go(func() { _ = b.Call(t.Context(), callgate.Background, mark("first")) })
		time.Sleep(time.Second)
		wg.Go(func() {
			_ = b.Call(t.Context(), callgate.Person, func(context.Context) error { time.Sleep(9 * time.Second); return nil })
		})
		time.Sleep(time.Second)
		wg.Go(func() { _ = b.Call(t.Context(), callgate.Background, mark("next")) })
		wg.Wait()
		if at["first"] != 10*time.Second || at["next"] != 75*time.Second {
			t.Errorf("Background starts at %v then %v, want 10s (after the trial) then 75s (Spacing from it)", at["first"], at["next"])
		}
	})
	inBubble(t, "released_binding_ahead", func(t *testing.T) {
		g := newGate(t, newStore(), func(c *callgate.Config) { c.Spacing = 65 * time.Second })
		ahead, b := g.Bind(t.Context(), secret("key-a")), g.Bind(t.Context(), secret("key-b"))
		curveHeld(t, b)
		start := time.Now()
		var wg sync.WaitGroup
		var refused error
		wg.Go(func() { refused = ahead.Call(t.Context(), callgate.Background, returns(nil)) })
		time.Sleep(time.Second)
		wg.Go(func() {
			_ = b.Call(t.Context(), callgate.Person, func(context.Context) error { time.Sleep(9 * time.Second); return nil })
		})
		time.Sleep(time.Second)
		var at time.Duration
		wg.Go(func() {
			_ = b.Call(t.Context(), callgate.Background, func(context.Context) error { at = time.Since(start); return nil })
		})
		time.Sleep(4 * time.Second)
		ahead.Release()
		wg.Wait()
		refusal(t, refused, callgate.CodeBindingReleased)
		if at != 10*time.Second {
			t.Errorf("the call behind a released one started at %v, want 10s (when the trial ended)", at)
		}
	})
}

// TestPriorityStartsFirst: WithPriority Background calls start ahead of an
// ordinary one paced for the same start, in their arrival order, across a
// Reconfigure.
func TestPriorityStartsFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newStore()
		g := newGate(t, st, func(c *callgate.Config) { c.Spacing = 10 * time.Second })
		b := g.Bind(t.Context(), secret("key-a"))
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Background, returns(nil))
		var mu sync.Mutex
		var order []string
		var at []time.Duration
		call := func(ctx context.Context, name string) {
			_ = b.Call(ctx, callgate.Background, func(context.Context) error {
				mu.Lock()
				order, at = append(order, name), append(at, time.Since(start))
				mu.Unlock()
				return nil
			})
		}
		var wg sync.WaitGroup
		wg.Go(func() { call(t.Context(), "scan") })
		time.Sleep(time.Second)
		wg.Go(func() { call(callgate.WithPriority(t.Context()), "refresh1") })
		time.Sleep(time.Second)
		wg.Go(func() { call(callgate.WithPriority(t.Context()), "refresh2") })
		time.Sleep(time.Second)
		if err := g.Reconfigure(config(st, func(c *callgate.Config) { c.Spacing = 20 * time.Second })); err != nil {
			t.Fatal(err)
		}
		wg.Wait()
		if want := []string{"refresh1", "refresh2", "scan"}; !slices.Equal(order, want) {
			t.Errorf("Background calls started in order %v, want %v", order, want)
		}
		if want := []time.Duration{20 * time.Second, 40 * time.Second, 60 * time.Second}; !slices.Equal(at, want) {
			t.Errorf("Background starts = %v, want %v", at, want)
		}
	})
}

func TestTimeCap(t *testing.T) {
	timeCap := func(c *callgate.Config) {
		c.PoolOf = poolOf
		c.TimeCap = &callgate.TimeCap{Window: time.Minute, Cap: 30 * time.Second, PoolCap: map[string]time.Duration{"graphql": 20 * time.Second}}
	}
	inBubble(t, "service_cap", func(t *testing.T) {
		u := &upstream{took: 10 * time.Second}
		g := newGate(t, newStore(), timeCap)
		rt := g.Wrap(u)
		older := g.Bind(t.Context(), secret("key-older"))
		b := g.Bind(t.Context(), secret("key-a"))
		start := time.Now()
		for range 3 {
			if err := b.Call(t.Context(), callgate.Background, attempt(rt, "core", nil)); err != nil {
				t.Fatalf("an attempt under the cap: %v", err)
			}
		}
		// The first attempt ended at 10 s and leaves the window at 70 s.
		called, err := ran(t, b, callgate.Background)
		if called {
			t.Error("Background ran at the time cap")
		}
		refusedUntil(t, err, "upstream_paced", start.Add(70*time.Second))
		stateIs(t, g, callgate.StatePaced, start.Add(70*time.Second))
		if s := older.State(); s.Code != callgate.StatePaced || !s.Until.Equal(start.Add(70*time.Second)) {
			t.Errorf("an older binding's State at the time cap = %+v, want the service's paced", s)
		}
		if err := b.Call(t.Context(), callgate.Person, attempt(rt, "core", nil)); err != nil {
			t.Errorf("Person at the time cap: %v; want it sent", err)
		}
		time.Sleep(time.Until(start.Add(100 * time.Second)))
		if called, err := ran(t, b, callgate.Background); !called || err != nil {
			t.Errorf("Background once the window moved on: ran %v, err %v", called, err)
		}
	})
	inBubble(t, "pool_cap", func(t *testing.T) {
		u := &upstream{took: 10 * time.Second}
		g := newGate(t, newStore(), timeCap)
		rt := g.Wrap(u)
		b := g.Bind(t.Context(), secret("key-a"))
		for range 2 {
			if err := b.Call(t.Context(), callgate.Background, attempt(rt, "graphql", nil)); err != nil {
				t.Fatalf("a graphql attempt under its cap: %v", err)
			}
		}
		before := len(u.sends())
		refusal(t, b.Call(t.Context(), callgate.Background, attempt(rt, "graphql", nil)), "upstream_paced")
		if len(u.sends()) != before {
			t.Error("a Background attempt on a pool at its cap was sent")
		}
		if err := b.Call(t.Context(), callgate.Background, attempt(rt, "core", nil)); err != nil {
			t.Errorf("a core attempt beside a capped graphql: %v", err)
		}
		if err := b.Call(t.Context(), callgate.Person, attempt(rt, "graphql", nil)); err != nil {
			t.Errorf("a Person graphql attempt at the pool's cap: %v", err)
		}
	})
	inBubble(t, "body_time_counts", func(t *testing.T) {
		g := newGate(t, newStore(), timeCap)
		rt := g.Wrap(&slowBody{took: 31 * time.Second})
		b := g.Bind(t.Context(), secret("key-a"))
		_ = b.Call(t.Context(), callgate.Background, attempt(rt, "core", nil))
		refusal(t, b.Call(t.Context(), callgate.Background, returns(nil)), "upstream_paced")
	})
	inBubble(t, "body_time_counts_to_its_end", func(t *testing.T) {
		g := newGate(t, newStore(), timeCap)
		rt := g.Wrap(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: &partsBody{parts: []string{"o", "k"}, gap: 31 * time.Second}, Request: r}, nil
		}))
		b := g.Bind(t.Context(), secret("key-a"))
		_ = b.Call(t.Context(), callgate.Background, attempt(rt, "core", nil))
		refusal(t, b.Call(t.Context(), callgate.Background, returns(nil)), "upstream_paced")
	})
	inBubble(t, "at_cap_until_below", func(t *testing.T) {
		// Cap 15 s: after a 10 s and a 15 s attempt the sum is 25 s, and the
		// first leaving drops it to 15 s, still at the cap, so the window
		// frees only when the second leaves.
		u := &upstream{took: 10 * time.Second}
		g := newGate(t, newStore(), func(c *callgate.Config) {
			c.TimeCap = &callgate.TimeCap{Window: time.Minute, Cap: 15 * time.Second}
		})
		rt := g.Wrap(u)
		b := g.Bind(t.Context(), secret("key-a"))
		start := time.Now()
		if err := b.Call(t.Context(), callgate.Background, attempt(rt, "", nil)); err != nil {
			t.Fatalf("the first attempt: %v", err)
		}
		u.mu.Lock()
		u.took = 15 * time.Second
		u.mu.Unlock()
		if err := b.Call(t.Context(), callgate.Background, attempt(rt, "", nil)); err != nil {
			t.Fatalf("the second attempt, under the cap: %v", err)
		}
		refusedUntil(t, b.Call(t.Context(), callgate.Background, returns(nil)), "upstream_paced", start.Add(25*time.Second+time.Minute))
	})
	inBubble(t, "person_attempts_count", func(t *testing.T) {
		g := newGate(t, newStore(), timeCap)
		rt := g.Wrap(&upstream{took: 10 * time.Second})
		b := g.Bind(t.Context(), secret("key-a"))
		for range 3 {
			if err := b.Call(t.Context(), callgate.Person, attempt(rt, "core", nil)); err != nil {
				t.Fatalf("a Person attempt: %v", err)
			}
		}
		refusal(t, b.Call(t.Context(), callgate.Background, returns(nil)), "upstream_paced")
	})
}

// TestHeldOutsidePacing: a long poll the upstream holds open is spaced by
// nothing the gate counts, so neither the spacing nor the time cap delays it.
func TestHeldOutsidePacing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGate(t, newStore(), func(c *callgate.Config) {
			c.Spacing = time.Minute
			c.TimeCap = &callgate.TimeCap{Window: time.Minute, Cap: 30 * time.Second}
		})
		rt := g.Wrap(&upstream{took: 31 * time.Second})
		b := g.Bind(t.Context(), secret("key-a"))
		_ = b.Call(t.Context(), callgate.Background, attempt(rt, "", nil))
		refusal(t, b.Call(t.Context(), callgate.Background, returns(nil)), callgate.CodePaced)
		start := time.Now()
		if called, err := ran(t, b, callgate.Held); !called || err != nil {
			t.Errorf("Held at the time cap: ran %v, err %v; want it run", called, err)
		}
		if waited := time.Since(start); waited != 0 {
			t.Errorf("Held waited %v behind the spacing, want none", waited)
		}
	})
}

// partsBody delivers its parts one Read each, waiting gap before every part
// after the first.
type partsBody struct {
	parts []string
	gap   time.Duration
	read  int
}

func (p *partsBody) Read(b []byte) (int, error) {
	if p.read == len(p.parts) {
		return 0, io.EOF
	}
	if p.read > 0 {
		time.Sleep(p.gap)
	}
	p.read++
	return copy(b, p.parts[p.read-1]), nil
}

func (*partsBody) Close() error { return nil }
