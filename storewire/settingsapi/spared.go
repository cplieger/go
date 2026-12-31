package settingsapi

import (
	"context"
	"database/sql"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
)

// SpareTime is for how long a save that shortens something, or a yes to what deletes, deletes
// nothing of what was there.
const SpareTime = 24 * time.Hour

// SparedBefore is the moment before which everything stays for now, for the job that deletes
// by a section: the last save, or file, that deletes something by its [Section.Removes], or the
// last yes to what the settings delete, while that is less than [SpareTime] ago, else the zero
// time. Whoever has mistyped a number of days
// has a day to set it right, and one more from the first start after it, since the server can
// have been off meanwhile. What is newer than that save goes by the new number alone. The store
// has whole milliseconds, so what has just this moment stays as well.
func SparedBefore(ctx context.Context, q sqlitestore.Queryer, section string) (time.Time, error) {
	type day struct{ saved, from int64 }
	d, is, err := sqlitestore.One(ctx, q, func(r *sql.Rows) (d day, err error) {
		err = r.Scan(&d.saved, &d.from)
		return d, err
	}, "select saved_at, max(saved_at, again_at) from settingsapi_shorter where section = ?", section)
	if err == nil && is && time.Since(time.UnixMilli(d.from)) < SpareTime {
		return time.UnixMilli(d.saved).UTC(), nil
	}
	return time.Time{}, err
}

// spareAgain is for a start. Each save gets it once, or an app that starts every night would
// never delete.
func spareAgain(ctx context.Context, tx *sqlitestore.Tx) error {
	now := time.Now()
	_, err := tx.ExecContext(ctx, "update settingsapi_shorter set again_at = ? where again_at = 0 and saved_at <= ?", now.UnixMilli(), now.Add(-SpareTime).UnixMilli())
	return err
}

// Shorter writes down that a save deletes something, for [SparedBefore]. The calls of the
// section do it by themselves. An app that saves a section with OwnCalls calls it in the same
// save, with the section as it was before and the value of now.
func (s *Section[T, S]) Shorter(ctx context.Context, tx *sqlitestore.Tx, was *settings.Stored[T], now T) error {
	if s.Removes == nil || len(s.deleting(was, now)) == 0 {
		return nil
	}
	return spare(ctx, tx, s.Section.Name)
}

// spare begins the day of a section anew.
func spare(ctx context.Context, tx *sqlitestore.Tx, section string) error {
	_, err := tx.ExecContext(ctx, "insert into settingsapi_shorter values(?, ?, 0) on conflict do update set saved_at = excluded.saved_at, again_at = 0", section, time.Now().UnixMilli())
	return err
}
