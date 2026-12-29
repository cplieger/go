package callgate_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/core/masked"
)

func TestReconfigureSpacing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newStore()
		g := newGate(t, st, func(c *callgate.Config) { c.Spacing = 5 * time.Second })
		b := g.Bind(t.Context(), secret("key-a"))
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
			b := g.Bind(t.Context(), secret("key-a"))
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
		b := g.Bind(t.Context(), secret("key-a"))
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
		other := g.Bind(t.Context(), secret("key-b"))
		_ = other.Call(t.Context(), callgate.Person, returns(attributedRefused()))
		if called, err := ran(t, other, callgate.Person); !called || err != nil {
			t.Errorf("a call after Reconfigure: ran %v, err %v; want the new classifier's OK", called, err)
		}
	})
}

// valueStore and valueWrites are stores held by value: two copies holding
// one pointer are one store under ==.
type valueStore struct{ *store }

type valueWrites struct{ *writeStore }

// mapStore and funcStore are stores of types == cannot compare.
type (
	mapStore  map[string]int
	funcStore func()
)

func (mapStore) Disables(context.Context, string) ([]callgate.Record, error) { return nil, nil }
func (mapStore) PutDisable(context.Context, string, callgate.Record) error   { return nil }
func (mapStore) DeleteDisable(context.Context, string, string) error         { return nil }
func (mapStore) Hash(context.Context, masked.Secret) (string, error)         { return "", nil }
func (mapStore) Verify(context.Context, string, masked.Secret) (bool, error) { return false, nil }
func (funcStore) CountSince(context.Context, time.Time) (int, time.Time, error) {
	return 0, time.Time{}, nil
}
func (funcStore) AddWrite(context.Context, time.Time) error    { return nil }
func (funcStore) PruneBefore(context.Context, time.Time) error { return nil }

func TestReconfigureComparesStores(t *testing.T) {
	window := []callgate.WriteWindow{{Limit: 1, Window: time.Hour}}
	writes := func(w callgate.WriteStore) func(*callgate.Config) {
		return func(c *callgate.Config) { c.WriteCap = &callgate.WriteCap{Store: w, Windows: window} }
	}
	t.Run("equal_values_are_one_store", func(t *testing.T) {
		st, ws := newStore(), &writeStore{}
		g, err := callgate.New(config(st, func(c *callgate.Config) { c.Disables = valueStore{st} }, writes(valueWrites{ws})))
		if err != nil {
			t.Fatalf("New with stores held by value: %v", err)
		}
		if err := g.Reconfigure(config(st, func(c *callgate.Config) { c.Disables = valueStore{st} }, writes(valueWrites{ws}))); err != nil {
			t.Errorf("Reconfigure with equal stores: %v", err)
		}
		if err := g.Reconfigure(config(st, func(c *callgate.Config) { c.Disables = valueStore{newStore()} }, writes(valueWrites{ws}))); err == nil || !strings.Contains(err.Error(), "Disables") {
			t.Errorf("Reconfigure with another value store = %v, want a refusal naming Disables", err)
		}
		if err := g.Reconfigure(config(st, func(c *callgate.Config) { c.Disables = valueStore{st} }, writes(valueWrites{&writeStore{}}))); err == nil || !strings.Contains(err.Error(), "WriteCap.Store") {
			t.Errorf("Reconfigure with another value write store = %v, want a refusal naming WriteCap.Store", err)
		}
	})
	for name, mod := range map[string]func(*callgate.Config){
		"disables_map":     func(c *callgate.Config) { c.Disables = mapStore{} },
		"write_store_func": writes(funcStore(func() {})),
	} {
		t.Run(name+"_panics", func(t *testing.T) {
			st := newStore()
			g, err := callgate.New(config(st, mod))
			if err != nil {
				t.Fatalf("New with a store == cannot compare: %v", err)
			}
			defer func() {
				if recover() == nil {
					t.Error("Reconfigure compared a store == cannot compare and did not panic")
				}
			}()
			_ = g.Reconfigure(config(st, mod))
		})
	}
}

// TestReconfigureAddsWriteCap: a gate built with no WriteCap takes the first
// one Reconfigure gives, and from then refuses another store.
func TestReconfigureAddsWriteCap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newStore()
		withCap := func(w *writeStore) func(*callgate.Config) {
			return func(c *callgate.Config) {
				c.WriteCap = &callgate.WriteCap{Store: w, Windows: []callgate.WriteWindow{{Limit: 10, Window: time.Hour}}}
			}
		}
		g := newGate(t, st)
		if err := g.Reconfigure(config(st, withCap(&writeStore{}))); err != nil {
			t.Fatalf("Reconfigure adding a WriteCap: %v", err)
		}
		if err := g.Reconfigure(config(st, withCap(&writeStore{}))); err == nil || !strings.Contains(err.Error(), "WriteCap.Store") {
			t.Errorf("Reconfigure to a second store = %v, want a refusal naming WriteCap.Store", err)
		}
	})
}

func TestReconfigureKeepsWriteStoreAcrossNoCap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st, ws, other := newStore(), &writeStore{}, &writeStore{}
		withCap := func(w *writeStore) func(*callgate.Config) {
			return func(c *callgate.Config) {
				c.WriteCap = &callgate.WriteCap{Store: w, Windows: []callgate.WriteWindow{{Limit: 10, Window: time.Hour}}}
			}
		}
		g := newGate(t, st, withCap(ws))
		if err := g.Reconfigure(config(st)); err != nil {
			t.Fatalf("Reconfigure with no WriteCap: %v", err)
		}
		if err := g.Reconfigure(config(st, withCap(other))); err == nil || !strings.Contains(err.Error(), "WriteCap.Store") {
			t.Errorf("Reconfigure to another store after a step with no WriteCap = %v, want a refusal naming WriteCap.Store", err)
		}
		if err := g.Reconfigure(config(st, withCap(ws))); err != nil {
			t.Errorf("Reconfigure back to the first store: %v", err)
		}
	})
}
