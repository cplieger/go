package toasttest

import (
	"errors"
	"slices"
	"time"

	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/toasttest/testdata"
)

func rowCases() []storeCase {
	return []storeCase{
		{name: "deliveries keep every field and list in subscription order", run: deliveries},
		{name: "DueDeliveries answers pending rows in time order", run: dueDeliveries},
		{name: "conditions keep every field and list in subject order", run: conditions},
		{name: "a condition with an empty subject is the kind's own row", run: kindCondition},
		{name: "a Sync with unchanged material facts rewrites nothing", run: syncUnchanged},
		{name: "a window row keeps every field", run: windowRoundTrip},
		{name: "LatestWindow answers the group's latest start", run: latestWindow},
		{name: "DueWindows answers unsettled fold windows in end order", run: dueWindows},
		{name: "OpenWindows and CarriedWindows answer a digest kind's windows", run: digestWindows},
		{name: "Members answers the rows whose Window is it", run: members},
		{name: "AddSeen answers whether a hash is new to the window", run: addSeen},
		{name: "DeleteWindow takes its values and no other window's", run: deleteWindow},
	}
}

func deliveries(e *env) {
	at := e.clock.Now()
	want := toast.DeliveryRow{
		NextAt: at.Add(time.Minute), SettledAt: at.Add(2 * time.Minute), FirstAt: at, ToastID: toast1, SubscriptionID: sub2,
		Attempts: 3, Turn: 2, HasAt: at.Add(3 * time.Minute), State: toast.DeliveryFailed, Locked: true,
	}
	e.update(func(tx toast.Tx) error {
		return errors.Join(
			tx.PutDelivery(want),
			tx.PutDelivery(toast.DeliveryRow{ToastID: toast1, SubscriptionID: sub1, State: toast.DeliveryPending}),
			tx.PutDelivery(toast.DeliveryRow{ToastID: toast2, SubscriptionID: sub1, State: toast.DeliveryPending}),
		)
	})
	of := func() []toast.DeliveryRow {
		return read(e, func(tx toast.Tx) ([]toast.DeliveryRow, error) { return tx.DeliveriesOf(toast1) })
	}
	rows := of()
	if len(rows) != 2 || rows[0].SubscriptionID != sub1 || !same(rows[1], want) {
		e.t.Fatalf("DeliveriesOf = %+v, want %s then %+v", rows, sub1, want)
	}
	e.update(func(tx toast.Tx) error {
		return errors.Join(
			tx.PutDelivery(toast.DeliveryRow{ToastID: toast1, SubscriptionID: sub1, Attempts: 2, State: toast.DeliveryAccepted}),
			tx.DeleteDelivery(toast1, sub2),
			tx.DeleteDelivery(toast3, sub3),
		)
	})
	rows = of()
	if len(rows) != 1 || rows[0].Attempts != 2 || rows[0].State != toast.DeliveryAccepted {
		e.t.Errorf("DeliveriesOf after a replace and a delete = %+v, want the replaced %s alone", rows, sub1)
	}
}

func dueDeliveries(e *env) {
	at := e.clock.Now()
	pending := func(id string, after time.Duration) toast.DeliveryRow {
		return toast.DeliveryRow{NextAt: at.Add(after), ToastID: id, SubscriptionID: sub1, State: toast.DeliveryPending}
	}
	settled := pending(toast4, time.Second)
	settled.State = toast.DeliveryAccepted
	e.update(func(tx toast.Tx) error {
		return errors.Join(
			tx.PutDelivery(pending(toast1, 3*time.Minute)),
			tx.PutDelivery(pending(toast2, time.Minute)),
			tx.PutDelivery(pending(toast3, 2*time.Minute)),
			tx.PutDelivery(pending("toast-5", 5*time.Minute)),
			tx.PutDelivery(settled),
		)
	})
	due := func(before time.Duration, limit int) []string {
		rows := read(e, func(tx toast.Tx) ([]toast.DeliveryRow, error) { return tx.DueDeliveries(at.Add(before), limit) })
		out := make([]string, len(rows))
		for i := range rows {
			out[i] = rows[i].ToastID
		}
		return out
	}
	if got, want := due(4*time.Minute, 10), []string{toast2, toast3, toast1}; !slices.Equal(got, want) {
		e.t.Errorf("DueDeliveries = %v, want %v", got, want)
	}
	if got, want := due(4*time.Minute, 1), []string{toast2}; !slices.Equal(got, want) {
		e.t.Errorf("DueDeliveries with limit 1 = %v, want %v", got, want)
	}
	if got := due(time.Minute, 10); len(got) != 0 {
		e.t.Errorf("DueDeliveries before the earliest = %v, want none", got)
	}
}

