package callgate_test

import (
	"context"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
)

// observed records every state an Observer is handed.
type observed struct {
	codes []callgate.StateCode
	mu    sync.Mutex
}

func (o *observed) observe(c *callgate.Config) {
	c.Observer.State = func(_ string, s callgate.State) {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.codes = append(o.codes, s.Code)
	}
}

func (o *observed) got() []callgate.StateCode {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.codes)
}

// TestBindReportsStoredDisable: a gate built after a restart reports a
// credential's stored disable from its Bind, before any call, and hands the
// observer that state.
func TestBindReportsStoredDisable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newStore()
		st.recs[service] = []callgate.Record{{At: time.Now(), Fingerprint: "fp:key-x", Reason: callgate.DisableRepeated, Status: http.StatusUnauthorized}}
		var obs observed
		g := newGate(t, st, obs.observe)
		g.Bind(t.Context(), secret("key-x"))
		if s := g.State(); s.Code != callgate.StateCredentialDisabled || s.Health != callgate.HealthDisabled {
			t.Errorf("State after Bind = %+v, want credential_disabled before any call", s)
		}
		if got, want := obs.got(), []callgate.StateCode{callgate.StateCredentialDisabled}; !slices.Equal(got, want) {
			t.Errorf("Observer.State codes after Bind = %q, want %q", got, want)
		}
	})
}

// TestBindStoreReadFails: a store that cannot be read at Bind leaves the
// state alone and logs once, and the first call checks again, refused with
// the busy wait until the store reads.
func TestBindStoreReadFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newStore()
		st.fault(&st.readErr, errBusy)
		logs, buf := logTo()
		var obs observed
		g := newGate(t, st, logs, obs.observe)
		b := g.Bind(t.Context(), secret("key-x"))
		if s := g.State(); s.Health != callgate.HealthOK {
			t.Errorf("State after a failed Bind check = %+v, want ok", s)
		}
		if got := obs.got(); len(got) != 0 {
			t.Errorf("Observer.State codes after a failed Bind check = %q, want none", got)
		}
		if n := strings.Count(buf.String(), "level=ERROR"); n != 1 || !strings.Contains(buf.String(), "msg=callgate.record.read_failed ") || !strings.Contains(buf.String(), " step=read ") {
			t.Errorf("logs after a failed Bind check = %q, want one ERROR line naming the unread records", buf.String())
		}
		called, err := ran(t, b, callgate.Person)
		if called {
			t.Error("the first call ran while the store could not be read")
		}
		if wait := waitOf(t, err, callgate.CodeCredentialWait); wait != 5*time.Second {
			t.Errorf("first call's wait = %v, want 5s", wait)
		}
		st.fault(&st.readErr, nil)
		runsNow(t, b, "a call once the store reads")
	})
}

// TestBindCanceledContext: a ctx that ended before Bind checks the records is
// a failed check: the state stays, one line is logged, and the first call
// checks again.
func TestBindCanceledContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newStore()
		st.recs[service] = []callgate.Record{{At: time.Now(), Fingerprint: "fp:key-x", Reason: callgate.DisableRepeated, Status: http.StatusUnauthorized}}
		logs, buf := logTo()
		g := newGate(t, st, logs)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		b := g.Bind(ctx, secret("key-x"))
		if s := g.State(); s.Health != callgate.HealthOK {
			t.Errorf("State after Bind with an ended ctx = %+v, want ok, since nothing was checked", s)
		}
		if got := buf.String(); strings.Count(got, "level=ERROR") != 1 || !strings.Contains(got, `err_class="context canceled"`) {
			t.Errorf("logs after Bind with an ended ctx = %q, want one ERROR line of class context canceled", got)
		}
		called, err := ran(t, b, callgate.Person)
		if called {
			t.Error("the first call ran a credential with a stored disable")
		}
		refusal(t, err, callgate.CodeCredentialDisabled)
		if s := g.State(); s.Code != callgate.StateCredentialDisabled {
			t.Errorf("State after the first call = %+v, want credential_disabled", s)
		}
	})
}

