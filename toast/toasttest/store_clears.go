package toasttest

import (
	"cmp"
	"errors"
	"slices"

	"github.com/cplieger/go/toast"
)

func clearCases() []storeCase {
	return []storeCase{
		{name: "a new store reports no clear", run: noClears},
		{name: "a grants group clear empties the group and keeps installations", run: grantsClear},
		{name: "a toast_rows clear from toasts empties the group and its cascade", run: func(e *env) { rowsClear(e, tableToasts) }},
		{name: "a toast_rows clear from windows empties the group and its cascade", run: func(e *env) { rowsClear(e, tableWindows) }},
		{name: "a toast_rows clear from window_values empties the group and its cascade", run: func(e *env) { rowsClear(e, tableValues) }},
		{name: "a clear stays reported until AckClear commits its token", run: clearToken},
	}
}

func noClears(e *env) {
	if got := read(e, func(tx toast.Tx) ([]toast.Clear, error) { return tx.Clears() }); len(got) != 0 {
		e.t.Errorf("Clears of a new store = %+v, want none", got)
	}
}

// memStore answers the case's store as a MemStore, the one store the
// suite can make report a clear or hold a row that does not open; another
// store runs these cases in its own tests.
func (e *env) memStore() *MemStore {
	m, ok := e.store.(*MemStore)
	if !ok {
		e.t.Skip("toast.Store has no call that causes this case's state; the store's own tests cover it")
	}
	return m
}

// ackAll reads the clears and acknowledges each in one Update, answering
// them as table, reason and cause.
func (e *env) ackAll() [][3]string {
	var out [][3]string
	e.update(func(tx toast.Tx) error {
		clears, err := tx.Clears()
		if err != nil {
			return err
		}
		for _, c := range clears {
			out = append(out, [3]string{c.Table, c.Reason, c.Cause})
			if err := tx.AckClear(c.Token); err != nil {
				return err
			}
		}
		return nil
	})
	slices.SortFunc(out, func(a, b [3]string) int { return cmp.Compare(a[0], b[0]) })
	return out
}

func grantsClear(e *env) {
	m := e.memStore()
	e.update(func(tx toast.Tx) error {
		return errors.Join(
			tx.PutInstallation(e.installation(inst1)),
			tx.PutSubscription(e.subscription(sub1, receiver1, inst1)),
			tx.PutServerKey(toast.ServerKeyRow{KeyID: keyID, Public: []byte{4}}),
			tx.PutCursorAndCheckpoint(toast.Cursor{Epoch: "e1", Seq: 3}),
			tx.PutPreferences(toast.PreferencesRow{Account: receiver1, Preset: standard}),
		)
	})
	if err := m.reportClear(e.t.Context(), tableServerKey); err != nil {
		e.t.Fatalf("reportClear: %v", err)
	}
	want := [][3]string{
		{tableCheckpoint, reasonGroup, tableServerKey},
		{tableCursors, reasonGroup, tableServerKey},
		{tableServerKey, reasonFormat, ""},
		{tableSubscriptions, reasonGroup, tableServerKey},
	}
	if got := e.ackAll(); !slices.Equal(got, want) {
		e.t.Errorf("Clears = %v, want %v", got, want)
	}
	e.view(func(tx toast.Tx) error {
		_, key, err1 := tx.ServerKey()
		_, cur, err2 := tx.Cursor()
		_, cp, err3 := tx.Checkpoint()
		_, sub, err4 := tx.Subscription(sub1)
		_, inst, err5 := tx.Installation(inst1)
		_, pref, err6 := tx.Preferences(receiver1)
		if key || cur || cp || sub {
			e.t.Errorf("after the clear: key %v, cursor %v, checkpoint %v, subscription %v; want none", key, cur, cp, sub)
		}
		if !inst || !pref {
			e.t.Errorf("after the clear: installation %v, preferences %v; want both kept", inst, pref)
		}
		return errors.Join(err1, err2, err3, err4, err5, err6)
	})
}

// rowsClear clears from table, one of toast_rows, and checks the group and
// the deliveries cascade went with it.
func rowsClear(e *env, table string) {
	m := e.memStore()
	member := e.open(toast1, receiver1, subjectA)
	member.Window = window1
	e.update(func(tx toast.Tx) error {
		_, err := tx.AddSeen(window1, [8]byte{1})
		return errors.Join(
			tx.PutToast(member),
			tx.PutWindow(e.window(window1, kindFold, receiver1, "")),
			err,
			tx.PutDelivery(toast.DeliveryRow{ToastID: toast1, SubscriptionID: sub1, State: toast.DeliveryPending}),
			tx.PutCondition(toast.ConditionRow{Kind: kindA, Subject: subjectA, Present: true}),
		)
	})
	if err := m.reportClear(e.t.Context(), table); err != nil {
		e.t.Fatalf("reportClear: %v", err)
	}
	want := [][3]string{{tableDeliveries, reasonCascade, tableToasts}}
	for _, t := range []string{tableToasts, tableValues, tableWindows} {
		if t == table {
			want = append(want, [3]string{t, reasonFormat, ""})
		} else {
			want = append(want, [3]string{t, reasonGroup, table})
		}
	}
	if got := e.ackAll(); !slices.Equal(got, want) {
		e.t.Errorf("Clears = %v, want %v", got, want)
	}
	if _, ok := e.readToast(toast1); ok {
		e.t.Error("the toast row survived the clear")
	}
	e.view(func(tx toast.Tx) error {
		_, win, err1 := tx.Window(window1)
		d, err2 := tx.DeliveriesOf(toast1)
		_, cond, err3 := tx.Condition(kindA, subjectA)
		if win || len(d) != 0 {
			e.t.Errorf("after the clear: window %v, deliveries %d; want none", win, len(d))
		}
		if !cond {
			e.t.Error("the clear took a condition, outside its group")
		}
		return errors.Join(err1, err2, err3)
	})
	e.putWindows(e.window(window1, kindFold, receiver1, ""))
	if !seen(e, window1, [8]byte{1}) {
		e.t.Error("the clear left the window's values")
	}
}

func clearToken(e *env) {
	m := e.memStore()
	if err := m.reportClear(e.t.Context(), tableConditions); err != nil {
		e.t.Fatalf("reportClear: %v", err)
	}
	boom := errors.New("boom")
	err := e.store.Update(e.t.Context(), func(tx toast.Tx) error {
		clears, err := tx.Clears()
		if err != nil || len(clears) != 1 {
			return errors.Join(err, errors.New("Clears answers no single clear"))
		}
		if err := tx.AckClear(clears[0].Token); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		e.t.Fatalf("Update = %v, want fn's error", err)
	}
	if got, want := e.ackAll(), [][3]string{{tableConditions, reasonFormat, ""}}; !slices.Equal(got, want) {
		e.t.Errorf("Clears after a failed acknowledgement = %v, want %v", got, want)
	}
	if got := read(e, func(tx toast.Tx) ([]toast.Clear, error) { return tx.Clears() }); len(got) != 0 {
		e.t.Errorf("Clears after AckClear committed = %+v, want none", got)
	}
}
