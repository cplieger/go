package toasttest

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/toasttest/testdata"
)

func peopleCases() []storeCase {
	return []storeCase{
		{name: "preferences keep every field and a write replaces them", run: preferences},
		{name: "PreferencesClearing answers the accounts clearing a value", run: preferencesClearing},
		{name: "an installation keeps every field", run: installationRoundTrip},
		{name: "a subscription keeps every field and is found by its endpoint", run: subscriptionRoundTrip},
		{name: "one endpoint holds one subscription", run: endpointUnique},
		{name: "Installations pages every account's installations in id order", run: installationsAll},
		{name: "SubscriptionsOf lists an account's subscriptions in id order", run: subscriptionsOf},
		{name: "Subscriptions pages every account's subscriptions in id order", run: subscriptionsAll},
		{name: "DeleteInstallation takes its subscriptions and SubscriptionCount follows", run: installationCascade},
		{name: "DeleteUnopenable answers 0 and deletes nothing when every subscription opens", run: allOpen},
		{name: "a subscription that no longer opens is skipped by every read until DeleteUnopenable deletes it", run: unopenable},
		{name: "the server key, the cursor and the checkpoint", run: grantsGroupRows},
		{name: "MarkForgotten marks an account once and Forgotten pages the marks in order", run: forgotten},
		{name: "every paged read refuses a limit below 1", run: pagedLimit},
		{name: "the forget pass deletes a free account after a first page of accounts that still owe", run: forgetPastOwing},
		{name: "DeleteAccount deletes every row keyed to the account and nothing else", run: deleteAccount},
		{name: "DeletePeople deletes the person data and keeps the grants' group", run: deletePeople},
		{name: "the expiry step deletes each row at its deadline", run: expiry},
		{name: "no read but the subscription row answers the endpoint, auth or proof", run: sealing},
	}
}

func preferences(e *env) {
	want := toast.PreferencesRow{
		Custom:  map[string]toast.Switches{kindA: {InApp: true}, kindB: {Browser: true}},
		Filters: map[string][]string{"owner": {"alice", "bob"}}, Account: receiver1, Preset: custom, TZ: "Europe/Paris", Revision: "r1",
	}
	e.update(func(tx toast.Tx) error { return tx.PutPreferences(want) })
	get := func() toast.PreferencesRow {
		return read(e, func(tx toast.Tx) (toast.PreferencesRow, error) {
			r, _, err := tx.Preferences(receiver1)
			return r, err
		})
	}
	if got := get(); !same(got, want) {
		e.t.Errorf("Preferences = %+v, want %+v", got, want)
	}
	next := toast.PreferencesRow{Account: receiver1, Preset: standard, Revision: "r2"}
	e.update(func(tx toast.Tx) error { return tx.PutPreferences(next) })
	if got := get(); !same(got, next) {
		e.t.Errorf("Preferences after a second write = %+v, want %+v", got, next)
	}
	if found := read(e, func(tx toast.Tx) (bool, error) { _, ok, err := tx.Preferences(receiver2); return ok, err }); found {
		e.t.Error("Preferences answers a document never written")
	}
}

func preferencesClearing(e *env) {
	prefs := func(account string, owners ...string) toast.PreferencesRow {
		return toast.PreferencesRow{Filters: map[string][]string{"owner": owners}, Account: account, Preset: custom}
	}
	other := toast.PreferencesRow{Filters: map[string][]string{"team": {"alice"}}, Account: "acc-4", Preset: custom}
	e.update(func(tx toast.Tx) error {
		return errors.Join(
			tx.PutPreferences(prefs(receiver3, "alice")),
			tx.PutPreferences(prefs(receiver1, "bob", "alice")),
			tx.PutPreferences(prefs(receiver2, "bob")),
			tx.PutPreferences(other),
		)
	})
	clearing := func(value string) []string {
		return read(e, func(tx toast.Tx) ([]string, error) { return tx.PreferencesClearing("owner", value) })
	}
	if got, want := clearing("alice"), []string{receiver1, receiver3}; !slices.Equal(got, want) {
		e.t.Errorf("PreferencesClearing(owner, alice) = %v, want %v", got, want)
	}
	e.update(func(tx toast.Tx) error { return tx.PutPreferences(prefs(receiver1, "bob")) })
	if got, want := clearing("alice"), []string{receiver3}; !slices.Equal(got, want) {
		e.t.Errorf("PreferencesClearing after a rewrite = %v, want %v", got, want)
	}
	if got := clearing("carol"); len(got) != 0 {
		e.t.Errorf("PreferencesClearing of a value nobody cleared = %v, want none", got)
	}
}

