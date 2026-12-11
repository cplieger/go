package toasttest

import (
	"cmp"
	"iter"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/toast"
)

// memTx is one MemStore transaction over its own copy of the state.
type memTx struct {
	m       *MemStore
	s       *state
	changed map[string]struct{}
	stamp   uint64
	done    atomic.Bool
	write   bool
	wake    bool
}

var _ toast.Tx = (*memTx)(nil)

func (tx *memTx) check(write bool) error {
	if tx.done.Load() {
		return errTxDone
	}
	if write && !tx.write {
		return errReadOnly
	}
	return nil
}

// scan yields the row match answers first after the one it yielded before,
// re-reading at each step, so a write inside the loop is seen as a store
// that seeks again after each step sees it.
func scan[R any](tx *memTx, match func() []*R, order func(a, b *R) int, copyRow func(*R) R) iter.Seq2[R, error] {
	return func(yield func(R, error) bool) {
		var prev *R
		for {
			if err := tx.check(false); err != nil {
				var zero R
				yield(zero, err)
				return
			}
			rows := match()
			slices.SortFunc(rows, order)
			i := 0
			if prev != nil {
				i = slices.IndexFunc(rows, func(r *R) bool { return order(r, prev) > 0 })
			}
			if i < 0 || i >= len(rows) {
				return
			}
			prev = rows[i]
			if !yield(copyRow(prev), nil) {
				return
			}
		}
	}
}

// pick answers up to limit rows that keep, in order, as copies.
func pick[K comparable, R any](rows map[K]*R, keep func(*R) bool, order func(a, b *R) int, copyRow func(*R) R, limit int) ([]R, error) {
	if limit < 1 {
		return nil, errLimit
	}
	sorted := filter(rows, keep)
	slices.SortFunc(sorted, order)
	return copies(sorted[:min(limit, len(sorted))], copyRow), nil
}

func filter[K comparable, R any](rows map[K]*R, keep func(*R) bool) []*R {
	var out []*R
	for _, r := range rows {
		if keep(r) {
			out = append(out, r)
		}
	}
	return out
}

func copies[R any](rows []*R, copyRow func(*R) R) []R {
	out := make([]R, len(rows))
	for i, r := range rows {
		out[i] = copyRow(r)
	}
	return out
}

// page answers the rows of sorted from the first that after holds for (from
// the start when after is nil), up to limit, and the position of the last
// one when more follow.
func page[R any](sorted []*R, after func(*R) bool, limit int, pos func(*R) string, copyRow func(*R) R) (rows []R, next string) {
	start := 0
	if after != nil {
		if start = slices.IndexFunc(sorted, after); start < 0 {
			start = len(sorted)
		}
	}
	rest := sorted[start:]
	n := min(limit, len(rest))
	if n > 0 && n < len(rest) {
		next = pos(rest[n-1])
	}
	return copies(rest[:n], copyRow), next
}

func byID(a, b *toast.ToastRow) int { return cmp.Compare(a.ID, b.ID) }

func copyToast(r *toast.ToastRow) toast.ToastRow {
	c := *r
	c.Facts = maps.Clone(r.Facts)
	c.Grants = slices.Clone(r.Grants)
	return c
}

func copyWindow(r *toast.WindowRow) toast.WindowRow {
	c := *r
	c.Counts = maps.Clone(r.Counts)
	c.Named = slices.Clone(r.Named)
	return c
}

func copyCondition(r *toast.ConditionRow) toast.ConditionRow {
	c := *r
	c.Material = maps.Clone(r.Material)
	return c
}

func copyPreferences(r *toast.PreferencesRow) toast.PreferencesRow {
	c := *r
	c.Custom = maps.Clone(r.Custom)
	if r.Filters != nil {
		c.Filters = make(map[string][]string, len(r.Filters))
		for k, v := range r.Filters {
			c.Filters[k] = slices.Clone(v)
		}
	}
	return c
}

func copyFlat[R any](r *R) R { return *r }

