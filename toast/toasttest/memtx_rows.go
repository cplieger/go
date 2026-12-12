package toasttest

import (
	"cmp"
	"iter"
	"maps"
	"slices"
	"time"

	"github.com/cplieger/go/toast"
)

// windows

func windowByID(a, b *toast.WindowRow) int { return cmp.Compare(a.ID, b.ID) }

func (tx *memTx) Window(id string) (toast.WindowRow, bool, error) {
	if err := tx.check(false); err != nil {
		return toast.WindowRow{}, false, err
	}
	r, ok := get(tx.s.windows, id, copyWindow)
	return r, ok, nil
}

func (tx *memTx) LatestWindow(receiver, kind, group string) (toast.WindowRow, bool, error) {
	if err := tx.check(false); err != nil {
		return toast.WindowRow{}, false, err
	}
	rows := filter(tx.s.windows, func(r *toast.WindowRow) bool {
		return r.Receiver == receiver && r.Kind == kind && r.Group == group
	})
	if len(rows) == 0 {
		return toast.WindowRow{}, false, nil
	}
	return copyWindow(slices.MaxFunc(rows, func(a, b *toast.WindowRow) int {
		return cmp.Or(a.Start.Compare(b.Start), windowByID(a, b))
	})), true, nil
}

func (tx *memTx) DueWindows(before time.Time, limit int) ([]toast.WindowRow, error) {
	if err := tx.check(false); err != nil {
		return nil, err
	}
	return pick(tx.s.windows, func(r *toast.WindowRow) bool {
		return !r.End.IsZero() && !r.Settled && r.End.Before(before)
	}, func(a, b *toast.WindowRow) int {
		return cmp.Or(a.End.Compare(b.End), windowByID(a, b))
	}, copyWindow, limit)
}

func (tx *memTx) OpenWindows(kind string) iter.Seq2[toast.WindowRow, error] {
	return scan(tx, func() []*toast.WindowRow {
		return filter(tx.s.windows, func(r *toast.WindowRow) bool {
			return r.Kind == kind && r.End.IsZero() && r.Delivered.IsZero()
		})
	}, windowByID, copyWindow)
}

func (tx *memTx) CarriedWindows(kind string) iter.Seq2[toast.WindowRow, error] {
	return scan(tx, func() []*toast.WindowRow {
		return filter(tx.s.windows, func(r *toast.WindowRow) bool {
			return r.Kind == kind && !r.Delivered.IsZero() && r.Open > 0
		})
	}, windowByID, copyWindow)
}

func (tx *memTx) Members(window string) iter.Seq2[toast.ToastRow, error] {
	return scan(tx, func() []*toast.ToastRow {
		return filter(tx.s.toasts, func(r *toast.ToastRow) bool { return r.Window == window })
	}, byID, copyToast)
}

func (tx *memTx) AddSeen(window string, hash [8]byte) (bool, error) {
	if err := tx.check(true); err != nil {
		return false, err
	}
	k := valueKey{window, hash}
	if _, ok := tx.s.values[k]; ok {
		return false, nil
	}
	tx.s.values[k] = struct{}{}
	return true, nil
}

func (tx *memTx) PutWindow(r toast.WindowRow) error { //nolint:gocritic // hugeParam: toast.Tx takes the row by value
	if err := tx.check(true); err != nil {
		return err
	}
	if r.ID == "" {
		return errNoKey
	}
	c := copyWindow(&r)
	tx.s.windows[r.ID] = &c
	return nil
}

func (tx *memTx) DeleteWindow(id string) error {
	if err := tx.check(true); err != nil {
		return err
	}
	tx.s.deleteWindow(id)
	return nil
}

// people

func (tx *memTx) Preferences(account string) (toast.PreferencesRow, bool, error) {
	if err := tx.check(false); err != nil {
		return toast.PreferencesRow{}, false, err
	}
	r, ok := get(tx.s.preferences, account, copyPreferences)
	return r, ok, nil
}

func (tx *memTx) PutPreferences(r toast.PreferencesRow) error { //nolint:gocritic // hugeParam: toast.Tx takes the row by value
	if err := tx.check(true); err != nil {
		return err
	}
	if r.Account == "" {
		return errNoKey
	}
	c := copyPreferences(&r)
	tx.s.preferences[r.Account] = &c
	return nil
}

func (tx *memTx) PreferencesClearing(filterID, value string) ([]string, error) {
	if err := tx.check(false); err != nil {
		return nil, err
	}
	var out []string
	for account, r := range tx.s.preferences {
		if slices.Contains(r.Filters[filterID], value) {
			out = append(out, account)
		}
	}
	slices.Sort(out)
	return out, nil
}