func (e *env) installation(id string) toast.InstallationRow {
	return toast.InstallationRow{CreatedAt: e.clock.Now(), ID: id, Account: receiver1, Epoch: "e1", ProofHash: [32]byte{7}}
}

func (e *env) subscription(id, account, inst string) toast.SubscriptionRow {
	now := e.clock.Now()
	return toast.SubscriptionRow{
		RenewedAt: now, CreatedAt: now, ID: id, Account: account, Epoch: "e1",
		Endpoint: "https://fcm.googleapis.com/fcm/send/" + id, P256dh: "p256dh-" + id, Auth: "auth-" + id,
		Installation: inst, PushHost: "fcm.googleapis.com", Origin: "https://app.example", Lang: "en",
		Binding: "binding-" + id, KeyID: keyID,
	}
}

func installationRoundTrip(e *env) {
	at := e.clock.Now()
	want := e.installation(inst1)
	want.StoppedAt, want.EndedAt = at.Add(time.Hour), at.Add(2*time.Hour)
	e.update(func(tx toast.Tx) error { return tx.PutInstallation(want) })
	got := read(e, func(tx toast.Tx) (toast.InstallationRow, error) { r, _, err := tx.Installation(inst1); return r, err })
	if !same(got, want) {
		e.t.Errorf("Installation = %+v, want %+v", got, want)
	}
	if found := read(e, func(tx toast.Tx) (bool, error) { _, ok, err := tx.Installation(inst2); return ok, err }); found {
		e.t.Error("Installation answers a row never written")
	}
}

func subscriptionRoundTrip(e *env) {
	at := e.clock.Now()
	want := e.subscription(sub1, receiver1, inst1)
	want.LastOKAt, want.LastPushAt, want.ExpiresAt = at.Add(time.Minute), at.Add(2*time.Minute), at.Add(24*time.Hour)
	want.RenewedBy, want.Device, want.CreatedSeq, want.EndSeq, want.Private = "session-1", "Firefox on Linux", 5, 9, true
	e.update(func(tx toast.Tx) error {
		return errors.Join(tx.PutInstallation(e.installation(inst1)), tx.PutSubscription(want))
	})
	got := read(e, func(tx toast.Tx) (toast.SubscriptionRow, error) { r, _, err := tx.Subscription(sub1); return r, err })
	if !same(got, want) {
		e.t.Errorf("Subscription = %+v, want %+v", got, want)
	}
	byEndpoint := func(endpoint string) string {
		return read(e, func(tx toast.Tx) (string, error) {
			r, _, err := tx.SubscriptionByEndpoint(endpoint)
			return r.ID, err
		})
	}
	if got := byEndpoint(want.Endpoint); got != sub1 {
		e.t.Errorf("SubscriptionByEndpoint = %q, want %q", got, sub1)
	}
	if got := byEndpoint(want.Endpoint + "x"); got != "" {
		e.t.Errorf("SubscriptionByEndpoint of another endpoint = %q, want no row", got)
	}
	moved := want
	moved.Endpoint = "https://updates.push.services.mozilla.com/wpush/v2/moved"
	e.update(func(tx toast.Tx) error { return tx.PutSubscription(moved) })
	if got := byEndpoint(want.Endpoint); got != "" {
		e.t.Errorf("SubscriptionByEndpoint of the replaced endpoint = %q, want no row", got)
	}
	if got := byEndpoint(moved.Endpoint); got != sub1 {
		e.t.Errorf("SubscriptionByEndpoint of the new endpoint = %q, want %q", got, sub1)
	}
}

func endpointUnique(e *env) {
	first := e.subscription(sub1, receiver1, inst1)
	e.update(func(tx toast.Tx) error {
		return errors.Join(tx.PutInstallation(e.installation(inst1)), tx.PutSubscription(first))
	})
	second := e.subscription(sub2, receiver2, inst1)
	second.Endpoint = first.Endpoint
	err := e.store.Update(e.t.Context(), func(tx toast.Tx) error { return tx.PutSubscription(second) })
	if err == nil {
		e.t.Error("a second subscription on one endpoint was written")
	}
	if found := read(e, func(tx toast.Tx) (bool, error) { _, ok, err := tx.Subscription(sub2); return ok, err }); found {
		e.t.Error("the refused subscription is stored")
	}
}

