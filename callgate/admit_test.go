package callgate_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/core/errcode"
)

// hookFed is a Config mod for a gate a client library's attempt hook feeds:
// it sends nothing through Wrap, so it names no Destinations.
func hookFed(c *callgate.Config) { c.Destinations = callgate.Destinations{} }

var (
	read       = callgate.Attempt{Write: false, Known: true}
	knownWrite = callgate.Attempt{Write: true, Known: true}
)

// admitted fails t unless Admit admits a, and returns it.
func admitted(t *testing.T, ctx context.Context, g *callgate.Gate, a callgate.Attempt) *callgate.Admitted {
	t.Helper()
	adm, err := g.Admit(ctx, a)
	if err != nil {
		t.Fatalf("Admit(%+v) = %v, want it admitted", a, err)
	}
	if adm == nil {
		t.Fatalf("Admit(%+v) admitted a nil *Admitted", a)
	}
	return adm
}

// refusedAdmit fails t unless Admit refuses a with code, and returns the
// refusal.
func refusedAdmit(t *testing.T, ctx context.Context, g *callgate.Gate, a callgate.Attempt, code string) *callgate.RefusedError {
	t.Helper()
	adm, err := g.Admit(ctx, a)
	if adm != nil {
		t.Errorf("Admit(%+v) refused with an *Admitted, want nil", a)
	}
	return refusal(t, err, errcode.Code(code))
}

func TestAdmitOpenGate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGate(t, newStore(), hookFed)
		admitted(t, t.Context(), g, read).Done(true, http.StatusOK)
		b := g.Bind(t.Context(), secret("key-a"))
		if err := b.Call(t.Context(), callgate.Background, func(ctx context.Context) error {
			admitted(t, ctx, g, knownWrite).Done(true, http.StatusOK)
			return nil
		}); err != nil {
			t.Errorf("a call admitting its attempt: %v", err)
		}
	})
}

func TestAdmitRefusesLeftGate(t *testing.T) {
	inBubble(t, "binding_released", func(t *testing.T) {
		g := newGate(t, newStore(), hookFed)
		b := g.Bind(t.Context(), secret("key-a"))
		var err error
		_ = b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			b.Release()
			_, err = g.Admit(ctx, read)
			return err
		})
		if re := refusal(t, err, callgate.CodeBindingReleased); !errors.Is(re, callgate.ErrReleased) {
			t.Errorf("err = %v, want it to wrap ErrReleased", re)
		}
	})
	inBubble(t, "gate_removed", func(t *testing.T) {
		var s callgate.Set
		g, err := s.Add("user:1", config(newStore(), hookFed))
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		s.Remove("user:1")
		if re := refusedAdmit(t, t.Context(), g, read, "gate_removed"); !errors.Is(re, callgate.ErrRemoved) {
			t.Errorf("err = %v, want it to wrap ErrRemoved", re)
		}
	})
}

// TestAdmitRefusesHeld: a hold refuses an attempt from the hook the way
// Wrap refuses one, a pool's keyed by Attempt.Pool with no Config.PoolOf.
func TestAdmitRefusesHeld(t *testing.T) {
	inBubble(t, "whole_service", func(t *testing.T) {
		g := newGate(t, newStore(), hookFed)
		b := g.Bind(t.Context(), secret("key-a"))
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			admitted(t, ctx, g, read).Done(true, http.StatusTooManyRequests)
			return limited(callgate.Answer{RetryAfter: time.Minute})
		})
		re := refusedAdmit(t, t.Context(), g, read, "upstream_held")
		if !re.Until.Equal(start.Add(time.Minute)) {
			t.Errorf("upstream_held Until = %v, want %v", re.Until, start.Add(time.Minute))
		}
		time.Sleep(time.Minute)
		admitted(t, t.Context(), g, read).Done(true, http.StatusOK)
	})
	inBubble(t, "pool", func(t *testing.T) {
		g := newGate(t, newStore(), hookFed)
		b := g.Bind(t.Context(), secret("key-a"))
		_ = b.Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{Pool: "search", RetryAfter: time.Minute})))
		refusedAdmit(t, t.Context(), g, callgate.Attempt{Pool: "search", Known: true}, "upstream_held")
		refusedAdmit(t, t.Context(), g, read, "upstream_held")
		admitted(t, t.Context(), g, callgate.Attempt{Pool: "core", Known: true}).Done(true, http.StatusOK)
	})
}

