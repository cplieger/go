package settingsapi

import (
	"context"
	"database/sql"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
)

// SpareTime is for how long a save that shortens something deletes nothing of what was there.
const SpareTime = 24 * time.Hour

// SparedBefore is the moment before which everything stays for now, for the job that deletes
// by a section: the last save, or file, that deletes something by its [Section.Removes], while
// that is less than [SpareTime] ago, else the zero time. Whoever has mistyped a number of days
// has a day to set it right. What is newer than that save goes by the new number alone. The store
// has whole milliseconds, so what has just this moment stays as well.
func SparedBefore(ctx context.Context, q sqlitestore.Queryer, section string) (time.Time, error) {
	at, is, err := sqlitestore.One(ctx, q, func(r *sql.Rows) (ms int64, err error) {
		err = r.Scan(&ms)
		return ms, err
	}, "select saved_at from settingsapi_shorter where section = ?", section)
	if saved := time.UnixMilli(at).UTC(); err == nil && is && time.Since(saved) < SpareTime {
		return saved, nil
	}
	return time.Time{}, err
}

// Shorter writes down that a save deletes something, for [SparedBefore]. The calls of the
// section do it by themselves. An app that saves a section with OwnCalls calls it in the same
// save, with the section as it was before and the value of now.
func (s *Section[T, S]) Shorter(ctx context.Context, tx *sqlitestore.Tx, was *settings.Stored[T], now T) error {
	if s.Removes == nil || len(s.deleting(was, now)) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, "insert into settingsapi_shorter values(?, ?) on conflict do update set saved_at = excluded.saved_at", s.Section.Name, time.Now().UnixMilli())
	return err
}
