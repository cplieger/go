package callgate_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/masked"
)

// warnLine is the first WARN line of logs holding want, empty when none.
func warnLine(logs, want string) string {
	for line := range strings.Lines(logs) {
		if strings.Contains(line, "level=WARN") && strings.Contains(line, want) {
			return line
		}
	}
	return ""
}

// refuseIn binds credential on g, sees one success and lets the third refusal in
// a row disable it.
func refuseIn(t *testing.T, g *callgate.Gate, credential string) *callgate.Binding {
	t.Helper()
	b := g.Bind(t.Context(), secret(credential))
	_ = b.Call(t.Context(), callgate.Person, returns(nil))
	_ = b.Call(t.Context(), callgate.Person, third(b))
	return b
}

// refusedNow fails t unless a call on b is refused credential_disabled.
func refusedNow(t *testing.T, b *callgate.Binding, what string) {
	t.Helper()
	called, err := ran(t, b, callgate.Person)
	if called {
		t.Errorf("%s ran", what)
		return
	}
	refusal(t, err, "upstream_credential_disabled")
}

// runsNow fails t unless a call on b runs.
func runsNow(t *testing.T, b *callgate.Binding, what string) {
	t.Helper()
	if called, err := ran(t, b, callgate.Person); !called || err != nil {
		t.Errorf("%s: ran %v, err %v; want it run", what, called, err)
	}
}