// get answers a copy of the row at k, and false when there is none.
func get[K comparable, R any](rows map[K]*R, k K, copyRow func(*R) R) (R, bool) {
	r, ok := rows[k]
	if !ok {
		var zero R
		return zero, false
	}
	return copyRow(r), true
}

// toasts

func (tx *memTx) Toast(id string) (toast.ToastRow, bool, error) {
	if err := tx.check(false); err != nil {
		return toast.ToastRow{}, false, err
	}
	r, ok := get(tx.s.toasts, id, copyToast)
	return r, ok, nil
}

func (tx *memTx) openToast(receiver, subject string) *toast.ToastRow {
	for _, r := range tx.s.toasts {
		if r.State == toast.Open && r.Receiver == receiver && r.Subject == subject {
			return r
		}
	}
	return nil
}

func (tx *memTx) OpenToast(receiver, subject string) (toast.ToastRow, bool, error) {
	if err := tx.check(false); err != nil {
		return toast.ToastRow{}, false, err
	}
	r := tx.openToast(receiver, subject)
	if r == nil {
		return toast.ToastRow{}, false, nil
	}
	return copyToast(r), true, nil
}

func (tx *memTx) LastToast(receiver, subject string) (toast.ToastRow, bool, error) {
	if err := tx.check(false); err != nil {
		return toast.ToastRow{}, false, err
	}
	rows := filter(tx.s.toasts, func(r *toast.ToastRow) bool { return r.Receiver == receiver && r.Subject == subject })
	if len(rows) == 0 {
		return toast.ToastRow{}, false, nil
	}
	return copyToast(slices.MaxFunc(rows, func(a, b *toast.ToastRow) int {
		return cmp.Or(a.RaisedAt.Compare(b.RaisedAt), cmp.Compare(a.Rev, b.Rev), byID(a, b))
	})), true, nil
}

func (tx *memTx) ToastsBySubject(subject string) iter.Seq2[toast.ToastRow, error] {
	return scan(tx, func() []*toast.ToastRow {
		return filter(tx.s.toasts, func(r *toast.ToastRow) bool { return r.Subject == subject })
	}, func(a, b *toast.ToastRow) int {
		return cmp.Or(cmp.Compare(a.Receiver, b.Receiver), byID(a, b))
	}, copyToast)
}

func bySubject(a, b *toast.ToastRow) int {
	return cmp.Or(cmp.Compare(a.Subject, b.Subject), cmp.Compare(a.Receiver, b.Receiver))
}

func (tx *memTx) OpenToastsByPrefix(prefix, from string, limit int) ([]toast.ToastRow, string, error) {
	if err := tx.check(false); err != nil {
		return nil, "", err
	}
	if limit < 1 {
		return nil, "", errLimit
	}
	var after func(*toast.ToastRow) bool
	if from != "" {
		mark, err := decodeSubjectPos(from)
		if err != nil {
			return nil, "", err
		}
		after = func(r *toast.ToastRow) bool { return bySubject(r, mark) > 0 }
	}
	rows := filter(tx.s.toasts, func(r *toast.ToastRow) bool {
		return r.State == toast.Open && strings.HasPrefix(r.Subject, prefix)
	})
	slices.SortFunc(rows, bySubject)
	out, next := page(rows, after, limit, encodeSubjectPos, copyToast)
	return out, next, nil
}

// encodeSubjectPos length-prefixes the subject, so no subject byte can be
// read as the separator.
func encodeSubjectPos(r *toast.ToastRow) string {
	return strconv.Itoa(len(r.Subject)) + ":" + r.Subject + r.Receiver
}

func decodeSubjectPos(pos string) (*toast.ToastRow, error) {
	n, rest, ok := strings.Cut(pos, ":")
	size, err := strconv.Atoi(n)
	if !ok || err != nil || size < 0 || size > len(rest) {
		return nil, errPosition
	}
	return &toast.ToastRow{Subject: rest[:size], Receiver: rest[size:]}, nil
}

