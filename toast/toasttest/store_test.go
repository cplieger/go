package toasttest

import (
	"context"
	"errors"
	"sync/atomic"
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

func TestSyncComparesTimesAsInstants(t *testing.T) {
	clk := NewClock(suiteStart)
	m := NewMemStore(0, clk.Now)
	zone := func(tx toast.Tx) toast.Tx { return zoneTx{tx} }
	syncUnchanged(&env{t: t, store: &txStore{MemStore: m, update: zone, view: zone}, expire: m.Expire, clock: clk})
}

// txStore is a MemStore whose transactions update and view wrap; a nil
// wrap leaves the transaction as it is. In wraps as Update does.
type txStore struct {
	*MemStore
	update, view func(toast.Tx) toast.Tx
}

type wrappedTx struct{ toast.Tx }

func wrapWith(wrap func(toast.Tx) toast.Tx, tx toast.Tx) wrappedTx {
	if wrap == nil {
		return wrappedTx{tx}
	}
	return wrappedTx{wrap(tx)}
}

func (s *txStore) Update(ctx context.Context, fn func(toast.Tx) error) error {
	return s.MemStore.Update(ctx, func(tx toast.Tx) error { return fn(wrapWith(s.update, tx)) })
}

func (s *txStore) View(ctx context.Context, fn func(toast.Tx) error) error {
	return s.MemStore.View(ctx, func(tx toast.Tx) error { return fn(wrapWith(s.view, tx)) })
}

func (s *txStore) In(txn toast.Txn) (toast.Tx, error) {
	if tx, ok := txn.Unwrap().(wrappedTx); ok {
		return tx, nil
	}
	tx, err := s.MemStore.In(txn)
	return wrapWith(s.update, tx), err
}

var errReadDown = errors.New("store reads down")

// failViewStore fails every View while fail is set.
type failViewStore struct {
	*MemStore
	fail atomic.Bool
}

func (s *failViewStore) View(ctx context.Context, fn func(toast.Tx) error) error {
	if s.fail.Load() {
		return errReadDown
	}
	return s.MemStore.View(ctx, fn)
}

// zoneTx reads every condition's material times back in another zone, as a
// store decoding with time.Unix does under a TZ that is not UTC.
type zoneTx struct{ toast.Tx }

func (z zoneTx) Condition(kind, subject string) (toast.ConditionRow, bool, error) {
	row, ok, err := z.Tx.Condition(kind, subject)
	material := make(map[string]any, len(row.Material))
	for name, v := range row.Material {
		if at, isTime := v.(time.Time); isTime {
			v = at.In(time.FixedZone("UTC+1", 3600))
		}
		material[name] = v
	}
	row.Material = material
	return row, ok, err
}
