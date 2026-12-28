package settings

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/cplieger/go/sqlitestore"
)

// keep is how many changes the history holds.
const keep = 1000

// ChangeRow is a line of the history. It never has a value.
type ChangeRow struct {
	ID      int64
	At      time.Time
	Who     string
	Section string
	// Fields are the paths of what was changed. A secret that goes on with
	// another address than it was given for ends with "(kept)".
	Fields []string
}

func note(ctx context.Context, tx *sqlitestore.Tx, who, section string, fields []string) error {
	if len(fields) == 0 { // an offer was turned down, or only rows of the app were saved
		return nil
	}
	list, err := json.Marshal(fields) // the key of a map can have a line break
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "insert into settings_changes(at, who, section, fields) values(?, ?, ?, ?)", now(), who, section, string(list)); err != nil {
		return err
	}
	// Counted, not reckoned: after a restore the numbers have a gap.
	_, err = tx.ExecContext(ctx, "delete from settings_changes where id <= (select id from settings_changes order by id desc limit 1 offset ?)", keep)
	return err
}

// Changes returns up to n lines of the history, the newest first, older than the
// line before, or from the newest on when before is 0.
func (s *Settings) Changes(ctx context.Context, q sqlitestore.Queryer, before int64, n int) ([]ChangeRow, error) {
	return sqlitestore.All(ctx, q, func(r *sql.Rows) (c ChangeRow, err error) {
		var at int64
		var fields string
		if err := r.Scan(&c.ID, &at, &c.Who, &c.Section, &fields); err != nil {
			return c, err
		}
		c.At = time.UnixMilli(at)
		return c, json.Unmarshal([]byte(fields), &c.Fields)
	}, "select id, at, who, section, fields from settings_changes where ?1 = 0 or id < ?1 order by id desc limit ?2", before, n)
}