// kindCondition: toast keeps one row per condition kind under the empty
// subject, recording that the kind's baseline Sync ran.
func kindCondition(e *env) {
	at := e.clock.Now()
	mark := toast.ConditionRow{Since: at, Kind: kindA, Present: true}
	e.update(func(tx toast.Tx) error {
		return errors.Join(tx.PutCondition(mark), tx.PutCondition(toast.ConditionRow{Kind: kindA, Subject: subjectA, Present: true}))
	})
	got := read(e, func(tx toast.Tx) (toast.ConditionRow, error) {
		r, _, err := tx.Condition(kindA, "")
		return r, err
	})
	if !same(got, mark) {
		e.t.Errorf("Condition(kind, \"\") = %+v, want %+v", got, mark)
	}
	rows := read(e, func(tx toast.Tx) ([]toast.ConditionRow, error) { return collect(tx.ConditionsOf(kindA)) })
	if len(rows) != 2 || rows[0].Subject != "" || rows[1].Subject != subjectA {
		e.t.Errorf("ConditionsOf = %+v, want the kind's row first, then %s", rows, subjectA)
	}
}

func conditions(e *env) {
	at := e.clock.Now()
	want := toast.ConditionRow{Since: at, ClearedAt: at.Add(time.Hour), Material: map[string]any{"count": int64(4)}, Kind: kindA, Subject: subjectB, Toast: toast1}
	e.update(func(tx toast.Tx) error {
		return errors.Join(
			tx.PutCondition(want),
			tx.PutCondition(toast.ConditionRow{Kind: kindA, Subject: subjectA, Present: true}),
			tx.PutCondition(toast.ConditionRow{Kind: kindB, Subject: subjectA, Present: true}),
		)
	})
	got := read(e, func(tx toast.Tx) (toast.ConditionRow, error) {
		r, _, err := tx.Condition(kindA, subjectB)
		return r, err
	})
	if !same(got, want) {
		e.t.Errorf("Condition = %+v, want %+v", got, want)
	}
	rows := read(e, func(tx toast.Tx) ([]toast.ConditionRow, error) { return collect(tx.ConditionsOf(kindA)) })
	if len(rows) != 2 || rows[0].Subject != subjectA || rows[1].Subject != subjectB {
		e.t.Errorf("ConditionsOf = %+v, want %s then %s of %s", rows, subjectA, subjectB, kindA)
	}
	if found := read(e, func(tx toast.Tx) (bool, error) { _, ok, err := tx.Condition(kindB, subjectB); return ok, err }); found {
		e.t.Error("Condition answers a row never written")
	}
}

// syncUnchanged runs a Service over the store: a second Sync with the same
// material facts, a time and an integer among them, must find them equal as
// the store reads them back, or each Sync would replace the toast again.
func syncUnchanged(e *env) {
	const since, tries = "since", "tries"
	tb := testdata.Table()
	k := tb.Kinds[slices.IndexFunc(tb.Kinds, func(k toast.Kind) bool { return k.Name == testdata.KindItemStalled })]
	k.Facts = append(slices.Clone(k.Facts), toast.Fact{Name: since, Cap: 16, Time: true}, toast.Fact{Name: tries, Cap: 4})
	k.Material, k.RaiseAfterClear = []string{"stage", since, tries}, true
	for _, entries := range tb.Words.Entries {
		if w, ok := entries[testdata.KindItemStalled]; ok {
			w.Body += " {since} {tries}"
			entries[testdata.KindItemStalled] = w
		}
	}
	tb.Kinds = append(slices.DeleteFunc(tb.Kinds, func(k toast.Kind) bool { return k.Name == testdata.KindItemStalled }), k)
	h := NewHarness(e.t, tb, e.clock, e.store, e.expire)
	present := toast.Present{Subject: subjectA, To: toast.Starter(receiver1), Facts: map[string]any{
		"item": "x", "stage": "copy", since: suiteStart.Add(-time.Hour), tries: 3,
	}}
	state := func() (toast.ConditionRow, toast.ToastRow) {
		var cond toast.ConditionRow
		var row toast.ToastRow
		e.view(func(tx toast.Tx) error {
			var err error
			if cond, _, err = tx.Condition(testdata.KindItemStalled, subjectA); err != nil {
				return err
			}
			row, _, err = tx.OpenToast(receiver1, subjectA)
			return err
		})
		return cond, row
	}
	sync := func() {
		h.Commit(func(txn toast.Txn) error {
			return h.Service().Sync(txn, testdata.KindItemStalled, []toast.Present{present})
		})
	}
	sync()
	cond, row := state()
	if row.ID == "" {
		e.t.Fatal("the first Sync raised nothing")
	}
	e.advance(time.Minute)
	sync()
	if gotCond, got := state(); !same(gotCond, cond) || got.Rev != row.Rev || !got.RaisedAt.Equal(row.RaisedAt) {
		e.t.Errorf("after an unchanged Sync: condition %+v, toast rev %d raised %v; want %+v, rev %d raised %v",
			gotCond, got.Rev, got.RaisedAt, cond, row.Rev, row.RaisedAt)
	}
}

