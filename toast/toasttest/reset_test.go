package toasttest

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/toasttest/testdata"
)

// writeLog records the name of every Tx write in the order it is called,
// and answers deletePeople, when set, from DeletePeople without calling it.
type writeLog struct {
	deletePeople error
	calls        []string
}

type loggedTx struct {
	toast.Tx
	log *writeLog
}

func (l loggedTx) note(name string) { l.log.calls = append(l.log.calls, name) }

func (l loggedTx) PutToast(r toast.ToastRow) error {
	l.note("PutToast")
	return l.Tx.PutToast(r)
}

func (l loggedTx) PutPush(id string, p toast.Push) error {
	l.note("PutPush")
	return l.Tx.PutPush(id, p)
}

func (l loggedTx) PutDelivery(r toast.DeliveryRow) error {
	l.note("PutDelivery")
	return l.Tx.PutDelivery(r)
}

func (l loggedTx) DeleteDelivery(toastID, subscriptionID string) error {
	l.note("DeleteDelivery")
	return l.Tx.DeleteDelivery(toastID, subscriptionID)
}

func (l loggedTx) PutCondition(r toast.ConditionRow) error {
	l.note("PutCondition")
	return l.Tx.PutCondition(r)
}

func (l loggedTx) AddSeen(window string, hash [8]byte) (bool, error) {
	l.note("AddSeen")
	return l.Tx.AddSeen(window, hash)
}

func (l loggedTx) PutWindow(r toast.WindowRow) error {
	l.note("PutWindow")
	return l.Tx.PutWindow(r)
}

func (l loggedTx) DeleteWindow(id string) error {
	l.note("DeleteWindow")
	return l.Tx.DeleteWindow(id)
}

func (l loggedTx) PutPreferences(r toast.PreferencesRow) error {
	l.note("PutPreferences")
	return l.Tx.PutPreferences(r)
}

func (l loggedTx) PutInstallation(r toast.InstallationRow) error {
	l.note("PutInstallation")
	return l.Tx.PutInstallation(r)
}

func (l loggedTx) DeleteInstallation(id string) error {
	l.note("DeleteInstallation")
	return l.Tx.DeleteInstallation(id)
}

func (l loggedTx) PutSubscription(r toast.SubscriptionRow) error {
	l.note("PutSubscription")
	return l.Tx.PutSubscription(r)
}

func (l loggedTx) DeleteSubscription(id string) error {
	l.note("DeleteSubscription")
	return l.Tx.DeleteSubscription(id)
}

func (l loggedTx) DeleteUnopenable() (int, error) {
	l.note("DeleteUnopenable")
	return l.Tx.DeleteUnopenable()
}

func (l loggedTx) MarkForgotten(account string) error {
	l.note("MarkForgotten")
	return l.Tx.MarkForgotten(account)
}

func (l loggedTx) DeleteAccount(account string) error {
	l.note("DeleteAccount")
	return l.Tx.DeleteAccount(account)
}

func (l loggedTx) DeletePeople() error {
	l.note("DeletePeople")
	if l.log.deletePeople != nil {
		return l.log.deletePeople
	}
	return l.Tx.DeletePeople()
}

func (l loggedTx) PutServerKey(r toast.ServerKeyRow) error {
	l.note("PutServerKey")
	return l.Tx.PutServerKey(r)
}

func (l loggedTx) PutCursorAndCheckpoint(c toast.Cursor) error {
	l.note("PutCursorAndCheckpoint")
	return l.Tx.PutCursorAndCheckpoint(c)
}

func (l loggedTx) AckClear(token string) error {
	l.note("AckClear")
	return l.Tx.AckClear(token)
}

// resetRig is a Harness over a MemStore whose write transactions log their
// writes, with a subscription, a toast and preferences stored.
func resetRig(t *testing.T) (*Harness, *txStore, *writeLog) {
	t.Helper()
	clk := NewClock(suiteStart)
	m := NewMemStore(0, clk.Now)
	log := &writeLog{}
	store := &txStore{MemStore: m, update: func(tx toast.Tx) toast.Tx { return loggedTx{tx, log} }}
	h := NewHarness(t, testdata.Table(), clk, store, m.Expire)
	h.SetHead(5)
	h.Service().MarkReady()
	h.Commit(func(txn toast.Txn) error { return h.Service().Raise(txn, password("acc:1")) })
	h.Advance(time.Minute)
	log.calls = nil
	return h, store, log
}

func TestResetDeletesPeopleFirst(t *testing.T) {
	h, store, log := resetRig(t)
	if err := store.Update(t.Context(), func(tx toast.Tx) error {
		return h.Service().Reset(toast.WrapTxn(tx), "epoch-2", 30)
	}); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if len(log.calls) == 0 || log.calls[0] != "DeletePeople" {
		t.Errorf("Reset's writes = %v, want DeletePeople first", log.calls)
	}
	for _, want := range []string{"PutCursorAndCheckpoint", "PutServerKey"} {
		if !slices.Contains(log.calls, want) {
			t.Errorf("Reset's writes = %v, want %s after DeletePeople", log.calls, want)
		}
	}
}

func TestResetStopsAtAFailedDeletePeople(t *testing.T) {
	h, store, log := resetRig(t)
	refused := errors.New("store refused the delete")
	log.deletePeople = refused
	before := cursorOf(t, store.MemStore)
	err := store.Update(t.Context(), func(tx toast.Tx) error {
		return h.Service().Reset(toast.WrapTxn(tx), "epoch-2", 30)
	})
	if !errors.Is(err, refused) {
		t.Errorf("Reset with DeletePeople failing = %v, want its error", err)
	}
	if !slices.Equal(log.calls, []string{"DeletePeople"}) {
		t.Errorf("Reset's writes = %v, want only the failed DeletePeople", log.calls)
	}
	if got := cursorOf(t, store.MemStore); got != before {
		t.Errorf("the cursor after a failed Reset = %+v, want %+v kept", got, before)
	}
}

func cursorOf(t *testing.T, m *MemStore) toast.Cursor {
	t.Helper()
	var c toast.Cursor
	if err := m.View(t.Context(), func(tx toast.Tx) error {
		var err error
		c, _, err = tx.Cursor()
		return err
	}); err != nil {
		t.Fatalf("Cursor: %v", err)
	}
	return c
}