func subscriptionsOf(e *env) {
	e.update(func(tx toast.Tx) error {
		return errors.Join(
			tx.PutInstallation(e.installation(inst1)),
			tx.PutSubscription(e.subscription(sub3, receiver1, inst1)),
			tx.PutSubscription(e.subscription(sub1, receiver1, inst1)),
			tx.PutSubscription(e.subscription(sub2, receiver2, inst1)),
		)
	})
	rows := read(e, func(tx toast.Tx) ([]toast.SubscriptionRow, error) { return tx.SubscriptionsOf(receiver1) })
	got := make([]string, len(rows))
	for i := range rows {
		got[i] = rows[i].ID
	}
	if want := []string{sub1, sub3}; !slices.Equal(got, want) {
		e.t.Errorf("SubscriptionsOf = %v, want %v", got, want)
	}
}

func allOpen(e *env) {
	e.update(func(tx toast.Tx) error {
		return errors.Join(tx.PutInstallation(e.installation(inst1)), tx.PutSubscription(e.subscription(sub1, receiver1, inst1)))
	})
	var n int
	e.update(func(tx toast.Tx) error {
		var err error
		n, err = tx.DeleteUnopenable()
		return err
	})
	if n != 0 {
		e.t.Errorf("DeleteUnopenable = %d, want 0", n)
	}
	if count := read(e, func(tx toast.Tx) (int64, error) { return tx.SubscriptionCount() }); count != 1 {
		e.t.Errorf("SubscriptionCount = %d, want 1", count)
	}
}

func unopenable(e *env) {
	m := e.memStore()
	e.update(func(tx toast.Tx) error {
		return errors.Join(
			tx.PutInstallation(e.installation(inst1)),
			tx.PutSubscription(e.subscription(sub1, receiver1, inst1)),
			tx.PutSubscription(e.subscription(sub2, receiver1, inst1)),
		)
	})
	off := e.subscription(sub1, receiver1, inst1)
	if err := m.markUnopenable(e.t.Context(), sub1); err != nil {
		e.t.Fatalf("markUnopenable: %v", err)
	}
	e.unopenableUnread(off.Endpoint)
	var first, second int
	e.update(func(tx toast.Tx) error {
		var err error
		if first, err = tx.DeleteUnopenable(); err != nil {
			return err
		}
		second, err = tx.DeleteUnopenable()
		return err
	})
	if first != 1 || second != 0 {
		e.t.Errorf("DeleteUnopenable = %d then %d, want 1 then 0", first, second)
	}
	if count := read(e, func(tx toast.Tx) (int64, error) { return tx.SubscriptionCount() }); count != 1 {
		e.t.Errorf("SubscriptionCount after DeleteUnopenable = %d, want 1", count)
	}
}

// unopenableUnread checks that no read answers sub1, which no longer opens,
// and that sub2 still reads.
func (e *env) unopenableUnread(endpoint string) {
	e.view(func(tx toast.Tx) error {
		if _, found, err := tx.Subscription(sub1); err != nil || found {
			e.t.Errorf("Subscription = found %v, %v; want not found", found, err)
		}
		if _, found, err := tx.SubscriptionByEndpoint(endpoint); err != nil || found {
			e.t.Errorf("SubscriptionByEndpoint = found %v, %v; want not found", found, err)
		}
		if rows, err := tx.SubscriptionsOf(receiver1); err != nil || len(rows) != 1 || rows[0].ID != sub2 {
			e.t.Errorf("SubscriptionsOf = %+v, %v; want only %s", rows, err, sub2)
		}
		if rows, _, err := tx.Subscriptions("", 10); err != nil || len(rows) != 1 || rows[0].ID != sub2 {
			e.t.Errorf("Subscriptions = %+v, %v; want only %s", rows, err, sub2)
		}
		return nil
	})
}

