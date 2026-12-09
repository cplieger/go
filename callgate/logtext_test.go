package callgate_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/callgate"
)

// storeMarker stands for what an adapter's error text can hold: a path, a
// key, a row.
const storeMarker = "/var/lib/app/disables.db"

// TestStoreErrorTextNotLogged: a store failure is logged with its error's
// class, never its text.
func TestStoreErrorTextNotLogged(t *testing.T) {
	plain := fmt.Errorf("open %s: permission denied", storeMarker)
	deadline := fmt.Errorf("read %s: %w", storeMarker, context.DeadlineExceeded)
	canceled := fmt.Errorf("read %s: %w", storeMarker, context.Canceled)
	for _, tc := range []struct {
		run   func(t *testing.T, mod func(*callgate.Config))
		name  string
		class string
	}{
		{name: "put_fails", class: `err_class="store error"`, run: func(t *testing.T, mod func(*callgate.Config)) {
			st := newStore()
			b := newGate(t, st, mod).Bind(t.Context(), secret("key-a"))
			_ = b.Call(t.Context(), callgate.Person, returns(nil))
			st.fault(&st.putErr, plain)
			_ = b.Call(t.Context(), callgate.Person, returns(attributedRefused()))
		}},
		{name: "hash_fails_deadline", class: `err_class="deadline exceeded"`, run: func(t *testing.T, mod func(*callgate.Config)) {
			st := newStore()
			b := newGate(t, st, mod).Bind(t.Context(), secret("key-a"))
			_ = b.Call(t.Context(), callgate.Person, returns(nil))
			st.fault(&st.hashErr, deadline)
			_ = b.Call(t.Context(), callgate.Person, returns(attributedRefused()))
		}},
		{name: "read_fails_canceled", class: `err_class="context canceled"`, run: func(t *testing.T, mod func(*callgate.Config)) {
			st := newStore()
			st.fault(&st.readErr, canceled)
			_ = newGate(t, st, mod).Bind(t.Context(), secret("key-a")).Call(t.Context(), callgate.Person, returns(nil))
		}},
		{name: "verify_fails", class: `err_class="store error"`, run: func(t *testing.T, mod func(*callgate.Config)) {
			st := newStore()
			st.recs[service] = []callgate.Record{{At: time.Now(), Fingerprint: "fp:other"}}
			st.fault(&st.hashErr, plain)
			_ = newGate(t, st, mod).Bind(t.Context(), secret("key-a")).Call(t.Context(), callgate.Person, returns(nil))
		}},
		{name: "prune_fails", class: `err_class="store error"`, run: func(t *testing.T, mod func(*callgate.Config)) {
			ws := &writeStore{}
			g := newGate(t, newStore(), mod, func(c *callgate.Config) {
				c.WriteCap = &callgate.WriteCap{Store: ws, Windows: []callgate.WriteWindow{{Limit: 1, Window: time.Hour}}}
			})
			ws.fail(nil, nil, plain)
			if err := write(t, g.Bind(t.Context(), secret("key-a")), g.Wrap(&upstream{})); err != nil {
				t.Fatalf("a write with a failing prune: %v; want it sent", err)
			}
		}},
	} {
		inBubble(t, tc.name, func(t *testing.T) {
			logs, buf := logTo()
			tc.run(t, logs)
			got := buf.String()
			if !strings.Contains(got, "level=ERROR") || !strings.Contains(got, tc.class) {
				t.Errorf("logs = %q, want an ERROR line with %s", got, tc.class)
			}
			if strings.Contains(got, storeMarker) {
				t.Errorf("logs = %q, hold the store error's text", got)
			}
		})
	}
}
