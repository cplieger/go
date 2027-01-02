package sqlitestore

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"modernc.org/sqlite"
)

// conn is one connection to a file. While app is set, statements of the app run
// on it and may not end the transaction or touch the store's own tables.
type conn struct {
	pool *sql.DB
	*sql.Conn
	app atomic.Bool
}

// newConn starts what database/sql needs for a connection, and touches no file.
func newConn(path string, as role) *conn {
	c := &conn{}
	c.pool = sql.OpenDB(connector{c: c, path: path, as: as})
	c.pool.SetMaxOpenConns(1)
	return c
}

// open opens the file, which exists. The log is told to stay before the first
// command: a connection that fails while it opens would delete it.
func (c *conn) open(ctx context.Context) (err error) {
	c.Conn, err = c.pool.Conn(ctx)
	return known(err)
}

func openConn(ctx context.Context, path string, as role) (*conn, error) {
	c := newConn(path, as)
	if err := c.open(ctx); err != nil {
		return nil, errors.Join(err, c.pool.Close())
	}
	return c, nil
}

// close closes the connection, if it was opened, and its pool.
func (c *conn) close() error {
	if c.Conn == nil {
		return c.pool.Close()
	}
	return errors.Join(c.Close(), c.pool.Close())
}

// do runs a command of the store itself.
func (c *conn) do(ctx context.Context, query string, args ...any) error {
	_, err := c.ExecContext(ctx, query, args...)
	return err
}

// settle carries the log into the main file and empties it.
func (c *conn) settle(ctx context.Context) error { return c.carry(ctx, "truncate") }

// carry carries the log into the main file. With "full" the log keeps what it
// has: beside a file that is marked as open, an empty one means a loss.
func (c *conn) carry(ctx context.Context, how string) error {
	var busy, frames, carried int
	if err := c.QueryRowContext(ctx, "pragma wal_checkpoint("+how+")").Scan(&busy, &frames, &carried); err != nil {
		return known(err)
	}
	if busy != 0 {
		return ErrBusy
	}
	return nil
}

// role is what a connection is for.
type role int

const (
	writing role = iota
	reading
	making  // an empty file, or a backup, becomes a live one
	scratch // a copy nobody else has, which may be lost
	looking // a finished backup, perhaps on a share: nobody changes it, so no lock is needed
)

type connector struct {
	c    *conn
	path string
	as   role
}

func (connector) Driver() driver.Driver { return &sqlite.Driver{} }

func (o connector) Connect(ctx context.Context) (driver.Conn, error) {
	how := "mode=rw"
	if o.as == looking {
		how = "mode=ro&immutable=1"
	}
	u := url.URL{Scheme: "file", Path: o.path, RawQuery: how + "&_dqs=0&_defensive=1"}
	d, err := o.Driver().Open(u.String())
	if err != nil {
		return nil, err
	}
	raw, ok := d.(rawConn)
	if !ok {
		return nil, errors.Join(errDriver, d.Close())
	}
	if err := o.prepare(ctx, raw); err != nil {
		return nil, errors.Join(err, d.Close())
	}
	return &driverConn{rawConn: raw, c: o.c, prepared: map[string]*prepared{}}, nil
}

var errDriver = errors.New("sqlitestore: this version of the driver lacks what the store needs")

// rawConn is what the store needs of the driver.
type rawConn interface {
	driver.Conn
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.SessionResetter
	driver.Validator
	sqlite.FileControl
	sqlite.AuthorizerRegisterer
}

// driverConn keeps the statements of the app prepared, by their text: SQLite takes
// longer to read a small one than to run it.
type driverConn struct {
	rawConn
	c        *conn
	prepared map[string]*prepared
}

type prepared struct {
	rawStmt
	inUse bool // its rows are still being read
}

type rawStmt interface {
	driver.Stmt
	driver.StmtExecContext
	driver.StmtQueryContext
}

// mostPrepared is for an app that writes values into the text of its SQL.
const mostPrepared = 100

// statement returns the prepared form of a query, or nil for one that has to run from
// its text. The store's own do: whoever may run a statement is asked when it is prepared.
// One that cannot be prepared says so when it runs.
func (d *driverConn) statement(ctx context.Context, query string) *prepared {
	if !d.c.app.Load() {
		return nil
	}
	if s := d.prepared[query]; s != nil {
		if s.inUse {
			return nil
		}
		return s
	}
	if len(d.prepared) >= mostPrepared {
		maps.DeleteFunc(d.prepared, func(_ string, s *prepared) bool { return !s.inUse && s.Close() == nil })
	}
	if len(d.prepared) >= mostPrepared {
		return nil
	}
	st, err := d.PrepareContext(ctx, query)
	if err != nil {
		return nil
	}
	raw, is := st.(rawStmt)
	if !is {
		_ = st.Close()
		return nil
	}
	s := &prepared{rawStmt: raw}
	d.prepared[query] = s
	return s
}

