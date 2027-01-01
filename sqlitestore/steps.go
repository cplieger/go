package sqlitestore

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/cplieger/go/core/slogx"
	lib "modernc.org/sqlite/lib"
)

// Part is the tables of one owner in a file: the app, or a library. Each counts
// its steps for itself.
type Part struct {
	// Name is the owner's, "toast". The tables of a library begin with it.
	Name string
	// Steps make and change the tables. A step's number is its place, from 1. A
	// step that data has gone through is never edited: a change is a new step.
	Steps []Step
	// NoBackup names tables whose rows a backup leaves out: what a scan gives
	// again, and what a restore must not revive, such as sessions.
	NoBackup []string
	// NotBack names tables whose rows count for the data beside them on that day alone, such as
	// a person's yes to a deletion. They are empty after [Back] and after [Confirm]. Unlike
	// WentBack it needs nothing of the file of today, so it holds no way back up. Each
	// stands in NoBackup too.
	NotBack []string
	// Secret names columns, "connections.token", that are NULL in a backup, and
	// after a restore as well unless Restored fills them.
	Secret []string
	// Sealed names those columns whose values the key of the app has sealed, for
	// [Set.CheckKey]: a new key makes each of them useless. None goes into a backup, so each
	// stands in Secret too, or its table in NoBackup.
	Sealed []string
	// Restored runs after a restore, before the app does, to take over what the
	// file of today alone has. today only reads, and has gone through just the
	// steps this part has now. It is nil when it has not, when there is no file of
	// today, or when nobody can read it. When it turns out to be damaged further
	// in, what was done is taken back and Restored runs again without it. Foreign
	// keys hold, and links are looked at in the end: a row deleted takes along
	// what hangs on it.
	Restored func(ctx context.Context, today, tx *Tx) error
	// WentBack runs after [Back] in the same way, for what must not come back,
	// such as the sign-ins of a person who was locked out since. today is nil when a
	// person has agreed to go on without it, as after an update that has changed this
	// part.
	WentBack func(ctx context.Context, today, tx *Tx) error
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
create table sqlitestore_files(name text primary key, this int not null) strict, without rowid;
create table sqlitestore_numbers(kind text primary key, n int not null) strict, without rowid;
create table sqlitestore_store(id text not null) strict;
pragma user_version = 1;`

// have is where the parts of a file stand.
type have map[string]struct {
	step          int
	sums, version string
}

// members are the files of a set, as one of them knows it.
type members struct {
	all  []string
	this string
	id   string // given to the file at its birth: a new store in its place has another
}

func readParts(ctx context.Context, c *conn) (have, members, error) {
	var form int
	var m members
	if err := c.QueryRowContext(ctx, "pragma user_version").Scan(&form); err != nil {
		return nil, m, known(err)
	}
	switch {
	case form > 1:
		return nil, m, ErrNewer
	case form < 1: // a SQLite file, but not one of ours
		return nil, m, ErrDamaged
	}
	if err := ownAsMade(ctx, c); err != nil {
		return nil, m, err
	}
	h := have{}
	err := Each(ctx, c, func(r *sql.Rows) error {
		var n string
		p := h[n]
		err := r.Scan(&n, &p.step, &p.sums, &p.version)
		if err == nil && p.step < 0 {
			err = ErrDamaged
		}
		h[n] = p
		return err
	}, "select name, step, sums, version from sqlitestore_parts")
	if err != nil {
		return nil, m, known(err)
	}
	err = Each(ctx, c, func(r *sql.Rows) (err error) {
		var name string
		var this bool
		err = r.Scan(&name, &this)
		m.all = append(m.all, name)
		if this {
			m.this = name
		}
		return err
	}, "select name, this from sqlitestore_files")
	if err == nil {
		err = c.QueryRowContext(ctx, "select id from sqlitestore_store").Scan(&m.id)
	}
	return h, m, known(err)
}

// judge says whether the program can use the file as it is, after steps, or not
// at all.
func (h have) judge(f File) (behind bool, err error) {
	for name, p := range h {
		if slices.Contains(f.Gone, name) {
			behind = true
		} else if !slices.ContainsFunc(f.Parts, func(q Part) bool { return q.Name == name }) {
			return false, fmt.Errorf("%w (%s): this program does not name its part %q", ErrNewer, p.version, name)
		}
	}
	for _, q := range f.Parts {
		p, there := h[q.Name]
		switch {
		case p.step > len(q.Steps):
			return false, fmt.Errorf("%w (%s): it has %d steps of %q, and this program %d", ErrNewer, p.version, p.step, q.Name, len(q.Steps))
		case p.sums != sums(q.Steps[:p.step]):
			return false, fmt.Errorf("%w (%s)", ErrEdited, q.Name)
		}
		behind = behind || !there || p.step < len(q.Steps)
	}
	return behind, nil
}

// knows says that the file has gone through just the steps a part has now.
func (h have) knows(q Part) bool {
	p, there := h[q.Name]
	return there && p.step == len(q.Steps) && p.sums == sums(q.Steps)
}

// judge looks at the files of the set too, as one of them knows it.
func (s *Set) judge(h have, in members, f File) (behind bool, err error) {
	if slices.ContainsFunc(in.all, func(n string) bool { return !slices.ContainsFunc(s.c.Files, func(o File) bool { return o.Name == n }) }) {
		return false, ErrNewer
	}
	behind, err = h.judge(f)
	return behind || len(in.all) < len(s.c.Files), err
}

// current says whether a file has gone through all steps of this version, and
// whether it is just as this version leaves it, which knows all files of its set.
func (s *Set) current(ctx context.Context, p string, f File) (steps, whole bool, err error) {
	err = with(ctx, p, reading, func(c *conn) error {
		h, in, e := readParts(ctx, c)
		if e != nil {
			return e
		}
		behind, e := s.judge(h, in, f)
		if e == nil {
			whole = !behind
			behind, e = h.judge(f)
			steps = !behind
		}
		return e
	})
	return steps && err == nil, whole && err == nil, err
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
		func() error {
			err := c.inTx(ctx, func() error { return s.steps(ctx, c, f, h, isNew) })
			if errors.Is(err, ErrRule) {
				err = errors.Join(err, c.twice(ctx, err))
			}
			return err
		},
	)
}

// twice names the rows that a new unique rule found equal, by their numbers and
// never by what they hold. It looks at the tables as they were, so a table the
// step had made is not there, and then it says nothing.
func (c *conn) twice(ctx context.Context, broken error) error {
	name, _ := Conflict(broken)
	var table string
	var cols []string
	for col := range strings.SplitSeq(name, ", ") {
		t, n, ok := strings.Cut(col, ".")
		if !ok {
			return nil
		}
		table, cols = t, append(cols, quote(n))
	}
	list := strings.Join(cols, ", ")
	rows, err := texts(ctx, c, fmt.Sprintf("select rowid from %s where (%s) in (select %[2]s from %[1]s group by %[2]s having count(*) > 1) limit 20", quote(table), list))
	if err != nil || len(rows) == 0 {
		return nil //nolint:nilerr // the rule is told already, this only adds to it
	}
	return fmt.Errorf("sqlitestore: equal in %s: rows %s", table, strings.Join(rows, ", "))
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
		if err := errors.Join(c.do(ctx, ownSQL), c.do(ctx, "insert into sqlitestore_store values(?)", rand.Text())); err != nil {
			return known(err)
		}
		if err := s.mark(ctx, c); err != nil {
			return known(err)
		}
	}
	before, err := given(ctx, c)
	if err != nil {
		return known(err)
	}
	if err := s.catchUp(ctx, c, f.Parts, h); err != nil {
		return err
	}
	// A table replaced by a new one of its name goes on counting.
	return inOrder(
		func() error { return known(s.note(ctx, c, f)) },
		func() error { return known(raise(ctx, c, before)) },
		func() error { return links(ctx, c) },
		func() error { return leavesOut(ctx, c, f) },
		func() error { return known(spread(ctx, c, "pragma optimize=0x10002")) },
	)
}

// spread lets SQLite look at how the rows are spread, since it picks its indexes by
// that. What it has seen of a small table is forgotten again: once such a table has
// grown, SQLite would go on walking through all of it.
func spread(ctx context.Context, c *conn, how string) error {
	if err := c.do(ctx, how); err != nil {
		return err
	}
	there, err := texts(ctx, c, "select name from sqlite_schema where name = 'sqlite_stat1'")
	if err != nil || len(there) == 0 {
		return err
	}
	return c.do(ctx, "delete from sqlite_stat1 where tbl in (select tbl from sqlite_stat1 group by tbl having max(cast(stat as int)) < 1000); analyze sqlite_schema")
}

// catchUp runs the steps that a file lacks.
func (s *Set) catchUp(ctx context.Context, c *conn, parts []Part, h have) error {
	for _, p := range parts {
		for i := h[p.Name].step; i < len(p.Steps); i++ {
			if err := s.step(ctx, c, p.Steps[i]); err != nil {
				return fmt.Errorf("sqlitestore: %s, step %d: %w", p.Name, i+1, err)
			}
		}
	}
	return nil
}

// note writes down where the parts of a file stand and which files belong to it.
func (s *Set) note(ctx context.Context, c *conn, f File) error {
	err := s.noteParts(ctx, c, f)
	for _, o := range s.c.Files {
		here, e := exists(s.path(o.Name))
		if err = errors.Join(err, e); here && !s.goes[o.Name] || s.coming[o.Name] { // the next start makes one that never was
			err = errors.Join(err, c.do(ctx, "insert into sqlitestore_files values(?, ?) on conflict do nothing", o.Name, o.Name == f.Name))
		}
	}
	return err
}

func (s *Set) noteParts(ctx context.Context, c *conn, f File) (err error) {
	for _, p := range f.Parts {
		err = errors.Join(err, c.do(ctx, "insert into sqlitestore_parts values(?1, ?2, ?3, ?4) on conflict do update set step=?2, sums=?3, version=?4", p.Name, len(p.Steps), sums(p.Steps), s.c.Version))
	}
	for _, n := range f.Gone {
		err = errors.Join(err, c.do(ctx, "delete from sqlitestore_parts where name = ?", n))
	}
	return err
}

func (s *Set) step(ctx context.Context, c *conn, st Step) error {
	tx := &Tx{c: c}
	c.app.Store(true)
	defer c.app.Store(false)
	err := s.guarded(func() error {
		if st.SQL != "" {
			if _, err := tx.ExecContext(ctx, st.SQL); err != nil {
				return err
			}
		}
		if st.Do != nil {
			return st.Do(ctx, tx)
		}
		return nil
	})
	if e := tx.end(); err == nil {
		err = e
	}
	return asRule(err)
}

// asRule is [ErrRule] for what a table does not take.
func asRule(err error) error {
	if _, broken := Conflict(err); !errors.Is(err, ErrRule) && (broken || code(err) == lib.SQLITE_MISMATCH) {
		return fmt.Errorf("%w: %w", ErrRule, err)
	}
	return err
}

// guarded makes an error of a panic, so that a change is undone like after any
// other error. What the panic says can hold a value, so only the log has it.
func (s *Set) guarded(do func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			s.c.log().LogAttrs(context.Background(), slog.LevelError, "sqlitestore.step.panic", slogx.PanicAttrs(r)...)
			err = errors.New("sqlitestore: a function of the app ended in a panic, the log has it")
		}
	}()
	return do()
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