func newestFirst(a, b *toast.ToastRow) int {
	return cmp.Or(b.RaisedAt.Compare(a.RaisedAt), byID(b, a))
}

func (tx *memTx) ToastsOf(receiver string, r toast.Range) ([]toast.ToastRow, string, error) {
	if err := tx.check(false); err != nil {
		return nil, "", err
	}
	if r.Limit < 1 {
		return nil, "", errLimit
	}
	var after func(*toast.ToastRow) bool
	if r.From != "" {
		mark, err := decodeRaisedPos(r.From)
		if err != nil {
			return nil, "", err
		}
		after = func(row *toast.ToastRow) bool { return newestFirst(row, mark) > 0 }
	}
	rows := filter(tx.s.toasts, func(row *toast.ToastRow) bool {
		return row.Receiver == receiver && (!r.OpenOnly || row.State == toast.Open)
	})
	slices.SortFunc(rows, newestFirst)
	out, next := page(rows, after, r.Limit, encodeRaisedPos, copyToast)
	return out, next, nil
}

func encodeRaisedPos(r *toast.ToastRow) string {
	return strconv.FormatInt(r.RaisedAt.UnixNano(), 10) + "." + r.ID
}

func decodeRaisedPos(pos string) (*toast.ToastRow, error) {
	n, id, ok := strings.Cut(pos, ".")
	ns, err := strconv.ParseInt(n, 10, 64)
	if !ok || err != nil {
		return nil, errPosition
	}
	return &toast.ToastRow{RaisedAt: time.Unix(0, ns), ID: id}, nil
}

func (tx *memTx) Undecided(limit int) ([]toast.ToastRow, error) {
	if err := tx.check(false); err != nil {
		return nil, err
	}
	return pick(tx.s.toasts, func(r *toast.ToastRow) bool {
		return r.State == toast.Open && r.Push.State == toast.PushNew
	}, func(a, b *toast.ToastRow) int {
		return cmp.Or(cmp.Compare(a.Rev, b.Rev), byID(a, b))
	}, copyToast, limit)
}

func (tx *memTx) pushDue(state toast.PushState, before time.Time, limit int) ([]toast.ToastRow, error) {
	if err := tx.check(false); err != nil {
		return nil, err
	}
	return pick(tx.s.toasts, func(r *toast.ToastRow) bool {
		return r.State == toast.Open && r.Push.State == state && r.Push.HoldUntil.Before(before)
	}, func(a, b *toast.ToastRow) int {
		return cmp.Or(a.Push.HoldUntil.Compare(b.Push.HoldUntil), byID(a, b))
	}, copyToast, limit)
}

func (tx *memTx) HeldDue(before time.Time, limit int) ([]toast.ToastRow, error) {
	return tx.pushDue(toast.PushHeld, before, limit)
}

func (tx *memTx) CappedDue(before time.Time, limit int) ([]toast.ToastRow, error) {
	return tx.pushDue(toast.PushCapped, before, limit)
}

func (tx *memTx) ExpiringToasts(before time.Time, limit int) ([]toast.ToastRow, error) {
	if err := tx.check(false); err != nil {
		return nil, err
	}
	return pick(tx.s.toasts, func(r *toast.ToastRow) bool {
		return r.State == toast.Open && !r.ExpiresAt.IsZero() && r.ExpiresAt.Before(before)
	}, func(a, b *toast.ToastRow) int {
		return cmp.Or(a.ExpiresAt.Compare(b.ExpiresAt), byID(a, b))
	}, copyToast, limit)
}

