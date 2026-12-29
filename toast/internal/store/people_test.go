package store_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/storetest"
	"github.com/cplieger/go/toast/internal/store"
)

func TestPreferences(t *testing.T) {
	e := newEnv(t)
	for _, want := range []store.Preferences{
		{Account: "a", Preset: "standard", TZ: "Europe/Paris", Revision: "r1"},
		{Account: "a", Preset: "custom", Custom: map[string]store.Switches{"k": {InApp: true}, "l": {Browser: true}}, Revision: "r2"},
		{Account: "a", Preset: "custom", Custom: map[string]store.Switches{}, Revision: "r3"},
	} {
		e.save(func(tx *store.Tx) error { return tx.PutPreferences(&want) })
		e.read(func(tx *store.Tx) error {
			got, found, err := tx.Preferences("a")
			if !found || !reflect.DeepEqual(got, want) {
				t.Errorf("read back = %+v, want %+v", got, want)
			}
			return err
		})
	}
}

func TestSubscriptionKeepsEveryField(t *testing.T) {
	e := newEnv(t)
	at := func(n int) time.Time { return start.Add(time.Duration(n) * time.Millisecond) }
	in := store.Installation{ID: "i", Account: "a", Epoch: "e", ProofHash: [32]byte{1, 2}, EndedAt: at(2), StoppedAt: at(3)}
	sub := store.Subscription{
		ID: "s", Account: "a", Installation: "i", KeyID: "k", Binding: "b", PushHost: "h", Origin: "o", Lang: "de", RenewedBy: "r",
		Device: "Firefox", Private: true, CreatedAt: at(1), RenewedAt: at(2), ExpiresAt: at(3), CreatedSeq: 6, EndSeq: 7,
	}
	keys := store.Keys{Endpoint: "https://push/s", P256dh: "point", Auth: "secret"}
	if err := sub.Seal(e.seal, keys); err != nil {
		t.Fatal(err)
	}
	e.save(func(tx *store.Tx) error { return errors.Join(tx.PutInstallation(&in), tx.PutSubscription(&sub)) })
	e.read(func(tx *store.Tx) error {
		gotIn, _, err := tx.Installation("i")
		if !reflect.DeepEqual(gotIn, in) {
			t.Errorf("the device = %+v, want %+v", gotIn, in)
		}
		got, found, err2 := tx.SubscriptionAt("https://push/s")
		if !found || !reflect.DeepEqual(got, sub) {
			t.Errorf("at its address = %+v (found %v), want %+v", got, found, sub)
		}
		if opened, err := got.Open(e.seal); err != nil || opened != keys {
			t.Errorf("opened = %+v, %v; want %+v", opened, err, keys)
		}
		if _, found, _ := tx.SubscriptionAt("https://push/other"); found {
			t.Error("found at another address")
		}
		return errors.Join(err, err2)
	})
	if err := e.try(func(tx *store.Tx) error {
		second := sub
		second.ID = "s2"
		return tx.PutSubscription(&second)
	}); err == nil {
		t.Error("a second subscription at the same address was stored")
	}
	e.save(func(tx *store.Tx) error { return tx.DeleteInstallation("i") })
	e.read(func(tx *store.Tx) error {
		n, err := tx.SubscriptionCount()
		if n != 0 {
			t.Errorf("subscriptions after their device went = %d, want 0", n)
		}
		return err
	})
}

func (e *env) ended(ids ...string) (out []bool) {
	e.Helper()
	e.read(func(tx *store.Tx) error {
		for _, id := range ids {
			in, found, err := tx.Installation("device-of-" + id)
			if err != nil || !found {
				return errors.Join(err, fmt.Errorf("device of %s: found %v", id, found))
			}
			out = append(out, in.EndedAt.Equal(e.now))
		}
		return nil
	})
	return out
}