// TestRecordsPerCredential: a refusal belongs to its credential, so a gate
// keeps one record per refused credential, a sibling never clears it, and
// only a passing Probe of that credential or Forget does.
func TestRecordsPerCredential(t *testing.T) {
	inBubble(t, "two_tokens_forget_one", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		g, err := s.Add("user:1", config(st))
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		a := refuseIn(t, g, "tok-a")
		b := refuseIn(t, g, "tok-b")
		refusedNow(t, a, "tok-a")
		refusedNow(t, b, "tok-b")
		if fps := st.fingerprints(service + "/user:1"); !slices.Equal(fps, []string{"fp:tok-a", "fp:tok-b"}) {
			t.Fatalf("records = %v, want one per refused token", fps)
		}
		if err := s.Forget(t.Context(), "user:1", secret("tok-a")); err != nil {
			t.Fatalf("Forget: %v", err)
		}
		runsNow(t, a, "tok-a after Forget")
		refusedNow(t, b, "tok-b after Forget of tok-a")
		if fps := st.fingerprints(service + "/user:1"); !slices.Equal(fps, []string{"fp:tok-b"}) {
			t.Errorf("records after Forget = %v, want tok-b's only", fps)
		}
	})
	inBubble(t, "forget_ends_the_wait", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(t.Context(), secret("tok-a"))
		other := g.Bind(t.Context(), secret("tok-b"))
		_ = b.Call(t.Context(), callgate.Person, returns(refused()))
		_ = other.Call(t.Context(), callgate.Person, returns(refused()))
		if err := g.Forget(t.Context(), secret("tok-a")); err != nil {
			t.Fatalf("Forget: %v", err)
		}
		if s := b.State(); s.Health != callgate.HealthOK || s.Status != 0 {
			t.Errorf("State after Forget = %+v, want ok", s)
		}
		_, err := ran(t, other, callgate.Person)
		if wait := waitOf(t, err, callgate.CodeCredentialWait); wait != 5*time.Minute {
			t.Errorf("tok-b's wait after Forget of tok-a = %v, want its own 5m", wait)
		}
		_ = b.Call(t.Context(), callgate.Person, returns(refused()))
		_, err = ran(t, b, callgate.Person)
		if wait := waitOf(t, err, callgate.CodeCredentialWait); wait != 5*time.Minute {
			t.Errorf("wait after a new refusal = %v, want the first one, 5m", wait)
		}
	})
	inBubble(t, "new_token_keeps_old_record", func(t *testing.T) {
		st := newStore()
		g := newGate(t, st)
		a := refuseIn(t, g, "tok-a")
		next := g.Bind(t.Context(), secret("tok-b"))
		runsNow(t, next, "the new token")
		if s := g.State(); s.Health != callgate.HealthOK {
			t.Errorf("State = %+v, want the newest token's: ok", s)
		}
		refusedNow(t, a, "the old token once a new one ran")
		if fps := st.fingerprints(service); !slices.Equal(fps, []string{"fp:tok-a"}) {
			t.Errorf("records = %v, want tok-a's kept", fps)
		}
	})
	inBubble(t, "forget_without_record", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		g, err := s.Add("user:1", config(st))
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		a := refuseIn(t, g, "tok-a")
		if err := s.Forget(t.Context(), "user:1", secret("tok-x")); err != nil {
			t.Errorf("Forget of a credential with no record = %v, want nil", err)
		}
		refusedNow(t, a, "tok-a after Forget of another token")
		if fps := st.fingerprints(service + "/user:1"); !slices.Equal(fps, []string{"fp:tok-a"}) {
			t.Errorf("records = %v, want tok-a's untouched", fps)
		}
	})
	inBubble(t, "remove_then_add_keeps_both", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		g, err := s.Add("user:1", config(st))
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		refuseIn(t, g, "tok-a")
		refuseIn(t, g, "tok-b")
		s.Remove("user:1")
		again, err := s.Add("user:1", config(st))
		if err != nil {
			t.Fatalf("Add again: %v", err)
		}
		refusedNow(t, again.Bind(t.Context(), secret("tok-a")), "tok-a after Remove and Add")
		refusedNow(t, again.Bind(t.Context(), secret("tok-b")), "tok-b after Remove and Add")
		if fps := st.fingerprints(service + "/user:1"); !slices.Equal(fps, []string{"fp:tok-a", "fp:tok-b"}) {
			t.Errorf("records = %v, want both kept", fps)
		}
	})
	inBubble(t, "second_refusal_during_save", func(t *testing.T) {
		var logs bytes.Buffer
		st := newStore()
		bs := &blockingPut{store: st, entered: make(chan struct{}, 1), release: make(chan struct{})}
		g := newGate(t, st, func(c *callgate.Config) { c.Disables, c.Logger = bs, slog.New(slog.NewTextHandler(&logs, nil)) })
		b := g.Bind(t.Context(), secret("tok-a"))
		_ = b.Call(t.Context(), callgate.Person, returns(nil))
		release := make(chan struct{})
		second := blocked(t, b, callgate.Person, release, refused())
		synctest.Wait() // it is under way before the first is refused
		callgate.LastTry(b)
		bs.block.Store(true)
		now := make(chan struct{})
		close(now)
		first := blocked(t, b, callgate.Person, now, refused())
		<-bs.entered
		bs.block.Store(false)
		callgate.LastTry(b)
		close(release)
		synctest.Wait()
		close(bs.release)
		<-first
		<-second
		if fps := st.fingerprints(service); !slices.Equal(fps, []string{"fp:tok-a"}) {
			t.Errorf("records = %v, want one for the one credential", fps)
		}
		if n := strings.Count(logs.String(), "callgate.credential.disabled"); n != 1 {
			t.Errorf("%d lines say that the credential went off, want 1: %q", n, logs.String())
		}
	})
	inBubble(t, "old_token", func(t *testing.T) {
		st := newStore()
		g := newGate(t, st)
		old := g.Bind(t.Context(), secret("tok-a"))
		_ = old.Call(t.Context(), callgate.Person, returns(nil))
		newest := g.Bind(t.Context(), secret("tok-b"))
		_ = old.Call(t.Context(), callgate.Person, third(old))
		refusedNow(t, old, "the old token after an attributed refusal")
		if fps := st.fingerprints(service); !slices.Equal(fps, []string{"fp:tok-a"}) {
			t.Errorf("records = %v, want the old token's own", fps)
		}
		runsNow(t, newest, "the newest token")
	})
	inBubble(t, "forget_unknown_key", func(t *testing.T) {
		var s callgate.Set
		if err := s.Forget(t.Context(), "user:9", secret("tok-a")); err == nil {
			t.Error("Forget on a key the Set does not hold = nil, want an error")
		}
	})
	inBubble(t, "forget_read_fails", func(t *testing.T) {
		st := newStore()
		g := newGate(t, st)
		a := refuseIn(t, g, "tok-a")
		st.fault(&st.readErr, errBusy)
		if err := g.Forget(t.Context(), secret("tok-a")); err == nil || !strings.Contains(err.Error(), errBusy.Error()) {
			t.Errorf("Forget with an unreadable store = %v, want the store's error", err)
		}
		st.fault(&st.readErr, nil)
		refusedNow(t, a, "tok-a after a Forget that failed")
	})
	inBubble(t, "removed_handle_cannot_forget", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		old, err := s.Add("user:1", config(st))
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		refuseIn(t, old, "tok-a")
		s.Remove("user:1")
		if err := old.Forget(t.Context(), secret("tok-a")); err == nil {
			t.Error("Forget on a removed gate = nil, want ErrRemoved")
		} else if !strings.Contains(err.Error(), callgate.ErrRemoved.Error()) {
			t.Errorf("Forget on a removed gate = %v, want ErrRemoved", err)
		}
		if fps := st.fingerprints(service + "/user:1"); !slices.Equal(fps, []string{"fp:tok-a"}) {
			t.Errorf("records = %v, want tok-a's kept", fps)
		}
	})
	inBubble(t, "gate_forget_after_rotation", func(t *testing.T) {
		st := newStore()
		g := newGate(t, st)
		refuseIn(t, g, "tok-a")
		g.Bind(t.Context(), secret("tok-b"))
		if err := g.Forget(t.Context(), secret("tok-a")); err != nil {
			t.Fatalf("Forget: %v", err)
		}
		if fps := st.fingerprints(service); len(fps) != 0 {
			t.Errorf("records after Forget = %v, want none", fps)
		}
		runsNow(t, newGate(t, st).Bind(t.Context(), secret("tok-a")), "the forgotten token after a restart")
	})
	inBubble(t, "cap_drops_oldest", func(t *testing.T) {
		st := newStore()
		logs, buf := logTo()
		g := newGate(t, st, logs)
		var bs []*callgate.Binding
		for i := range 65 {
			bs = append(bs, refuseIn(t, g, fmt.Sprintf("tok-%d", i)))
			time.Sleep(time.Minute)
		}
		fps := st.fingerprints(service)
		if len(fps) != 64 || fps[0] != "fp:tok-1" || fps[63] != "fp:tok-64" {
			t.Errorf("records = %d from %v, want 64 from fp:tok-1 to fp:tok-64", len(fps), fps[:min(len(fps), 2)])
		}
		line := warnLine(buf.String(), "gate="+service)
		if !strings.Contains(line, "age=1h4m0s") || strings.Contains(line, "tok-0") {
			t.Errorf("WARN line %q, want the gate and the dropped record's age 1h4m0s, never its fingerprint", line)
		}
		runsNow(t, bs[0], "tok-0 once its record was dropped")
		refusedNow(t, bs[64], "tok-64")
	})
	inBubble(t, "store_over_cap_trimmed", func(t *testing.T) {
		st := newStore()
		for i := range 70 {
			st.recs[service] = append(st.recs[service], callgate.Record{At: time.Now().Add(time.Duration(i-70) * time.Minute), Fingerprint: fmt.Sprintf("fp:old-%d", i)})
		}
		logs, buf := logTo()
		g := newGate(t, st, logs)
		refuseIn(t, g, "tok-a")
		fps := st.fingerprints(service)
		if len(fps) != 64 || fps[0] != "fp:old-7" || fps[63] != "fp:tok-a" {
			t.Errorf("records = %d from %v, want 64 from fp:old-7 to fp:tok-a", len(fps), fps[:min(len(fps), 2)])
		}
		if n := strings.Count(buf.String(), "level=WARN"); n != 7 {
			t.Errorf("%d WARN lines, want one per dropped record, 7", n)
		}
	})
}