// ExecContext runs a statement that returns no rows.
func (d *driverConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if s := d.statement(ctx, query); s != nil {
		return s.ExecContext(ctx, args)
	}
	return d.rawConn.ExecContext(ctx, query, args)
}

// Close closes the statements before the connection.
func (d *driverConn) Close() error {
	var errs []error
	for _, s := range d.prepared {
		errs = append(errs, s.Close())
	}
	return errors.Join(append(errs, d.rawConn.Close())...)
}

// driverRows is everything the driver's rows can do for database/sql.
type driverRows interface {
	driver.Rows
	driver.RowsColumnScanner
	driver.RowsColumnTypeDatabaseTypeName
	driver.RowsColumnTypeLength
	driver.RowsColumnTypeNullable
	driver.RowsColumnTypePrecisionScale
	driver.RowsColumnTypeScanType
}

func (o connector) prepare(ctx context.Context, d rawConn) error {
	switch o.as {
	case looking:
		return errors.Join(set(ctx, d, "query_only=1"), d.RegisterAuthorizer(o.c.allow))
	case scratch:
		return set(ctx, d, "journal_mode=memory", "synchronous=off", "foreign_keys=0")
	}
	if n, err := d.FileControlPersistWAL("main", 1); err != nil || n != 1 {
		return errors.Join(errors.New("sqlitestore: the log cannot be kept"), err)
	}
	want := []string{"busy_timeout=10000", "journal_mode=wal", "synchronous=full", "foreign_keys=1", "secure_delete=1", "journal_size_limit=1048576"}
	switch o.as {
	case reading:
		want = append(want, "query_only=1")
	case making:
		// SQLite turns the log on through a rollback file and says nothing when
		// the folder's sync after deleting it fails. Back after a power cut, that
		// file would undo the whole database, so it is never made.
		want = append([]string{"journal_mode=memory"}, want...)
	}
	if o.as != reading {
		if err := tempDir.set(ctx, d, filepath.Dir(o.path)); err != nil {
			return err
		}
	}
	if err := set(ctx, d, want...); err != nil {
		return err
	}
	// SQLite ignores a setting it does not take, so what counts is read back.
	for p, want := range map[string]string{"journal_mode": "wal", "synchronous": "2", "foreign_keys": "1"} {
		if got, err := pragma(ctx, d, p); err != nil || got != want {
			return errors.Join(fmt.Errorf("sqlitestore: %s is %q", p, got), err)
		}
	}
	return d.RegisterAuthorizer(o.c.allow)
}

// tempDir is where SQLite puts a large sort, and what takes one large statement back. An image can
// have no other place that takes a file. It is one value for the whole process, and SQLite reads it
// without a lock while another connection works. So it is set once, and never changed.
var tempDir onePlace

type onePlace struct {
	mu   sync.Mutex
	live string // the live folder that was opened last
	done bool
}

func (o *onePlace) take(live string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.live = live
}

func (o *onePlace) set(ctx context.Context, d rawConn, beside string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.done {
		return nil
	}
	err := set(ctx, d, "temp_store_directory='"+strings.ReplaceAll(cmp.Or(o.live, beside), "'", "''")+"'")
	o.done = err == nil
	return err
}

func set(ctx context.Context, d rawConn, pragmas ...string) error {
	for _, p := range pragmas {
		if _, err := d.ExecContext(ctx, "pragma "+p, nil); err != nil {
			return err
		}
	}
	return nil
}

func pragma(ctx context.Context, d rawConn, name string) (string, error) {
	rows, err := d.QueryContext(ctx, "pragma "+name, nil)
	if err != nil {
		return "", err
	}
	v := make([]driver.Value, 1)
	err = rows.Next(v)
	return fmt.Sprint(v[0]), errors.Join(err, rows.Close())
}

func (c *conn) allow(op sqlite.AuthorizerActionCode, a, b, _, _ string) sqlite.AuthorizerReturnCode {
	if !c.app.Load() {
		return sqlite.AuthorizerOK
	}
	switch op {
	case sqlite.AuthTransaction, sqlite.AuthSavepoint, sqlite.AuthAttach, sqlite.AuthDetach:
		return sqlite.AuthorizerDeny
	case sqlite.AuthPragma:
		switch a {
		case "data_version", "quick_check": // SQLite runs them itself, for a search table and for ALTER TABLE
		case "page_count", "freelist_count", "page_size": // what [DB.State] asks inside a read
			if b != "" {
				return sqlite.AuthorizerDeny
			}
		default:
			return sqlite.AuthorizerDeny
		}
	case sqlite.AuthRead, sqlite.AuthSelect, sqlite.AuthAnalyze:
		return sqlite.AuthorizerOK
	}
	if strings.HasPrefix(a, ownTables) || strings.HasPrefix(b, ownTables) {
		return sqlite.AuthorizerDeny
	}
	return sqlite.AuthorizerOK
}
