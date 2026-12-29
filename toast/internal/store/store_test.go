package store_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/storetest"
	"github.com/cplieger/go/toast/internal/store"
)

var start = time.Date(2026, time.December, 17, 9, 0, 0, 0, time.UTC)

// env is a file with toast's tables, a clock and a bound.
type env struct {
	*testing.T
	db    *sqlitestore.DB
	now   time.Time
	bound int
	seal  *sealed.Sealer
}

func newEnv(t *testing.T) *env {
	t.Helper()
	return &env{T: t, db: storetest.DB(t, store.Part()), now: start, seal: sealed.NewEphemeral()}
}

func (e *env) try(fn func(*store.Tx) error) error {
	return e.db.Save(e.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		t := store.In(ctx, tx, func() time.Time { return e.now }, e.bound)
		if err := fn(t); err != nil {
			return err
		}
		return t.Told()
	})
}

func (e *env) save(fn func(*store.Tx) error) {
	e.Helper()
	if err := e.try(fn); err != nil {
		e.Fatalf("save: %v", err)
	}
}

func (e *env) read(fn func(*store.Tx) error) {
	e.Helper()
	if err := e.db.Read(e.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		return fn(store.In(ctx, tx, func() time.Time { return e.now }, e.bound))
	}); err != nil {
		e.Fatalf("read: %v", err)
	}
}

func (e *env) put(rows ...store.Toast) {
	e.Helper()
	e.save(func(tx *store.Tx) error {
		for i := range rows {
			if err := tx.PutToast(&rows[i]); err != nil {
				return err
			}
		}
		return nil
	})
}

// open is an undecided open toast raised now.
func (e *env) open(id, receiver, subject string) store.Toast {
	return store.Toast{
		ID: id, Receiver: receiver, Kind: "kind-a", Subject: subject, Route: "/", RaisedAt: e.now, UpdatedAt: e.now,
		State: store.Open, Push: store.Push{State: store.PushNew},
	}
}

func (e *env) closed(row store.Toast) store.Toast {
	row.State, row.Cause, row.ClosedAt, row.Push = store.Closed, store.CauseResolved, e.now, store.Push{State: store.PushNone}
	return row
}

func (e *env) toast(id string) (row store.Toast, found bool) {
	e.Helper()
	e.read(func(tx *store.Tx) (err error) { row, found, err = tx.Toast(id); return err })
	return row, found
}

// device writes a device and a live subscription on it.
func (e *env) device(account, id string) {
	e.Helper()
	e.save(func(tx *store.Tx) error {
		sub := store.Subscription{ID: id, Account: account, Installation: "device-of-" + id, CreatedAt: e.now, RenewedAt: e.now}
		return errors.Join(
			sub.Seal(e.seal, store.Keys{Endpoint: "https://push/" + id, P256dh: "p", Auth: "a"}),
			tx.PutInstallation(&store.Installation{ID: sub.Installation, Account: account}),
			tx.PutSubscription(&sub),
		)
	})
}

func ids(rows []store.Toast) string {
	out := make([]string, len(rows))
	for i := range rows {
		out[i] = rows[i].ID
	}
	return strings.Join(out, " ")
}

// listed holds what each read answers against the ids it has to.
func (e *env) listed(want map[string]string, reads map[string]func(*store.Tx) ([]store.Toast, error)) {
	e.Helper()
	for name, read := range reads {
		var rows []store.Toast
		e.read(func(tx *store.Tx) (err error) { rows, err = read(tx); return err })
		if got := ids(rows); got != want[name] {
			e.Errorf("%s = %q, want %q", name, got, want[name])
		}
	}
}

