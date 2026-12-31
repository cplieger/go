package callgate_test

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
)

// refusedWith is a Refused answer carrying status.
func refusedWith(status int) error {
	return &upErr{msg: "refused", a: callgate.Answer{Kind: callgate.Refused, Status: status}}
}

// TestDisableReasonString pins each reason's value and name, which a
// DisableStore and a log field keep.
func TestDisableReasonString(t *testing.T) {
	for _, tc := range []struct {
		name string
		r    callgate.DisableReason
		n    int
	}{
		{"DisableReason(0)", 0, 0},
		{"DisableReason(1)", 1, 1},
		{"repeated", callgate.DisableRepeated, 2},
		{"DisableReason(9)", 9, 9},
	} {
		if got := tc.r.String(); got != tc.name || int(tc.r) != tc.n {
			t.Errorf("DisableReason %d String = %q, want %d %q", int(tc.r), got, tc.n, tc.name)
		}
	}
}

// TestDisableCause: each path that turns a credential off records its
// reason and the status of the answer that did it, and State carries both.
func TestDisableCause(t *testing.T) {
	for _, tc := range []struct {
		refuse func(t *testing.T, b *callgate.Binding)
		name   string
		text   string
		reason callgate.DisableReason
		status int
	}{
		{name: "repeated", reason: callgate.DisableRepeated, status: http.StatusForbidden, text: "the credential was refused 3 times: answered 403", refuse: func(t *testing.T, b *callgate.Binding) {
			for _, status := range []int{http.StatusUnauthorized, http.StatusUnauthorized, http.StatusForbidden} {
				_ = b.Call(t.Context(), callgate.Background, returns(refusedWith(status)))
				time.Sleep(time.Hour)
			}
		}},
		{name: "no_status", reason: callgate.DisableRepeated, status: 0, text: "the credential was refused 3 times", refuse: func(t *testing.T, b *callgate.Binding) {
			callgate.LastTry(b)
			_ = b.Call(t.Context(), callgate.Person, returns(refusedWith(0)))
		}},
	} {
		inBubble(t, tc.name, func(t *testing.T) {
			st := newStore()
			g := newGate(t, st)
			tc.refuse(t, g.Bind(t.Context(), secret("key-a")))
			if rec, _ := st.record(t); rec.Reason != tc.reason || rec.Status != tc.status {
				t.Errorf("record = %+v, want Reason %v and Status %d", rec, tc.reason, tc.status)
			}
			if s := g.State(); s.Code != callgate.StateCredentialDisabled || s.Disable != tc.reason || s.Status != tc.status || s.Reason != tc.text {
				t.Errorf("State = %+v, want credential_disabled with Disable %v, Status %d and Reason %q", s, tc.reason, tc.status, tc.text)
			}
		})
	}
	inBubble(t, "not_stored", func(t *testing.T) {
		st := newStore()
		g, _ := refuseUnsaved(t, st, &st.putErr)
		want := "the credential was refused 3 times: answered 401 (not stored)"
		if s := g.State(); s.Disable != callgate.DisableRepeated || s.Status != http.StatusUnauthorized || s.Reason != want {
			t.Errorf("State = %+v, want Disable repeated, Status 401 and Reason %q", s, want)
		}
	})
}

// TestRefusedSideBySide: calls that are under way together and are all refused count as one
// refusal, whenever they end, so the two waits come in any case.
func TestRefusedSideBySide(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(t.Context(), secret("key-a"))
		together := func() {
			var all sync.WaitGroup
			for i := range 2 {
				all.Go(func() {
					_ = b.Call(t.Context(), callgate.Person, func(context.Context) error {
						time.Sleep(time.Duration(i+1) * 10 * time.Second)
						return refusedWith(http.StatusUnauthorized)
					})
				})
			}
			all.Wait()
		}
		for n, wait := range []time.Duration{5 * time.Minute, 30 * time.Minute} {
			start := time.Now()
			together()
			s := g.State()
			if s.Code != callgate.StateCredentialWait || s.Until.Sub(start) != 10*time.Second+wait {
				t.Fatalf("round %d: State = %+v, want a wait of %v from the first refusal", n+1, s, wait)
			}
			time.Sleep(time.Until(s.Until))
		}
		together()
		if s := g.State(); s.Code != callgate.StateCredentialDisabled {
			t.Errorf("round 3: State = %+v, want credential_disabled", s)
		}
	})
}