func TestDevicesEnd(t *testing.T) {
	e := newEnv(t)
	for _, id := range []string{"live", "over", "lost", "gone"} {
		e.device("a", id)
	}
	e.now = start.Add(time.Hour)
	e.save(func(tx *store.Tx) error {
		over, _, err := tx.Subscription("over")
		over.EndSeq = 5
		lost, _, err2 := tx.Subscription("lost")
		return errors.Join(err, err2, tx.PutSubscription(&over), lost.Seal(sealed.NewEphemeral(), store.Keys{Endpoint: "https://push/lost"}),
			tx.PutSubscription(&lost), tx.DeleteSubscription("gone"), tx.EndEmptyInstallation("device-of-live"),
			tx.EndEmptyInstallation("device-of-over"), tx.EndEmptyInstallation("device-of-gone"))
	})
	if got := e.ended("live", "over", "lost", "gone"); !slices.Equal(got, []bool{false, true, false, true}) {
		t.Errorf("ended = %v, want those with no live grant", got)
	}
	e.save(func(tx *store.Tx) error {
		n, err := tx.DeleteUnopenable(e.seal)
		if n != 1 {
			t.Errorf("DeleteUnopenable = %d, want 1", n)
		}
		return err
	})
	if got := e.ended("live", "lost"); !slices.Equal(got, []bool{false, true}) {
		t.Errorf("ended = %v, want the device of the subscription no key opens", got)
	}
	e.save(func(tx *store.Tx) error {
		n, err := tx.DeleteSubscriptions()
		if n != 2 {
			t.Errorf("DeleteSubscriptions = %d, want 2", n)
		}
		return err
	})
	if got := e.ended("live"); !got[0] {
		t.Error("the last device did not end")
	}
}

func TestForgottenAccount(t *testing.T) {
	e := newEnv(t)
	e.device("a", "sub")
	e.device("b", "kept")
	owed := e.open("owed", "a", "owed")
	owed.Locked, owed.ExpiresAt = true, start.Add(time.Hour)
	e.put(owed)
	e.save(func(tx *store.Tx) error {
		return errors.Join(
			tx.PutDelivery(&store.Delivery{ToastID: "owed", SubscriptionID: "sub", State: store.DeliveryPending, NextAt: start, Locked: true}),
			tx.PutWindow(&store.Window{ID: "w", Receiver: "a", Start: start}), tx.PutPreferences(&store.Preferences{Account: "a"}),
			tx.PutPreferences(&store.Preferences{Account: "b"}), tx.Forget("a"), tx.Forget("a"), tx.Forget("nobody"),
		)
	})
	ready := func(now time.Time) (out []string) {
		e.read(func(tx *store.Tx) (err error) { out, err = tx.Forgettable(now); return err })
		return out
	}
	if got := ready(start); !slices.Equal(got, []string{"nobody"}) {
		t.Errorf("Forgettable while a notice is owed = %v, want nobody", got)
	}
	e.device("c", "of-c")
	e.put(e.open("ordinary", "c", "s"))
	e.save(func(tx *store.Tx) error {
		return errors.Join(tx.Forget("c"), tx.PutDelivery(&store.Delivery{ToastID: "ordinary", SubscriptionID: "of-c", State: store.DeliveryPending, NextAt: start}))
	})
	if got := ready(start); !slices.Equal(got, []string{"c", "nobody"}) {
		t.Errorf("Forgettable with an ordinary message to send = %v, want c too", got)
	}
	e.save(func(tx *store.Tx) error { _, err := tx.DeleteAccount("c"); return err })
	if got := ready(start.Add(time.Hour)); !slices.Equal(got, []string{"a", "nobody"}) {
		t.Errorf("Forgettable past the notice's TTL = %v, want both", got)
	}
	var many []store.Toast
	for i := range 1500 {
		many = append(many, e.closed(e.open(fmt.Sprintf("m%d", i), "a", "s")))
	}
	e.put(append(many, e.open("of-b", "b", "s"))...)
	pieces := 0
	for done := false; !done; pieces++ {
		e.save(func(tx *store.Tx) (err error) { done, err = tx.DeleteAccount("a"); return err })
		if got := ready(start.Add(time.Hour)); !done && !slices.Contains(got, "a") {
			t.Error("the mark went before the last piece")
		}
	}
	if pieces != 2 {
		t.Errorf("pieces = %d, want 2 for 1501 toasts", pieces)
	}
	e.read(func(tx *store.Tx) error {
		rows, _, err := tx.ToastsOf("a", store.Range{Limit: 5})
		_, window, err2 := tx.Window("w")
		_, choices, err3 := tx.Preferences("a")
		subs, err4 := tx.SubscriptionsOf("a")
		if len(rows) != 0 || window || choices || len(subs) != 0 {
			t.Errorf("left of the account: %d toasts, window %v, choices %v, %d subscriptions", len(rows), window, choices, len(subs))
		}
		_, kept, err5 := tx.Preferences("b")
		other, err6 := tx.SubscriptionsOf("b")
		if _, found, _ := tx.Toast("of-b"); !found || !kept || len(other) != 1 {
			t.Error("another account lost something")
		}
		return errors.Join(err, err2, err3, err4, err5, err6)
	})
	if got := ready(start); !slices.Equal(got, []string{"nobody"}) {
		t.Errorf("marks after the deletion = %v, want nobody", got)
	}
}