// window answers an open digest window started now.
func (e *env) window(id, kind, receiver, group string) toast.WindowRow {
	return toast.WindowRow{Start: e.clock.Now(), ID: id, Receiver: receiver, Kind: kind, Group: group}
}

func (e *env) putWindows(rows ...toast.WindowRow) {
	e.t.Helper()
	e.update(func(tx toast.Tx) error {
		errs := make([]error, 0, len(rows))
		for i := range rows {
			errs = append(errs, tx.PutWindow(rows[i]))
		}
		return errors.Join(errs...)
	})
}

func windowIDs(rows []toast.WindowRow) []string {
	out := make([]string, len(rows))
	for i := range rows {
		out[i] = rows[i].ID
	}
	return out
}

func windowRoundTrip(e *env) {
	at := e.clock.Now()
	want := toast.WindowRow{
		Start: at, End: at.Add(time.Hour), Last: at.Add(-24 * time.Hour), Delivered: at.Add(2 * time.Hour),
		Counts: map[string]int{"better": 2, "gone": 1}, ID: window1, Receiver: receiver1, Kind: kindFold, Group: "sonarr",
		Label: "Sonarr", Toast: toast1, Named: []string{"Show A", "Show B"}, Members: 3, Open: 2, Distinct: 5, Settled: true,
	}
	e.putWindows(want)
	got := read(e, func(tx toast.Tx) (toast.WindowRow, error) { r, _, err := tx.Window(window1); return r, err })
	if !same(got, want) {
		e.t.Errorf("Window = %+v, want %+v", got, want)
	}
	if found := read(e, func(tx toast.Tx) (bool, error) { _, ok, err := tx.Window(window2); return ok, err }); found {
		e.t.Error("Window answers a row never written")
	}
}

func latestWindow(e *env) {
	first := e.window(window1, kindFold, receiver1, "g")
	e.clock.Advance(time.Hour)
	e.putWindows(e.window(window2, kindFold, receiver1, "g"), first,
		e.window(window3, kindFold, receiver1, "other"), e.window("window-4", kindFold, receiver2, "g"),
		e.window("window-5", kindDig, receiver1, "g"))
	latest := func(group string) string {
		return read(e, func(tx toast.Tx) (string, error) {
			r, _, err := tx.LatestWindow(receiver1, kindFold, group)
			return r.ID, err
		})
	}
	if got := latest("g"); got != window2 {
		e.t.Errorf("LatestWindow = %q, want %q", got, window2)
	}
	if got := latest("none"); got != "" {
		e.t.Errorf("LatestWindow of a group with none = %q, want no row", got)
	}
}

func dueWindows(e *env) {
	at := e.clock.Now()
	fold := func(id string, end time.Duration) toast.WindowRow {
		w := e.window(id, kindFold, receiver1, id)
		w.End = at.Add(end)
		return w
	}
	settled := fold("window-4", time.Second)
	settled.Settled = true
	e.putWindows(fold(window1, 3*time.Minute), fold(window2, time.Minute), fold(window3, 2*time.Minute),
		settled, e.window("window-5", kindDig, receiver1, ""))
	due := func(before time.Duration, limit int) []string {
		return windowIDs(read(e, func(tx toast.Tx) ([]toast.WindowRow, error) { return tx.DueWindows(at.Add(before), limit) }))
	}
	if got, want := due(4*time.Minute, 10), []string{window2, window3, window1}; !slices.Equal(got, want) {
		e.t.Errorf("DueWindows = %v, want %v", got, want)
	}
	if got, want := due(4*time.Minute, 2), []string{window2, window3}; !slices.Equal(got, want) {
		e.t.Errorf("DueWindows with limit 2 = %v, want %v", got, want)
	}
	if got := due(time.Minute, 10); len(got) != 0 {
		e.t.Errorf("DueWindows before the earliest = %v, want none", got)
	}
}