// TestBindReplacedCredential: binding a replacement checks only its own
// records, so it reads ok beside a disabled sibling, and a late refusal on
// the old binding stores only the old credential's fingerprint.
func TestBindReplacedCredential(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newStore()
		g := newGate(t, st)
		old := g.Bind(t.Context(), secret("key-x"))
		callgate.LastTry(old)
		answer := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			done <- old.Call(t.Context(), callgate.Person, func(context.Context) error {
				<-answer
				return refused()
			})
		}()
		synctest.Wait()
		replaced := g.Bind(t.Context(), secret("key-y"))
		close(answer)
		if err := <-done; err == nil {
			t.Fatal("key-x's late refusal returned nil")
		}
		if got, want := st.fingerprints(service), []string{"fp:key-x"}; !slices.Equal(got, want) {
			t.Errorf("stored fingerprints after key-x's late refusal = %q, want %q", got, want)
		}
		if s := g.State(); s.Health != callgate.HealthOK {
			t.Errorf("State after key-x's late refusal = %+v, want ok, since it reports key-y", s)
		}
		runsNow(t, replaced, "key-y after key-x's late refusal")

		restarted := newGate(t, st)
		restarted.Bind(t.Context(), secret("key-x"))
		if s := restarted.State(); s.Code != callgate.StateCredentialDisabled {
			t.Errorf("State after a restart's Bind of key-x = %+v, want credential_disabled", s)
		}
		y := restarted.Bind(t.Context(), secret("key-y"))
		if s := restarted.State(); s.Health != callgate.HealthOK {
			t.Errorf("State after a restart's Bind of key-y = %+v, want ok", s)
		}
		runsNow(t, y, "key-y after the restart")
		if got, want := st.fingerprints(service), []string{"fp:key-x"}; !slices.Equal(got, want) {
			t.Errorf("stored fingerprints after the restart = %q, want %q", got, want)
		}
	})
}

// TestBindStartsNoGoroutine: Bind's record check runs on the caller's
// goroutine, whether it passes, fails on the store or meets an ended ctx.
func TestBindStartsNoGoroutine(t *testing.T) {
	st := newStore()
	st.recs[service] = []callgate.Record{{At: time.Now(), Fingerprint: "fp:key-x", Reason: callgate.DisableRepeated, Status: http.StatusUnauthorized}}
	failing := newStore()
	failing.fault(&failing.readErr, errBusy)
	logs, _ := logTo()
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	before := runtime.NumGoroutine()
	for range 50 {
		newGate(t, st).Bind(t.Context(), secret("key-x"))
		newGate(t, st).Bind(t.Context(), secret("key-y"))
		newGate(t, failing, logs).Bind(t.Context(), secret("key-x"))
		newGate(t, st, logs).Bind(ended, secret("key-x"))
	}
	if after := runtime.NumGoroutine(); after > before {
		t.Errorf("goroutines after 200 Binds = %d, want at most %d", after, before)
	}
}

// TestBindStoredDisabledReplacement: binding a stored-disabled replacement
// while the current credential is disabled never hands the observer an ok
// state between the two disables.
func TestBindStoredDisabledReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newStore()
		st.recs[service] = []callgate.Record{
			{At: time.Now(), Fingerprint: "fp:key-x", Reason: callgate.DisableRepeated, Status: http.StatusUnauthorized},
			{At: time.Now(), Fingerprint: "fp:key-y", Reason: callgate.DisableRepeated, Status: http.StatusUnauthorized},
		}
		var obs observed
		g := newGate(t, st, obs.observe)
		g.Bind(t.Context(), secret("key-x"))
		g.Bind(t.Context(), secret("key-y"))
		for _, c := range obs.got() {
			if c != callgate.StateCredentialDisabled {
				t.Errorf("Observer.State codes = %q, want credential_disabled alone", obs.got())
				break
			}
		}
		if s := g.State(); s.Code != callgate.StateCredentialDisabled {
			t.Errorf("State after binding key-y = %+v, want credential_disabled", s)
		}
	})
}

// TestBindRemovedGate: Bind on a gate out of its Set reads no records and
// logs nothing, and the binding's calls answer gate_removed.
func TestBindRemovedGate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		logs, buf := logTo()
		g, _ := add(t, &s, st, "user:1", []func(*callgate.Config){logs})
		st.fault(&st.readErr, errBusy)
		s.Remove("user:1")
		b := g.Bind(t.Context(), secret("key-z"))
		if got := buf.String(); strings.Contains(got, "level=ERROR") {
			t.Errorf("logs after Bind on a removed gate = %q, want no ERROR line", got)
		}
		called, err := ran(t, b, callgate.Person)
		if called {
			t.Error("a call ran on a removed gate")
		}
		refusal(t, err, callgate.CodeGateRemoved)
	})
}

// TestReleasedUncheckedBinding: a released binding whose records could not
// be read answers binding_released, not the store's wait.
func TestReleasedUncheckedBinding(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newStore()
		st.fault(&st.readErr, errBusy)
		logs, _ := logTo()
		b := newGate(t, st, logs).Bind(t.Context(), secret("key-x"))
		b.Release()
		called, err := ran(t, b, callgate.Person)
		if called {
			t.Error("a call ran on a released binding")
		}
		refusal(t, err, callgate.CodeBindingReleased)
	})
}