func TestToastKeepsEveryField(t *testing.T) {
	e := newEnv(t)
	e.save(func(tx *store.Tx) error {
		return tx.PutWindow(&store.Window{ID: "w", Receiver: "a", Kind: "fold", Start: start})
	})
	at := start.Add(1234 * time.Millisecond)
	e.put(e.open("fold", "a", "s-fold"))
	want := store.Toast{
		ID: "t", Receiver: "a", Kind: "k", Subject: "s", Route: "/r?x=1", RaisedAt: at, UpdatedAt: at.Add(time.Second),
		ClosedAt: at.Add(2 * time.Second), ExpiresAt: at.Add(time.Hour), Fold: "fold", Window: "w",
		Facts: map[string]any{"text": "ü \" {\"ms\":1}", "count": int64(1 << 60), "yes": true, "at": at, "none": int64(0)},
		Push:  store.Push{State: store.PushCapped, HoldUntil: at.Add(time.Minute)}, Grants: []string{"g1", "g2"}, Seq: 7,
		State: store.Seen, Cause: store.CauseMuted, Devices: store.DevicesCurrent, Locked: true, Quiet: true,
	}
	e.put(want)
	got, found := e.toast("t")
	want.Rev = got.Rev
	if !found || got.Rev == 0 || !reflect.DeepEqual(got, want) {
		t.Errorf("read back = %+v, want %+v", got, want)
	}
	plain := e.open("t", "a", "s")
	e.put(plain)
	again, _ := e.toast("t")
	plain.Rev, plain.Facts, plain.Grants = again.Rev, map[string]any{}, []string{}
	if again.Rev <= got.Rev || !reflect.DeepEqual(again, plain) {
		t.Errorf("written over = %+v, want %+v under a higher Rev", again, plain)
	}
}

func TestOneOpenToastForASubject(t *testing.T) {
	e := newEnv(t)
	e.put(e.open("t1", "a", "s"))
	if err := e.try(func(tx *store.Tx) error {
		second, other := e.open("t2", "a", "s"), e.open("t3", "a", "s2")
		return errors.Join(tx.PutToast(&other), tx.PutToast(&second))
	}); err == nil {
		t.Error("a second open toast on the subject was stored")
	}
	if _, found := e.toast("t3"); found {
		t.Error("the refused save stored its other toast")
	}
	first, _ := e.toast("t1")
	e.put(e.closed(first), e.open("t2", "a", "s"), e.open("t3", "b", "s"))
	e.read(func(tx *store.Tx) error {
		row, found, err := tx.OpenToast("a", "s")
		if row.ID != "t2" || !found {
			t.Errorf("OpenToast = %q, %v; want t2", row.ID, found)
		}
		return err
	})
}

func TestLastToast(t *testing.T) {
	e := newEnv(t)
	e.put(e.closed(e.open("new", "a", "s")))
	e.now = start.Add(-time.Hour)
	e.put(e.open("old-but-written-later", "a", "s"))
	e.listed(map[string]string{"last": "new"}, map[string]func(*store.Tx) ([]store.Toast, error){
		"last": func(tx *store.Tx) ([]store.Toast, error) {
			row, _, err := tx.LastToast("a", "s")
			return []store.Toast{row}, err
		},
	})
	e.now = start
	e.put(e.closed(e.open("raised-together-written-last", "a", "s")))
	e.read(func(tx *store.Tx) error {
		row, _, err := tx.LastToast("a", "s")
		if row.ID != "raised-together-written-last" {
			t.Errorf("LastToast = %q, want the one written last", row.ID)
		}
		return err
	})
}

func TestToastsUnderAPrefix(t *testing.T) {
	e := newEnv(t)
	for i, s := range []string{"entry:12:b", "entry:12:a", "entry:123:a", "entry:12", "entry_12:a", "ENTRY:12:a", "100%:a", "1000:a"} {
		e.put(e.open(fmt.Sprintf("t%d", i), "a", s))
	}
	e.put(e.closed(e.open("closed", "b", "entry:12:c")), e.open("other", "b", "entry:12:a"))
	under := func(prefix string) func(*store.Tx) ([]store.Toast, error) {
		return func(tx *store.Tx) ([]store.Toast, error) { return tx.OpenUnder(prefix) }
	}
	e.listed(map[string]string{"entry:12:": "t1 other t0", "entry_12:": "t4", "100%": "t6", "z": ""}, map[string]func(*store.Tx) ([]store.Toast, error){
		"entry:12:": under("entry:12:"), "entry_12:": under("entry_12:"), "100%": under("100%"), "z": under("z"),
	})
}

