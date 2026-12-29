package toasttest

import (
	"errors"
	"io"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/internal/store"
	"github.com/cplieger/go/toast/toasttest/testdata"
)

// TestResealHook rotates the app's key file: the pair and every
// subscription's keys are sealed under the new key, and stay what they were.
func TestResealHook(t *testing.T) {
	keys, err := sealed.OpenKeyFile(t.Context(), filepath.Join(t.TempDir(), "keys", "sealing.key"))
	if err != nil {
		t.Fatalf("OpenKeyFile: %v", err)
	}
	t.Cleanup(func() { _ = keys.Close() })
	if err := keys.Create(t.Context()); err != nil {
		t.Fatalf("Create: %v", err)
	}
	clk, db := NewClock(suiteStart), newDB(t)
	onKeys := WithConfig(func(c *toast.Config) { c.Sealer = keys.Sealer() })
	h := NewHarness(t, testdata.Table(), clk, db, onKeys)
	h.Service().MarkReady()
	dev := newDevice(t, 1)
	c, err := h.Service().Subscribe(t.Context(), testdata.Session(alice), subscribeReq(dev))
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	stored := func() (key store.ServerKey, sub store.Subscription) {
		t.Helper()
		if err := read(t.Context(), db, clk, func(tx *store.Tx) (err error) {
			if key, _, err = tx.ServerKey(); err == nil {
				sub, _, err = tx.Subscription(c.ID)
			}
			return err
		}); err != nil {
			t.Fatalf("read: %v", err)
		}
		return key, sub
	}
	hook := toast.ResealHook(db)
	pending := func(with *sealed.Sealer) sealed.ResealPending {
		t.Helper()
		p, err := hook.Pending(t.Context(), sealed.ResealInput{Sealer: with, Before: with})
		if err != nil {
			t.Fatalf("Pending: %v", err)
		}
		return p
	}
	made, _ := stored()

	if p := pending(keys.Sealer()); p.Stale != 0 || len(p.Unopenable) != 0 {
		t.Errorf("Pending under the current key = %+v, want nothing", p)
	}
	if p := pending(sealed.NewEphemeral()); p.Stale != 0 || !slices.Equal(p.Unopenable, []string{"toast subscription " + c.ID, "toast/server-key"}) {
		t.Errorf("Pending under another key = %+v, want both values named", p)
	}
	if _, err := hook.Pending(t.Context(), sealed.ResealInput{Sealer: &sealed.Sealer{}}); !errors.Is(err, sealed.ErrNoKey) {
		t.Errorf("Pending under a keyless sealer = %v, want sealed.ErrNoKey", err)
	}
	rotate := sealed.RotateInput{KeyFile: keys, Hooks: map[string]sealed.ResealHook{"toast": hook}}
	if code := sealed.RunRotateKey(t.Context(), rotate, nil, io.Discard, io.Discard); code != 0 {
		t.Fatalf("rotate-key exit %d, want 0 with everything sealed again", code)
	}
	if p := pending(keys.Sealer()); p.Stale != 0 || len(p.Unopenable) != 0 {
		t.Errorf("Pending after the rotation = %+v, want nothing", p)
	}
	key, sub := stored()
	if key.Private == made.Private {
		t.Error("the private key is sealed as before the rotation")
	}
	if got, err := sub.Open(keys.Sealer()); err != nil || got != store.Keys(dev) {
		t.Errorf("the subscription's keys = %+v, %v; want the device's", got, err)
	}
	NewHarness(t, testdata.Table(), clk, db, onKeys)
	again, _ := stored()
	if again.KeyID != made.KeyID || again.Private != key.Private {
		t.Errorf("after a restart the pair is %s, want %s as resealed", again.KeyID, made.KeyID)
	}
}
