package callgate_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
)

// refuseUnsaved binds key-a on a new gate over st, sees one success, then
// makes the store fail with fault and lets an attributed refusal disable the
// key, so its record cannot be saved.
func refuseUnsaved(t *testing.T, st *store, fault *error, mods ...func(*callgate.Config)) (*callgate.Gate, *callgate.Binding) {
	t.Helper()
	g := newGate(t, st, mods...)
	b := g.Bind(secret("key-a"))
	_ = b.Call(t.Context(), callgate.Person, returns(nil))
	st.fault(fault, errBusy)
	err := b.Call(t.Context(), callgate.Person, returns(attributedRefused()))
	if e, ok := errors.AsType[*upErr](err); !ok || e.a.Kind != callgate.Refused {
		t.Errorf("the call returned %v, want its own refusal", err)
	}
	return g, b
}

// TestFailedSaveKeepsKeyOff: a refused credential whose record cannot be
// saved is kept off in memory, its state says the refusal is not stored,
// and the save is retried once a minute until it lands.
func TestFailedSaveKeepsKeyOff(t *testing.T) {
	for name, field := range map[string]func(*store) *error{
		"put_fails":  func(s *store) *error { return &s.putErr },
		"hash_fails": func(s *store) *error { return &s.hashErr },
	} {
		inBubble(t, name, func(t *testing.T) {
			st := newStore()
			logs, buf := logTo()
			g, b := refuseUnsaved(t, st, field(st), logs)
			if !strings.Contains(buf.String(), "level=ERROR") {
				t.Errorf("no ERROR logged; logs: %q", buf.String())
			}
			s := g.State()
			if s.Health != callgate.HealthDisabled || s.Code != callgate.StateCredentialDisabled || !strings.HasSuffix(s.Reason, "(not stored)") {
				t.Errorf("State %+v, want disabled with a reason ending (not stored)", s)
			}
			for _, c := range []callgate.Class{callgate.Person, callgate.Background} {
				called, err := ran(t, b, c)
				if called {
					t.Errorf("class %v reached the upstream with the refused key", c)
				}
				refusal(t, err, "upstream_credential_disabled")
			}
			if _, found := st.record(t); found {
				t.Error("a record exists while the store fails")
			}
		})
	}
	inBubble(t, "retried_once_a_minute", func(t *testing.T) {
		st := newStore()
		g, b := refuseUnsaved(t, st, &st.putErr)
		if n := st.putCalls(); n != 1 {
			t.Fatalf("%d writes after the refusal, want 1", n)
		}
		time.Sleep(time.Minute - time.Second)
		synctest.Wait()
		if n := st.putCalls(); n != 1 {
			t.Errorf("%d writes before a minute passed, want 1", n)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if n := st.putCalls(); n != 2 {
			t.Errorf("%d writes after a minute, want 2", n)
		}
		st.fault(&st.putErr, nil)
		time.Sleep(time.Minute)
		synctest.Wait()
		if n := st.putCalls(); n != 3 {
			t.Errorf("%d writes after two minutes, want 3", n)
		}
		rec, found := st.record(t)
		if !found || rec.Fingerprint != "fp:key-a" {
			t.Fatalf("record %+v found %v after the store came back, want key-a's", rec, found)
		}
		if s := g.State(); s.Health != callgate.HealthDisabled || strings.Contains(s.Reason, "not stored") {
			t.Errorf("State %+v after the save, want disabled and stored", s)
		}
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if n := st.putCalls(); n != 3 {
			t.Errorf("%d writes ten minutes after the save, want no more than 3", n)
		}
		_, err := ran(t, b, callgate.Person)
		refusal(t, err, "upstream_credential_disabled")
	})
	inBubble(t, "eviction_keeps_it_off", func(t *testing.T) {
		st := newStore()
		g, b := refuseUnsaved(t, st, &st.putErr)
		for _, k := range []string{"key-b", "key-c", "key-d", "key-e"} {
			g.Bind(secret(k))
		}
		called, err := ran(t, b, callgate.Person)
		if called {
			t.Error("an evicted credential's refused key reached the upstream")
		}
		refusal(t, err, "upstream_credential_disabled")
	})
	inBubble(t, "restart_loses_it_logged", func(t *testing.T) {
		st := newStore()
		logs, buf := logTo()
		refuseUnsaved(t, st, &st.putErr, logs)
		if !strings.Contains(buf.String(), "restart") {
			t.Errorf("the ERROR line does not say a restart loses the block; logs: %q", buf.String())
		}
		st.fault(&st.putErr, nil)
		restarted := newGate(t, st)
		if called, err := ran(t, restarted.Bind(secret("key-a")), callgate.Background); !called || err != nil {
			t.Errorf("after a restart: ran %v, err %v; want the unsaved block gone", called, err)
		}
	})
	inBubble(t, "probe_clears_it", func(t *testing.T) {
		st := newStore()
		g, b := refuseUnsaved(t, st, &st.putErr)
		st.fault(&st.putErr, nil)
		cleared, err := g.Probe(t.Context(), secret("key-a"), returns(nil))
		if !cleared || err != nil {
			t.Errorf("Probe = %v, %v; want cleared", cleared, err)
		}
		if called, err := ran(t, b, callgate.Background); !called || err != nil {
			t.Errorf("after a passing Probe: ran %v, err %v", called, err)
		}
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if n := st.putCalls(); n != 1 {
			t.Errorf("%d writes after the Probe cleared the block, want the first only", n)
		}
		if _, found := st.record(t); found {
			t.Error("a record was written after the Probe cleared the block")
		}
	})
	inBubble(t, "failing_probe_keeps_it", func(t *testing.T) {
		st := newStore()
		g, b := refuseUnsaved(t, st, &st.putErr)
		if cleared, _ := g.Probe(t.Context(), secret("key-a"), returns(attributedRefused())); cleared {
			t.Error("a failing Probe cleared the block")
		}
		if cleared, _ := g.Probe(t.Context(), secret("key-b"), returns(nil)); cleared {
			t.Error("a passing Probe of another key cleared the block")
		}
		_, err := ran(t, b, callgate.Person)
		refusal(t, err, "upstream_credential_disabled")
	})
	inBubble(t, "replaced_key_keeps_it", func(t *testing.T) {
		st := newStore()
		g, b := refuseUnsaved(t, st, &st.putErr)
		st.fault(&st.putErr, nil)
		next := g.Bind(secret("key-b"))
		if s := g.State(); s.Health != callgate.HealthOK {
			t.Errorf("State %+v with a new key bound, want ok", s)
		}
		if called, err := ran(t, next, callgate.Background); !called || err != nil {
			t.Errorf("the new key: ran %v, err %v", called, err)
		}
		if called, err := ran(t, b, callgate.Background); called {
			t.Error("the refused key ran once a new key was bound")
		} else {
			refusal(t, err, "upstream_credential_disabled")
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if fps := st.fingerprints(service); !slices.Equal(fps, []string{"fp:key-a"}) {
			t.Errorf("records after the retry = %v, want the refused key's", fps)
		}
	})
	inBubble(t, "probe_during_write_clears_it", func(t *testing.T) {
		st := newStore()
		bs := &blockingPut{store: st, entered: make(chan struct{}, 1), release: make(chan struct{})}
		g, b := refuseUnsaved(t, st, &st.putErr, func(c *callgate.Config) { c.Disables = bs })
		st.fault(&st.putErr, nil)
		bs.block.Store(true)
		time.Sleep(time.Minute)
		<-bs.entered
		type probed struct {
			err     error
			cleared bool
		}
		done := make(chan probed, 1)
		go func() {
			cleared, err := g.Probe(t.Context(), secret("key-a"), returns(nil))
			done <- probed{err, cleared}
		}()
		synctest.Wait()
		close(bs.release)
		if p := <-done; !p.cleared || p.err != nil {
			t.Errorf("Probe during the write = %v, %v; want cleared", p.cleared, p.err)
		}
		if _, found := st.record(t); found {
			t.Error("a write that ended during the Probe left its record")
		}
		if called, err := ran(t, b, callgate.Background); !called || err != nil {
			t.Errorf("after the Probe: ran %v, err %v", called, err)
		}
	})
	inBubble(t, "forget_clears_it", func(t *testing.T) {
		st := newStore()
		g, b := refuseUnsaved(t, st, &st.putErr)
		if err := g.Forget(t.Context(), secret("key-a")); err != nil {
			t.Fatalf("Forget: %v", err)
		}
		if called, err := ran(t, b, callgate.Background); !called || err != nil {
			t.Errorf("after Forget: ran %v, err %v", called, err)
		}
		st.fault(&st.putErr, nil)
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if n := st.putCalls(); n != 1 {
			t.Errorf("%d writes after Forget, want the first only", n)
		}
	})
	inBubble(t, "cap_drops_oldest_unstored", func(t *testing.T) {
		st := newStore()
		logs, buf := logTo()
		g := newGate(t, st, logs)
		st.fault(&st.putErr, errBusy)
		bs := make([]*callgate.Binding, 65)
		for i := range bs {
			bs[i] = g.Bind(secret(fmt.Sprintf("tok-%d", i)))
			_ = bs[i].Call(t.Context(), callgate.Person, returns(attributedRefused()))
			time.Sleep(time.Minute)
		}
		if called, err := ran(t, bs[0], callgate.Person); !called || err != nil {
			t.Errorf("the oldest unstored refusal past 64: ran %v, err %v; want it dropped", called, err)
		}
		if called, _ := ran(t, bs[1], callgate.Person); called {
			t.Error("the second oldest unstored refusal ran; want 64 kept")
		}
		line := warnLine(buf.String(), "gate="+service)
		if !strings.Contains(line, "age=1h4m0s") || strings.Contains(line, "tok-0") {
			t.Errorf("WARN line %q, want the gate and the age 1h4m0s, never the credential", line)
		}
	})
	inBubble(t, "forget_waiting_when_removed", func(t *testing.T) {
		st := newStore()
		bs := &blockingPut{store: st, entered: make(chan struct{}, 1), release: make(chan struct{})}
		var set callgate.Set
		g, err := set.Add("user:1", config(st, func(c *callgate.Config) { c.Disables = bs }))
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		b := g.Bind(secret("key-a"))
		_ = b.Call(t.Context(), callgate.Person, returns(nil))
		st.fault(&st.putErr, errBusy)
		_ = b.Call(t.Context(), callgate.Person, returns(attributedRefused()))
		st.fault(&st.putErr, nil)
		bs.block.Store(true)
		time.Sleep(time.Minute)
		<-bs.entered
		forgot := make(chan error, 1)
		go func() { forgot <- g.Forget(t.Context(), secret("key-a")) }()
		synctest.Wait()
		set.Remove("user:1")
		close(bs.release)
		if err := <-forgot; !errors.Is(err, callgate.ErrRemoved) {
			t.Errorf("Forget waiting while its gate was removed = %v, want ErrRemoved", err)
		}
		if fps := st.fingerprints(service + "/user:1"); !slices.Equal(fps, []string{"fp:key-a"}) {
			t.Errorf("records = %v, want the write in flight kept", fps)
		}
	})
	inBubble(t, "close_keeps_a_write_in_flight", func(t *testing.T) {
		st := newStore()
		bs := &blockingPut{store: st, entered: make(chan struct{}, 1), release: make(chan struct{})}
		var set callgate.Set
		g, err := set.Add("user:1", config(st, func(c *callgate.Config) { c.Disables = bs }))
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		b := g.Bind(secret("key-a"))
		_ = b.Call(t.Context(), callgate.Person, returns(nil))
		st.fault(&st.putErr, errBusy)
		_ = b.Call(t.Context(), callgate.Person, returns(attributedRefused()))
		st.fault(&st.putErr, nil)
		bs.block.Store(true)
		time.Sleep(time.Minute)
		<-bs.entered
		set.Close()
		close(bs.release)
		synctest.Wait()
		if rec, found := st.named(service + "/user:1"); !found || rec.Fingerprint != "fp:key-a" {
			t.Errorf("record %+v found %v after Close, want the write in flight kept", rec, found)
		}
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if n := st.putCalls(); n != 2 {
			t.Errorf("%d writes after Close, want no retry past the one in flight", n)
		}
	})
	inBubble(t, "removed_gate_stops_retrying", func(t *testing.T) {
		st := newStore()
		var set callgate.Set
		g, err := set.Add("user:1", config(st))
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		b := g.Bind(secret("key-a"))
		_ = b.Call(t.Context(), callgate.Person, returns(nil))
		st.fault(&st.putErr, errBusy)
		_ = b.Call(t.Context(), callgate.Person, returns(attributedRefused()))
		st.fault(&st.putErr, nil)
		set.Close()
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if n := st.putCalls(); n != 1 {
			t.Errorf("%d writes after the gate left its Set, want the first only", n)
		}
	})
	inBubble(t, "gate_lock_free_during_write", func(t *testing.T) {
		st := newStore()
		bs := &blockingPut{store: st, entered: make(chan struct{}, 1), release: make(chan struct{})}
		g, _ := refuseUnsaved(t, st, &st.putErr, func(c *callgate.Config) { c.Disables = bs })
		st.fault(&st.putErr, nil)
		bs.block.Store(true)
		time.Sleep(time.Minute)
		<-bs.entered
		done := make(chan callgate.State, 1)
		go func() { done <- g.State() }()
		synctest.Wait()
		select {
		case s := <-done:
			if !strings.HasSuffix(s.Reason, "(not stored)") {
				t.Errorf("State during the write %+v, want (not stored)", s)
			}
		default:
			t.Error("State waited for the store: the write holds the gate lock")
		}
		close(bs.release)
		synctest.Wait()
		if _, found := st.record(t); !found {
			t.Error("the retried write left no record")
		}
	})
}

// blockingPut is a store whose PutDisable, while block is set, signals
// entered and waits for release.
type blockingPut struct {
	*store
	entered chan struct{}
	release chan struct{}
	block   atomic.Bool
}

func (b *blockingPut) PutDisable(ctx context.Context, gate string, r callgate.Record) error {
	if b.block.Load() {
		b.entered <- struct{}{}
		<-b.release
	}
	return b.store.PutDisable(ctx, gate, r)
}