// TestAdmitPoolTimeCap: Done adds the attempt's time to its pool's window
// and a Background attempt on a pool at its cap is refused; a Person one
// and one on another pool are admitted.
func TestAdmitPoolTimeCap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGate(t, newStore(), hookFed, func(c *callgate.Config) {
			c.TimeCap = &callgate.TimeCap{Window: time.Minute, PoolCap: map[string]time.Duration{"graphql": 20 * time.Second}}
		})
		b := g.Bind(t.Context(), secret("key-a"))
		graphql := callgate.Attempt{Pool: "graphql", Known: true}
		start := time.Now()
		var err error
		_ = b.Call(t.Context(), callgate.Background, func(ctx context.Context) error {
			for range 2 {
				adm := admitted(t, ctx, g, graphql)
				time.Sleep(10 * time.Second)
				adm.Done(true, http.StatusOK)
			}
			admitted(t, ctx, g, callgate.Attempt{Pool: "core", Known: true}).Done(true, http.StatusOK)
			_, err = g.Admit(ctx, graphql)
			return err
		})
		// The first attempt ended at 10 s and leaves the window at 70 s.
		refusedUntil(t, err, callgate.CodePaced, start.Add(70*time.Second))
		_ = b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			admitted(t, ctx, g, graphql).Done(true, http.StatusOK)
			return nil
		})
	})
}

// TestAdmittedDone: Done completes its attempt once, a second Done changes
// nothing, and an attempt never dispatched adds no time.
func TestAdmittedDone(t *testing.T) {
	timeCap := func(c *callgate.Config) {
		c.TimeCap = &callgate.TimeCap{Window: time.Minute, PoolCap: map[string]time.Duration{"graphql": 15 * time.Second}}
	}
	graphql := callgate.Attempt{Pool: "graphql", Known: true}
	inBubble(t, "once", func(t *testing.T) {
		g := newGate(t, newStore(), hookFed, timeCap)
		b := g.Bind(t.Context(), secret("key-a"))
		err := b.Call(t.Context(), callgate.Background, func(ctx context.Context) error {
			adm := admitted(t, ctx, g, graphql)
			time.Sleep(10 * time.Second)
			adm.Done(true, http.StatusOK)
			time.Sleep(time.Second)
			adm.Done(true, http.StatusOK)
			_, err := g.Admit(ctx, graphql)
			return err
		})
		if err != nil {
			t.Errorf("an attempt after one 10 s attempt done twice under a 15 s cap: %v; want it admitted", err)
		}
	})
	inBubble(t, "not_dispatched", func(t *testing.T) {
		g := newGate(t, newStore(), hookFed, timeCap)
		b := g.Bind(t.Context(), secret("key-a"))
		err := b.Call(t.Context(), callgate.Background, func(ctx context.Context) error {
			adm := admitted(t, ctx, g, graphql)
			time.Sleep(20 * time.Second)
			adm.Done(false, 0)
			_, err := g.Admit(ctx, graphql)
			return err
		})
		if err != nil {
			t.Errorf("an attempt after a 20 s one never dispatched under a 15 s cap: %v; want it admitted", err)
		}
	})
}

// TestAdmitWriteCap: Admit commits a write the cap counts before it
// answers, refuses one the cap is full for, and counts a write fact it
// does not know.
func TestAdmitWriteCap(t *testing.T) {
	capWrites := func(ws *writeStore) func(*callgate.Config) {
		return func(c *callgate.Config) {
			c.WriteCap = &callgate.WriteCap{Store: ws, Windows: []callgate.WriteWindow{{Limit: 2, Window: time.Hour}}}
		}
	}
	inBubble(t, "counted_before_send", func(t *testing.T) {
		ws := &writeStore{}
		g := newGate(t, newStore(), hookFed, capWrites(ws))
		start := time.Now()
		adm := admitted(t, t.Context(), g, knownWrite)
		if n := len(ws.writes()); n != 1 {
			t.Errorf("writes counted once Admit answered = %d, want 1", n)
		}
		adm.Done(true, http.StatusCreated)
		admitted(t, t.Context(), g, read).Done(true, http.StatusOK)
		if n := len(ws.writes()); n != 1 {
			t.Errorf("writes counted after a read = %d, want 1", n)
		}
		admitted(t, t.Context(), g, callgate.Attempt{}).Done(true, http.StatusOK)
		if n := len(ws.writes()); n != 2 {
			t.Errorf("writes counted after an attempt of unknown write fact = %d, want 2", n)
		}
		refusedUntil(t, func() error { _, err := g.Admit(t.Context(), knownWrite); return err }(), callgate.CodeWriteCapReached, start.Add(time.Hour))
		if n := len(ws.writes()); n != 2 {
			t.Errorf("writes counted after a refused write = %d, want 2", n)
		}
	})
	inBubble(t, "store_unavailable", func(t *testing.T) {
		ws := &writeStore{addErr: errBusy}
		g := newGate(t, newStore(), hookFed, capWrites(ws))
		if re := refusedAdmit(t, t.Context(), g, knownWrite, "store_unavailable"); !errors.Is(re, errBusy) {
			t.Errorf("err = %v, want it to wrap the store's error", re)
		}
	})
}