func TestToastsToClose(t *testing.T) {
	e := newEnv(t)
	locked := e.closed(e.open("locked", "a", "s"))
	locked.Locked = true
	e.put(e.open("b-open", "b", "s"), e.closed(e.open("a-closed", "a", "s")), locked, e.open("a-open", "a", "s"), e.open("x", "a", "other"))
	e.listed(map[string]string{"close": "a-open locked b-open"}, map[string]func(*store.Tx) ([]store.Toast, error){
		"close": func(tx *store.Tx) ([]store.Toast, error) { return tx.ToastsToClose("s") },
	})
}

func TestPages(t *testing.T) {
	e := newEnv(t)
	for i := range 7 {
		row := e.open(fmt.Sprintf("t%d", i), "a", fmt.Sprintf("s%d", i))
		if i%2 == 1 {
			row = e.closed(row)
		}
		e.put(row)
		if i > 1 { // the first three were raised together
			e.now = e.now.Add(time.Second)
		}
	}
	e.put(e.open("b", "b", "s"))
	for _, c := range []struct {
		want  string
		limit int
		open  bool
	}{
		{"t6 t5 t4 | t3 t2 t1 | t0", 3, false},
		{"t6 t5 t4 t3 t2 t1 t0", 7, false},
		{"t6 t4 | t2 t0", 2, true},
	} {
		var pages []string
		for from, more := "", true; more; {
			e.read(func(tx *store.Tx) error {
				rows, next, err := tx.ToastsOf("a", store.Range{From: from, Limit: c.limit, OpenOnly: c.open})
				pages, from, more = append(pages, ids(rows)), next, next != ""
				return err
			})
		}
		if got := strings.Join(pages, " | "); got != c.want {
			t.Errorf("pages of %d, open only %v = %q, want %q", c.limit, c.open, got, c.want)
		}
	}
	e.listed(map[string]string{"open": "t6 t4 t2 t0"}, map[string]func(*store.Tx) ([]store.Toast, error){
		"open": func(tx *store.Tx) ([]store.Toast, error) { return tx.OpenOf("a") },
	})
	for _, from := range []string{"x", "12", "x.t1", "' or 1=1"} {
		e.read(func(tx *store.Tx) error {
			if _, _, err := tx.ToastsOf("a", store.Range{From: from, Limit: 1}); !errors.Is(err, store.ErrPosition) {
				t.Errorf("ToastsOf from %q = %v, want ErrPosition", from, err)
			}
			return nil
		})
	}
}

func TestBudget(t *testing.T) {
	e := newEnv(t)
	e.device("a", "sub")
	row := e.open("t", "a", "s")
	row.ExpiresAt = start.Add(time.Hour)
	e.put(row)
	e.save(func(tx *store.Tx) error {
		sub, _, err := tx.Subscription("sub")
		sub.PushHost = "push.example"
		return errors.Join(err, tx.PutSubscription(&sub))
	})
	e.read(func(tx *store.Tx) error {
		kind, host, expires, err := tx.Budget(&store.Delivery{ToastID: "t", SubscriptionID: "sub"})
		if kind != "kind-a" || host != "push.example" || !expires.Equal(row.ExpiresAt) {
			t.Errorf("Budget = %q, %q, %v; want the toast's kind and end and the browser's host", kind, host, expires)
		}
		return err
	})
}

