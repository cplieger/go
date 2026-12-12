//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package toasttest

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"testing"

	"github.com/cplieger/go/sealed/v2"
	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/toasttest/testdata"
)

// serverKeyHook is a store's sealed.ResealHook over a MemStore's server_key
// row, as docs/store.md says a store wires it.
func serverKeyHook(t *testing.T, m *MemStore) sealed.ResealHook {
	t.Helper()
	pending := func(_ context.Context, in sealed.ResealInput) (sealed.ResealPending, error) {
		var p sealed.ResealPending
		row := serverKeyRow(t, m)
		_, stale, err := toast.ResealServerKey(in.Sealer, row.Private)
		switch {
		case errors.Is(err, sealed.ErrInvalid):
			p.Unopenable = append(p.Unopenable, "server_key")
		case err != nil:
			return p, err
		case stale:
			p.Stale++
		}
		return p, nil
	}
	reseal := func(ctx context.Context, in sealed.ResealInput) (int, error) {
		row := serverKeyRow(t, m)
		v, stale, err := toast.ResealServerKey(in.Sealer, row.Private)
		switch {
		case errors.Is(err, sealed.ErrInvalid) || err == nil && !stale:
			return 0, nil
		case err != nil:
			return 0, err
		}
		row.Private = v
		return 1, m.Update(ctx, func(tx toast.Tx) error { return tx.PutServerKey(row) })
	}
	return sealed.ResealHook{Pending: pending, Reseal: reseal}
}

func serverKeyRow(t *testing.T, m *MemStore) toast.ServerKeyRow {
	t.Helper()
	var row toast.ServerKeyRow
	if err := m.View(t.Context(), func(tx toast.Tx) error {
		var found bool
		var err error
		if row, found, err = tx.ServerKey(); err == nil && !found {
			err = errors.New("no server key row")
		}
		return err
	}); err != nil {
		t.Fatalf("ServerKey: %v", err)
	}
	return row
}

func TestResealServerKey(t *testing.T) {
	keys, err := sealed.OpenKeyFile(t.Context(), filepath.Join(t.TempDir(), "keys", "sealing.key"))
	if err != nil {
		t.Fatalf("OpenKeyFile: %v", err)
	}
	t.Cleanup(func() { _ = keys.Close() })
	if err := keys.Create(t.Context()); err != nil {
		t.Fatalf("Create: %v", err)
	}
	clk := NewClock(suiteStart)
	m := NewMemStore(0, clk.Now)
	onKeys := WithConfig(func(c *toast.Config) { c.Sealer = keys.Sealer() })
	NewHarness(t, testdata.Table(), clk, m, m.Expire, onKeys)
	made := serverKeyRow(t, m)

	t.Run("a value the current key sealed answers unchanged and not stale", func(t *testing.T) {
		v, stale, err := toast.ResealServerKey(keys.Sealer(), made.Private)
		if err != nil || stale || v != made.Private {
			t.Errorf("ResealServerKey = %q, %v, %v; want the value unchanged, false, nil", v, stale, err)
		}
	})
	t.Run("a sealer holding none of the value's keys answers ErrInvalid", func(t *testing.T) {
		if _, _, err := toast.ResealServerKey(sealed.NewEphemeral(), made.Private); !errors.Is(err, sealed.ErrInvalid) {
			t.Errorf("ResealServerKey under another sealer = %v, want sealed.ErrInvalid", err)
		}
	})
	t.Run("a value that is not a sealed value answers ErrInvalid", func(t *testing.T) {
		if _, _, err := toast.ResealServerKey(keys.Sealer(), "not-sealed"); !errors.Is(err, sealed.ErrInvalid) {
			t.Errorf("ResealServerKey of a malformed value = %v, want sealed.ErrInvalid", err)
		}
	})
	t.Run("a sealer holding no key answers ErrNoKey, never ErrInvalid", func(t *testing.T) {
		_, _, err := toast.ResealServerKey(&sealed.Sealer{}, made.Private)
		if !errors.Is(err, sealed.ErrNoKey) || errors.Is(err, sealed.ErrInvalid) {
			t.Errorf("ResealServerKey under a keyless sealer = %v, want sealed.ErrNoKey alone", err)
		}
	})
	rotate := sealed.RotateInput{KeyFile: keys, Hooks: map[string]sealed.ResealHook{"toast.server_key": serverKeyHook(t, m)}}
	if code := sealed.RunRotateKey(t.Context(), rotate, nil, io.Discard, io.Discard); code != 0 {
		t.Fatalf("rotate-key exit %d, want 0 with the server key resealed", code)
	}
	resealed := serverKeyRow(t, m)
	t.Run("rotate-key's reseal seals the private key under the new key", func(t *testing.T) {
		if resealed.Private == made.Private {
			t.Error("the server key's Private is unchanged after rotate-key")
		}
		if _, stale, err := toast.ResealServerKey(keys.Sealer(), resealed.Private); err != nil || stale {
			t.Errorf("ResealServerKey after the rotation = %v, %v; want current", stale, err)
		}
	})
	t.Run("toast's key open keeps the resealed pair", func(t *testing.T) {
		NewHarness(t, testdata.Table(), clk, m, m.Expire, onKeys)
		got := serverKeyRow(t, m)
		keyID, public, private := got.KeyID == made.KeyID, string(got.Public) == string(made.Public), got.Private == resealed.Private
		if !keyID || !public || !private {
			t.Errorf("after a restart: KeyID kept %v, Public kept %v, Private kept as resealed %v; want all true", keyID, public, private)
		}
	})
}
