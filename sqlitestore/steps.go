package sqlitestore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Part is the tables of one owner in a file: the app, or a library. Each counts
// its steps for itself.
type Part struct {
	// Name is the owner's, "toast". The tables of a library begin with it.
	Name string
	// Steps make and change the tables. A step's number is its place, from 1. A
	// step that data has gone through is never edited: a change is a new step.
	Steps []Step
	// From is the oldest step number this program still opens. The zero value
	// opens all.
	From int
	// NoBackup names tables whose rows a backup leaves out: what a scan gives
	// again, and what a restore must not revive, such as sessions.
	NoBackup []string
	// Secret names columns, "connections.token", that are NULL in a backup.
	Secret []string
	// Restored runs after a restore, before the app does, to take over what the
	// file of today alone has. today only reads. It is nil when there is no file
	// of today, or a person has gone on without it.
	Restored func(ctx context.Context, today, tx *Tx) error
}

// Step is one change of the tables, as SQL or, where SQL cannot say it, as a
// function. Foreign keys are not enforced while it runs and are checked before
// it counts, so a table can be replaced by a new one.
type Step struct {
	SQL string
	Do  func(context.Context, *Tx) error
}

// sum does not change when a step is only laid out differently.
func (s Step) sum() string {
	h := sha256.Sum256([]byte(strings.Join(strings.Fields(s.SQL), " ")))
	return hex.EncodeToString(h[:8])
}

// ownTables is how the store's own tables begin.
const ownTables = "sqlitestore_"

const ownSQL = `
create table sqlitestore_parts(name text primary key, step int not null, sums text not null, version text not null) strict, without rowid;
create table sqlitestore_files(name text primary key) strict, without rowid;
create table sqlitestore_numbers(kind text primary key, n int not null) strict, without rowid;
pragma user_version = 1;`

// have is where the parts of a file stand.
type have map[string]struct {
	step          int
	sums, version string
}

func readParts(ctx context.Context, c *conn) (have, []string, error) {
	var form int
	if err := c.QueryRowContext(ctx, "pragma user_version").Scan(&form); err != nil {
		return nil, nil, known(err)
	}
	switch {
	case form > 1:
		return nil, nil, ErrNewer
	case form < 1: // a SQLite file, but not one of ours
		return nil, nil, ErrDamaged
	}
	h := have{}
	err := Each(ctx, c, func(r *sql.Rows) error {
		var n string
		p := h[n]
		err := r.Scan(&n, &p.step, &p.sums, &p.version)
		h[n] = p
		return err
	}, "select name, step, sums, version from sqlitestore_parts")
	if err != nil {
		return nil, nil, known(err)
	}
	files, err := All(ctx, c, func(r *sql.Rows) (n string, err error) { err = r.Scan(&n); return n, err }, "select name from sqlitestore_files")
	return h, files, known(err)
}

// judge says whether the program can use the file as it is, after steps, or not
// at all.
func (h have) judge(parts []Part) (behind bool, err error) {
	for name, p := range h {
		if !slices.ContainsFunc(parts, func(q Part) bool { return q.Name == name }) {
			return false, fmt.Errorf("%w (%s)", ErrNewer, p.version)
		}
	}
	for _, q := range parts {
		p, there := h[q.Name]
		switch {
		case p.step > len(q.Steps):
			return false, fmt.Errorf("%w (%s)", ErrNewer, p.version)
		case there && p.step < q.From:
			return false, fmt.Errorf("%w (%s)", ErrTooOld, p.version)
		case p.sums != sums(q.Steps[:p.step]):
			return false, fmt.Errorf("%w (%s)", ErrEdited, q.Name)
		}
		behind = behind || !there || p.step < len(q.Steps)
	}
	return behind, nil
}

func sums(steps []Step) string {
	s := make([]string, len(steps))
	for i, x := range steps {
		s[i] = x.sum()
	}
	return strings.Join(s, " ")
}

// run takes a file through the steps it lacks, all in one transaction.
func (s *Set) run(ctx context.Context, c *conn, f File, h have, isNew bool) error {
	return inOrder(
		// Has no effect inside a transaction, so it comes before.
		func() error { return known(c.do(ctx, "pragma foreign_keys=0")) },
		func() error { return c.inTx(ctx, func() error { return s.steps(ctx, c, f, h, isNew) }) },
	)
}

// inTx runs do in a transaction of the store itself.
func (c *conn) inTx(ctx context.Context, do func() error) error {
	if err := c.do(ctx, "begin immediate"); err != nil {
		return known(err)
	}
	err := do()
	if err == nil {
		err = known(c.do(ctx, "commit"))
	}
	if err != nil {
		return errors.Join(err, c.do(context.WithoutCancel(ctx), "rollback"))
	}
	return nil
}

func (s *Set) steps(ctx context.Context, c *conn, f File, h have, isNew bool) error {
	if isNew {
		if err := c.do(ctx, ownSQL); err != nil {
			return known(err)
		}
	}
	for _, p := range f.Parts {
		for i := h[p.Name].step; i < len(p.Steps); i++ {
			if err := s.step(ctx, c, p.Steps[i]); err != nil {
				return fmt.Errorf("sqlitestore: %s, step %d: %w", p.Name, i+1, err)
			}
		}
		if err := c.do(ctx, "insert into sqlitestore_parts values(?1, ?2, ?3, ?4) on conflict do update set step=?2, sums=?3, version=?4", p.Name, len(p.Steps), sums(p.Steps), s.c.Version); err != nil {
			return known(err)
		}
	}
	for _, o := range s.c.Files {
		if err := c.do(ctx, "insert into sqlitestore_files values(?) on conflict do nothing", o.Name); err != nil {
			return known(err)
		}
	}
	return links(ctx, c)
}

func (s *Set) step(ctx context.Context, c *conn, st Step) error {
	tx := &Tx{c: c}
	var err error
	c.app.Store(true)
	defer c.app.Store(false)
	if st.SQL != "" {
		_, err = tx.ExecContext(ctx, st.SQL)
	}
	if err == nil && st.Do != nil {
		err = st.Do(ctx, tx)
	}
	err = errors.Join(err, tx.end())
	if _, broken := Conflict(err); broken {
		err = fmt.Errorf("%w: %w", ErrRule, err)
	}
	return err
}

// links checks every foreign key, and that each points at a table that exists:
// SQLite passes an empty table whose target is gone and refuses its first row.
func links(ctx context.Context, c *conn) error {
	broken, err := All(ctx, c, func(r *sql.Rows) (string, error) {
		var table, parent string
		var row sql.NullInt64
		var n int
		err := r.Scan(&table, &row, &parent, &n)
		return fmt.Sprintf("%s row %d has no %s", table, row.Int64, parent), err
	}, "pragma foreign_key_check")
	if err != nil {
		return known(err)
	}
	gone, err := All(ctx, c, func(r *sql.Rows) (s string, err error) { err = r.Scan(&s); return s, err },
		`select distinct t.name || ' points at ' || k."table" from sqlite_schema t, pragma_foreign_key_list(t.name) k
		 where t.type = 'table' and not exists (select 1 from sqlite_schema p where p.type = 'table' and p.name = k."table" collate nocase)`)
	if err != nil {
		return known(err)
	}
	if broken = append(broken, gone...); len(broken) > 0 {
		const shown = 20
		more := ""
		if len(broken) > shown {
			broken, more = broken[:shown], fmt.Sprintf(" and %d more", len(broken)-shown)
		}
		return fmt.Errorf("%w: %s%s", ErrRule, strings.Join(broken, "; "), more)
	}
	return nil
}