func digestWindows(e *env) {
	delivered := func(id string, open int) toast.WindowRow {
		w := e.window(id, kindDig, receiver1, id)
		w.Delivered, w.Settled, w.Open, w.Members = e.clock.Now(), true, open, 2
		return w
	}
	fold := e.window("window-6", kindDig, receiver1, "fold")
	fold.End = e.clock.Now().Add(time.Hour)
	e.putWindows(e.window(window1, kindDig, receiver1, ""), e.window(window2, kindDig, receiver2, ""),
		delivered(window3, 1), delivered("window-4", 0), e.window("window-5", kindFold, receiver1, ""), fold)
	sorted := func(rows []toast.WindowRow) []string {
		out := windowIDs(rows)
		slices.Sort(out)
		return out
	}
	open := sorted(read(e, func(tx toast.Tx) ([]toast.WindowRow, error) { return collect(tx.OpenWindows(kindDig)) }))
	if want := []string{window1, window2}; !slices.Equal(open, want) {
		e.t.Errorf("OpenWindows = %v, want %v", open, want)
	}
	carried := sorted(read(e, func(tx toast.Tx) ([]toast.WindowRow, error) { return collect(tx.CarriedWindows(kindDig)) }))
	if want := []string{window3}; !slices.Equal(carried, want) {
		e.t.Errorf("CarriedWindows = %v, want %v", carried, want)
	}
}

func members(e *env) {
	in := func(id, receiver, subject, window string) toast.ToastRow {
		r := e.open(id, receiver, subject)
		r.Window = window
		return r
	}
	e.putToasts(in(toast1, receiver1, subjectA, window1), e.closed(in(toast2, receiver1, subjectB, window1)),
		in(toast3, receiver2, subjectA, window2), e.open(toast4, receiver2, subjectB))
	got := ids(read(e, func(tx toast.Tx) ([]toast.ToastRow, error) { return collect(tx.Members(window1)) }))
	slices.Sort(got)
	if want := []string{toast1, toast2}; !slices.Equal(got, want) {
		e.t.Errorf("Members = %v, want %v", got, want)
	}
}

func seen(e *env, window string, hash [8]byte) bool {
	e.t.Helper()
	var added bool
	e.update(func(tx toast.Tx) error {
		var err error
		added, err = tx.AddSeen(window, hash)
		return err
	})
	return added
}

func addSeen(e *env) {
	e.putWindows(e.window(window1, kindFold, receiver1, ""), e.window(window2, kindFold, receiver1, "b"))
	h := [8]byte{1, 2, 3}
	var first, again bool
	var errFirst, errAgain, errAfter error
	e.update(func(tx toast.Tx) error {
		first, errFirst = tx.AddSeen(window1, h)
		again, errAgain = tx.AddSeen(window1, h)
		errAfter = tx.PutToast(e.open(toast1, receiver1, subjectA))
		return nil
	})
	if !first || errFirst != nil {
		e.t.Errorf("AddSeen of a new hash = %v, %v; want true", first, errFirst)
	}
	if again || errAgain != nil {
		e.t.Errorf("AddSeen of a held hash = %v, %v; want false, nil", again, errAgain)
	}
	if errAfter != nil {
		e.t.Errorf("a write after AddSeen answered false = %v, want nil", errAfter)
	}
	if seen(e, window1, h) {
		e.t.Error("AddSeen of a committed hash answers true")
	}
	if !seen(e, window2, h) {
		e.t.Error("AddSeen in another window of a hash the first holds answers false")
	}
}

func deleteWindow(e *env) {
	e.putWindows(e.window(window1, kindFold, receiver1, ""), e.window(window2, kindFold, receiver1, "b"))
	h := [8]byte{9}
	seen(e, window1, h)
	seen(e, window2, h)
	e.update(func(tx toast.Tx) error { return errors.Join(tx.DeleteWindow(window1), tx.DeleteWindow("window-none")) })
	if found := read(e, func(tx toast.Tx) (bool, error) { _, ok, err := tx.Window(window1); return ok, err }); found {
		e.t.Error("Window answers a deleted window")
	}
	if seen(e, window2, h) {
		e.t.Error("DeleteWindow took another window's value")
	}
	e.putWindows(e.window(window1, kindFold, receiver1, ""))
	if !seen(e, window1, h) {
		e.t.Error("DeleteWindow left the window's values")
	}
}
