package toasttest

import (
	"context"
	"testing"
	"time"

	"github.com/cplieger/go/toast"
)

func TestMemStorePassesStore(t *testing.T) {
	Store(t, func(_ *testing.T, bound int, now func() time.Time) (toast.Store, func(context.Context) error) {
		m := NewMemStore(bound, now)
		return m, m.Expire
	})
}
