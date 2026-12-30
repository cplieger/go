package sqlitestore

import (
	"context"
	"database/sql"
	"os"
	"slices"
	"time"
)

// About is what a backup says of itself.
type About struct {
	// File is the file of the app it is of, Version the app's that wrote it.
	File, Version string
	// Store is the identity of the store it is of, as [DB.Identity] has it.
	Store string
	// Text is what [DB.BackupWith] was given for it.
	Text string
	// Fits is nil when this version can take it back, and otherwise the error
	// that [Restore] would have. Damage further in shows only there.
	Fits error
}

// Look reads what a backup says of itself. It changes nothing, takes no lock and
// so works on a network share. Its error is that of a file that is no backup.
func Look(ctx context.Context, c Config, path string) (a About, err error) {
	f, err := os.Open(path)
	if err != nil {
		return a, plain(err)
	}
	defer f.Close()
	if mark, e := markIn(f); e != nil {
		return a, e
	} else if mark != 0 {
		return a, ErrCopied
	}
	err = with(ctx, path, looking, func(q *conn) error { return a.read(ctx, q, c) })
	return a, err
}

// From returns what the backup said of itself that the file was restored from, as
// [DB.BackupWith] was given it, and when that was. It is empty for a file that was never
// restored, or from a backup that said nothing. Another restore and [Back] change it.
func (d *DB) From(ctx context.Context) (text string, at time.Time, err error) {
	var ms int64
	err = d.asStore(ctx, func(c asks) error {
		there, e := texts(ctx, c, "select name from sqlite_schema where name = 'sqlitestore_from'")
		if e != nil || len(there) == 0 {
			return e
		}
		return c.QueryRowContext(ctx, "select text, at from sqlitestore_from").Scan(&text, &ms)
	})
	if ms != 0 {
		at = time.UnixMilli(ms)
	}
	return text, at, err
}

// keepAbout keeps in a restored file what the backup said of itself, under another name:
// a closed live file must not look like a backup.
func keepAbout(ctx context.Context, c *conn) error {
	// A version before this one has left it in its backups.
	if err := c.do(ctx, "drop table if exists sqlitestore_from"); err != nil {
		return err
	}
	there, err := saysOfItself(ctx, c)
	if err == nil && there {
		err = c.do(ctx, fromSQL+"; insert into sqlitestore_from select text, ?1 from sqlitestore_about limit 1", time.Now().UnixMilli())
	}
	if err != nil {
		return err
	}
	return c.do(ctx, "drop table if exists sqlitestore_about") // also one that a stranger has made
}

// saysOfItself is false for a table of another form, which nothing is read from.
func saysOfItself(ctx context.Context, q Queryer) (bool, error) {
	there, err := texts(ctx, q, "select name from sqlite_schema where name = 'sqlitestore_about' and sql = ?", aboutSQL)
	return len(there) > 0, err
}

func (a *About) read(ctx context.Context, q *conn, c Config) error {
	h, in, err := readParts(ctx, q)
	if err != nil {
		return err
	}
	a.File, a.Store = in.this, in.id
	for _, p := range h {
		a.Version = p.version
	}
	there, err := saysOfItself(ctx, q)
	if err != nil {
		return err
	}
	if there {
		if e := Each(ctx, q, func(r *sql.Rows) error { return r.Scan(&a.Text) }, "select text from sqlitestore_about"); e != nil {
			return e
		}
	}
	a.Fits = ErrOther
	if i := slices.IndexFunc(c.Files, func(f File) bool { return f.Name == in.this }); i >= 0 {
		_, a.Fits = (&Set{c: c}).judge(h, in, c.Files[i])
	}
	return nil
}

// Identity is given to a file at its birth and stays through every update. A restored file
// has that of the one whose place it takes, or a new one where there was none. Only in the
// place of a damaged file it has that of the backup.
func (d *DB) Identity() string { return d.in.id }

// Optimize lets SQLite look at how the rows are spread, where that has changed, so
// that it picks good indexes. Once a day is often enough. An update does it too.
func (d *DB) Optimize(ctx context.Context) error {
	return d.saveOwn(ctx, func(c *conn) error { return measure(ctx, c, "pragma optimize") })
}
