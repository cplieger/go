package sqlitestore

import (
	"context"
	"database/sql"
	"os"
	"slices"
	"strings"
)

// LeavesOut says what a backup leaves out of a table: all its rows, or the values
// of some columns. It is for a library that writes rows elsewhere.
func (d *DB) LeavesOut(table string) (rows bool, columns []string) {
	for _, p := range d.parts {
		rows = rows || slices.Contains(p.NoBackup, table)
		for _, s := range p.Secret {
			if t, col, _ := strings.Cut(s, "."); t == table {
				columns = append(columns, col)
			}
		}
	}
	return rows, columns
}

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

func (a *About) read(ctx context.Context, q *conn, c Config) error {
	h, in, err := readParts(ctx, q)
	if err != nil {
		return err
	}
	a.File, a.Store = in.this, in.id
	for _, p := range h {
		a.Version = p.version
	}
	there, err := texts(ctx, q, "select name from sqlite_schema where name = 'sqlitestore_about'")
	if err != nil {
		return err
	}
	if len(there) > 0 {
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

// Identity is given to a file at its birth and stays through every update and
// restore. A new store in the place of a lost one has another.
func (d *DB) Identity() string { return d.in.id }

// Optimize lets SQLite look at how the rows are spread, where that has changed, so
// that it picks good indexes. Once a day is often enough. An update does it too.
func (d *DB) Optimize(ctx context.Context) error {
	return d.saveOwn(ctx, func(c *conn) error { return measure(ctx, c, "pragma optimize") })
}