func TestAge(t *testing.T) {
	e := newEnv(t)
	const life = 30 * 24 * time.Hour
	e.device("a", "sub")
	e.device("a", "live")
	member := e.closed(e.open("t", "a", "s"))
	member.Window = "w"
	e.save(func(tx *store.Tx) error {
		in, _, err := tx.Installation("device-of-sub")
		in.EndedAt = start
		return errors.Join(err, tx.PutInstallation(&in), tx.PutWindow(&store.Window{ID: "w", Receiver: "a", Start: start}),
			tx.PutCondition(&store.Condition{Kind: "k", Subject: "s", Since: start, ClearedAt: start}),
			tx.PutCondition(&store.Condition{Kind: "k", Subject: "holds", Since: start, Present: true}))
	})
	e.put(member, e.open("open", "a", "open"))
	there := func() (out []bool) {
		e.read(func(tx *store.Tx) error {
			_, toast, err := tx.Toast("t")
			_, window, err2 := tx.Window("w")
			_, condition, err3 := tx.Condition("k", "s")
			_, device, err4 := tx.Installation("device-of-sub")
			_, sub, err5 := tx.Subscription("sub")
			out = []bool{toast, window, condition, device, sub}
			_, open, err6 := tx.Toast("open")
			_, holds, err7 := tx.Condition("k", "holds")
			_, live, err8 := tx.Subscription("live")
			if !open || !holds || !live {
				t.Errorf("what is not over: toast %v, condition %v, subscription %v; want all kept", open, holds, live)
			}
			return errors.Join(err, err2, err3, err4, err5, err6, err7, err8)
		})
		return out
	}
	age := func() (more bool) {
		e.save(func(tx *store.Tx) (err error) { more, err = tx.Age(); return err })
		return more
	}
	e.now = start.Add(life - time.Millisecond)
	age()
	if got := there(); slices.Contains(got, false) {
		t.Errorf("kept before 30 days = %v, want all", got)
	}
	e.now = start.Add(life)
	if age() {
		t.Error("Age says there is more after a small piece")
	}
	if got := there(); slices.Contains(got, true) {
		t.Errorf("kept after 30 days = %v, want none", got)
	}
	var many []store.Toast
	for i := range 1001 {
		row := e.closed(e.open(fmt.Sprintf("m%d", i), "a", "s"))
		row.ClosedAt = start
		many = append(many, row)
	}
	e.put(many...)
	if first, second := age(), age(); !first || second {
		t.Errorf("Age of 1001 toasts says more %v, then %v; want true, then false", first, second)
	}
}

// TestEndedGrantGoes keeps an ended grant for 30 days and for as long as a
// notice is owed to it, also while its device has another one.
func TestEndedGrantGoes(t *testing.T) {
	e := newEnv(t)
	e.device("a", "live")
	e.device("a", "over")
	e.put(e.open("t", "a", "s"))
	send := store.Delivery{ToastID: "t", SubscriptionID: "over", State: store.DeliveryPending, NextAt: start}
	e.save(func(tx *store.Tx) error {
		sub, _, err := tx.Subscription("over")
		sub.EndSeq, sub.Installation = 5, "device-of-live"
		return errors.Join(err, tx.PutSubscription(&sub), tx.PutDelivery(&send))
	})
	left := func() (out string) {
		e.save(func(tx *store.Tx) error {
			_, err := tx.Age()
			rows, err2 := tx.SubscriptionsOf("a")
			for i := range rows {
				out += rows[i].ID + " "
			}
			return errors.Join(err, err2)
		})
		return out
	}
	e.now = start.Add(30 * 24 * time.Hour)
	if got := left(); got != "live over " {
		t.Errorf("grants while a notice is owed = %q, want both", got)
	}
	send.State = store.DeliveryAccepted
	e.save(func(tx *store.Tx) error { return tx.PutDelivery(&send) })
	e.now = e.now.Add(-time.Millisecond)
	if got := left(); got != "live over " {
		t.Errorf("grants before 30 days = %q, want both", got)
	}
	e.now = e.now.Add(time.Millisecond)
	if got := left(); got != "live " {
		t.Errorf("grants after the notice went and 30 days = %q, want the live one", got)
	}
}

