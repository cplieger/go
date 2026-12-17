package callgate_test

import (
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
)

// TestBindingStateOwnCredential: each binding answers its own credential's
// state, and Gate.State the newest binding's.
func TestBindingStateOwnCredential(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGate(t, newStore())
		old := g.Bind(t.Context(), secret("key-x"))
		replaced := g.Bind(t.Context(), secret("key-y"))
		if err := old.Call(t.Context(), callgate.Person, returns(attributedRefused())); err == nil {
			t.Fatal("key-x's refusal returned nil")
		}
		if s := old.State(); s.Health != callgate.HealthDisabled || s.Code != callgate.StateCredentialDisabled || s.Disable != callgate.DisableRefused || s.Status != http.StatusUnauthorized || s.Reason == "" {
			t.Errorf("key-x's State = %+v, want disabled credential_disabled, DisableRefused, 401, with its reason", s)
		}
		if s := replaced.State(); s.Health != callgate.HealthOK || s.Code != "" {
			t.Errorf("key-y's State = %+v, want ok beside its disabled sibling", s)
		}
		if s := g.State(); s.Health != callgate.HealthOK {
			t.Errorf("Gate.State = %+v, want ok, since it reports the newest credential, key-y", s)
		}

		start := time.Now()
		_ = replaced.Call(t.Context(), callgate.Person, returns(refused()))
		if s := replaced.State(); s.Code != callgate.StateCredentialWait || !s.Until.Equal(start.Add(5*time.Minute)) || s.Status != http.StatusUnauthorized {
			t.Errorf("key-y's State after its refusal = %+v, want credential_wait until the wait's end, status 401", s)
		}
		if gs, bs := g.State(), replaced.State(); !sameState(gs, bs) {
			t.Errorf("Gate.State = %+v, newest binding's State = %+v, want alike", gs, bs)
		}
		if s := old.State(); s.Code != callgate.StateCredentialDisabled {
			t.Errorf("key-x's State after key-y's wait = %+v, want still credential_disabled", s)
		}
	})
}

// TestBindingStateSameCredential: bindings of one credential answer alike,
// a released one included, as the credential learns.
func TestBindingStateSameCredential(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGate(t, newStore())
		released := g.Bind(t.Context(), secret("key-z"))
		live := g.Bind(t.Context(), secret("key-z"))
		released.Release()
		start := time.Now()
		_ = live.Call(t.Context(), callgate.Person, returns(refused()))
		for name, b := range map[string]*callgate.Binding{"released": released, "live": live} {
			if s := b.State(); s.Code != callgate.StateCredentialWait || !s.Until.Equal(start.Add(5*time.Minute)) {
				t.Errorf("%s binding's State = %+v, want key-z's credential_wait until the wait's end", name, s)
			}
		}
	})
}

// TestBindingStateSharesService: the service's holds, cooldown and pools
// show in every binding's State, after the binding's own disable.
func TestBindingStateSharesService(t *testing.T) {
	inBubble(t, "hold_and_pools", func(t *testing.T) {
		g := newGate(t, newStore(), func(c *callgate.Config) {
			c.Budget = func() []callgate.Pool { return []callgate.Pool{{Name: "core", Remaining: 10, Limit: 5000}} }
		})
		old := g.Bind(t.Context(), secret("key-x"))
		replaced := g.Bind(t.Context(), secret("key-y"))
		start := time.Now()
		_ = replaced.Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{RetryAfter: time.Hour})))
		for name, b := range map[string]*callgate.Binding{"key-x": old, "key-y": replaced} {
			s := b.State()
			if s.Code != callgate.StateSlowed || !s.Until.Equal(start.Add(time.Hour)) {
				t.Errorf("%s's State = %+v, want the service's slowed until the hold's end", name, s)
			}
			if len(s.Pools) != 1 || s.Pools[0].Name != "core" || !s.Pools[0].Reported || s.Pools[0].Remaining != 10 || s.Pools[0].Limit != 5000 || s.Pools[0].Code != callgate.StateSlowed {
				t.Errorf("%s's State.Pools = %+v, want Budget's core row, slowed", name, s.Pools)
			}
		}
	})
	inBubble(t, "disable_over_cooldown", func(t *testing.T) {
		g := newGate(t, newStore())
		old := g.Bind(t.Context(), secret("key-x"))
		replaced := g.Bind(t.Context(), secret("key-y"))
		_ = old.Call(t.Context(), callgate.Person, returns(attributedRefused()))
		cool(t, replaced)
		if s := old.State(); s.Code != callgate.StateCredentialDisabled {
			t.Errorf("key-x's State = %+v, want its credential_disabled over the cooldown", s)
		}
		if s := replaced.State(); s.Code != callgate.StateUnreachable {
			t.Errorf("key-y's State = %+v, want the service's unreachable", s)
		}
	})
	inBubble(t, "cooldown_over_wait", func(t *testing.T) {
		g := newGate(t, newStore())
		old := g.Bind(t.Context(), secret("key-x"))
		replaced := g.Bind(t.Context(), secret("key-y"))
		_ = old.Call(t.Context(), callgate.Person, returns(refused()))
		if s := old.State(); s.Code != callgate.StateCredentialWait || s.Reason == "" {
			t.Fatalf("key-x's State after its refusal = %+v, want credential_wait with its reason", s)
		}
		cool(t, replaced)
		if s := old.State(); s.Code != callgate.StateUnreachable {
			t.Errorf("key-x's State = %+v, want unreachable over its wait, in Gate.State's order", s)
		}
		again := g.Bind(t.Context(), secret("key-x"))
		if gs, bs := g.State(), again.State(); !sameState(gs, bs) || gs.Code != callgate.StateUnreachable {
			t.Errorf("Gate.State = %+v with key-x newest, key-x's State = %+v, want both unreachable", gs, bs)
		}
	})
}

