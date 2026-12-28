package store

import (
	"database/sql"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"
)

const toastColumns = `m.id, m.account, m.kind, m.subject, m.route, m.facts, m.raised_at, m.updated_at, m.closed_at, m.expires_at,
	m.state, m.cause, m.push, m.push_at, m.fold, m.batch, m.devices, m.grants, m.seq, m.rev, m.locked, m.quiet`

func scanToast(r *sql.Rows) (row Toast, err error) {
	err = r.Scan(&row.ID, &row.Receiver, &row.Kind, &row.Subject, &row.Route, facts{&row.Facts},
		moment{&row.RaisedAt}, moment{&row.UpdatedAt}, moment{&row.ClosedAt}, moment{&row.ExpiresAt},
		&row.State, &row.Cause, &row.Push.State, moment{&row.Push.HoldUntil}, name{&row.Fold}, name{&row.Window},
		&row.Devices, asJSON{&row.Grants}, &row.Seq, &row.Rev, &row.Locked, &row.Quiet)
	return row, err
}

// Toast reads one toast.
func (t *Tx) Toast(id string) (Toast, bool, error) {
	return one(t, scanToast, "select "+toastColumns+" from toast_messages m where m.id = ?", id)
}

// OpenToast is the receiver's one open toast on subject.
func (t *Tx) OpenToast(receiver, subject string) (Toast, bool, error) {
	return one(t, scanToast, "select "+toastColumns+` from toast_messages m
		where m.account = ? and m.subject = ? and m.state = 1`, receiver, subject)
}

// LastToast is the receiver's newest raise on subject, open or closed.
func (t *Tx) LastToast(receiver, subject string) (Toast, bool, error) {
	return one(t, scanToast, "select "+toastColumns+` from toast_messages m
		where m.subject = ? and m.account = ? order by m.raised_at desc, m.rev desc limit 1`, subject, receiver)
}

// ToastsToClose are the toasts on subject a close can act on, of every
// receiver: the open ones, and locked ones that may still be sent.
func (t *Tx) ToastsToClose(subject string) ([]Toast, error) {
	return all(t, scanToast, "select "+toastColumns+` from toast_messages m
		where m.subject = ? and (m.state = 1 or m.locked = 1) order by m.account, m.id`, subject)
}

// OpenUnder are the open toasts of every receiver whose subject starts with
// prefix, which holds at least one byte.
func (t *Tx) OpenUnder(prefix string) ([]Toast, error) {
	return all(t, scanToast, "select "+toastColumns+` from toast_messages m
		where m.state = 1 and m.subject >= ? and m.subject < ? order by m.subject, m.account`, prefix, behind(prefix))
}

// behind is the least text behind every one that starts with prefix. A like
// would read a % in the prefix as anything.
func behind(prefix string) string {
	b := []byte(prefix)
	for len(b) > 1 && b[len(b)-1] == 0xff { // no byte is behind it, and UTF-8 has none
		b = b[:len(b)-1]
	}
	b[len(b)-1]++
	return string(b)
}

// OpenOf are a receiver's open toasts, the newest raise first.
func (t *Tx) OpenOf(receiver string) ([]Toast, error) {
	return all(t, scanToast, "select "+toastColumns+` from toast_messages m
		where m.account = ? and m.state = 1 order by m.raised_at desc, m.id desc`, receiver)
}

// Range selects a page of a receiver's toasts.
type Range struct {
	From     string // a position ToastsOf answered, "" for the first page
	Limit    int
	OpenOnly bool
}

// ErrPosition refuses a position ToastsOf has not answered.
var ErrPosition = errors.New("toast: no such position")

// ToastsOf is a page of a receiver's toasts, the newest raise first, and the
// position of the next one, "" after the last.
func (t *Tx) ToastsOf(receiver string, r Range) ([]Toast, string, error) {
	raised, id, err := position(r.From)
	if err != nil {
		return nil, "", err
	}
	rows, err := all(t, scanToast, "select "+toastColumns+` from toast_messages m
		where m.account = ?1 and (m.raised_at, m.id) < (?2, ?3) and (m.state = 1 or not ?4)
		order by m.raised_at desc, m.id desc limit ?5`, receiver, raised, id, r.OpenOnly, r.Limit+1)
	if err != nil || len(rows) <= r.Limit {
		return rows, "", err
	}
	rows = rows[:r.Limit]
	last := &rows[len(rows)-1]
	return rows, strconv.FormatInt(last.RaisedAt.UnixMilli(), 10) + "." + last.ID, nil
}