func TestDeletePeople(t *testing.T) {
	e := newEnv(t)
	filled(e)
	e.save(func(tx *store.Tx) error { return tx.DeletePeople() })
	e.read(func(tx *store.Tx) error {
		_, key, err := tx.ServerKey()
		c, _, err2 := tx.Cursor()
		n, err3 := tx.SubscriptionCount()
		_, toast, err4 := tx.Toast("t")
		_, choices, err5 := tx.Preferences("a")
		_, own, err6 := tx.Condition("k", "")
		if !key || c != (store.Cursor{Seq: 9, Epoch: "e"}) || n != 0 || toast || choices || own {
			t.Errorf("key %v, cursor %+v, %d subscriptions, toast %v, choices %v, condition %v; want the key and the cursor alone", key, c, n, toast, choices, own)
		}
		return errors.Join(err, err2, err3, err4, err5, err6)
	})
}

// filled puts a row with a value in each column into every table.
func filled(e *env) {
	e.Helper()
	at := func(n int) time.Time { return start.Add(time.Duration(n) * time.Second) }
	e.save(func(tx *store.Tx) error {
		sub := store.Subscription{
			ID: "sub", Account: "a", Installation: "in", KeyID: "k", Binding: "b", PushHost: "h", Origin: "o", Lang: "de", RenewedBy: "r",
			Device: "Firefox", CreatedAt: at(1), RenewedAt: at(2), ExpiresAt: at(3),
		}
		row := e.closed(e.open("t", "a", "s"))
		row.ExpiresAt, row.Push.HoldUntil, row.Window, row.Fold = at(1), at(1), "w", "fold"
		fold := e.open("fold", "a", "fold")
		_, seen := tx.AddSeen("w", [8]byte{1})
		return errors.Join(
			tx.PutInstallation(&store.Installation{ID: "in", Account: "a", Epoch: "e", EndedAt: at(2), StoppedAt: at(3)}),
			sub.Seal(e.seal, store.Keys{Endpoint: "https://push/sub", P256dh: "p", Auth: "a"}), tx.PutSubscription(&sub),
			tx.PutWindow(&store.Window{ID: "w", Receiver: "a", Kind: "f", Start: at(1), End: at(2), Last: at(3), Delivered: at(4), Toast: "fold"}), seen,
			tx.PutToast(&fold), tx.PutToast(&row),
			tx.PutDelivery(&store.Delivery{ToastID: "t", SubscriptionID: "sub", State: store.DeliveryAccepted, NextAt: at(1), FirstAt: at(1), HasAt: at(2)}),
			tx.PutCondition(&store.Condition{Kind: "k", Since: at(1), ClearedAt: at(2)}),
			tx.PutPreferences(&store.Preferences{Account: "a", Preset: "custom", Custom: map[string]store.Switches{"k": {}}, TZ: "UTC", Revision: "r"}),
			tx.PutServerKey(&store.ServerKey{KeyID: "k", Public: []byte{4}, Private: "sealed"}),
			tx.PutCursor(store.Cursor{Seq: 9, Epoch: "e"}), tx.Forget("gone"),
		)
	})
}

func TestTables(t *testing.T) {
	storetest.Rules(t, store.Part())
	e := newEnv(t)
	storetest.Schema(t, e.db, filepath.Join("testdata", "schema.txt"))
	storetest.Queries(t, e.db, ".")
	filled(e)
	storetest.Backup(t, e.db, filepath.Join("testdata", "backup.txt"))
}

// TestNoWalk holds the reads of the tables that grow to their indexes.
func TestNoWalk(t *testing.T) {
	e := newEnv(t)
	for table, statements := range map[string][]string{
		"toast_messages": {
			"select id from toast_messages m where m.account = ? and m.subject = ? and m.state = 1",
			"select id from toast_messages m where m.subject = ? and m.account = ? order by m.raised_at desc, m.rev desc limit 1",
			"select id from toast_messages m where m.subject = ? and (m.state = 1 or m.locked = 1) order by m.account, m.id",
			"select id from toast_messages m where m.state = 1 and m.subject >= ? and m.subject < ? order by m.subject, m.account",
			"select id from toast_messages m where m.account = ? and m.state = 1 order by m.raised_at desc, m.id desc",
			"select id from toast_messages m where m.account = ?1 and (m.raised_at, m.id) < (?2, ?3) and (m.state = 1 or not ?4) order by m.raised_at desc, m.id desc limit ?5",
			"select id from toast_messages m where m.batch = ? order by m.id",
			"select m.id from toast_messages m join toast_sends s on s.message = m.id and s.browser = ? where m.account = ? and m.state <> 1 and m.closed_at > ? and s.has_at is not null",
			"select m.id from toast_messages m join toast_sends s on s.message = m.id and s.browser = ? where m.fold = ? and m.state = 1 and s.has_at is not null",
			"delete from toast_batches where id = ?",
			"delete from toast_messages where id = ?",
		},
		"toast_sends": {
			"select browser from toast_sends s where s.message = ? order by s.browser",
			"update toast_sends set state = 4 where message = ? and state = 1",
			"delete from toast_browsers where id = ?",
		},
	} {
		for _, statement := range statements {
			storetest.NoScan(t, e.db, table, statement)
		}
	}
}