// refusedFor fails t unless a call on b is refused credential_disabled for
// service svc.
func refusedFor(t *testing.T, b *callgate.Binding, svc, what string) {
	t.Helper()
	called, err := ran(t, b, callgate.Person)
	if called {
		t.Errorf("%s ran", what)
		return
	}
	re, ok := errors.AsType[*callgate.RefusedError](err)
	if !ok || re.Code != "upstream_credential_disabled" || re.Service != svc {
		t.Errorf("%s: err = %v, want %s's upstream_credential_disabled", what, err, svc)
	}
}

// TestRecordNamespace: one store holds every gate's records, each gate's
// under its own name, so no gate reads or erases another's: a Set gate's
// name joins its Service and its key, and a gate built by New has its
// Service alone, which holds no "/".
func TestRecordNamespace(t *testing.T) {
	inBubble(t, "two_sets_share_a_key", func(t *testing.T) {
		st := newStore()
		var hub, lab callgate.Set
		gh, err := hub.Add("user:1", config(st, func(c *callgate.Config) { c.Service = "github" }))
		if err != nil {
			t.Fatalf("Add github: %v", err)
		}
		gl, err := lab.Add("user:1", config(st, func(c *callgate.Config) { c.Service = "gitlab" }))
		if err != nil {
			t.Fatalf("Add gitlab: %v", err)
		}
		hubTok := refuseIn(t, gh, "tok")
		labTok := gl.Bind(t.Context(), secret("tok"))
		if called, err := ran(t, labTok, callgate.Person); !called || err != nil {
			t.Errorf("gitlab's user:1 with the token github refused: ran %v, err %v; want it run", called, err)
		}
		if err := lab.Forget(t.Context(), "user:1", secret("tok")); err != nil {
			t.Fatalf("gitlab Forget: %v", err)
		}
		refusedFor(t, hubTok, "github", "github's token after gitlab forgot its own")
		if fps := st.fingerprints("github/user:1"); !slices.Equal(fps, []string{"fp:tok"}) {
			t.Errorf("github/user:1 records = %v, want github's refusal", fps)
		}
		if fps := st.fingerprints("gitlab/user:1"); len(fps) != 0 {
			t.Errorf("gitlab/user:1 records = %v, want none", fps)
		}
		if fps := st.fingerprints(service + "/user:1"); len(fps) != 0 {
			t.Errorf("records under the bare key = %v, want none", fps)
		}
	})
	inBubble(t, "new_service_equals_set_key", func(t *testing.T) {
		st := newStore()
		alone := newGate(t, st)
		var s callgate.Set
		inSet, err := s.Add(service, config(st))
		if err != nil {
			t.Fatalf("Add(%q): %v", service, err)
		}
		aloneTok := refuseIn(t, alone, "tok-a")
		setTok := refuseIn(t, inSet, "tok-b")
		runsNow(t, inSet.Bind(t.Context(), secret("tok-a")), "the Set gate with the token the New gate refused")
		runsNow(t, alone.Bind(t.Context(), secret("tok-b")), "the New gate with the token the Set gate refused")
		if err := s.Forget(t.Context(), service, secret("tok-a")); err != nil {
			t.Fatalf("Set Forget: %v", err)
		}
		if err := alone.Forget(t.Context(), secret("tok-b")); err != nil {
			t.Fatalf("Gate Forget: %v", err)
		}
		refusedNow(t, aloneTok, "the New gate's token after the Set gate forgot it")
		refusedNow(t, setTok, "the Set gate's token after the New gate forgot it")
		if fps := st.fingerprints(service); !slices.Equal(fps, []string{"fp:tok-a"}) {
			t.Errorf("%s records = %v, want the New gate's", service, fps)
		}
		if fps := st.fingerprints(service + "/" + service); !slices.Equal(fps, []string{"fp:tok-b"}) {
			t.Errorf("%s/%s records = %v, want the Set gate's", service, service, fps)
		}
	})
	inBubble(t, "set_cap_spares_new_gate", func(t *testing.T) {
		st := newStore()
		alone := newGate(t, st)
		aloneTok := refuseIn(t, alone, "tok-alone")
		var s callgate.Set
		inSet, err := s.Add(service, config(st))
		if err != nil {
			t.Fatalf("Add(%q): %v", service, err)
		}
		for i := range 65 {
			refuseIn(t, inSet, fmt.Sprintf("tok-%d", i))
		}
		refusedNow(t, aloneTok, "the New gate's token after the Set gate passed its cap")
		if fps := st.fingerprints(service); !slices.Equal(fps, []string{"fp:tok-alone"}) {
			t.Errorf("%s records = %v, want the New gate's alone", service, fps)
		}
	})
}

