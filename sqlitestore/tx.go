package sqlitestore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"maps"
	"slices"
	"sync"
)

// Tx is the transaction of one save or read. It has the calls of database/sql,
// so a library can take it through an interface of its own. It cannot be ended
// by whoever gets it, is dead when the function returns, and is dead after the
// first statement that fails: SQLite may have rolled everything back by then,
// and a later statement would save by itself. One goroutine uses it at a time.
type Tx struct {
	c       *conn
	set     *Set // none in a step
	epoch   string
	saves   bool // it is that of a [DB.Save]
	changes []Change

	mu      sync.Mutex // database/sql closes rows from a goroutine of its own too
	err     error
	open    map[*cursor]struct{}
	closing sync.WaitGroup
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
	c, ctx := t.cursor(ctx)
	rows, err := t.c.QueryContext(ctx, query, args...)
	if err != nil {
		c.cancel()
		return nil, t.note(err)
	}
	c.rows = rows
	return rows, nil
}

// QueryRowContext runs a query that returns at most one row.
func (t *Tx) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	c, ctx := t.cursor(ctx)
	row := t.c.QueryRowContext(ctx, query, args...)
	if err := row.Err(); err != nil {
		c.cancel()
		_ = t.note(err) // the row has it too
	}
	return row
}

// note keeps the first error, and returns err with this package's in front.
func (t *Tx) note(err error) error {
	if t.saves {
		err = unsaved(err)
	} else {
		err = known(err)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.err == nil {
		t.err = err
	}
	return err
}

func (t *Tx) stands() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.err
}

// end closes what is open and says whether a statement has failed.
func (t *Tx) end() error {
	t.mu.Lock()
	open := slices.Collect(maps.Keys(t.open))
	t.mu.Unlock()
	for _, c := range open {
		if c.rows != nil {
			_ = c.rows.Close() // noted by the cursor
		} else {
			c.cancel() // nobody but database/sql can close a Row
		}
	}
	t.closing.Wait()
	t.mu.Lock()
	defer t.mu.Unlock()
	err := t.err
	t.err = errOver
	return err
}

// cursor is the rows of one query, seen from under database/sql: so an error
// counts that the caller does not look at, and a Row nobody read is known.
type cursor struct {
	driverRows
	t       *Tx
	ctx     context.Context // the caller's
	cancel  context.CancelFunc
	rows    *sql.Rows // nil for a Row
	atEnd   bool
	of      *prepared // nil when it runs from its text
	closing sync.Once
}

type cursorKey struct{}

func (t *Tx) cursor(ctx context.Context) (*cursor, context.Context) {
	c := &cursor{t: t, ctx: ctx}
	ctx, c.cancel = context.WithCancel(ctx)
	return c, context.WithValue(ctx, cursorKey{}, c)
}

// NextRow is what database/sql calls, and never Next, since the driver's rows scan by
// themselves.
func (c *cursor) NextRow() error {
	err := c.driverRows.NextRow()
	if errors.Is(err, io.EOF) {
		c.atEnd = true
		return err
	}
	return c.t.note(err)
}

func (c *cursor) Close() (err error) {
	c.closing.Do(func() {
		err = c.driverRows.Close()
		if c.of != nil {
			c.of.inUse = false
		}
		if err == nil && !c.atEnd {
			err = c.ctx.Err() // read in part, and the caller may not know
		}
		err = c.t.note(err)
		c.cancel()
		c.t.mu.Lock()
		defer c.t.mu.Unlock()
		delete(c.t.open, c)
		c.t.closing.Done()
	})
	return err
}

// QueryContext ties the rows to the transaction they are read in.
func (d *driverConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c, ok := ctx.Value(cursorKey{}).(*cursor)
	if !ok {
		return d.rawConn.QueryContext(ctx, query, args)
	}
	if err := c.t.stands(); err != nil {
		return nil, err
	}
	var rows driver.Rows
	var err error
	if s := d.statement(ctx, query); s != nil {
		if rows, err = s.QueryContext(ctx, args); err == nil {
			s.inUse, c.of = true, s
		}
	} else {
		rows, err = d.rawConn.QueryContext(ctx, query, args)
	}
	if err != nil {
		return nil, err
	}
	if c.driverRows, ok = rows.(driverRows); !ok {
		return nil, errors.Join(errDriver, rows.Close())
	}
	c.t.mu.Lock()
	defer c.t.mu.Unlock()
	if c.t.open == nil {
		c.t.open = map[*cursor]struct{}{}
	}
	c.t.open[c] = struct{}{}
	c.t.closing.Add(1)
	return c, nil
}
