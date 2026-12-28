// Package store is toast's tables in the app's own SQLite file: the rows, and
// the queries the engine runs inside one save or read.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/sqlitestore"
)

// Bound is how many toasts one person has at most, open and closed.
const Bound = 10_000

// ErrBound refuses a new unlocked toast for a receiver at the bound. The save
// goes on.
var ErrBound = errors.New("toast: receiver at its bound")

// Tx is toast's tables inside one open save or read of the app. A statement
// that fails ends the whole save, so what can be refused is asked before it is
// written.
type Tx struct {
	// ctx is the save's. A Tx lives no longer than the function it was made in,
	// as database/sql's.
	ctx   context.Context
	db    *sqlitestore.Tx
	now   func() time.Time
	bound int
	told  map[string]bool // the accounts whose toasts were written
	work  bool            // the delivery loop has to look
}

// In makes a Tx of an open save or read. A bound of 0 is Bound.
func In(ctx context.Context, db *sqlitestore.Tx, now func() time.Time, bound int) *Tx {
	if bound == 0 {
		bound = Bound
	}
	return &Tx{ctx: ctx, db: db, now: now, bound: bound, told: map[string]bool{}}
}

// Context and DB are the save's own, for the app's functions.
func (t *Tx) Context() context.Context { return t.ctx }

// DB is the app's transaction.
func (t *Tx) DB() *sqlitestore.Tx { return t.db }

// Told says what was written, once for all of it: whose toasts, and that the
// delivery loop has work. The save calls it last.
func (t *Tx) Told() error {
	if len(t.told) > 0 {
		if _, err := t.db.Changed(t.ctx, KindMessages, slices.Sorted(maps.Keys(t.told))...); err != nil {
			return err
		}
	}
	if t.work {
		if _, err := t.db.Changed(t.ctx, KindSends); err != nil {
			return err
		}
	}
	t.told, t.work = map[string]bool{}, false
	return nil
}

func (t *Tx) exec(query string, args ...any) (int, error) {
	res, err := t.db.ExecContext(t.ctx, query, args...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

func one[T any](t *Tx, scan func(*sql.Rows) (T, error), query string, args ...any) (v T, found bool, err error) {
	return sqlitestore.One(t.ctx, t.db, scan, query, args...)
}

func all[T any](t *Tx, scan func(*sql.Rows) (T, error), query string, args ...any) ([]T, error) {
	return sqlitestore.All(t.ctx, t.db, scan, query, args...)
}

func number(r *sql.Rows) (n int64, err error) {
	err = r.Scan(&n)
	return n, err
}

func text(r *sql.Rows) (s string, err error) {
	err = r.Scan(&s)
	return s, err
}
func instant(r *sql.Rows) (time.Time, error) { n, err := number(r); return at(n), err }
func at(ms int64) time.Time                  { return time.UnixMilli(ms).UTC() }

// moment is a time in a column that may be NULL, which is the zero time.
type moment struct{ to *time.Time }

func (m moment) Scan(v any) error {
	switch v := v.(type) {
	case nil:
		*m.to = time.Time{}
	case int64:
		*m.to = at(v)
	default:
		return fmt.Errorf("toast: a time stored as %T", v)
	}
	return nil
}

// orNull is t in milliseconds, or NULL for the zero time.
func orNull(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UnixMilli()
}

// name is a reference in a column that may be NULL, which is "".
type name struct{ to *string }

func (n name) Scan(v any) error {
	switch v := v.(type) {
	case nil:
		*n.to = ""
	case string:
		*n.to = v
	default:
		return fmt.Errorf("toast: a name stored as %T", v)
	}
	return nil
}

func nameOrNull(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// asJSON reads and writes a value in a JSON column.
type asJSON struct{ to any }

func (j asJSON) Scan(v any) error {
	s, ok := v.(string)
	if !ok {
		return fmt.Errorf("toast: JSON stored as %T", v)
	}
	return json.Unmarshal([]byte(s), j.to)
}

func toJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

// facts are a toast's facts in a JSON column, each of the type it was: a time
// is {"ms": n} and every number an int64.
type facts struct{ to *map[string]any }

func (f facts) Scan(v any) error {
	s, ok := v.(string)
	if !ok {
		return fmt.Errorf("toast: facts stored as %T", v)
	}
	d := json.NewDecoder(strings.NewReader(s))
	d.UseNumber()
	var in map[string]any
	if err := d.Decode(&in); err != nil {
		return err
	}
	for key, v := range in {
		switch v := v.(type) {
		case json.Number:
			n, err := v.Int64()
			if err != nil {
				return err
			}
			in[key] = n
		case map[string]any:
			n, ok := v["ms"].(json.Number)
			if !ok {
				return errors.New("toast: a stored fact is no time")
			}
			ms, err := n.Int64()
			if err != nil {
				return err
			}
			in[key] = at(ms)
		}
	}
	*f.to = in
	return nil
}

func factsJSON(in map[string]any) (string, error) {
	out := make(map[string]any, len(in))
	for key, v := range in {
		if t, ok := v.(time.Time); ok {
			v = map[string]int64{"ms": t.UnixMilli()}
		}
		out[key] = v
	}
	return toJSON(out)
}