// blockingRead is a store whose Disables waits for release while block is
// set, telling entered when it starts waiting.
type blockingRead struct {
	*store
	entered chan struct{}
	release chan struct{}
	block   atomic.Bool
}

func (b *blockingRead) Disables(ctx context.Context, gate string) ([]callgate.Record, error) {
	if b.block.Load() {
		b.entered <- struct{}{}
		<-b.release
	}
	return b.store.Disables(ctx, gate)
}

// TestRecordsMeetingStoreCalls: a record operation that meets a store call
// in progress, or a store that fails, leaves the gate whole.
func TestRecordsMeetingStoreCalls(t *testing.T) {
	inBubble(t, "forget_delete_fails", func(t *testing.T) {
		st := newStore()
		g := newGate(t, st)
		a := refuseIn(t, g, "tok-a")
		st.fault(&st.putErr, errBusy)
		if err := g.Forget(t.Context(), secret("tok-a")); !errors.Is(err, errBusy) {
			t.Errorf("Forget with a failing delete = %v, want the store's error", err)
		}
		st.fault(&st.putErr, nil)
		refusedNow(t, a, "tok-a after a Forget whose delete failed")
		if fps := st.fingerprints(service); !slices.Equal(fps, []string{"fp:tok-a"}) {
			t.Errorf("records = %v, want tok-a's kept", fps)
		}
	})
	inBubble(t, "refused_during_forget", func(t *testing.T) {
		st := newStore()
		br := &blockingRead{store: st, entered: make(chan struct{}, 1), release: make(chan struct{})}
		g := newGate(t, st, func(c *callgate.Config) { c.Disables = br })
		b := g.Bind(t.Context(), secret("tok-a"))
		runsNow(t, b, "tok-a")
		br.block.Store(true)
		forgot := make(chan error, 1)
		go func() { forgot <- g.Forget(t.Context(), secret("tok-a")) }()
		<-br.entered
		br.block.Store(false)
		called := make(chan error, 1)
		go func() { called <- b.Call(t.Context(), callgate.Person, third(b)) }()
		synctest.Wait()
		close(br.release)
		if err := <-forgot; err != nil {
			t.Errorf("Forget = %v, want nil", err)
		}
		<-called
		if fps := st.fingerprints(service); len(fps) != 0 {
			t.Errorf("records = %v, want the refusal Forget took before its save kept nothing", fps)
		}
		runsNow(t, b, "tok-a once Forget took its pending refusal")
	})
	inBubble(t, "evicted_during_write", func(t *testing.T) {
		st := newStore()
		bp := &blockingPut{store: st, entered: make(chan struct{}, 1), release: make(chan struct{})}
		g := newGate(t, st, func(c *callgate.Config) { c.Disables = bp })
		b := g.Bind(t.Context(), secret("tok-a"))
		runsNow(t, b, "tok-a")
		bp.block.Store(true)
		called := make(chan error, 1)
		go func() { called <- b.Call(t.Context(), callgate.Person, third(b)) }()
		<-bp.entered
		bp.block.Store(false)
		// The write holds the records lock, so a live ctx would wait out
		// its Bind check; an ended one still evicts tok-a.
		ended, cancel := context.WithCancel(t.Context())
		cancel()
		for i := range 4 {
			g.Bind(ended, secret(fmt.Sprintf("tok-%d", i)))
		}
		close(bp.release)
		<-called
		if fps := st.fingerprints(service); !slices.Equal(fps, []string{"fp:tok-a"}) {
			t.Errorf("records = %v, want tok-a's stored though it left the credential cache", fps)
		}
		refusedNow(t, g.Bind(t.Context(), secret("tok-a")), "tok-a bound again")
	})
}