// config names a folder of the test with toast's tables and nothing else.
func config(t *testing.T) sqlitestore.Config {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "live")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return sqlitestore.Config{Dir: dir, Version: "1", Files: []sqlitestore.File{{Name: "app", Parts: []sqlitestore.Part{store.Part()}}}}
}

func opened(t *testing.T, make func(context.Context, sqlitestore.Config) (*sqlitestore.Set, error), c sqlitestore.Config) (*env, func()) {
	t.Helper()
	set, err := make(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	db, err := set.DB("app")
	if err != nil {
		t.Fatal(err)
	}
	return &env{T: t, db: db, now: start, seal: sealed.NewEphemeral()}, func() {
		if err := set.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

// what is there of each group after a restore or a way back.
func (e *env) left() (choices, toast, grant, key bool, log store.Cursor) {
	e.Helper()
	e.read(func(tx *store.Tx) error {
		var errs [5]error
		_, choices, errs[0] = tx.Preferences("a")
		_, toast, errs[1] = tx.Toast("t")
		_, grant, errs[2] = tx.Installation("in")
		_, key, errs[3] = tx.ServerKey()
		log, _, errs[4] = tx.Cursor()
		return errors.Join(errs[:]...)
	})
	return choices, toast, grant, key, log
}

// TestRestoreAndBack holds what neither may revive: a browser somebody shut out
// since, and the place in the log that says nobody was.
func TestRestoreAndBack(t *testing.T) {
	c := config(t)
	e, closeSet := opened(t, sqlitestore.Create, c)
	filled(e)
	e.now = start.Add(400 * 24 * time.Hour) // a clock that ran ahead and is put back after
	e.put(e.open("ahead", "b", "s"))
	e.now = start
	last, _ := e.toast("ahead")
	backup := filepath.Join(t.TempDir(), "app.db")
	if err := e.db.Backup(t.Context(), backup); err != nil {
		t.Fatal(err)
	}
	closeSet()
	if err := sqlitestore.Restore(t.Context(), c, sqlitestore.Restoring{File: "app", Backup: backup}); err != nil {
		t.Fatal(err)
	}
	e, closeSet = opened(t, sqlitestore.Open, c)
	if choices, toast, grant, key, log := e.left(); !choices || toast || grant || key || log != (store.Cursor{Epoch: "e"}) {
		t.Errorf("after a restore: choices %v, toast %v, grant %v, key %v, log %+v; want the choices, and the log from its beginning", choices, toast, grant, key, log)
	}
	e.now = start.Add(time.Second)
	e.put(e.open("new", "a", "s"))
	if row, _ := e.toast("new"); row.Rev <= last.Rev {
		t.Errorf("Rev after a restore = %d, want above %d", row.Rev, last.Rev)
	}
	closeSet()
	if err := sqlitestore.Back(t.Context(), c, ""); err != nil {
		t.Fatal(err)
	}
	e, closeSet = opened(t, sqlitestore.Open, c)
	defer closeSet()
	e.put(e.open("newer", "b", "s2"))
	if row, _ := e.toast("newer"); row.Rev <= last.Rev+1 {
		t.Errorf("Rev after the way back = %d, want above the one after the restore, %d", row.Rev, last.Rev+1)
	}
	if choices, toast, grant, key, log := e.left(); !choices || !toast || grant || key || log != (store.Cursor{Epoch: "e"}) {
		t.Errorf("after the way back: choices %v, toast %v, grant %v, key %v, log %+v; want the choices, the toasts, and the log from its beginning", choices, toast, grant, key, log)
	}
}
