package sqlitestore

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// partial begins the name of a backup that is not finished. A backup tool leaves
// such files out.
const partial = ".partial-"

// Backup writes the file as it is at one moment to a new file at to, while saves
// go on. It holds every table. Rows of the tables in [Part.NoBackup] are left
// out, and columns in [Part.Secret] are NULL. The file has its name only when it
// is whole, checked and on the disk, and its folder has to exist.
func (d *DB) Backup(ctx context.Context, to string) (err error) {
	if !filepath.IsAbs(to) {
		return errors.New("sqlitestore: a backup needs an absolute path")
	}
	if here, e := exists(to); e != nil || here {
		return errors.Join(e, ErrExists)
	}
	if e := d.enter(); e != nil {
		return e
	}
	defer d.leave()
	name := filepath.Join(filepath.Dir(to), partial+rand.Text())
	all, wanted := name+"-1", name+"-2"
	defer func() { err = errors.Join(err, remove(all, wanted)) }()
	return inOrder(
		func() error { return copyInto(ctx, d.path, writing, all) },
		func() error { return d.strip(ctx, all) },
		// Written anew, so that no page of a row taken out is left in it.
		func() error { return copyInto(ctx, all, scratch, wanted) },
		func() error { return whole(ctx, wanted) },
		func() error { return syncPath(wanted) },
		func() error { return rename(wanted, to) },
		func() error { return syncPath(filepath.Dir(to)) },
	)
}

// with opens a file, runs do and closes it.
func with(ctx context.Context, p string, as role, do func(*conn) error) error {
	c, err := openConn(ctx, p, as)
	if err != nil {
		return err
	}
	return errors.Join(known(do(c)), c.close())
}

func copyInto(ctx context.Context, from string, as role, to string) error {
	if err := put(eof{}, to); err != nil { // SQLite takes an empty file, which nobody else can read
		return err
	}
	return with(ctx, from, as, func(c *conn) error { return c.do(ctx, "vacuum into ?", to) })
}