func position(from string) (raised int64, id string, err error) {
	if from == "" {
		return math.MaxInt64, "", nil
	}
	ms, id, ok := strings.Cut(from, ".")
	if raised, err = strconv.ParseInt(ms, 10, 64); err != nil || !ok {
		return 0, "", ErrPosition
	}
	return raised, id, nil
}

// Undecided are open toasts the loop has not decided on, the oldest write
// first.
func (t *Tx) Undecided(limit int) ([]Toast, error) {
	return all(t, scanToast, "select "+toastColumns+` from toast_messages m
		where m.state = 1 and m.push = 1 order by m.rev limit ?`, limit)
}

// Waiting are open toasts whose hold is over at now, and with offers those
// whose offer is.
func (t *Tx) Waiting(now time.Time, offers bool, limit int) ([]Toast, error) {
	return all(t, scanToast, "select "+toastColumns+` from toast_messages m
		where m.state = 1 and m.push in (3, 6) and m.push_at <= ? and (m.push = 3 or ?)
		order by m.push_at, m.id limit ?`, now.UnixMilli(), offers, limit)
}

// Capped are open toasts whose capped hour is over at now.
func (t *Tx) Capped(now time.Time, limit int) ([]Toast, error) {
	return all(t, scanToast, "select "+toastColumns+` from toast_messages m
		where m.state = 1 and m.push = 5 and m.push_at <= ? order by m.push_at, m.id limit ?`, now.UnixMilli(), limit)
}

// Ending are open toasts past their TTL at now.
func (t *Tx) Ending(now time.Time, limit int) ([]Toast, error) {
	return all(t, scanToast, "select "+toastColumns+` from toast_messages m
		where m.state = 1 and m.expires_at is not null and m.expires_at <= ?
		order by m.expires_at, m.id limit ?`, now.UnixMilli(), limit)
}

// NextWait is when the first hold ends, or with offers the first offer.
func (t *Tx) NextWait(offers bool) (time.Time, bool, error) {
	return one(t, instant, `select push_at from toast_messages
		where state = 1 and push in (3, 6) and (push = 3 or ?) order by push_at limit 1`, offers)
}

// NextEnd is when the first open toast reaches its TTL.
func (t *Tx) NextEnd() (time.Time, bool, error) {
	return one(t, instant, `select expires_at from toast_messages
		where state = 1 and expires_at is not null order by expires_at limit 1`)
}

// PutToast writes a toast under a new and higher Rev, which it sets in row. It
// refuses a new unlocked one of a receiver at the bound with ErrBound, and
// writes nothing then. The window it names has to be stored before.
func (t *Tx) PutToast(row *Toast) error {
	if !row.Locked {
		full, _, err := one(t, number, `select not exists(select 1 from toast_messages where id = ?1)
			and (select count(*) from (select 1 from toast_messages where account = ?2 limit ?3)) >= ?3`, row.ID, row.Receiver, t.bound)
		if err != nil {
			return err
		}
		if full == 1 {
			return ErrBound
		}
	}
	said, err := factsJSON(row.Facts)
	if err != nil {
		return err
	}
	grants, err := toJSON(append([]string{}, row.Grants...))
	if err != nil {
		return err
	}
	// It rises over a restore and a way back too, where the row is gone or old.
	rev, _, err := one(t, number, `insert into toast_stamp(one, n) values(1, ?)
		on conflict(one) do update set n = max(n + 1, excluded.n) returning n`, t.now().UnixMilli())
	if err != nil {
		return err
	}
	row.Rev = uint64(rev) //nolint:gosec // milliseconds since 1970 and more
	_, err = t.exec(`insert into toast_messages(id, account, kind, subject, route, facts, raised_at, updated_at, closed_at, expires_at,
			state, cause, push, push_at, fold, batch, devices, grants, seq, rev, locked, quiet)
		values(?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11, ?12, ?13, ?14, ?15,
			(select id from toast_batches where id = ?16), ?17, ?18, ?19, ?20, ?21, ?22)
		on conflict(id) do update set account = excluded.account, kind = excluded.kind, subject = excluded.subject,
			route = excluded.route, facts = excluded.facts, raised_at = excluded.raised_at, updated_at = excluded.updated_at,
			closed_at = excluded.closed_at, expires_at = excluded.expires_at, state = excluded.state, cause = excluded.cause,
			push = excluded.push, push_at = excluded.push_at, fold = excluded.fold, batch = excluded.batch,
			devices = excluded.devices, grants = excluded.grants, seq = excluded.seq, rev = excluded.rev,
			locked = excluded.locked, quiet = excluded.quiet`,
		row.ID, row.Receiver, row.Kind, row.Subject, row.Route, said, row.RaisedAt.UnixMilli(), row.UpdatedAt.UnixMilli(),
		orNull(row.ClosedAt), orNull(row.ExpiresAt), row.State, row.Cause, row.Push.State, orNull(row.Push.HoldUntil),
		nameOrNull(row.Fold), nameOrNull(row.Window), row.Devices, grants, row.Seq, row.Rev, row.Locked, row.Quiet)
	if err != nil {
		return err
	}
	t.told[row.Receiver] = true
	t.work = t.work || row.State == Open
	return nil
}