func TestWhatIsDue(t *testing.T) {
	e := newEnv(t)
	push := func(id string, state store.PushState, at time.Time) store.Toast {
		row := e.open(id, "a", id)
		row.Push = store.Push{State: state, HoldUntil: at}
		return row
	}
	ends := func(id string, at time.Time) store.Toast {
		row := push(id, store.PushNone, time.Time{})
		row.ExpiresAt = at
		return row
	}
	gone := e.closed(e.open("gone", "a", "gone"))
	gone.Push, gone.ExpiresAt = store.Push{State: store.PushHeld, HoldUntil: start}, start
	soon := start.Add(time.Millisecond)
	e.put(
		push("new-2", store.PushNew, time.Time{}), push("new-1", store.PushNew, time.Time{}),
		push("held", store.PushHeld, start), push("held-first", store.PushHeld, start.Add(-time.Second)), push("held-soon", store.PushHeld, soon),
		push("offered", store.PushOffered, start.Add(-time.Minute)),
		push("capped", store.PushCapped, start), push("capped-soon", store.PushCapped, soon),
		ends("ends", start), ends("ends-soon", soon), gone,
	)
	type read = func(*store.Tx) ([]store.Toast, error)
	e.listed(map[string]string{
		"undecided": "new-2 new-1", "one undecided": "new-2", "waiting": "offered held-first held", "waiting without offers": "held-first held",
		"capped": "capped", "ending": "ends", "one waiting": "offered",
	}, map[string]read{
		"undecided":              func(tx *store.Tx) ([]store.Toast, error) { return tx.Undecided(9) },
		"one undecided":          func(tx *store.Tx) ([]store.Toast, error) { return tx.Undecided(1) },
		"waiting":                func(tx *store.Tx) ([]store.Toast, error) { return tx.Waiting(start, true, 9) },
		"one waiting":            func(tx *store.Tx) ([]store.Toast, error) { return tx.Waiting(start, true, 1) },
		"waiting without offers": func(tx *store.Tx) ([]store.Toast, error) { return tx.Waiting(start, false, 9) },
		"capped":                 func(tx *store.Tx) ([]store.Toast, error) { return tx.Capped(start, 9) },
		"ending":                 func(tx *store.Tx) ([]store.Toast, error) { return tx.Ending(start, 9) },
	})
	for _, c := range []struct {
		name string
		read func(*store.Tx) (time.Time, bool, error)
		want time.Time
	}{
		{"the next wait", func(tx *store.Tx) (time.Time, bool, error) { return tx.NextWait(true) }, start.Add(-time.Minute)},
		{"the next hold", func(tx *store.Tx) (time.Time, bool, error) { return tx.NextWait(false) }, start.Add(-time.Second)},
		{"the next end", (*store.Tx).NextEnd, start},
	} {
		e.read(func(tx *store.Tx) error {
			got, found, err := c.read(tx)
			if !found || !got.Equal(c.want) {
				t.Errorf("%s = %v (found %v), want %v", c.name, got, found, c.want)
			}
			return err
		})
	}
	newEnv(t).read(func(tx *store.Tx) error {
		_, wait, err := tx.NextWait(true)
		_, end, err2 := tx.NextEnd()
		if wait || end {
			t.Error("an empty table has something due")
		}
		return errors.Join(err, err2)
	})
}

func TestBound(t *testing.T) {
	e := newEnv(t)
	e.bound = 2
	first := e.open("t1", "a", "s1")
	e.put(e.closed(first), e.open("t2", "a", "s2"))
	e.save(func(tx *store.Tx) error {
		third := e.open("t3", "a", "s3")
		if err := tx.PutToast(&third); !errors.Is(err, store.ErrBound) {
			t.Errorf("a third = %v, want ErrBound", err)
		}
		locked, other, again := e.open("t4", "a", "s4"), e.open("t5", "b", "s1"), e.open("t2", "a", "s2")
		locked.Locked = true
		return errors.Join(tx.PutToast(&locked), tx.PutToast(&other), tx.PutToast(&again))
	})
	for id, want := range map[string]bool{"t3": false, "t4": true, "t5": true} {
		if _, found := e.toast(id); found != want {
			t.Errorf("%s stored = %v, want %v", id, found, want)
		}
	}
}