// noMatch is a Hasher whose fingerprints match no credential.
type noMatch struct{}

func (noMatch) Hash(context.Context, masked.Secret) (string, error) { return "", nil }

func (noMatch) Verify(context.Context, string, masked.Secret) (bool, error) { return false, nil }

// TestForgetRecord: a removed or never-added key's record is forgotten
// through the store and its Hasher, with no gate.
func TestForgetRecord(t *testing.T) {
	inBubble(t, "after_remove", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		g, err := s.Add("user:1", config(st))
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		refuseIn(t, g, "tok-a")
		s.Remove("user:1")
		if err := callgate.ForgetRecord(t.Context(), st, st, service, "user:1", secret("tok-a")); err != nil {
			t.Fatalf("ForgetRecord: %v", err)
		}
		if fps := st.fingerprints(service + "/user:1"); len(fps) != 0 {
			t.Errorf("records after ForgetRecord = %v, want none", fps)
		}
		again, err := s.Add("user:1", config(st))
		if err != nil {
			t.Fatalf("Add again: %v", err)
		}
		runsNow(t, again.Bind(t.Context(), secret("tok-a")), "the forgotten token on the key added again")
	})
	inBubble(t, "after_restart", func(t *testing.T) {
		st := newStore()
		var before callgate.Set
		g, err := before.Add("user:1", config(st))
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		refuseIn(t, g, "tok-a")
		before.Close()
		var after callgate.Set
		if err := callgate.ForgetRecord(t.Context(), st, st, service, "user:1", secret("tok-a")); err != nil {
			t.Fatalf("ForgetRecord on a key the new Set never held: %v", err)
		}
		if fps := st.fingerprints(service + "/user:1"); len(fps) != 0 {
			t.Errorf("records after ForgetRecord = %v, want none", fps)
		}
		g, err = after.Add("user:1", config(st))
		if err != nil {
			t.Fatalf("Add after the restart: %v", err)
		}
		runsNow(t, g.Bind(t.Context(), secret("tok-a")), "the forgotten token after the restart")
	})
	inBubble(t, "sibling_stays", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		g, err := s.Add("user:1", config(st))
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		refuseIn(t, g, "tok-a")
		refuseIn(t, g, "tok-b")
		s.Remove("user:1")
		if err := callgate.ForgetRecord(t.Context(), st, st, service, "user:1", secret("tok-a")); err != nil {
			t.Fatalf("ForgetRecord: %v", err)
		}
		if fps := st.fingerprints(service + "/user:1"); !slices.Equal(fps, []string{"fp:tok-b"}) {
			t.Errorf("records after ForgetRecord of tok-a = %v, want tok-b's", fps)
		}
		again, err := s.Add("user:1", config(st))
		if err != nil {
			t.Fatalf("Add again: %v", err)
		}
		runsNow(t, again.Bind(t.Context(), secret("tok-a")), "tok-a after ForgetRecord")
		refusedNow(t, again.Bind(t.Context(), secret("tok-b")), "tok-b after ForgetRecord of tok-a")
	})
	inBubble(t, "matches_through_the_hasher", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		g, err := s.Add("user:1", config(st))
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		refuseIn(t, g, "tok-a")
		s.Remove("user:1")
		if err := callgate.ForgetRecord(t.Context(), st, noMatch{}, service, "user:1", secret("tok-a")); err != nil {
			t.Fatalf("ForgetRecord: %v", err)
		}
		if fps := st.fingerprints(service + "/user:1"); !slices.Equal(fps, []string{"fp:tok-a"}) {
			t.Errorf("records after a ForgetRecord whose hasher matches nothing = %v, want tok-a's kept", fps)
		}
	})
	inBubble(t, "store_error", func(t *testing.T) {
		st := newStore()
		st.fault(&st.readErr, errBusy)
		if err := callgate.ForgetRecord(t.Context(), st, st, service, "user:1", secret("tok-a")); !errors.Is(err, errBusy) {
			t.Errorf("ForgetRecord with an unreadable store = %v, want the store's error", err)
		}
	})
	inBubble(t, "no_record_is_nil", func(t *testing.T) {
		st := newStore()
		if err := callgate.ForgetRecord(t.Context(), st, st, service, "user:1", secret("tok-a")); err != nil {
			t.Errorf("ForgetRecord with no record = %v, want nil", err)
		}
	})
	for _, bad := range []struct{ name, service, key string }{
		{"service_with_slash", "git/hub", "user:1"},
		{"service_empty", "", "user:1"},
		{"key_empty", service, ""},
		{"key_upper", service, "User:1"},
		{"key_too_long", service, strings.Repeat("a", 129)},
	} {
		inBubble(t, bad.name, func(t *testing.T) {
			st := newStore()
			st.recs[bad.service+"/"+bad.key] = []callgate.Record{{Fingerprint: "fp:tok-a"}}
			if err := callgate.ForgetRecord(t.Context(), st, st, bad.service, bad.key, secret("tok-a")); err == nil {
				t.Errorf("ForgetRecord(%q, %q) = nil, want a grammar error", bad.service, bad.key)
			}
			if len(st.fingerprints(bad.service+"/"+bad.key)) != 1 {
				t.Error("a refused ForgetRecord deleted a record")
			}
		})
	}
}