// PutPush writes only a toast's push state, which no page shows.
func (t *Tx) PutPush(id string, p Push) error {
	_, err := t.exec("update toast_messages set push = ?, push_at = ? where id = ?", p.State, orNull(p.HoldUntil), id)
	return err
}

const deliveryColumns = "s.message, s.browser, s.state, s.attempts, s.next_at, s.first_at, s.has_at, s.turn, s.locked"

func scanDelivery(r *sql.Rows) (d Delivery, err error) {
	err = r.Scan(&d.ToastID, &d.SubscriptionID, &d.State, &d.Attempts, moment{&d.NextAt}, moment{&d.FirstAt},
		moment{&d.HasAt}, &d.Turn, &d.Locked)
	return d, err
}

// DeliveriesOf are a toast's deliveries.
func (t *Tx) DeliveriesOf(toastID string) ([]Delivery, error) {
	return all(t, scanDelivery, "select "+deliveryColumns+" from toast_sends s where s.message = ? order by s.browser", toastID)
}

// Delivery is one toast's delivery to one subscription.
func (t *Tx) Delivery(toastID, subscriptionID string) (Delivery, bool, error) {
	return one(t, scanDelivery, "select "+deliveryColumns+" from toast_sends s where s.message = ? and s.browser = ?", toastID, subscriptionID)
}

// Budget is what a retry of d goes by. It reads neither the facts of the toast nor
// the keys of the subscription: one that cannot be read is put off with it.
func (t *Tx) Budget(d *Delivery) (kind, host string, expires time.Time, err error) {
	_, _, err = one(t, func(r *sql.Rows) (none struct{}, err error) {
		err = r.Scan(&kind, &host, moment{&expires})
		return none, err
	}, `select m.kind, b.push_host, m.expires_at from toast_messages m join toast_browsers b on b.id = ?
		where m.id = ?`, d.SubscriptionID, d.ToastID)
	return kind, host, expires, err
}

// Due are the pending deliveries whose time has come by until, the earliest
// first.
func (t *Tx) Due(until time.Time, limit int) ([]Delivery, error) {
	return all(t, scanDelivery, "select "+deliveryColumns+` from toast_sends s
		where s.state = 1 and s.next_at <= ? order by s.next_at, s.message, s.browser limit ?`, until.UnixMilli(), limit)
}

// PutDelivery writes a delivery.
func (t *Tx) PutDelivery(d *Delivery) error {
	_, err := t.exec(`insert into toast_sends(message, browser, state, attempts, next_at, first_at, has_at, turn, locked)
		values(?, ?, ?, ?, ?, ?, ?, ?, ?)
		on conflict(message, browser) do update set state = excluded.state, attempts = excluded.attempts, next_at = excluded.next_at,
			first_at = excluded.first_at, has_at = excluded.has_at, turn = excluded.turn,
			locked = excluded.locked`,
		d.ToastID, d.SubscriptionID, d.State, d.Attempts, d.NextAt.UnixMilli(), orNull(d.FirstAt),
		orNull(d.HasAt), d.Turn, d.Locked)
	return err
}

// ExpirePending settles what a toast has still to send as expired, unsent.
func (t *Tx) ExpirePending(toastID string) error {
	_, err := t.exec("update toast_sends set state = 4 where message = ? and state = 1", toastID)
	return err
}

// SentClosed are the receiver's toasts closed after since that a subscription
// has.
func (t *Tx) SentClosed(receiver, subscriptionID string, since time.Time) ([]Toast, error) {
	return all(t, scanToast, "select "+toastColumns+` from toast_messages m
		join toast_sends s on s.message = m.id and s.browser = ?
		where m.account = ? and m.state <> 1 and m.closed_at > ? and s.has_at is not null
		order by m.closed_at desc, m.id`, subscriptionID, receiver, since.UnixMilli())
}

// SentUnder are the open toasts under a fold or digest that a subscription has.
func (t *Tx) SentUnder(fold, subscriptionID string) ([]Toast, error) {
	return all(t, scanToast, "select "+toastColumns+` from toast_messages m
		join toast_sends s on s.message = m.id and s.browser = ?
		where m.fold = ? and m.state = 1 and s.has_at is not null order by m.id`, subscriptionID, fold)
}