// TestRev holds that a page never takes an old write for a newer one: the
// number rises when the clock stands still or goes back.
func TestRev(t *testing.T) {
	e := newEnv(t)
	last := uint64(0)
	for i, d := range []time.Duration{0, 0, time.Hour, -2 * time.Hour, 0} {
		e.now = e.now.Add(d)
		e.put(e.open("t", "a", "s"))
		row, _ := e.toast("t")
		if row.Rev <= last {
			t.Errorf("write %d has Rev %d after %d", i, row.Rev, last)
		}
		last = row.Rev
	}
	e.save(func(tx *store.Tx) error { return tx.PutPush("t", store.Push{State: store.PushHeld, HoldUntil: start}) })
	if row, _ := e.toast("t"); row.Rev != last || row.Push != (store.Push{State: store.PushHeld, HoldUntil: start}) {
		t.Errorf("after PutPush = %+v at Rev %d, want held at %d", row.Push, row.Rev, last)
	}
}

func TestTold(t *testing.T) {
	e := newEnv(t)
	e.device("a", "sub")
	told := make(chan []sqlitestore.Change, 16)
	e.Cleanup(e.db.OnSaved(func(c []sqlitestore.Change) { told <- c }))
	for _, c := range []struct {
		name  string
		fn    func(*store.Tx) error
		want  string
		fails bool
	}{
		{name: "two people's toasts", want: "toast.messages a b, toast.sends", fn: func(tx *store.Tx) error {
			b, a, a2 := e.open("t1", "b", "s"), e.open("t2", "a", "s"), e.open("t3", "a", "s2")
			return errors.Join(tx.PutToast(&b), tx.PutToast(&a), tx.PutToast(&a2))
		}},
		{name: "a closed toast", want: "toast.messages a", fn: func(tx *store.Tx) error {
			a := e.closed(e.open("t2", "a", "s"))
			return tx.PutToast(&a)
		}},
		{name: "the log's place", want: "toast.sends", fn: func(tx *store.Tx) error { return tx.PutCursor(store.Cursor{Seq: 1}) }},
		{name: "a forgotten account", want: "toast.sends", fn: func(tx *store.Tx) error { return tx.Forget("a") }},
		{name: "a save taken back", fails: true, fn: func(tx *store.Tx) error {
			a := e.open("t4", "c", "s")
			return errors.Join(tx.PutToast(&a), errors.New("no"))
		}},
		{name: "a push and a delivery", fn: func(tx *store.Tx) error {
			return errors.Join(tx.PutPush("t1", store.Push{State: store.PushNone}),
				tx.PutDelivery(&store.Delivery{ToastID: "t1", SubscriptionID: "sub", State: store.DeliveryPending, NextAt: start}))
		}},
		{name: "the end", want: "toast.messages z, toast.sends", fn: func(tx *store.Tx) error { z := e.open("z", "z", "s"); return tx.PutToast(&z) }},
	} {
		if err := e.try(c.fn); (err != nil) != c.fails {
			t.Fatalf("%s: %v", c.name, err)
		}
		if c.want == "" {
			continue // the next one that is told shows that this one was not
		}
		var got []string
		select {
		case changes := <-told:
			for _, one := range changes {
				got = append(got, strings.TrimSpace(one.Kind+" "+strings.Join(one.Keys, " ")))
			}
		case <-time.After(5 * time.Second):
		}
		slices.Sort(got)
		if strings.Join(got, ", ") != c.want {
			t.Errorf("%s told %q, want %q", c.name, strings.Join(got, ", "), c.want)
		}
	}
}