func subscriptionsAll(e *env) {
	e.update(func(tx toast.Tx) error {
		return errors.Join(
			tx.PutInstallation(e.installation(inst1)),
			tx.PutSubscription(e.subscription(sub3, receiver1, inst1)),
			tx.PutSubscription(e.subscription(sub1, receiver2, inst1)),
			tx.PutSubscription(e.subscription(sub2, receiver1, inst1)),
		)
	})
	var got []string
	from := ""
	for range 4 {
		var rows []toast.SubscriptionRow
		e.view(func(tx toast.Tx) error {
			var err error
			rows, from, err = tx.Subscriptions(from, 2)
			return err
		})
		for i := range rows {
			got = append(got, rows[i].ID)
		}
		if from == "" {
			break
		}
	}
	if want := []string{sub1, sub2, sub3}; !slices.Equal(got, want) {
		e.t.Errorf("Subscriptions in pages of 2 = %v, want %v", got, want)
	}
	if from != "" {
		e.t.Errorf("Subscriptions' last page answered the position %q, want \"\"", from)
	}
	var full []toast.SubscriptionRow
	e.view(func(tx toast.Tx) error {
		var err error
		full, from, err = tx.Subscriptions("", 3)
		return err
	})
	if len(full) != 3 || from != "" {
		e.t.Errorf("Subscriptions(\"\", 3) over 3 rows = %d rows, %q; want 3 and \"\"", len(full), from)
	}
}

func installationsAll(e *env) {
	e.update(func(tx toast.Tx) error {
		other := e.installation(inst2)
		other.Account = receiver2
		return errors.Join(
			tx.PutInstallation(e.installation(inst3)),
			tx.PutInstallation(other),
			tx.PutInstallation(e.installation(inst1)),
		)
	})
	var got []string
	from := ""
	for range 4 {
		var rows []toast.InstallationRow
		e.view(func(tx toast.Tx) error {
			var err error
			rows, from, err = tx.Installations(from, 2)
			return err
		})
		for i := range rows {
			got = append(got, rows[i].ID)
		}
		if from == "" {
			break
		}
	}
	if want := []string{inst1, inst2, inst3}; !slices.Equal(got, want) {
		e.t.Errorf("Installations in pages of 2 = %v, want %v", got, want)
	}
	if from != "" {
		e.t.Errorf("Installations' last page answered the position %q, want \"\"", from)
	}
	var full []toast.InstallationRow
	e.view(func(tx toast.Tx) error {
		var err error
		full, from, err = tx.Installations("", 3)
		return err
	})
	if len(full) != 3 || from != "" {
		e.t.Errorf("Installations(\"\", 3) over 3 rows = %d rows, %q; want 3 and \"\"", len(full), from)
	}
}

func installationCascade(e *env) {
	count := func() int64 { return read(e, func(tx toast.Tx) (int64, error) { return tx.SubscriptionCount() }) }
	if got := count(); got != 0 {
		e.t.Errorf("SubscriptionCount of an empty store = %d, want 0", got)
	}
	e.update(func(tx toast.Tx) error {
		return errors.Join(
			tx.PutInstallation(e.installation(inst1)),
			tx.PutInstallation(e.installation(inst2)),
			tx.PutSubscription(e.subscription(sub1, receiver1, inst1)),
			tx.PutSubscription(e.subscription(sub2, receiver1, inst1)),
			tx.PutSubscription(e.subscription(sub3, receiver1, inst2)),
		)
	})
	if got := count(); got != 3 {
		e.t.Errorf("SubscriptionCount after three = %d, want 3", got)
	}
	e.update(func(tx toast.Tx) error { return tx.PutSubscription(e.subscription(sub1, receiver1, inst1)) })
	if got := count(); got != 3 {
		e.t.Errorf("SubscriptionCount after a rewrite = %d, want 3", got)
	}
	e.update(func(tx toast.Tx) error {
		return errors.Join(tx.DeleteSubscription(sub2), tx.DeleteSubscription("sub-none"))
	})
	if got := count(); got != 2 {
		e.t.Errorf("SubscriptionCount after a delete = %d, want 2", got)
	}
	e.update(func(tx toast.Tx) error { return tx.DeleteInstallation(inst1) })
	if got := count(); got != 1 {
		e.t.Errorf("SubscriptionCount after the cascade = %d, want 1", got)
	}
	left := read(e, func(tx toast.Tx) ([]toast.SubscriptionRow, error) { return tx.SubscriptionsOf(receiver1) })
	if len(left) != 1 || left[0].ID != sub3 {
		e.t.Errorf("SubscriptionsOf after the cascade = %+v, want %s alone", left, sub3)
	}
	if found := read(e, func(tx toast.Tx) (bool, error) { _, ok, err := tx.Installation(inst2); return ok, err }); !found {
		e.t.Error("DeleteInstallation took another installation")
	}
}

