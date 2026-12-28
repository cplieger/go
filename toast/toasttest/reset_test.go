package toasttest

import (
	"testing"

	"github.com/cplieger/go/toast/internal/store"
)

// TestResetStopsAtAFailedDelete fails a delete in the middle: the app's save
// ends with it, and everything stands as before.
func TestResetStopsAtAFailedDelete(t *testing.T) {
	r, _, created := newPushRig(t)
	r.raise(password("acc:1"))
	before := r.checkpoint()
	mend := breaks(t, r.db, "delete on toast_devices")
	err := r.try(func(tx *store.Tx) error { return r.svc.Reset(tx.Context(), tx.DB(), "epoch-2", 30) })
	mend()
	if err == nil {
		t.Error("Reset with a delete failing = nil, want its error")
	}
	if got := r.checkpoint(); got != before {
		t.Errorf("the cursor after a failed Reset = %d, want %d kept", got, before)
	}
	if _, found := r.subscription(created.ID); !found || len(r.rows(alice)) != 1 {
		t.Error("a failed Reset deleted something")
	}
}