func TestDeliveries(t *testing.T) {
	e := newEnv(t)
	for _, id := range []string{"s1", "s2", "s3"} {
		e.device("a", id)
	}
	e.put(e.open("t1", "a", "s1"), e.open("t2", "a", "s2"))
	d := func(toast, sub string, state store.DeliveryState, next time.Time) store.Delivery {
		return store.Delivery{ToastID: toast, SubscriptionID: sub, State: state, NextAt: next}
	}
	full := store.Delivery{
		ToastID: "t2", SubscriptionID: "s3", State: store.DeliveryAccepted, NextAt: start, FirstAt: start.Add(time.Second),
		HasAt: start.Add(3 * time.Second), Attempts: 4, Turn: 5, Locked: true,
	}
	rows := []store.Delivery{
		d("t1", "s2", store.DeliveryPending, start), d("t1", "s1", store.DeliveryPending, start.Add(-time.Second)),
		d("t1", "s3", store.DeliveryFailed, start), d("t2", "s1", store.DeliveryPending, start.Add(time.Millisecond)), full,
	}
	e.save(func(tx *store.Tx) error {
		var errs []error
		for i := range rows {
			errs = append(errs, tx.PutDelivery(&rows[i]))
		}
		return errors.Join(errs...)
	})
	e.read(func(tx *store.Tx) error {
		got, _, err := tx.Delivery("t2", "s3")
		if !reflect.DeepEqual(got, full) {
			t.Errorf("read back = %+v, want %+v", got, full)
		}
		due, err2 := tx.Due(start, 9)
		if len(due) != 2 || due[0].SubscriptionID != "s1" || due[1].SubscriptionID != "s2" {
			t.Errorf("Due = %+v, want t1's to s1 and s2", due)
		}
		one, err3 := tx.Due(start, 1)
		if len(one) != 1 || one[0].SubscriptionID != "s1" {
			t.Errorf("Due of one = %+v, want the earliest", one)
		}
		return errors.Join(err, err2, err3)
	})
	e.save(func(tx *store.Tx) error { return tx.ExpirePending("t1") })
	states := func(toast string) (out []string) {
		e.read(func(tx *store.Tx) error {
			ds, err := tx.DeliveriesOf(toast)
			for _, d := range ds {
				out = append(out, fmt.Sprintf("%s:%d", d.SubscriptionID, d.State))
			}
			return err
		})
		return out
	}
	if got, want := states("t1"), []string{"s1:4", "s2:4", "s3:3"}; !slices.Equal(got, want) {
		t.Errorf("t1's after ExpirePending = %v, want %v", got, want)
	}
	if got, want := states("t2"), []string{"s1:1", "s3:2"}; !slices.Equal(got, want) {
		t.Errorf("t2's after ExpirePending of t1 = %v, want %v", got, want)
	}
	e.save(func(tx *store.Tx) error { return tx.DeleteSubscription("s1") })
	if got := append(states("t1"), states("t2")...); len(got) != 3 {
		t.Errorf("deliveries after s1 went = %v, want its two gone", got)
	}
}

// TestWhatADeviceHas finds the toasts a push takes away on a device: those it
// has accepted, and no guess at others.
func TestWhatADeviceHas(t *testing.T) {
	e := newEnv(t)
	e.device("a", "sub")
	e.device("a", "other")
	e.put(e.open("fold", "a", "fold"))
	member := func(id string) store.Toast { r := e.open(id, "a", id); r.Fold = "fold"; return r }
	e.put(member("has"), member("has-not"), e.closed(member("has-closed")), e.closed(e.open("closed-has-not", "a", "x")))
	e.now = start.Add(time.Second)
	e.put(e.closed(e.open("closed-later", "a", "y")))
	e.save(func(tx *store.Tx) error {
		var errs []error
		for _, id := range []string{"has", "has-closed", "closed-later"} {
			errs = append(errs, tx.PutDelivery(&store.Delivery{ToastID: id, SubscriptionID: "sub", State: store.DeliveryFailed, NextAt: start, HasAt: start}))
		}
		for _, id := range []string{"has-not", "closed-has-not"} {
			errs = append(errs, tx.PutDelivery(&store.Delivery{ToastID: id, SubscriptionID: "sub", State: store.DeliveryAccepted, NextAt: start}))
		}
		return errors.Join(errs...)
	})
	sent := func(sub string, since time.Time) func(*store.Tx) ([]store.Toast, error) {
		return func(tx *store.Tx) ([]store.Toast, error) { return tx.SentClosed("a", sub, since) }
	}
	e.listed(map[string]string{"closed": "closed-later has-closed", "closed after the start": "closed-later", "on another": "", "under the fold": "has"},
		map[string]func(*store.Tx) ([]store.Toast, error){
			"closed": sent("sub", start.Add(-time.Second)), "closed after the start": sent("sub", start), "on another": sent("other", start.Add(-time.Second)),
			"under the fold": func(tx *store.Tx) ([]store.Toast, error) { return tx.SentUnder("fold", "sub") },
		})
}