// TestLateRefusalAfterRotation: an attempt is bound to the credential its
// call was admitted under, so a refusal that arrives after the app bound a
// new credential lands on the old one and leaves the new one usable.
func TestLateRefusalAfterRotation(t *testing.T) {
	for _, tc := range []struct {
		name string
		last bool         // the refusal is the third in a row
		code errcode.Code // the old credential's refusal after it
	}{
		{"third", true, "upstream_credential_disabled"},
		{"first", false, "upstream_credential_wait"},
	} {
		inBubble(t, tc.name, func(t *testing.T) {
			g := newGate(t, newStore())
			old := g.Bind(t.Context(), secret("tok-a"))
			runsNow(t, old, "tok-a before the rotation")
			if tc.last {
				callgate.LastTry(old)
			}
			answer := make(chan struct{})
			done := make(chan error, 1)
			go func() {
				done <- old.Call(t.Context(), callgate.Person, func(context.Context) error {
					<-answer
					return refused()
				})
			}()
			synctest.Wait()
			rotated := g.Bind(t.Context(), secret("tok-b"))
			runsNow(t, rotated, "tok-b after the rotation")
			close(answer)
			if err := <-done; err == nil {
				t.Fatal("tok-a's late refusal returned nil")
			}
			runsNow(t, rotated, "tok-b after tok-a's late refusal")
			if s := g.State(); s.Health != callgate.HealthOK {
				t.Errorf("State after tok-a's late refusal = %+v, want ok, since it reports tok-b", s)
			}
			_, err := ran(t, old, callgate.Person)
			refusal(t, err, tc.code)
		})
	}
}