func grantsGroupRows(e *env) {
	empty := read(e, func(tx toast.Tx) ([]bool, error) {
		_, key, err1 := tx.ServerKey()
		_, cur, err2 := tx.Cursor()
		_, cp, err3 := tx.Checkpoint()
		return []bool{key, cur, cp}, errors.Join(err1, err2, err3)
	})
	if slices.Contains(empty, true) {
		e.t.Errorf("an empty store answers the key, cursor, checkpoint = %v, want none", empty)
	}
	key := toast.ServerKeyRow{CreatedAt: e.clock.Now(), Private: "sealed-key", KeyID: keyID, Epoch: "e1", Public: []byte{4, 1, 2, 3}}
	cur := toast.Cursor{Epoch: "e1", Seq: 12}
	e.update(func(tx toast.Tx) error { return errors.Join(tx.PutServerKey(key), tx.PutCursorAndCheckpoint(cur)) })
	e.view(func(tx toast.Tx) error {
		gotKey, _, err1 := tx.ServerKey()
		gotCur, _, err2 := tx.Cursor()
		cp, _, err3 := tx.Checkpoint()
		if !same(gotKey, key) {
			e.t.Errorf("ServerKey = %+v, want %+v", gotKey, key)
		}
		if gotCur != cur || cp != cur.Seq {
			e.t.Errorf("Cursor = %+v, Checkpoint = %d; want %+v and %d", gotCur, cp, cur, cur.Seq)
		}
		return errors.Join(err1, err2, err3)
	})
}

// expiry writes, for each deadline, a row that reaches it and a row that
// never expires, and checks both a second before and at the deadline.
func expiry(e *env) {
	start := e.clock.Now()
	closed := e.closed(e.open(toast1, receiver1, subjectA))
	e.update(func(tx toast.Tx) error {
		cleared := toast.ConditionRow{ClearedAt: start, Kind: kindA, Subject: subjectA}
		ended := e.installation(inst1)
		ended.EndedAt = start
		return errors.Join(
			tx.PutToast(closed),
			tx.PutToast(e.open(toast2, receiver1, subjectB)),
			tx.PutDelivery(toast.DeliveryRow{ToastID: toast1, SubscriptionID: sub1, State: toast.DeliveryPending}),
			tx.PutDelivery(toast.DeliveryRow{SettledAt: start, ToastID: toast2, SubscriptionID: sub1, State: toast.DeliveryAccepted}),
			tx.PutDelivery(toast.DeliveryRow{ToastID: toast2, SubscriptionID: sub2, State: toast.DeliveryPending}),
			tx.PutCondition(cleared),
			tx.PutCondition(toast.ConditionRow{Since: start, Kind: kindA, Subject: subjectB, Present: true}),
			tx.PutInstallation(ended),
			tx.PutInstallation(e.installation(inst2)),
			tx.PutSubscription(e.subscription(sub1, receiver1, inst1)),
			tx.PutSubscription(e.subscription(sub2, receiver1, inst2)),
		)
	})
	const settled = "delivery toast-2/sub-1"
	steps := []struct {
		gone []string
		at   time.Duration
	}{
		{at: settledDeliveryLife - time.Second},
		{at: settledDeliveryLife, gone: []string{settled}},
		{at: closedToastLife - time.Second, gone: []string{settled}},
		{at: closedToastLife, gone: []string{
			settled, "toast toast-1", "delivery toast-1/sub-1", "condition job:a", "installation inst-1", "subscription sub-1",
		}},
	}
	for _, s := range steps {
		e.advance(start.Add(s.at).Sub(e.clock.Now()))
		got := e.missing()
		slices.Sort(got)
		slices.Sort(s.gone)
		if !slices.Equal(got, s.gone) {
			e.t.Errorf("after %v the rows gone are %v, want %v", s.at, got, s.gone)
		}
	}
}