func TestConditions(t *testing.T) {
	e := newEnv(t)
	want := store.Condition{
		Kind: "k", Subject: "b", Since: start, ClearedAt: start.Add(time.Hour), Material: map[string]any{"n": int64(1), "at": start.Add(time.Millisecond)},
	}
	e.save(func(tx *store.Tx) error {
		return errors.Join(
			tx.PutCondition(&want),
			tx.PutCondition(&store.Condition{Kind: "k", Present: true, Since: start}),
			tx.PutCondition(&store.Condition{Kind: "k", Subject: "c", Present: true, Since: start}),
			tx.PutCondition(&store.Condition{Kind: "k", Subject: "a", Present: true, Since: start}),
			tx.PutCondition(&store.Condition{Kind: "k2", Subject: "a", Present: true, Since: start}),
		)
	})
	e.read(func(tx *store.Tx) error {
		got, _, err := tx.Condition("k", "b")
		if !reflect.DeepEqual(got, want) {
			t.Errorf("read back = %+v, want %+v", got, want)
		}
		own, found, err2 := tx.Condition("k", "")
		if !found || !own.Present {
			t.Errorf("the kind's own = %+v, %v; want present", own, found)
		}
		present, err3 := tx.PresentConditions("k")
		if len(present) != 2 || present[0].Subject != "a" || present[1].Subject != "c" {
			t.Errorf("PresentConditions = %+v, want a and c", present)
		}
		return errors.Join(err, err2, err3)
	})
}