// hookedRecords runs its armed hook once, inside the next record read.
type hookedRecords struct {
	*store
	hook atomic.Pointer[func()]
}

func (s *hookedRecords) Disables(ctx context.Context, gate string) ([]callgate.Record, error) {
	if h := s.hook.Swap(nil); h != nil {
		(*h)()
	}
	return s.store.Disables(ctx, gate)
}

// TestCall_aRecordCheckKeepsTheCredentialsRefusalWait: a credential evicted
// during a call, then recreated with a refusal wait, is refreshed again once
// its record check holds the records lock, so the Binds made while it waited
// for that lock and one Bind during the check cannot drop the wait.
func TestCall_aRecordCheckKeepsTheCredentialsRefusalWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rs := &hookedRecords{store: newStore()}
		g := newGate(t, rs.store, func(c *callgate.Config) { c.Disables = rs })
		bind := func(keys ...string) {
			for _, k := range keys {
				g.Bind(t.Context(), secret(k))
			}
		}
		a := g.Bind(t.Context(), secret("key-a"))
		release, done := make(chan struct{}), make(chan error, 1)
		go func() {
			done <- a.Call(t.Context(), callgate.Person, func(context.Context) error { <-release; return refused() })
		}()
		synctest.Wait()
		bind("key-b", "key-c", "key-d", "key-e") // key-a is evicted mid-call
		close(release)
		if err := <-done; err == nil {
			t.Fatal("an unattributed refusal returned nil")
		}
		// Another Forget holds the records lock while key-a's call waits for
		// it; the Binds made meanwhile leave key-a least recently used.
		held, unhold := make(chan struct{}), make(chan struct{})
		hold := func() {
			close(held)
			<-unhold
		}
		rs.hook.Store(&hold)
		forgot := make(chan error, 1)
		go func() { forgot <- g.Forget(t.Context(), secret("key-z")) }()
		<-held
		type call struct {
			ran bool
			err error
		}
		res := make(chan call, 1)
		go func() {
			called, err := ran(t, a, callgate.Person)
			res <- call{called, err}
		}()
		synctest.Wait()
		bind("key-c", "key-d", "key-e")
		evict := func() {
			go bind("key-f")
			synctest.Wait()
		}
		rs.hook.Store(&evict)
		close(unhold)
		if err := <-forgot; err != nil {
			t.Fatalf("Forget of an unknown key = %v", err)
		}
		got := <-res
		if got.ran {
			t.Error("a credential in its refusal wait was sent after Binds during its record check")
		}
		refusal(t, got.err, "upstream_credential_wait")
	})
}