// TestLateRefusal: a refusal of a call that began before a wait ended, or before a passed
// connection test or Forget, counts for nothing when it arrives after it.
func TestLateRefusal(t *testing.T) {
	late := func(t *testing.T, g *callgate.Gate, b *callgate.Binding, meanwhile func()) callgate.State {
		t.Helper()
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = b.Call(t.Context(), callgate.Person, func(context.Context) error {
				time.Sleep(6 * time.Minute)
				return refusedWith(http.StatusUnauthorized)
			})
		}()
		synctest.Wait()
		meanwhile()
		<-done
		return g.State()
	}
	inBubble(t, "after_the_wait", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(t.Context(), secret("key-a"))
		s := late(t, g, b, func() { _ = b.Call(t.Context(), callgate.Person, returns(refusedWith(http.StatusUnauthorized))) })
		if s.Code != "" {
			t.Errorf("State = %+v, want none of a second refusal", s)
		}
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Person, returns(refusedWith(http.StatusUnauthorized)))
		if s := g.State(); s.Until.Sub(start) != 30*time.Minute {
			t.Errorf("State after the next refusal = %+v, want the second wait, 30 minutes", s)
		}
	})
	inBubble(t, "after_a_passed_test", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(t.Context(), secret("key-a"))
		s := late(t, g, b, func() {
			time.Sleep(time.Second)
			if _, err := g.Probe(t.Context(), secret("key-a"), returns(nil)); err != nil {
				t.Fatalf("Probe: %v", err)
			}
		})
		if s.Code != "" {
			t.Errorf("State = %+v, want ok: the key was tested good after that call began", s)
		}
	})
	inBubble(t, "after_Forget", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(t.Context(), secret("key-a"))
		s := late(t, g, b, func() {
			time.Sleep(time.Second)
			if err := g.Forget(t.Context(), secret("key-a")); err != nil {
				t.Fatalf("Forget: %v", err)
			}
		})
		if s.Code != "" {
			t.Errorf("State = %+v, want ok", s)
		}
	})
}

// TestDisableIsLogged: one line at ERROR when the credential goes off, none for the waits
// before it nor for a gate that reads the record later.
func TestDisableIsLogged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var buf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&buf, nil))
		st := newStore()
		logs := func(c *callgate.Config) { c.Logger = logger }
		b := newGate(t, st, logs).Bind(t.Context(), secret("key-a"))
		for range 2 {
			_ = b.Call(t.Context(), callgate.Person, returns(refusedWith(http.StatusForbidden)))
			time.Sleep(time.Hour)
		}
		if buf.Len() != 0 {
			t.Errorf("after two refusals the log has %q, want nothing", buf.String())
		}
		_ = b.Call(t.Context(), callgate.Person, returns(refusedWith(http.StatusForbidden)))
		_ = b.Call(t.Context(), callgate.Person, returns(nil))
		newGate(t, st, logs).Bind(t.Context(), secret("key-a"))
		got := buf.String()
		if strings.Count(got, "\n") != 1 || !strings.Contains(got, "level=ERROR msg=callgate.credential.disabled gate=") || !strings.Contains(got, "status=403") {
			t.Errorf("log = %q, want one ERROR line with the status", got)
		}
		if strings.Contains(got, "key-a") {
			t.Errorf("log = %q, names the key", got)
		}
	})
}

// TestDisableCauseSurvivesRestart: a gate built over the same store reads
// the record's reason and status back at Bind.
func TestDisableCauseSurvivesRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newStore()
		before := newGate(t, st)
		b := before.Bind(t.Context(), secret("key-a"))
		for _, status := range []int{http.StatusUnauthorized, http.StatusUnauthorized, http.StatusForbidden} {
			_ = b.Call(t.Context(), callgate.Background, returns(refusedWith(status)))
			time.Sleep(time.Hour)
		}
		after := newGate(t, st)
		after.Bind(t.Context(), secret("key-a"))
		want := "the credential was refused 3 times: answered 403"
		if s := after.State(); s.Code != callgate.StateCredentialDisabled || s.Disable != callgate.DisableRepeated || s.Status != http.StatusForbidden || s.Reason != want {
			t.Errorf("State after a restart = %+v, want credential_disabled, Disable repeated, Status 403 and Reason %q", s, want)
		}
	})
}