func TestWindows(t *testing.T) {
	e := newEnv(t)
	e.put(e.open("fold", "a", "fold"))
	want := store.Window{
		ID: "full", Receiver: "a", Kind: "fold", Group: "g", Label: "G", Start: start, End: start.Add(time.Hour), Last: start.Add(-time.Hour),
		Delivered: start.Add(time.Minute), Counts: map[string]int{"x": 2}, Named: []string{"A", "B"}, Members: 3, Open: 2, Distinct: 4, Settled: true, Toast: "fold",
	}
	w := func(id, kind string, at, end, delivered time.Time, open int, settled bool) store.Window {
		return store.Window{ID: id, Receiver: "a", Kind: kind, Start: at, End: end, Delivered: delivered, Open: open, Settled: settled}
	}
	none := time.Time{}
	all := []store.Window{
		want, w("ended", "f", start, start, none, 1, false), w("ended-first", "f", start.Add(time.Second), start.Add(-time.Second), none, 1, false),
		w("runs", "f", start, start.Add(time.Millisecond), none, 1, false), w("settled", "f", start, start, none, 1, true),
		w("waits", "d", start.Add(time.Second), none, none, 1, false), w("waits-first", "d", start, none, none, 1, false),
		w("carried", "d", start, none, start, 1, true), w("delivered-empty", "d", start, none, start, 0, true),
	}
	e.save(func(tx *store.Tx) error {
		var errs []error
		for i := range all {
			errs = append(errs, tx.PutWindow(&all[i]))
		}
		return errors.Join(errs...)
	})
	names := func(ws []store.Window) string {
		var out []string
		for i := range ws {
			out = append(out, ws[i].ID)
		}
		return strings.Join(out, " ")
	}
	e.read(func(tx *store.Tx) error {
		got, _, err := tx.Window("full")
		if !reflect.DeepEqual(got, want) {
			t.Errorf("read back = %+v, want %+v", got, want)
		}
		twin, _, err3 := tx.LatestWindow("a", "d", "")
		if twin.ID != "waits" {
			t.Errorf("LatestWindow = %q, want waits", twin.ID)
		}
		earlier, err4 := tx.EarlierWindows(&store.Window{ID: "waits", Receiver: "a", Kind: "d"})
		if names(earlier) != "carried" {
			t.Errorf("EarlierWindows = %q, want carried", names(earlier))
		}
		none, err5 := tx.EarlierWindows(&store.Window{ID: "carried", Receiver: "a", Kind: "d"})
		if len(none) != 0 {
			t.Errorf("EarlierWindows of the one there is = %q, want none", names(none))
		}
		latest, _, err2 := tx.LatestWindow("a", "f", "")
		if latest.ID != "ended-first" {
			t.Errorf("LatestWindow = %q, want the latest start", latest.ID)
		}
		errs := []error{err, err2, err3, err4, err5}
		for name, read := range map[string]func() ([]store.Window, error){
			"ended-first ended": func() ([]store.Window, error) { return tx.EndedWindows(start, 9) },
			"ended-first":       func() ([]store.Window, error) { return tx.EndedWindows(start, 1) },
			"waits-first waits": func() ([]store.Window, error) { return tx.WaitingWindows("d") },
			"carried":           func() ([]store.Window, error) { return tx.CarriedWindows("d") },
		} {
			ws, err := read()
			if names(ws) != name {
				t.Errorf("windows = %q, want %q", names(ws), name)
			}
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	})
}

// TestWindowsOfOneMoment tells two windows that began in the same millisecond
// apart by which was stored last, whatever their ids.
func TestWindowsOfOneMoment(t *testing.T) {
	for _, order := range [][]string{{"a", "b"}, {"b", "a"}} {
		e := newEnv(t)
		for _, id := range order {
			e.save(func(tx *store.Tx) error {
				return tx.PutWindow(&store.Window{ID: id, Receiver: "p", Kind: "d", Start: start})
			})
		}
		e.save(func(tx *store.Tx) error { // written again, it is no newer
			return tx.PutWindow(&store.Window{ID: order[0], Receiver: "p", Kind: "d", Start: start, Settled: true})
		})
		e.read(func(tx *store.Tx) error {
			w, _, err := tx.LatestWindow("p", "d", "")
			if w.ID != order[1] {
				t.Errorf("stored %v: LatestWindow = %q", order, w.ID)
			}
			return err
		})
	}
}

func TestWindowGoes(t *testing.T) {
	e := newEnv(t)
	hash := [8]byte{1}
	seen := func(window string) (added bool) {
		e.save(func(tx *store.Tx) (err error) { added, err = tx.AddSeen(window, hash); return err })
		return added
	}
	e.save(func(tx *store.Tx) error {
		return errors.Join(tx.PutWindow(&store.Window{ID: "w1", Receiver: "a", Start: start}), tx.PutWindow(&store.Window{ID: "w2", Receiver: "a", Start: start}))
	})
	member, stray := e.open("m", "a", "m"), e.open("stray", "a", "stray")
	member.Window, stray.Window = "w1", "never-stored"
	e.put(member, stray)
	if row, _ := e.toast("stray"); row.Window != "" {
		t.Errorf("a toast names the window %q, which is not there", row.Window)
	}
	if !seen("w1") || seen("w1") || !seen("w2") {
		t.Error("AddSeen: a value is new once in each window")
	}
	e.listed(map[string]string{"members": "m"}, map[string]func(*store.Tx) ([]store.Toast, error){
		"members": func(tx *store.Tx) ([]store.Toast, error) { return tx.Members("w1") },
	})
	e.save(func(tx *store.Tx) error { return tx.DeleteWindow("w1") })
	if row, found := e.toast("m"); !found || row.Window != "" {
		t.Errorf("the member after its window went = %+v (found %v), want it kept in none", row, found)
	}
	e.save(func(tx *store.Tx) error { return tx.PutWindow(&store.Window{ID: "w1", Receiver: "a", Start: start}) })
	if !seen("w1") || seen("w2") {
		t.Error("the values of w1 did not go with it, or those of w2 did")
	}
}
