package sqlitestore

import (
	"context"
	"database/sql"
	"errors"
)

// Tx is the transaction of one save or read. It has the calls of database/sql,
// so a library can take it through an interface of its own. It cannot be ended
// by whoever gets it, is dead when the function returns, and is dead after the
// first statement that fails: SQLite may have rolled everything back by then,
// and a later statement would save by itself. One goroutine uses it at a time.
type Tx struct {
	c       *conn
	epoch   string
	rows    []*sql.Rows
	changes []Change
	err     error
}

var errOver = errors.New("sqlitestore: the transaction is over")

// ExecContext runs a statement that returns no rows.
func (t *Tx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if err := t.stands(); err != nil {
		return nil, err
	}
	res, err := t.c.ExecContext(ctx, query, args...)
	return res, t.note(err)
}

// QueryContext runs a query. Rows left open are closed when the function
// returns.
func (t *Tx) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if err := t.stands(); err != nil {
		return nil, err
	}
	rows, err := t.c.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, t.note(err)
	}
	t.rows = append(t.rows, rows)
	return rows, nil
}

// QueryRowContext runs a query that returns at most one row.
func (t *Tx) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if t.stands() != nil { // a Row cannot be made with an error of ours
		done, cancel := context.WithCancel(ctx)
		cancel()
		return t.c.QueryRowContext(done, query, args...)
	}
	row := t.c.QueryRowContext(ctx, query, args...)
	_ = t.note(row.Err()) // the row has it too
	return row
}

// note keeps the first error, and returns err with this package's in front.
func (t *Tx) note(err error) error {
	err = known(err)
	if t.err == nil {
		t.err = err
	}
	return err
}

// stands looks at the rows given out as well: an error can come while they are
// read.
func (t *Tx) stands() error {
	open := t.rows[:0]
	for _, r := range t.rows {
		_ = t.note(r.Err())
		if _, err := r.Columns(); err == nil {
			open = append(open, r)
		}
	}
	t.rows = open
	return t.err
}

// end closes what is open and says whether a statement has failed.
func (t *Tx) end() error {
	for _, r := range t.rows {
		_ = t.note(errors.Join(r.Err(), r.Close()))
	}
	t.rows = nil
	err := t.err
	t.err = errOver
	return err
}