// missing answers the rows expiry wrote that are no longer stored.
func (e *env) missing() []string {
	var gone []string
	e.view(func(tx toast.Tx) error {
		var errs []error
		check := func(name string, found bool, err error) {
			errs = append(errs, err)
			if !found {
				gone = append(gone, name)
			}
		}
		for _, id := range []string{toast1, toast2} {
			_, ok, err := tx.Toast(id)
			check("toast "+id, ok, err)
		}
		for _, k := range [][2]string{{toast1, sub1}, {toast2, sub1}, {toast2, sub2}} {
			rows, err := tx.DeliveriesOf(k[0])
			check("delivery "+k[0]+"/"+k[1], slices.ContainsFunc(rows, func(r toast.DeliveryRow) bool { return r.SubscriptionID == k[1] }), err)
		}
		for _, s := range []string{subjectA, subjectB} {
			_, ok, err := tx.Condition(kindA, s)
			check("condition "+s, ok, err)
		}
		for _, id := range []string{inst1, inst2} {
			_, ok, err := tx.Installation(id)
			check("installation "+id, ok, err)
		}
		for _, id := range []string{sub1, sub2} {
			_, ok, err := tx.Subscription(id)
			check("subscription "+id, ok, err)
		}
		return errors.Join(errs...)
	})
	return gone
}

// sealing checks what the suite can see of the store's sealing: the
// subscription row is the one read that answers the endpoint and keys, and
// the installation holds only the proof's hash. The raw file read is the
// store's own test.
func sealing(e *env) {
	const marker = "SEALED-MARKER"
	sub := e.subscription(sub1, receiver1, inst1)
	sub.Endpoint, sub.P256dh, sub.Auth = sub.Endpoint+marker, marker+"-p256dh", marker+"-auth"
	inst := e.installation(inst1)
	row := e.open(toast1, receiver1, subjectA)
	row.Grants, row.Devices = []string{sub1}, toast.DevicesCurrent
	e.update(func(tx toast.Tx) error {
		return errors.Join(
			tx.PutInstallation(inst), tx.PutSubscription(sub), tx.PutToast(row),
			tx.PutDelivery(toast.DeliveryRow{ToastID: toast1, SubscriptionID: sub1, State: toast.DeliveryPending}),
			tx.PutServerKey(toast.ServerKeyRow{Private: "sealed-key", KeyID: keyID, Public: []byte{4}}),
		)
	})
	var reads []any
	e.view(func(tx toast.Tx) error {
		t, _, err1 := tx.Toast(toast1)
		d, err2 := tx.DeliveriesOf(toast1)
		i, _, err3 := tx.Installation(inst1)
		k, _, err4 := tx.ServerKey()
		reads = []any{t, d, i, k}
		return errors.Join(err1, err2, err3, err4)
	})
	for _, r := range reads {
		if s := fmt.Sprintf("%+v", r); strings.Contains(s, marker) {
			e.t.Errorf("a %T read holds the endpoint or a key: %s", r, s)
		}
	}
	got := read(e, func(tx toast.Tx) (toast.SubscriptionRow, error) { r, _, err := tx.Subscription(sub1); return r, err })
	if got.Endpoint != sub.Endpoint || got.P256dh != sub.P256dh || got.Auth != sub.Auth {
		e.t.Error("the subscription row does not answer its endpoint and keys in clear")
	}
}

func forgotten(e *env) {
	e.update(func(tx toast.Tx) error {
		return errors.Join(tx.MarkForgotten(receiver3), tx.MarkForgotten(receiver1), tx.MarkForgotten(receiver2), tx.MarkForgotten(receiver3))
	})
	marks := func(from string, limit int) (got []string, next string) {
		e.view(func(tx toast.Tx) error {
			var err error
			got, next, err = tx.Forgotten(from, limit)
			return err
		})
		return got, next
	}
	if got, next := marks("", 10); !slices.Equal(got, []string{receiver1, receiver2, receiver3}) || next != "" {
		e.t.Errorf("Forgotten(\"\", 10) = %v, %q; want each mark once in order and \"\"", got, next)
	}
	if got, next := marks("", 3); len(got) != 3 || next != "" {
		e.t.Errorf("Forgotten(\"\", 3) over 3 marks = %v, %q; want all three and \"\"", got, next)
	}
	var got []string
	from := ""
	for range 4 {
		var rows []string
		rows, from = marks(from, 2)
		got = append(got, rows...)
		if from == "" {
			break
		}
	}
	if want := []string{receiver1, receiver2, receiver3}; !slices.Equal(got, want) {
		e.t.Errorf("Forgotten in pages of 2 = %v, want %v", got, want)
	}
	if from != "" {
		e.t.Errorf("Forgotten's last page answered the position %q, want \"\"", from)
	}
	if got, _ := marks(receiver1, 10); !slices.Equal(got, []string{receiver2, receiver3}) {
		e.t.Errorf("Forgotten after %s = %v, want the marks after it, not it", receiver1, got)
	}
	if got, next := marks(receiver3, 10); len(got) != 0 || next != "" {
		e.t.Errorf("Forgotten after the last mark = %v, %q; want none and \"\"", got, next)
	}
}