// TestStoredReasonOutsideSet: a stored record whose Reason is 0 or outside
// the constants still disables its credential, and State words it plainly.
func TestStoredReasonOutsideSet(t *testing.T) {
	for _, tc := range []struct {
		name   string
		text   string
		reason callgate.DisableReason
		status int
	}{
		{name: "zero", reason: 0, status: 0, text: "the credential was disabled"},
		{name: "unknown", reason: 9, status: http.StatusUnauthorized, text: "the credential was disabled: answered 401"},
	} {
		inBubble(t, tc.name, func(t *testing.T) {
			st := newStore()
			st.recs[service] = []callgate.Record{{At: time.Now(), Fingerprint: "fp:key-a", Reason: tc.reason, Status: tc.status}}
			g := newGate(t, st)
			g.Bind(t.Context(), secret("key-a"))
			if s := g.State(); s.Code != callgate.StateCredentialDisabled || s.Disable != tc.reason || s.Status != tc.status || s.Reason != tc.text {
				t.Errorf("State = %+v, want credential_disabled with Disable %v, Status %d and Reason %q", s, tc.reason, tc.status, tc.text)
			}
		})
	}
}

// TestStateStatusOutsideDisable: a credential's wait carries the status of
// the refusal that started it, and no other state carries a status or a
// disable reason.
func TestStateStatusOutsideDisable(t *testing.T) {
	inBubble(t, "credential_wait", func(t *testing.T) {
		g := newGate(t, newStore())
		_ = g.Bind(t.Context(), secret("key-a")).Call(t.Context(), callgate.Person, returns(refusedWith(http.StatusForbidden)))
		if s := g.State(); s.Code != callgate.StateCredentialWait || s.Status != http.StatusForbidden || s.Disable != 0 {
			t.Errorf("State = %+v, want credential_wait with Status 403 and no Disable", s)
		}
		time.Sleep(5 * time.Minute)
		if s := g.State(); s.Code != "" || s.Status != 0 || s.Disable != 0 {
			t.Errorf("State after the wait = %+v, want ok with no Status or Disable", s)
		}
	})
	inBubble(t, "credential_wait_no_status", func(t *testing.T) {
		g := newGate(t, newStore())
		_ = g.Bind(t.Context(), secret("key-a")).Call(t.Context(), callgate.Person, returns(refusedWith(0)))
		if s := g.State(); s.Code != callgate.StateCredentialWait || s.Status != 0 {
			t.Errorf("State = %+v, want credential_wait with Status 0", s)
		}
	})
	inBubble(t, "unreachable", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(t.Context(), secret("key-a"))
		for range 5 {
			_ = b.Call(t.Context(), callgate.Person, returns(answer(callgate.Answer{Kind: callgate.Transient, Status: http.StatusServiceUnavailable})))
		}
		if s := g.State(); s.Code != callgate.StateUnreachable || s.Status != 0 || s.Disable != 0 {
			t.Errorf("State = %+v, want unreachable with no Status or Disable", s)
		}
	})
}

// TestObserverHearsDisableCause: the observer hears a wait's status, then
// the disable that follows with its reason and new status.
func TestObserverHearsDisableCause(t *testing.T) {
	type seen struct {
		code    callgate.StateCode
		disable callgate.DisableReason
		status  int
	}
	synctest.Test(t, func(t *testing.T) {
		var (
			mu  sync.Mutex
			got []seen
		)
		g := newGate(t, newStore(), func(c *callgate.Config) {
			c.Observer.State = func(_ string, s callgate.State) {
				mu.Lock()
				defer mu.Unlock()
				got = append(got, seen{s.Code, s.Disable, s.Status})
			}
		})
		b := g.Bind(t.Context(), secret("key-a"))
		_ = b.Call(t.Context(), callgate.Person, returns(refusedWith(http.StatusUnauthorized)))
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		_ = b.Call(t.Context(), callgate.Person, returns(refusedWith(http.StatusForbidden)))
		time.Sleep(30 * time.Minute)
		synctest.Wait()
		_ = b.Call(t.Context(), callgate.Person, returns(refusedWith(http.StatusForbidden)))
		mu.Lock()
		defer mu.Unlock()
		want := []seen{
			{callgate.StateCredentialWait, 0, http.StatusUnauthorized},
			{"", 0, 0},
			{callgate.StateCredentialWait, 0, http.StatusForbidden},
			{"", 0, 0},
			{callgate.StateCredentialDisabled, callgate.DisableRepeated, http.StatusForbidden},
		}
		if !slices.Equal(got, want) {
			t.Errorf("Observer.State = %v, want %v", got, want)
		}
	})
}
