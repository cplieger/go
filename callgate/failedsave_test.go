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

// refuseWriting binds key-a on g, whose store is bs, sees one success, then
// lets an attributed refusal disable the key while its record's write waits
// on bs; the refusing call's error arrives once bs is released.
func refuseWriting(t *testing.T, g *callgate.Gate, bs *blockingPut) <-chan error {
	t.Helper()
	b := g.Bind(t.Context(), secret("key-a"))
	_ = b.Call(t.Context(), callgate.Person, returns(nil))
	bs.block.Store(true)
	done := make(chan error, 1)
	go func() { done <- b.Call(t.Context(), callgate.Person, returns(attributedRefused())) }()
	<-bs.entered
	return done
}

// refuseUnsaved binds key-a on a new gate over st, sees one success, then
// makes the store fail with fault and lets an attributed refusal disable the
// key, so its record cannot be saved.
func refuseUnsaved(t *testing.T, st *store, fault *error, mods ...func(*callgate.Config)) (*callgate.Gate, *callgate.Binding) {
	t.Helper()
	g := newGate(t, st, mods...)
	b := g.Bind(t.Context(), secret("key-a"))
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
// and nothing writes the record again.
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
	inBubble(t, "not_retried", func(t *testing.T) {
		st := newStore()
		g, b := refuseUnsaved(t, st, &st.putErr)
		st.fault(&st.putErr, nil)
		time.Sleep(time.Hour)
		synctest.Wait()
		if n := st.putCalls(); n != 1 {
			t.Errorf("%d writes an hour after the failed one, want 1", n)
		}
		if _, found := st.record(t); found {
			t.Error("a record was written after the failed write")
		}
		if s := g.State(); s.Health != callgate.HealthDisabled || !strings.HasSuffix(s.Reason, "(not stored)") {
			t.Errorf("State %+v an hour on, want disabled with a reason ending (not stored)", s)
		}
		_, err := ran(t, b, callgate.Person)
		refusal(t, err, "upstream_credential_disabled")
	})
	inBubble(t, "eviction_keeps_it_off", func(t *testing.T) {
		st := newStore()
		g, b := refuseUnsaved(t, st, &st.putErr)
		for _, k := range []string{"key-b", "key-c", "key-d", "key-e"} {
			g.Bind(t.Context(), secret(k))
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
		if called, err := ran(t, restarted.Bind(t.Context(), secret("key-a")), callgate.Background); !called || err != nil {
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
		next := g.Bind(t.Context(), secret("key-b"))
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
	})
	inBubble(t, "probe_during_write_clears_it", func(t *testing.T) {
		st := newStore()
		bs := &blockingPut{store: st, entered: make(chan struct{}, 1), release: make(chan struct{})}
		g := newGate(t, st, func(c *callgate.Config) { c.Disables = bs })
		refused := refuseWriting(t, g, bs)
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
		<-refused
		if p := <-done; !p.cleared || p.err != nil {
			t.Errorf("Probe during the write = %v, %v; want cleared", p.cleared, p.err)
		}
		if _, found := st.record(t); found {
			t.Error("a write that ended during the Probe left its record")
		}
		if called, err := ran(t, g.Bind(t.Context(), secret("key-a")), callgate.Background); !called || err != nil {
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
	})
	inBubble(t, "unstored_not_capped", func(t *testing.T) {
		st := newStore()
		logs, buf := logTo()
		g := newGate(t, st, logs)
		st.fault(&st.putErr, errBusy)
		bs := make([]*callgate.Binding, 65)
		for i := range bs {
			bs[i] = g.Bind(t.Context(), secret(fmt.Sprintf("tok-%d", i)))
			_ = bs[i].Call(t.Context(), callgate.Person, returns(attributedRefused()))
		}
		for i, b := range bs {
			if called, _ := ran(t, b, callgate.Person); called {
				t.Errorf("unstored refusal %d of 65 ran; want every one kept", i)
			}
		}
		if line := warnLine(buf.String(), "dropped"); line != "" {
			t.Errorf("WARN line %q, want no unstored refusal dropped", line)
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
		refused := refuseWriting(t, g, bs)
		forgot := make(chan error, 1)
		go func() { forgot <- g.Forget(t.Context(), secret("key-a")) }()
		synctest.Wait()
		set.Remove("user:1")
		close(bs.release)
		<-refused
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
		refused := refuseWriting(t, g, bs)
		set.Close()
		close(bs.release)
		<-refused
		if rec, found := st.named(service + "/user:1"); !found || rec.Fingerprint != "fp:key-a" {
			t.Errorf("record %+v found %v after Close, want the write in flight kept", rec, found)
		}
	})
	inBubble(t, "gate_lock_free_during_write", func(t *testing.T) {
		st := newStore()
		bs := &blockingPut{store: st, entered: make(chan struct{}, 1), release: make(chan struct{})}
		g := newGate(t, st, func(c *callgate.Config) { c.Disables = bs })
		refused := refuseWriting(t, g, bs)
		done := make(chan callgate.State, 1)
		go func() { done <- g.State() }()
		synctest.Wait()
		select {
		case s := <-done:
			if s.Health != callgate.HealthDisabled {
				t.Errorf("State during the write %+v, want disabled", s)
			}
		default:
			t.Error("State waited for the store: the write holds the gate lock")
		}
		close(bs.release)
		<-refused
		if _, found := st.record(t); !found {
			t.Error("the write left no record")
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