func pagedLimit(e *env) {
	e.putToasts(e.open(toast1, receiver1, subjectA))
	e.update(func(tx toast.Tx) error {
		return errors.Join(
			tx.PutInstallation(e.installation(inst1)),
			tx.PutSubscription(e.subscription(sub1, receiver1, inst1)),
			tx.MarkForgotten(receiver1),
		)
	})
	reads := map[string]func(tx toast.Tx, limit int) error{
		"ToastsOf": func(tx toast.Tx, limit int) error {
			_, _, err := tx.ToastsOf(receiver1, toast.Range{Limit: limit})
			return err
		},
		"OpenToastsByPrefix": func(tx toast.Tx, limit int) error {
			_, _, err := tx.OpenToastsByPrefix("job:", "", limit)
			return err
		},
		"Installations": func(tx toast.Tx, limit int) error { _, _, err := tx.Installations("", limit); return err },
		"Subscriptions": func(tx toast.Tx, limit int) error { _, _, err := tx.Subscriptions("", limit); return err },
		"Forgotten":     func(tx toast.Tx, limit int) error { _, _, err := tx.Forgotten("", limit); return err },
	}
	for name, page := range reads {
		for _, limit := range []int{0, -1} {
			if err := e.store.View(e.t.Context(), func(tx toast.Tx) error { return page(tx, limit) }); err == nil {
				e.t.Errorf("%s with limit %d answered no error", name, limit)
			}
		}
	}
}

// forgetPastOwing runs a Service over the store: forgotten accounts that
// all still owe a locked delivery, more than one page of the forget pass's
// reads, must not hide the free account after them, which the pass
// deletes. owing must exceed toast's batch (key.go); toast's own
// TestReadyToForgetPastOwingPages is sized from batch itself.
func forgetPastOwing(e *env) {
	const owing = 300
	free := "acc-zfree" // sorts after every owing account
	later := e.clock.Now().AddDate(1, 0, 0)
	owes := func(i int) (account, id string) {
		return fmt.Sprintf("acc-owes-%03d", i), fmt.Sprintf("toast-owes-%03d", i)
	}
	e.update(func(tx toast.Tx) error {
		for i := range owing {
			account, id := owes(i)
			row := e.open(id, account, subjectA)
			row.Kind, row.Locked, row.Push = testdata.KindPassword, true, toast.Push{State: toast.PushSent}
			err := errors.Join(
				tx.PutToast(row),
				tx.PutDelivery(toast.DeliveryRow{ToastID: id, SubscriptionID: sub1, State: toast.DeliveryPending, NextAt: later}),
				tx.MarkForgotten(account),
			)
			if err != nil {
				return err
			}
		}
		return errors.Join(tx.PutPreferences(toast.PreferencesRow{Account: free, Preset: standard}), tx.MarkForgotten(free))
	})
	h := NewHarness(e.t, testdata.Table(), e.clock, e.store, e.expire)
	h.Advance(time.Minute)
	if found := read(e, func(tx toast.Tx) (bool, error) { _, ok, err := tx.Preferences(free); return ok, err }); found {
		e.t.Error("the forget pass kept a free account forgotten after a first page of accounts that still owe a locked delivery")
	}
	for _, i := range []int{0, owing - 1} {
		if _, id := owes(i); !hasToast(e, id) {
			e.t.Errorf("the forget pass deleted %s, which still owes a locked delivery", id)
		}
	}
}

func hasToast(e *env, id string) bool {
	_, found := e.readToast(id)
	return found
}

