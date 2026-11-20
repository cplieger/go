package callgate_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
)

func TestReconfigureSpacing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newStore()
		g := newGate(t, st, func(c *callgate.Config) { c.Spacing = 5 * time.Second })
		b := g.Bind(secret("key-a"))
		_ = b.Call(t.Context(), callgate.Background, returns(nil))
		if err := g.Reconfigure(config(st, func(c *callgate.Config) { c.Spacing = 20 * time.Second })); err != nil {
			t.Fatalf("Reconfigure: %v", err)
		}
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Background, returns(nil))
		if got := time.Since(start); got != 20*time.Second {
			t.Errorf("the next Background start waited %v, want the new 20s", got)
		}
	})
}

func TestReconfigureRefusesInvalid(t *testing.T) {
	cases := map[string]struct {
		mod   func(*callgate.Config)
		names string
	}{
		"no_classify":      {func(c *callgate.Config) { c.Classify = nil }, "Classify"},
		"bad_window":       {func(c *callgate.Config) { c.WriteCap = &callgate.WriteCap{Store: &writeStore{}} }, "WriteCap"},
		"service_changed":  {func(c *callgate.Config) { c.Service = "sonarr" }, "Service"},
		"disables_changed": {func(c *callgate.Config) { c.Disables = newStore() }, "Disables"},
		"write_store_moved": {func(c *callgate.Config) {
			c.WriteCap = &callgate.WriteCap{Store: &writeStore{}, Windows: []callgate.WriteWindow{{Limit: 1, Window: time.Hour}}}
		}, "WriteCap.Store"},
	}
	for name, tc := range cases {
		inBubble(t, name, func(t *testing.T) {
			st := newStore()
			ws := &writeStore{}
			base := func(c *callgate.Config) {
				c.Spacing = 5 * time.Second
				c.WriteCap = &callgate.WriteCap{Store: ws, Windows: []callgate.WriteWindow{{Limit: 400, Window: time.Hour}}}
			}
			g := newGate(t, st, base)
			b := g.Bind(secret("key-a"))
			_ = b.Call(t.Context(), callgate.Background, returns(nil))
			err := g.Reconfigure(config(st, base, func(c *callgate.Config) { c.Spacing = time.Minute }, tc.mod))
			if err == nil || !strings.Contains(err.Error(), tc.names) {
				t.Errorf("Reconfigure = %v, want a refusal naming %s", err, tc.names)
			}
			start := time.Now()
			_ = b.Call(t.Context(), callgate.Background, returns(nil))
			if got := time.Since(start); got != 5*time.Second {
				t.Errorf("after a refused Reconfigure the next start waited %v, want the old 5s", got)
			}
		})
	}
}

func TestReconfigureLeavesCallInFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newStore()
		g := newGate(t, st)
		b := g.Bind(secret("key-a"))
		release := make(chan struct{})
		var (
			wg      sync.WaitGroup
			flying  error
			flyDone bool
		)
		wg.Go(func() {
			flying = b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
				<-release
				if ctx.Err() != nil {
					return ctx.Err()
				}
				flyDone = true
				return attributedRefused()
			})
		})
		synctest.Wait()
		// The new classifier reads every error as this request's alone.
		ignoreAll := func(c *callgate.Config) {
			c.Classify = func(error) callgate.Answer { return callgate.Answer{Kind: callgate.OK} }
		}
		if err := g.Reconfigure(config(st, ignoreAll)); err != nil {
			t.Fatalf("Reconfigure: %v", err)
		}
		close(release)
		wg.Wait()
		if !flyDone || flying == nil {
			t.Fatalf("the call in flight: done %v, err %v; want it run to its own answer", flyDone, flying)
		}
		if _, found := st.record(t); !found {
			t.Error("the call admitted before Reconfigure was not classified under its own Config")
		}
		other := g.Bind(secret("key-b"))
		_ = other.Call(t.Context(), callgate.Person, returns(attributedRefused()))
		if called, err := ran(t, other, callgate.Person); !called || err != nil {
			t.Errorf("a call after Reconfigure: ran %v, err %v; want the new classifier's OK", called, err)
		}
	})
}