// TestBindingStateDroppedRecord: a credential the gate no longer remembers
// answers with no record, and reading it evicts no other credential.
func TestBindingStateDroppedRecord(t *testing.T) {
	inBubble(t, "stored", func(t *testing.T) {
		st := newStore()
		g := newGate(t, st)
		first := g.Bind(t.Context(), secret("key-0"))
		_ = first.Call(t.Context(), callgate.Person, returns(attributedRefused()))
		if _, ok := st.named(service); !ok {
			t.Fatal("key-0's disable was not stored")
		}
		waiting := g.Bind(t.Context(), secret("key-1"))
		_ = waiting.Call(t.Context(), callgate.Person, returns(refused()))
		g.Bind(t.Context(), secret("key-2"))
		g.Bind(t.Context(), secret("key-3"))
		if s := first.State(); s.Code != callgate.StateCredentialDisabled {
			t.Errorf("key-0's State with four credentials remembered = %+v, want credential_disabled", s)
		}
		newest := g.Bind(t.Context(), secret("key-4"))
		if s := first.State(); s.Health != callgate.HealthOK || s.Code != "" {
			t.Errorf("key-0's State once its record was dropped = %+v, want ok", s)
		}
		if s := waiting.State(); s.Code != callgate.StateCredentialWait {
			t.Errorf("key-1's State after key-0's was read = %+v, want its credential_wait kept", s)
		}
		start := time.Now()
		_ = newest.Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{RetryAfter: time.Hour})))
		if s := first.State(); s.Code != callgate.StateSlowed || !s.Until.Equal(start.Add(time.Hour)) {
			t.Errorf("key-0's State during a hold = %+v, want the service's slowed", s)
		}
		called, err := ran(t, first, callgate.Person)
		if called {
			t.Error("key-0's call ran though its stored disable names it")
		}
		refusal(t, err, callgate.CodeCredentialDisabled)
		if s := first.State(); s.Code != callgate.StateCredentialDisabled || s.Disable != callgate.DisableRefused {
			t.Errorf("key-0's State after its call checked the records = %+v, want credential_disabled", s)
		}
	})
	inBubble(t, "unstored", func(t *testing.T) {
		st := newStore()
		st.fault(&st.putErr, errBusy)
		g := newGate(t, st)
		first := g.Bind(t.Context(), secret("key-0"))
		_ = first.Call(t.Context(), callgate.Person, returns(attributedRefused()))
		for _, k := range []string{"key-1", "key-2", "key-3", "key-4"} {
			g.Bind(t.Context(), secret(k))
		}
		if s := first.State(); s.Code != callgate.StateCredentialDisabled || !strings.Contains(s.Reason, "(not stored)") {
			t.Errorf("key-0's State once its credential was dropped = %+v, want credential_disabled, not stored", s)
		}
	})
}