// accountRows writes one row of every table keyed to account, with ids
// suffixed by n.
func accountRows(e *env, account, n string) {
	e.t.Helper()
	now := e.clock.Now()
	e.update(func(tx toast.Tx) error {
		row := e.open("toast-"+n, account, "job:"+n)
		row.Window = "window-" + n
		_, err := tx.AddSeen("window-"+n, [8]byte{1})
		return errors.Join(
			err,
			tx.PutToast(row),
			tx.PutDelivery(toast.DeliveryRow{ToastID: "toast-" + n, SubscriptionID: "sub-" + n, State: toast.DeliveryPending, NextAt: now}),
			tx.PutWindow(toast.WindowRow{ID: "window-" + n, Receiver: account, Kind: kindFold, Start: now, End: now.Add(time.Hour), Members: 1, Open: 1}),
			tx.PutInstallation(toast.InstallationRow{ID: "inst-" + n, Account: account, CreatedAt: now}),
			tx.PutSubscription(toast.SubscriptionRow{ID: "sub-" + n, Account: account, Installation: "inst-" + n, Endpoint: "https://fcm.googleapis.com/" + n}),
			tx.PutPreferences(toast.PreferencesRow{Account: account, Preset: standard}),
			tx.PutCondition(toast.ConditionRow{Kind: kindA, Subject: "job:" + n, Present: true, Since: now}),
			tx.MarkForgotten(account),
		)
	})
}

// held reports which of the rows accountRows wrote under n are stored.
func held(e *env, account, n string) map[string]bool {
	out := map[string]bool{}
	e.view(func(tx toast.Tx) error {
		var errs [8]error
		_, out["toast"], errs[0] = tx.Toast("toast-" + n)
		ds, err := tx.DeliveriesOf("toast-" + n)
		out["delivery"], errs[1] = len(ds) > 0, err
		_, out["window"], errs[2] = tx.Window("window-" + n)
		_, out["installation"], errs[3] = tx.Installation("inst-" + n)
		_, out["subscription"], errs[4] = tx.Subscription("sub-" + n)
		_, out["preferences"], errs[5] = tx.Preferences(account)
		_, out["condition"], errs[6] = tx.Condition(kindA, "job:"+n)
		marks, _, err := tx.Forgotten("", 10)
		out["mark"], errs[7] = slices.Contains(marks, account), err
		return errors.Join(errs[:]...)
	})
	return out
}

func deleteAccount(e *env) {
	accountRows(e, receiver1, "1")
	accountRows(e, receiver2, "2")
	e.update(func(tx toast.Tx) error { return tx.DeleteAccount(receiver1) })
	for table, kept := range held(e, receiver1, "1") {
		if kept != (table == "condition") {
			e.t.Errorf("after DeleteAccount the account's %s row is kept %v, want %v", table, kept, table == "condition")
		}
	}
	for table, kept := range held(e, receiver2, "2") {
		if !kept {
			e.t.Errorf("DeleteAccount took another account's %s row", table)
		}
	}
	e.update(func(tx toast.Tx) error {
		added, err := tx.AddSeen("window-1", [8]byte{1})
		if !added {
			e.t.Error("the deleted window's values were kept")
		}
		return err
	})
}

func deletePeople(e *env) {
	accountRows(e, receiver1, "1")
	e.update(func(tx toast.Tx) error {
		return errors.Join(
			tx.PutServerKey(toast.ServerKeyRow{KeyID: keyID, Public: []byte{4}}),
			tx.PutCursorAndCheckpoint(toast.Cursor{Seq: 7, Epoch: "e1"}),
		)
	})
	e.quiet()
	e.update(func(tx toast.Tx) error { return tx.DeletePeople() })
	for table, kept := range held(e, receiver1, "1") {
		if kept {
			e.t.Errorf("DeletePeople kept the %s row", table)
		}
	}
	e.view(func(tx toast.Tx) error {
		_, keyFound, kerr := tx.ServerKey()
		c, cursorFound, cerr := tx.Cursor()
		cp, _, perr := tx.Checkpoint()
		clears, lerr := tx.Clears()
		if err := errors.Join(kerr, cerr, perr, lerr); err != nil {
			return err
		}
		if !keyFound || !cursorFound || c.Seq != 7 || cp != 7 {
			e.t.Errorf("DeletePeople took the grants' group: key %v, cursor %+v (%v), checkpoint %d", keyFound, c, cursorFound, cp)
		}
		if len(clears) != 0 {
			e.t.Errorf("DeletePeople reported clears %+v, want none", clears)
		}
		return nil
	})
	if got := e.store.Changed(); len(got) != 0 {
		e.t.Errorf("Changed after DeletePeople = %v, want none", got)
	}
}