func (tx *memTx) Installation(id string) (toast.InstallationRow, bool, error) {
	if err := tx.check(false); err != nil {
		return toast.InstallationRow{}, false, err
	}
	r, ok := get(tx.s.installations, id, copyFlat)
	return r, ok, nil
}

func (tx *memTx) Installations(from string, limit int) ([]toast.InstallationRow, string, error) {
	if err := tx.check(false); err != nil {
		return nil, "", err
	}
	if limit < 1 {
		return nil, "", errLimit
	}
	var after func(*toast.InstallationRow) bool
	if from != "" {
		after = func(r *toast.InstallationRow) bool { return r.ID > from }
	}
	rows := filter(tx.s.installations, func(*toast.InstallationRow) bool { return true })
	slices.SortFunc(rows, func(a, b *toast.InstallationRow) int { return cmp.Compare(a.ID, b.ID) })
	out, next := page(rows, after, limit, func(r *toast.InstallationRow) string { return r.ID }, copyFlat)
	return out, next, nil
}

func (tx *memTx) PutInstallation(r toast.InstallationRow) error { //nolint:gocritic // hugeParam: toast.Tx takes the row by value
	if err := tx.check(true); err != nil {
		return err
	}
	if r.ID == "" {
		return errNoKey
	}
	tx.s.installations[r.ID] = &r
	return nil
}

func (tx *memTx) DeleteInstallation(id string) error {
	if err := tx.check(true); err != nil {
		return err
	}
	tx.s.deleteInstallation(id)
	return nil
}

func (tx *memTx) Subscription(id string) (toast.SubscriptionRow, bool, error) {
	if err := tx.check(false); err != nil {
		return toast.SubscriptionRow{}, false, err
	}
	if _, off := tx.s.unopenable[id]; off {
		return toast.SubscriptionRow{}, false, nil
	}
	r, ok := get(tx.s.subscriptions, id, copyFlat)
	return r, ok, nil
}

// opens reports whether r's sealed fields open; every read but
// DeleteUnopenable skips a row that does not.
func (tx *memTx) opens(r *toast.SubscriptionRow) bool {
	_, off := tx.s.unopenable[r.ID]
	return !off
}

func (tx *memTx) byEndpoint(endpoint string) *toast.SubscriptionRow {
	for _, r := range tx.s.subscriptions {
		if r.Endpoint == endpoint {
			return r
		}
	}
	return nil
}

func (tx *memTx) SubscriptionByEndpoint(endpoint string) (toast.SubscriptionRow, bool, error) {
	if err := tx.check(false); err != nil {
		return toast.SubscriptionRow{}, false, err
	}
	r := tx.byEndpoint(endpoint)
	if r == nil || !tx.opens(r) {
		return toast.SubscriptionRow{}, false, nil
	}
	return *r, true, nil
}

func (tx *memTx) SubscriptionsOf(account string) ([]toast.SubscriptionRow, error) {
	if err := tx.check(false); err != nil {
		return nil, err
	}
	rows := filter(tx.s.subscriptions, func(r *toast.SubscriptionRow) bool { return r.Account == account && tx.opens(r) })
	slices.SortFunc(rows, func(a, b *toast.SubscriptionRow) int { return cmp.Compare(a.ID, b.ID) })
	return copies(rows, copyFlat), nil
}

func (tx *memTx) Subscriptions(from string, limit int) ([]toast.SubscriptionRow, string, error) {
	if err := tx.check(false); err != nil {
		return nil, "", err
	}
	if limit < 1 {
		return nil, "", errLimit
	}
	var after func(*toast.SubscriptionRow) bool
	if from != "" {
		after = func(r *toast.SubscriptionRow) bool { return r.ID > from }
	}
	rows := filter(tx.s.subscriptions, tx.opens)
	slices.SortFunc(rows, func(a, b *toast.SubscriptionRow) int { return cmp.Compare(a.ID, b.ID) })
	out, next := page(rows, after, limit, func(r *toast.SubscriptionRow) string { return r.ID }, copyFlat)
	return out, next, nil
}

func (tx *memTx) SubscriptionCount() (int64, error) {
	if err := tx.check(false); err != nil {
		return 0, err
	}
	return int64(len(tx.s.subscriptions)), nil
}

func (tx *memTx) PutSubscription(r toast.SubscriptionRow) error { //nolint:gocritic // hugeParam: toast.Tx takes the row by value
	if err := tx.check(true); err != nil {
		return err
	}
	if r.ID == "" || r.Endpoint == "" {
		return errNoKey
	}
	if other := tx.byEndpoint(r.Endpoint); other != nil && other.ID != r.ID {
		return errEndpoint
	}
	tx.s.subscriptions[r.ID] = &r
	delete(tx.s.unopenable, r.ID)
	return nil
}