func (tx *memTx) PutToast(row toast.ToastRow) error { //nolint:gocritic // hugeParam: toast.Tx takes the row by value
	if err := tx.check(true); err != nil {
		return err
	}
	if row.ID == "" {
		return errNoKey
	}
	if _, stored := tx.s.toasts[row.ID]; !stored && !row.Locked && tx.held(row.Receiver) >= tx.m.bound {
		return toast.ErrBound
	}
	if row.State == toast.Open {
		if other := tx.openToast(row.Receiver, row.Subject); other != nil && other.ID != row.ID {
			return errOpenTaken
		}
	}
	c := copyToast(&row)
	c.Rev = tx.stamp
	tx.s.toasts[c.ID] = &c
	tx.changed[c.Receiver] = struct{}{}
	tx.wake = true
	return nil
}

// held counts the receiver's rows, open and closed, as the bound does.
func (tx *memTx) held(receiver string) int {
	n := 0
	for _, r := range tx.s.toasts {
		if r.Receiver == receiver {
			n++
		}
	}
	return n
}

func (tx *memTx) PutPush(id string, p toast.Push) error {
	if err := tx.check(true); err != nil {
		return err
	}
	r, ok := tx.s.toasts[id]
	if !ok {
		return toast.ErrNoToast
	}
	c := *r
	c.Push = p
	tx.s.toasts[id] = &c
	return nil
}

// deliveries

func (tx *memTx) DeliveriesOf(toastID string) ([]toast.DeliveryRow, error) {
	if err := tx.check(false); err != nil {
		return nil, err
	}
	rows := filter(tx.s.deliveries, func(r *toast.DeliveryRow) bool { return r.ToastID == toastID })
	slices.SortFunc(rows, func(a, b *toast.DeliveryRow) int { return cmp.Compare(a.SubscriptionID, b.SubscriptionID) })
	return copies(rows, copyFlat), nil
}

func (tx *memTx) DueDeliveries(before time.Time, limit int) ([]toast.DeliveryRow, error) {
	if err := tx.check(false); err != nil {
		return nil, err
	}
	return pick(tx.s.deliveries, func(r *toast.DeliveryRow) bool {
		return r.State == toast.DeliveryPending && r.NextAt.Before(before)
	}, func(a, b *toast.DeliveryRow) int {
		return cmp.Or(a.NextAt.Compare(b.NextAt), cmp.Compare(a.ToastID, b.ToastID), cmp.Compare(a.SubscriptionID, b.SubscriptionID))
	}, copyFlat, limit)
}

func (tx *memTx) PutDelivery(r toast.DeliveryRow) error { //nolint:gocritic // hugeParam: toast.Tx takes the row by value
	if err := tx.check(true); err != nil {
		return err
	}
	if r.ToastID == "" || r.SubscriptionID == "" {
		return errNoKey
	}
	tx.s.deliveries[deliveryKey{r.ToastID, r.SubscriptionID}] = &r
	return nil
}

func (tx *memTx) DeleteDelivery(toastID, subscriptionID string) error {
	if err := tx.check(true); err != nil {
		return err
	}
	delete(tx.s.deliveries, deliveryKey{toastID, subscriptionID})
	return nil
}

// conditions

func (tx *memTx) Condition(kind, subject string) (toast.ConditionRow, bool, error) {
	if err := tx.check(false); err != nil {
		return toast.ConditionRow{}, false, err
	}
	r, ok := get(tx.s.conditions, conditionKey{kind, subject}, copyCondition)
	return r, ok, nil
}

func (tx *memTx) ConditionsOf(kind string) iter.Seq2[toast.ConditionRow, error] {
	return scan(tx, func() []*toast.ConditionRow {
		return filter(tx.s.conditions, func(r *toast.ConditionRow) bool { return r.Kind == kind })
	}, func(a, b *toast.ConditionRow) int { return cmp.Compare(a.Subject, b.Subject) }, copyCondition)
}

func (tx *memTx) PutCondition(r toast.ConditionRow) error { //nolint:gocritic // hugeParam: toast.Tx takes the row by value
	if err := tx.check(true); err != nil {
		return err
	}
	if r.Kind == "" || r.Subject == "" {
		return errNoKey
	}
	c := copyCondition(&r)
	tx.s.conditions[conditionKey{r.Kind, r.Subject}] = &c
	return nil
}