// TestAdmitInsideAct: inside Act an attempt of unknown write fact is
// refused and logged, and one of known fact is admitted.
func TestAdmitInsideAct(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs, buf := logTo()
		g := newGate(t, newStore(), hookFed, logs)
		b := g.Bind(t.Context(), secret("key-a"))
		var err error
		res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error {
			admitted(t, ctx, g, knownWrite).Done(false, 0)
			_, err = g.Admit(ctx, callgate.Attempt{Write: true})
			return err
		})
		if re := refusal(t, err, callgate.CodeWriteUnclassified); !errors.Is(re, callgate.ErrWriteUnclassified) {
			t.Errorf("err = %v, want it to wrap ErrWriteUnclassified", re)
		}
		if res.Outcome != callgate.OutcomeRefused {
			t.Errorf("Act = %+v, want OutcomeRefused: no write was dispatched", res)
		}
		if !strings.Contains(buf.String(), "level=ERROR") {
			t.Errorf("logs = %q, want the refusal logged at ERROR", buf.String())
		}
		if err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			admitted(t, ctx, g, callgate.Attempt{Write: true}).Done(true, http.StatusOK)
			return nil
		}); err != nil {
			t.Errorf("an attempt of unknown write fact outside Act: %v; want it admitted", err)
		}
	})
}

// TestAdmittedDoneRecordsForAct: Act reads what Done told of each
// dispatched attempt, so a write sent before a refused one may have run.
func TestAdmittedDoneRecordsForAct(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ws := &writeStore{}
		g := newGate(t, newStore(), hookFed, func(c *callgate.Config) {
			c.WriteCap = &callgate.WriteCap{Store: ws, Windows: []callgate.WriteWindow{{Limit: 1, Window: time.Hour}}}
		})
		b := g.Bind(t.Context(), secret("key-a"))
		res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error {
			admitted(t, ctx, g, knownWrite).Done(true, http.StatusOK)
			_, err := g.Admit(ctx, knownWrite)
			return err
		})
		if res.Outcome != callgate.OutcomeUnknown {
			t.Errorf("Act = %+v, want OutcomeUnknown: the first write was dispatched and answered 200", res)
		}
		refusal(t, res.Err, callgate.CodeWriteCapReached)
	})
}

// TestAdmittedDoneNoAnswer: a write dispatched with no answer may have run.
func TestAdmittedDoneNoAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGate(t, newStore(), hookFed)
		b := g.Bind(t.Context(), secret("key-a"))
		res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error {
			admitted(t, ctx, g, knownWrite).Done(true, 0)
			return errors.New("connection reset")
		})
		if res.Outcome != callgate.OutcomeUnknown {
			t.Errorf("Act = %+v, want OutcomeUnknown: the write was dispatched and met no answer", res)
		}
	})
}

// TestAdmittedDoneStatusTeaches: Done itself learns only a limit, but when
// fn ends on a refusal it never saw the answer before, the call learns that
// answer by the status Done was told.
func TestAdmittedDoneStatusTeaches(t *testing.T) {
	// call runs a Person call that dispatches a read answered status, then
	// meets the full write cap.
	call := func(t *testing.T, g *callgate.Gate, b *callgate.Binding, status int) {
		t.Helper()
		_ = b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			admitted(t, ctx, g, read).Done(true, status)
			_, err := g.Admit(ctx, knownWrite)
			return err
		})
	}
	full := func(c *callgate.Config) {
		ws := &writeStore{at: []time.Time{time.Now()}}
		c.WriteCap = &callgate.WriteCap{Store: ws, Windows: []callgate.WriteWindow{{Limit: 1, Window: time.Hour}}}
	}
	inBubble(t, "ok_teaches_nothing", func(t *testing.T) {
		g := newGate(t, newStore(), hookFed, full)
		b := g.Bind(t.Context(), secret("key-a"))
		for range 5 {
			call(t, g, b, http.StatusOK)
		}
		if called, err := ran(t, b, callgate.Background); !called || err != nil {
			t.Errorf("Background after five 200s: ran %v, err %v; want it run", called, err)
		}
	})
	inBubble(t, "retried_status_is_transient", func(t *testing.T) {
		g := newGate(t, newStore(), hookFed, full)
		b := g.Bind(t.Context(), secret("key-a"))
		for range 5 {
			call(t, g, b, http.StatusServiceUnavailable)
		}
		_, err := ran(t, b, callgate.Background)
		refusal(t, err, callgate.CodeCooling)
	})
	inBubble(t, "done_alone_learns_no_transient", func(t *testing.T) {
		g := newGate(t, newStore(), hookFed)
		for range 5 {
			admitted(t, t.Context(), g, read).Done(true, http.StatusServiceUnavailable)
		}
		if called, err := ran(t, g.Bind(t.Context(), secret("key-a")), callgate.Background); !called || err != nil {
			t.Fatalf("Background after five standalone 503s: ran %v, err %v", called, err)
		}
	})
}