func (tx *memTx) DeleteSubscription(id string) error {
	if err := tx.check(true); err != nil {
		return err
	}
	delete(tx.s.subscriptions, id)
	delete(tx.s.unopenable, id)
	return nil
}

func (tx *memTx) DeleteUnopenable() (int, error) {
	if err := tx.check(true); err != nil {
		return 0, err
	}
	n := 0
	for id := range tx.s.unopenable {
		if _, ok := tx.s.subscriptions[id]; ok {
			delete(tx.s.subscriptions, id)
			n++
		}
	}
	clear(tx.s.unopenable)
	return n, nil
}

func (tx *memTx) MarkForgotten(account string) error {
	if err := tx.check(true); err != nil {
		return err
	}
	if account == "" {
		return errNoKey
	}
	tx.s.forgotten[account] = struct{}{}
	return nil
}

func (tx *memTx) Forgotten(from string, limit int) (accounts []string, next string, err error) {
	if err := tx.check(false); err != nil {
		return nil, "", err
	}
	if limit < 1 {
		return nil, "", errLimit
	}
	var after func(*string) bool
	if from != "" {
		after = func(a *string) bool { return *a > from }
	}
	marks := slices.Sorted(maps.Keys(tx.s.forgotten))
	rows := make([]*string, len(marks))
	for i := range marks {
		rows[i] = &marks[i]
	}
	accounts, next = page(rows, after, limit, func(a *string) string { return *a }, func(a *string) string { return *a })
	return accounts, next, nil
}

func (tx *memTx) DeleteAccount(account string) error {
	if err := tx.check(true); err != nil {
		return err
	}
	s := tx.s
	for id, r := range s.toasts {
		if r.Receiver == account {
			s.deleteToast(id)
		}
	}
	for id, r := range s.windows {
		if r.Receiver == account {
			s.deleteWindow(id)
		}
	}
	for id, r := range s.installations {
		if r.Account == account {
			s.deleteInstallation(id)
		}
	}
	maps.DeleteFunc(s.subscriptions, func(_ string, r *toast.SubscriptionRow) bool { return r.Account == account })
	delete(s.preferences, account)
	delete(s.forgotten, account)
	return nil
}

func (tx *memTx) DeletePeople() error {
	if err := tx.check(true); err != nil {
		return err
	}
	for _, t := range []string{
		tableToasts, tableDeliveries, tableConditions, tableWindows, tableValues,
		tableInstallations, tableSubscriptions, tablePreferences, tableForgotten,
	} {
		tx.s.empty(t)
	}
	return nil
}

// the grants' group

func (tx *memTx) ServerKey() (toast.ServerKeyRow, bool, error) {
	if err := tx.check(false); err != nil {
		return toast.ServerKeyRow{}, false, err
	}
	if tx.s.serverKey == nil {
		return toast.ServerKeyRow{}, false, nil
	}
	r := *tx.s.serverKey
	r.Public = slices.Clone(r.Public)
	return r, true, nil
}

func (tx *memTx) PutServerKey(r toast.ServerKeyRow) error { //nolint:gocritic // hugeParam: toast.Tx takes the row by value
	if err := tx.check(true); err != nil {
		return err
	}
	r.Public = slices.Clone(r.Public)
	tx.s.serverKey = &r
	return nil
}

func (tx *memTx) Cursor() (toast.Cursor, bool, error) {
	if err := tx.check(false); err != nil {
		return toast.Cursor{}, false, err
	}
	if tx.s.cursor == nil {
		return toast.Cursor{}, false, nil
	}
	return *tx.s.cursor, true, nil
}

func (tx *memTx) Checkpoint() (seq uint64, found bool, err error) {
	if err = tx.check(false); err != nil || tx.s.checkpoint == nil {
		return 0, false, err
	}
	return *tx.s.checkpoint, true, nil
}

func (tx *memTx) PutCursorAndCheckpoint(c toast.Cursor) error {
	if err := tx.check(true); err != nil {
		return err
	}
	seq := c.Seq
	tx.s.cursor, tx.s.checkpoint = &c, &seq
	tx.wake = true
	return nil
}

// clears

func (tx *memTx) Clears() ([]toast.Clear, error) {
	if err := tx.check(false); err != nil {
		return nil, err
	}
	return slices.Clone(tx.s.clears), nil
}

func (tx *memTx) AckClear(token string) error {
	if err := tx.check(true); err != nil {
		return err
	}
	i := slices.IndexFunc(tx.s.clears, func(c toast.Clear) bool { return c.Token == token })
	if i < 0 {
		return errUnknownToken
	}
	tx.s.clears = slices.Delete(tx.s.clears, i, i+1)
	return nil
}