func quote(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

func texts(ctx context.Context, q Queryer, query string, args ...any) ([]string, error) {
	return All(ctx, q, func(r *sql.Rows) (s string, err error) { err = r.Scan(&s); return s, err }, query, args...)
}

// searchTables are the FTS5 tables whose text lies in another table, so that
// their index can be made again.
func searchTables(ctx context.Context, q Queryer) ([]string, error) {
	return texts(ctx, q, `select name from sqlite_schema where type = 'table' and sql like 'create virtual table%using fts5%content%=%' and replace(replace(sql, ' ', ''), '"', '''') not like '%content=''''%'`)
}

type trigger struct{ name, sql string }

// strip takes out of a copy what a backup does not hold.
func (d *DB) strip(ctx context.Context, p string) error {
	return with(ctx, p, scratch, func(c *conn) error {
		triggers, err := All(ctx, c, func(r *sql.Rows) (t trigger, err error) { err = r.Scan(&t.name, &t.sql); return t, err }, "select name, sql from sqlite_schema where type = 'trigger'")
		if err != nil {
			return err
		}
		search, err := searchTables(ctx, c)
		if err != nil {
			return err
		}
		return c.inTx(ctx, func() error {
			for _, q := range d.stripping(triggers, search) {
				if err := c.do(ctx, q); err != nil {
					return fmt.Errorf("sqlitestore: %.60s: %w", q, err)
				}
			}
			return nil
		})
	})
}

func (d *DB) stripping(triggers []trigger, search []string) (do []string) {
	for _, t := range triggers { // they would act on every row taken out
		do = append(do, "drop trigger "+quote(t.name))
	}
	for _, t := range search {
		do = append(do, fmt.Sprintf("insert into %s(%[1]s) values('delete-all')", quote(t)))
	}
	for _, p := range d.parts {
		for _, t := range p.NoBackup {
			if !slices.Contains(search, t) {
				do = append(do, "delete from "+quote(t))
			}
		}
		for _, s := range p.Secret {
			t, col, _ := strings.Cut(s, ".")
			do = append(do, fmt.Sprintf("update %s set %s = null", quote(t), quote(col)))
		}
	}
	for _, t := range triggers {
		do = append(do, t.sql)
	}
	// A backup is no file a running app has open.
	return append(do, "pragma application_id=0")
}

// whole checks a file SQLite has written.
func whole(ctx context.Context, p string) error {
	return with(ctx, p, scratch, func(c *conn) error {
		problems, err := check(ctx, c)
		if err == nil && len(problems) > 0 {
			err = fmt.Errorf("%w: %s", ErrDamaged, strings.Join(problems, "; "))
		}
		return err
	})
}

func check(ctx context.Context, c *conn) ([]string, error) {
	problems, err := texts(ctx, c, "pragma integrity_check(20)")
	if err != nil {
		return nil, known(err)
	}
	if slices.Equal(problems, []string{"ok"}) {
		problems = nil
	}
	err = links(ctx, c)
	if errors.Is(err, ErrRule) {
		return append(problems, err.Error()), nil
	}
	return problems, err
}

// Check reads the whole file and returns what is wrong with it: damage SQLite
// finds, and links to rows that are not there. No problem is an empty list. It
// takes as long as reading the file does, and saves go on beside it.
func (d *DB) Check(ctx context.Context) ([]string, error) {
	if err := d.enter(); err != nil {
		return nil, err
	}
	defer d.leave()
	var problems []string
	err := with(ctx, d.path, reading, func(c *conn) (err error) {
		problems, err = check(ctx, c)
		return err
	})
	return problems, err
}

// Restoring names a backup and the file it takes the place of.
type Restoring struct {
	File   string
	Backup string
	// WithoutToday goes on when the file of today cannot be read. Then nothing
	// of today is kept: keys, and whatever [Part.Restored] would take over. A
	// person decides that.
	WithoutToday bool
}

// ErrToday says that the file of today cannot be read, so nothing of it could be
// kept.
var ErrToday = errors.New("sqlitestore: the file of today cannot be read, and what it alone holds would be lost")

// Restore puts a backup in the place of a file. The backup goes through the
// steps it lacks, no number is given a second time, search tables are filled,
// and every [Part.Restored] runs. The store is closed while Restore runs, a power
// cut leaves the old file or the new one, and [Back] returns to the old one.
func Restore(ctx context.Context, c Config, r Restoring) error {
	s, err := take(ctx, c, true)
	if err != nil {
		return err
	}
	defer s.release()
	i := slices.IndexFunc(c.Files, func(f File) bool { return f.Name == r.File })
	if i < 0 {
		return fmt.Errorf("sqlitestore: no file %q in this store", r.File)
	}
	if mark, e := readMark(r.Backup); e != nil || mark != 0 {
		return errors.Join(e, ErrCopied)
	}
	here, readable, err := s.settled(ctx, r.File)
	if err != nil {
		return err
	}
	if here && !readable && !r.WithoutToday {
		return ErrToday
	}
	return s.change([]changed{{Name: r.File, New: !here}}, func() error {
		today := ""
		if readable {
			today = s.in(nextName, r.File+".db")
		}
		p := s.path(r.File)
		return inOrder(
			func() error { return remove(p, walOf(p), shmOf(p)) },
			func() error { return copyFile(r.Backup, p) },
			func() error { return emptyLog(walOf(p)) },
			func() error { return syncPath(s.c.Dir) },
			func() error { return s.takeOver(ctx, c.Files[i], today) },
			func() error { return syncPath(p) },
		)
	})
}

// takeOver makes a restored file one of this version, with today's file at hand.
func (s *Set) takeOver(ctx context.Context, f File, today string) error {
	return with(ctx, s.path(f.Name), making, func(c *conn) error {
		return inOrder(
			func() error {
				h, _, err := readParts(ctx, c)
				if err != nil {
					return err
				}
				if _, err = h.judge(f.Parts); err != nil {
					return err
				}
				return s.run(ctx, c, f, h, false)
			},
			func() error { return refill(ctx, c) },
			func() error {
				if today == "" {
					return s.restored(ctx, c, nil, f)
				}
				return with(ctx, today, reading, func(old *conn) error {
					return inOrder(
						func() error { return raise(ctx, c, old) },
						func() error { return s.restored(ctx, c, old, f) },
					)
				})
			},
			func() error { return c.settle(ctx) },
		)
	})
}

// refill makes the index of every search table again from the text it is over.
func refill(ctx context.Context, c *conn) error {
	search, err := searchTables(ctx, c)
	for _, t := range search {
		err = errors.Join(err, c.do(ctx, fmt.Sprintf("insert into %s(%[1]s) values('rebuild')", quote(t))))
	}
	return err
}

// raise takes over the highest numbers given, so that none is given again.
func raise(ctx context.Context, c, old *conn) error {
	type given struct {
		table string
		n     int64
	}
	all, err := All(ctx, old, func(r *sql.Rows) (g given, err error) { err = r.Scan(&g.table, &g.n); return g, err }, "select name, seq from sqlite_sequence")
	if err != nil {
		return err
	}
	for _, g := range all {
		if err := c.do(ctx, "update sqlite_sequence set seq = max(seq, ?1) where name = ?2", g.n, g.table); err != nil {
			return err
		}
		if err := c.do(ctx, `insert into sqlite_sequence(name, seq) select ?2, ?1 where not exists (select 1 from sqlite_sequence where name = ?2)
			and exists (select 1 from sqlite_schema where type = 'table' and name = ?2 and sql like '%autoincrement%')`, g.n, g.table); err != nil {
			return err
		}
	}
	return nil
}

// restored lets every part take over what only today's file has.
func (s *Set) restored(ctx context.Context, c, old *conn, f File) error {
	return c.inTx(ctx, func() error {
		for _, p := range f.Parts {
			if p.Restored == nil {
				continue
			}
			err := s.step(ctx, c, Step{Do: func(ctx context.Context, tx *Tx) error {
				if old == nil {
					return p.Restored(ctx, nil, tx)
				}
				today := &Tx{c: old}
				old.app.Store(true)
				defer old.app.Store(false)
				return errors.Join(p.Restored(ctx, today, tx), today.end())
			}})
			if err != nil {
				return fmt.Errorf("sqlitestore: %s after a restore: %w", p.Name, err)
			}
		}
		return nil
	})
}
