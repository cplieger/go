package store

import (
	"database/sql"
	"time"
)

const conditionColumns = "kind, subject, present, since_at, cleared_at, material"

func scanCondition(r *sql.Rows) (c Condition, err error) {
	err = r.Scan(&c.Kind, &c.Subject, &c.Present, moment{&c.Since}, moment{&c.ClearedAt}, facts{&c.Material})
	return c, err
}

// Condition reads one condition; an empty subject is the kind's own.
func (t *Tx) Condition(kind, subject string) (Condition, bool, error) {
	return one(t, scanCondition, "select "+conditionColumns+" from toast_conditions where kind = ? and subject = ?", kind, subject)
}

// PresentConditions are the kind's present conditions but its own.
func (t *Tx) PresentConditions(kind string) ([]Condition, error) {
	return all(t, scanCondition, "select "+conditionColumns+` from toast_conditions
		where kind = ? and subject <> '' and present = 1 order by subject`, kind)
}

// PutCondition writes a condition.
func (t *Tx) PutCondition(c *Condition) error {
	material, err := factsJSON(c.Material)
	if err != nil {
		return err
	}
	_, err = t.exec(`insert into toast_conditions(kind, subject, present, since_at, cleared_at, material) values(?, ?, ?, ?, ?, ?)
		on conflict(kind, subject) do update set present = excluded.present, since_at = excluded.since_at,
			cleared_at = excluded.cleared_at, material = excluded.material`,
		c.Kind, c.Subject, c.Present, c.Since.UnixMilli(), orNull(c.ClearedAt), material)
	return err
}

const windowColumns = `id, account, kind, by_value, label, start_at, end_at, last_at, delivered_at, counts, named,
	members, open, different, settled, message`

func scanWindow(r *sql.Rows) (w Window, err error) {
	err = r.Scan(&w.ID, &w.Receiver, &w.Kind, &w.Group, &w.Label, moment{&w.Start}, moment{&w.End}, moment{&w.Last},
		moment{&w.Delivered}, asJSON{&w.Counts}, asJSON{&w.Named}, &w.Members, &w.Open, &w.Distinct, &w.Settled, name{&w.Toast})
	return w, err
}

// Window reads one window.
func (t *Tx) Window(id string) (Window, bool, error) {
	return one(t, scanWindow, "select "+windowColumns+" from toast_batches where id = ?", id)
}

// LatestWindow is the group's window with the latest start, of two that began
// together the one stored last.
func (t *Tx) LatestWindow(receiver, kind, group string) (Window, bool, error) {
	return one(t, scanWindow, "select "+windowColumns+` from toast_batches
		where account = ? and kind = ? and by_value = ? order by start_at desc, rowid desc limit 1`, receiver, kind, group)
}

// EndedWindows are the fold windows whose end has come and that still take
// members, the earliest first.
func (t *Tx) EndedWindows(now time.Time, limit int) ([]Window, error) {
	return all(t, scanWindow, "select "+windowColumns+` from toast_batches
		where settled = 0 and end_at is not null and end_at <= ? order by end_at, id limit ?`, now.UnixMilli(), limit)
}

// WaitingWindows are the kind's digest windows not yet delivered.
func (t *Tx) WaitingWindows(kind string) ([]Window, error) {
	return all(t, scanWindow, "select "+windowColumns+` from toast_batches
		where kind = ? and delivered_at is null and end_at is null order by start_at, id`, kind)
}

// CarriedWindows are the kind's delivered windows with an open member.
func (t *Tx) CarriedWindows(kind string) ([]Window, error) {
	return all(t, scanWindow, "select "+windowColumns+` from toast_batches
		where kind = ? and delivered_at is not null and open > 0 order by start_at, id`, kind)
}

// EarlierWindows are the other delivered windows of w's group with an open
// member.
func (t *Tx) EarlierWindows(w *Window) ([]Window, error) {
	return all(t, scanWindow, "select "+windowColumns+` from toast_batches
		where account = ? and kind = ? and by_value = ? and id <> ? and delivered_at is not null and open > 0
		order by start_at, id`, w.Receiver, w.Kind, w.Group, w.ID)
}

// Members are the toasts whose window it is, with the fold or digest that
// shows it.
func (t *Tx) Members(window string) ([]Toast, error) {
	return all(t, scanToast, "select "+toastColumns+" from toast_messages m where m.batch = ? order by m.id", window)
}

// AddSeen records hash, the first 8 bytes of the SHA-256 of a List value, among
// the window's values and answers whether it was new.
func (t *Tx) AddSeen(window string, hash [8]byte) (bool, error) {
	n, err := t.exec("insert into toast_seen_values(batch, hash) values(?, ?) on conflict do nothing", window, hash[:])
	return n == 1, err
}

// PutWindow writes a window.
func (t *Tx) PutWindow(w *Window) error {
	counts, err := toJSON(w.Counts)
	if err != nil {
		return err
	}
	named, err := toJSON(w.Named)
	if err != nil {
		return err
	}
	_, err = t.exec(`insert into toast_batches(id, account, kind, by_value, label, start_at, end_at, last_at, delivered_at, counts, named,
			members, open, different, settled, message)
		values(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		on conflict(id) do update set end_at = excluded.end_at, last_at = excluded.last_at, delivered_at = excluded.delivered_at,
			counts = excluded.counts, named = excluded.named, members = excluded.members, open = excluded.open,
			different = excluded.different, settled = excluded.settled, message = excluded.message`,
		w.ID, w.Receiver, w.Kind, w.Group, w.Label, w.Start.UnixMilli(), orNull(w.End), orNull(w.Last), orNull(w.Delivered),
		counts, named, w.Members, w.Open, w.Distinct, w.Settled, nameOrNull(w.Toast))
	return err
}

// DeleteWindow deletes a window with its values. Its toasts stay.
func (t *Tx) DeleteWindow(id string) error {
	_, err := t.exec("delete from toast_batches where id = ?", id)
	return err
}
