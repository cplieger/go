package toasttest

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/toast/internal/store"
	"github.com/cplieger/go/toast/toasttest/testdata"
)

const (
	receiver1 = "receiver-1"
	toast1    = "toast-1"
	sub1      = "sub-1"
	sub2      = "sub-2"
	inst1     = "inst-1"
	inst2     = "inst-2"
)

var (
	suiteStart  = time.Date(2026, time.December, 17, 9, 0, 0, 0, time.UTC)
	farFuture   = time.Date(9999, time.December, 31, 0, 0, 0, 0, time.UTC)
	errReadDown = errors.New("store reads down")
)

// putSub writes a subscription at endpoint, with its device where that is not
// stored yet, as a test's setup. An empty endpoint is one of its own.
func putSub(tx *store.Tx, s store.Subscription, endpoint string) error {
	if s.Installation == "" {
		s.Installation = "device-of-" + s.ID
	}
	if endpoint == "" {
		endpoint = "https://fcm.googleapis.com/fcm/send/" + s.ID
	}
	_, found, err := tx.Installation(s.Installation)
	if err != nil {
		return err
	}
	if !found {
		if err := tx.PutInstallation(&store.Installation{ID: s.Installation, Account: s.Account, CreatedAt: s.CreatedAt}); err != nil {
			return err
		}
	}
	if err := s.Seal(testdata.Sealer(), store.Keys{Endpoint: endpoint}); err != nil {
		return err
	}
	return tx.PutSubscription(&s)
}

// owes writes toast1 of account with a pending delivery to a subscription.
func owes(tx *store.Tx, account, subscription string) error {
	return errors.Join(
		tx.PutToast(&store.Toast{
			ID: toast1, Receiver: account, Kind: testdata.KindItemFailed, Subject: "owed", State: store.Open, Push: store.Push{State: store.PushSent},
		}),
		tx.PutDelivery(&store.Delivery{ToastID: toast1, SubscriptionID: subscription, State: store.DeliveryPending, NextAt: serviceStart}),
	)
}

// keysOf opens a stored subscription's address and keys.
func keysOf(t *testing.T, s store.Subscription) store.Keys {
	t.Helper()
	keys, err := s.Open(testdata.Sealer())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return keys
}

// moveSub gives a stored subscription other keys.
func (r *rig) moveSub(id string, change func(*store.Keys)) {
	r.t.Helper()
	sub, _ := r.subscription(id)
	keys := keysOf(r.t, sub)
	change(&keys)
	if err := sub.Seal(testdata.Sealer(), keys); err != nil {
		r.t.Fatalf("Seal: %v", err)
	}
	r.update(func(tx *store.Tx) error { return tx.PutSubscription(&sub) })
}

// breaks makes every write the trigger's head names fail, until mend.
func breaks(t *testing.T, db *sqlitestore.DB, head string) (mend func()) {
	t.Helper()
	run := func(statement string) {
		t.Helper()
		if err := db.Save(context.WithoutCancel(t.Context()), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := tx.ExecContext(ctx, statement)
			return err
		}); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	run("create trigger broken before " + head + " begin select raise(abort, 'store down'); end")
	return func() { t.Helper(); run("drop trigger broken") }
}

// saves is how many saves are on the disk.
func saves(t *testing.T, db *sqlitestore.DB) uint64 {
	t.Helper()
	s, err := db.State(t.Context())
	if err != nil {
		t.Fatalf("State: %v", err)
	}
	return s.Saves
}

func ids(rows []store.Toast) []string {
	out := make([]string, len(rows))
	for i := range rows {
		out[i] = rows[i].ID
	}
	return out
}

func same(a, b any) bool { return reflect.DeepEqual(a, b) }
