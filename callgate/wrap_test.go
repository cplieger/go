package callgate_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/errcode"
)

// TestWrapRefusesLeftBinding holds Wrap to refusing every attempt of a call
// whose binding was released, or whose gate left its Set, while fn runs:
// nothing is sent, fn sees the code with its sentinel, the action's outcome
// is OutcomeRefused and the gate's state is unchanged.
func TestWrapRefusesLeftBinding(t *testing.T) {
	type leave struct {
		name string
		code errcode.Code
		err  error
		do   func(s *callgate.Set, b *callgate.Binding)
	}
	for _, l := range []leave{
		{"released", "binding_released", callgate.ErrReleased, func(_ *callgate.Set, b *callgate.Binding) { b.Release() }},
		{"removed", "gate_removed", callgate.ErrRemoved, func(s *callgate.Set, _ *callgate.Binding) { s.Remove("user:1") }},
		{"closed", "gate_removed", callgate.ErrClosed, func(s *callgate.Set, _ *callgate.Binding) { s.Close() }},
	} {
		for _, act := range []bool{false, true} {
			name := l.name + "_call"
			if act {
				name = l.name + "_act"
			}
			inBubble(t, name, func(t *testing.T) {
				var s callgate.Set
				g, b := add(t, &s, newStore(), "user:1", []func(*callgate.Config){writesBy})
				up := &upstream{}
				rt := g.Wrap(up)
				before := g.State()
				fn := func(ctx context.Context) error {
					l.do(&s, b)
					return sendAs(ctx, rt, http.MethodPost, "", "write", nil)
				}
				var err error
				if act {
					res := b.Act(t.Context(), callgate.Person, fn)
					if res.Outcome != callgate.OutcomeRefused {
						t.Errorf("Act outcome = %v, want OutcomeRefused", res.Outcome)
					}
					err = res.Err
				} else {
					err = b.Call(t.Context(), callgate.Person, fn)
				}
				refusal(t, err, l.code)
				if !errors.Is(err, l.err) {
					t.Errorf("err = %v, want it to match %v", err, l.err)
				}
				if n := len(up.sends()); n != 0 {
					t.Errorf("the upstream was sent %d attempts, want 0", n)
				}
				if after := g.State(); after != before {
					t.Errorf("State after the refusal = %+v, want %+v", after, before)
				}
			})
		}
	}
}

// TestAdmissionRefusesLeftBinding holds Call's admission to answering a
// released binding or a gate that left its Set with the same refusal Wrap
// gives, fn never run.
func TestAdmissionRefusesLeftBinding(t *testing.T) {
	inBubble(t, "released", func(t *testing.T) {
		var s callgate.Set
		_, b := add(t, &s, newStore(), "user:1", nil)
		b.Release()
		called, err := ran(t, b, callgate.Person)
		if called {
			t.Error("fn ran on a released binding")
		}
		refusal(t, err, "binding_released")
		if !errors.Is(err, callgate.ErrReleased) {
			t.Errorf("err = %v, want it to match ErrReleased", err)
		}
	})
	inBubble(t, "removed", func(t *testing.T) {
		var s callgate.Set
		g, b := add(t, &s, newStore(), "user:1", nil)
		s.Remove("user:1")
		called, err := ran(t, b, callgate.Person)
		if called {
			t.Error("fn ran on a removed gate")
		}
		refusal(t, err, "gate_removed")
		if !errors.Is(err, callgate.ErrRemoved) {
			t.Errorf("err = %v, want it to match ErrRemoved", err)
		}
		_, err = g.Probe(t.Context(), secret("key-user:1"), func(context.Context) error { return nil })
		refusal(t, err, "gate_removed")
	})
	inBubble(t, "closed", func(t *testing.T) {
		var s callgate.Set
		_, b := add(t, &s, newStore(), "user:1", nil)
		s.Close()
		_, err := ran(t, b, callgate.Person)
		refusal(t, err, "gate_removed")
		if !errors.Is(err, callgate.ErrClosed) {
			t.Errorf("err = %v, want it to match ErrClosed", err)
		}
	})
}
