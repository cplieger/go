package storetest_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/storetest"
)

var notes = sqlitestore.Part{Name: "app", Steps: []sqlitestore.Step{{SQL: `
	create table notes(id integer primary key autoincrement, body text not null) strict;
	create index notes_body on notes(body)`}}}

func save(ctx context.Context, db *sqlitestore.DB, body string) error {
	return db.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "insert into notes(body) values(?)", body)
		return err
	})
}

func bodies(t *testing.T, db *sqlitestore.DB) (all []string) {
	t.Helper()
	err := db.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		rows, err := tx.QueryContext(ctx, "select body from notes order by id")
		if err != nil {
			return err
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return err
			}
			all = append(all, s)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatalf("read the notes: %v", err)
	}
	return all
}

func TestRefuseSaves(t *testing.T) {
	db := storetest.DB(t, notes)
	undo := storetest.RefuseSaves(t, db, sqlitestore.ErrFull)
	if err := save(t.Context(), db, "lost"); !errors.Is(err, sqlitestore.ErrFull) {
		t.Errorf("Save = %v, want the planted ErrFull", err)
	}
	if got := bodies(t, db); len(got) != 0 {
		t.Errorf("a refused save stored %q", got)
	}
	undo()
	if err := save(t.Context(), db, "kept"); err != nil {
		t.Errorf("Save after undo = %v", err)
	}
	if got := bodies(t, db); !slices.Equal(got, []string{"kept"}) {
		t.Errorf("the notes are %q, want the one saved after undo", got)
	}
}

func TestFailReads(t *testing.T) {
	db := storetest.DB(t, notes)
	planted := errors.New("planted")
	undo := storetest.FailReads(t, db, planted)
	ran := false
	err := db.Read(t.Context(), func(context.Context, *sqlitestore.Tx) error { ran = true; return nil })
	if !errors.Is(err, planted) || ran {
		t.Errorf("Read = %v, ran %v; want the planted error and no run", err, ran)
	}
	if err := save(t.Context(), db, "a"); err != nil {
		t.Errorf("Save while reads fail = %v", err)
	}
	undo()
	if got := bodies(t, db); !slices.Equal(got, []string{"a"}) {
		t.Errorf("the notes are %q after undo", got)
	}
}

func TestLoseTrack(t *testing.T) {
	for name, stored := range map[string]bool{"stored": storetest.Stored, "lost": storetest.Lost} {
		t.Run(name, func(t *testing.T) {
			c := sqlitestore.Config{Dir: filepath.Join(t.TempDir(), "live"), Version: "1", Files: []sqlitestore.File{{Name: "notes", Parts: []sqlitestore.Part{notes}}}}
			set, err := sqlitestore.Create(t.Context(), c)
			if err != nil {
				t.Fatal(err)
			}
			db, err := set.DB("notes")
			if err != nil {
				t.Fatal(err)
			}
			if err := save(t.Context(), db, "before"); err != nil {
				t.Fatal(err)
			}
			storetest.LoseTrack(t, db, stored)
			if err := save(t.Context(), db, "in doubt"); !errors.Is(err, sqlitestore.ErrUnknown) {
				t.Fatalf("Save = %v, want ErrUnknown", err)
			}
			select {
			case <-db.Stopped():
			default:
				t.Error("the file still takes work")
			}
			if err := set.Close(t.Context()); err != nil {
				t.Fatalf("Close: %v", err)
			}
			if set, err = sqlitestore.Open(t.Context(), c); err != nil {
				t.Fatalf("Open again: %v", err)
			}
			defer func() { _ = set.Close(context.Background()) }()
			if db, err = set.DB("notes"); err != nil {
				t.Fatal(err)
			}
			want := []string{"before"}
			if stored {
				want = append(want, "in doubt")
			}
			if got := bodies(t, db); !slices.Equal(got, want) {
				t.Errorf("the notes are %q after opening again, want %q", got, want)
			}
		})
	}
}

func TestAtCommit(t *testing.T) {
	db := storetest.DB(t, notes)
	var steps []string
	storetest.AtCommit(t, db,
		func() { steps = append(steps, fmt.Sprint("before ", len(bodies(t, db)))) },
		func() { steps = append(steps, fmt.Sprint("after ", len(bodies(t, db)))) })
	if err := save(t.Context(), db, "a"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"before 0", "after 1"}; !slices.Equal(steps, want) {
		t.Errorf("the save went through %q, want %q", steps, want)
	}
}

// report records what a check says, in place of the test that runs it.
type report struct {
	testing.TB
	said []string
}

func (*report) Helper()                          {}
func (r *report) Errorf(format string, a ...any) { r.said = append(r.said, fmt.Sprintf(format, a...)) }
func (r *report) Fatalf(format string, a ...any) { r.Errorf(format, a...); runtime.Goexit() }

// says checks that check reports exactly the lines that hold each of want.
func says(t *testing.T, check func(testing.TB), want ...string) {
	t.Helper()
	r := &report{TB: t}
	done := make(chan struct{})
	go func() { defer close(done); check(r) }() // Fatalf ends the goroutine
	<-done
	for _, w := range want {
		if !slices.ContainsFunc(r.said, func(s string) bool { return strings.Contains(s, w) }) {
			t.Errorf("nothing says %q in %q", w, r.said)
		}
	}
	if len(r.said) != len(want) {
		t.Errorf("%d reports, want %d: %q", len(r.said), len(want), r.said)
	}
}

func TestQueries(t *testing.T) {
	db := storetest.DB(t, notes)
	dir := t.TempDir()
	write := func(name, code string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("package app\n\n"+code), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("right.go", `import ("fmt"; "example.com/other"; "example.com/sqlitestore")

const columns = "id, body"

const list = "select " + columns + " from notes where body = :body and id > ?2 order by id"

var put = `+"`"+`
	-- a note
	insert into notes(body) values(?)
	on conflict do update set body = excluded.body`+"`"+`

var two = "delete from notes where id = ?; update notes set body = '; or replace' where id = 1"

var kind = "select sqlite_version()"

var words = []string{"with love", "replace the disk", "selected", "update", "insert note"}

func pieces(cols string, err error) (string, error) {
	return "select id from nots where " + cols, fmt.Errorf("select x from y: %w", err)
}

var elsewhere = "select " + other.Columns + " from nots"

var steps = []sqlitestore.Step{{SQL: "update notes set gone = 1"}}
`)
	write("right_test.go", `const wrong = "select x from y"`)
	says(t, func(r testing.TB) { storetest.Queries(r, db, dir) })

	write("wrong.go", `
const from = "from nots"

const both = "select body " + from

var second = "delete from notes; delete from nots"

var comment = "select/* all */title from notes"

var again = both
`)
	says(t, func(r testing.TB) { storetest.Queries(r, db, dir) },
		"wrong.go:6: SQL logic error: no such table: nots", "wrong.go:8: SQL logic error: no such table: nots", "no such column: title")
	says(t, func(r testing.TB) { storetest.Queries(r, db, t.TempDir()) }, "file does not exist")
	if got := bodies(t, db); len(got) != 0 {
		t.Errorf("a statement ran: %q", got)
	}
}

func TestCompile(t *testing.T) {
	db := storetest.DB(t, notes)
	says(t, func(r testing.TB) {
		storetest.Compile(r, db,
			"select body from notes where id = ? or id = @id or id = $other or id = ?1",
			"delete from notes where id = ?",
			"select id from notes -- one; or none\n where id = ?",
			"select 'or replace', replace(body, '-', '') from notes where id = 1 or replace(body, '-', '') = ?",
			"insert into notes(body) values(?) returning id;")
	})
	says(t, func(r testing.TB) {
		storetest.Compile(r, db,
			"insert or /* now */ replace into notes(id, body) values(?, ?)",
			"REPLACE into notes(id, body) values(?, ?)",
			"select title from notes",
			"select body frm notes",
			"select body from notes where id = :1",
			"delete from sqlitestore_numbers")
	}, "on conflict do update", "on conflict do update", "no such column: title", "syntax error", "missing named argument", "not authorized")
}

func TestNoScan(t *testing.T) {
	db := storetest.DB(t, notes, sqlitestore.Part{Name: "more", Steps: []sqlitestore.Step{{SQL: `
		create table more_notes(id integer primary key autoincrement, n int not null, state text not null) strict;
		create index more_open on more_notes(n) where state = 'open';
		create index more_state on more_notes(state collate nocase);
		create table more_log(n int not null) strict;
		create trigger more_gone after delete on more_notes begin delete from more_log where n = old.n; end;
		create trigger more_new after update of state on more_notes begin
			update more_log set n = n + 1 where rowid in (select old.n union select new.n);
		end`}}})
	says(t, func(r testing.TB) {
		storetest.NoScan(r, db, "notes", "select id from notes where body = ?")
		storetest.NoScan(r, db, "notes", "select n.id from notes n where n.id = ?")
		storetest.NoScan(r, db, "more_notes", "select n from more_notes where state like ?", "op%")
		storetest.NoScan(r, db, "notes", "select n from more_notes")
		storetest.NoScan(r, db, "more_notes", "update more_notes set n = 1 where id = ?")
		storetest.NoScan(r, db, "more_notes", "update more_notes set state = 'done' where id = ?")
	})
	for statement, table := range map[string]string{
		"select body from notes where body like ?":                               "notes",
		"select n.id from notes AS n":                                            "notes",
		"select count(*) from Notes":                                             "notes",
		"select body from notes order by body":                                   "notes",
		"select id from notes order by id desc":                                  "notes",
		"update more_notes set n = 1 where n = ?":                                "more_notes",
		"select 1 from more_notes a join more_log b on a.n = b.n where a.id = ?": "more_log",
		"delete from more_notes where id = ?":                                    "more_log",
	} {
		says(t, func(r testing.TB) { storetest.NoScan(r, db, table, statement) }, "all of "+table)
	}
	says(t, func(r testing.TB) {
		storetest.NoScan(r, db, "more_notes", "select x from more_notes")
		storetest.NoScan(r, db, "nots", "select id from notes")
	}, "no such column: x", "there is no table nots")
}

func TestRules(t *testing.T) {
	part := func(name, sql string) sqlitestore.Part {
		return sqlitestore.Part{Name: name, Steps: []sqlitestore.Step{{SQL: sql}}}
	}
	says(t, func(r testing.TB) {
		storetest.Rules(r, part("lib", "create table lib_a(x int) strict"), part("app", `
			create table users(id integer primary key autoincrement, name text not null) strict;
			create table titles(tmdb integer primary key, name text not null) strict;
			create table codes(id integer primary key, n int) strict, without rowid;
			create table roles(user int not null references users(id), role text not null, primary key(user, role)) strict, without rowid;
			create virtual table words using fts5(name, content='titles', content_rowid='tmdb');
			create virtual table lines using fts5(text, content = '', contentless_delete=1);
			create view named as select name from users`))
	})
	for want, parts := range map[string][]sqlitestore.Part{
		"a is not strict":           {part("app", "create table a(x int)")},
		"words_log is not strict":   {part("app", "create table a(id integer primary key autoincrement, x text) strict; create virtual table words using fts5(x, content='a'); create table words_log(x int)")},
		"liberty of the part lib":   {part("lib", "create table lib(x int) strict; create table liberty(x int) strict"), part("app", "create table a(x int) strict")},
		"other of the part lib":     {part("lib", "create table other(x int) strict"), part("app", "create table lib2(x int) strict")},
		"a.id is not autoincrement": {part("app", "create table a(id integer primary key, x text default 'autoincrement') strict")},
		"w keeps its own text":      {part("app", "create virtual table w using fts5(x)")},
	} {
		says(t, func(r testing.TB) { storetest.Rules(r, parts...) }, want)
	}
}

func TestSchemaAndRows(t *testing.T) {
	db := storetest.DB(t, notes)
	if err := save(t.Context(), db, `two "words"`); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	schema, rows := filepath.Join(dir, "a", "schema.sql"), filepath.Join(dir, "a", "rows.txt")
	says(t, func(r testing.TB) { storetest.Schema(r, db, schema) }, "UPDATE_GOLDEN=1")

	t.Setenv("UPDATE_GOLDEN", "1")
	storetest.Schema(t, db, schema)
	storetest.Rows(t, db, rows, "notes")
	t.Setenv("UPDATE_GOLDEN", "")
	storetest.Schema(t, db, schema)
	storetest.Rows(t, db, rows, "notes")
	got, err := os.ReadFile(rows)
	if want := "# notes\nid=1 body=\"two \\\"words\\\"\"\n"; err != nil || string(got) != want {
		t.Errorf("the rows are written as %q (%v), want %q", got, err, want)
	}
	if got, err := os.ReadFile(schema); err != nil || !strings.Contains(string(got), "create index notes_body") && !strings.Contains(string(got), "CREATE INDEX notes_body") {
		t.Errorf("the schema file lacks the index: %q (%v)", got, err)
	}

	if err := save(t.Context(), db, "one more"); err != nil {
		t.Fatal(err)
	}
	says(t, func(r testing.TB) { storetest.Rows(r, db, rows, "notes") }, "differs")
	other := storetest.DB(t, sqlitestore.Part{Name: "app", Steps: []sqlitestore.Step{{SQL: "create table notes(id int) strict"}}})
	says(t, func(r testing.TB) { storetest.Schema(r, other, schema) }, "differs")
}

// TestSchemaSeesWhatStandsBesideASearchTable: a trigger that keeps the search
// table in step and a table whose name begins with its name are the app's.
func TestSchemaSeesWhatStandsBesideASearchTable(t *testing.T) {
	db := storetest.DB(t, sqlitestore.Part{Name: "app", Steps: []sqlitestore.Step{{SQL: `
		create table a(id integer primary key autoincrement, x text) strict;
		create virtual table words using fts5(x, content='a');
		create table words_log(x int) strict;
		create trigger words_ai after insert on a begin insert into words(rowid, x) values(new.rowid, new.x); end`}}})
	file := filepath.Join(t.TempDir(), "schema.sql")
	t.Setenv("UPDATE_GOLDEN", "1")
	storetest.Schema(t, db, file)
	got, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"words using", "words_log", "words_ai"} {
		if !strings.Contains(string(got), name) {
			t.Errorf("the schema lacks %s:\n%s", name, got)
		}
	}
	if strings.Contains(string(got), "words_data") {
		t.Errorf("the schema shows the search table's own tables:\n%s", got)
	}
}

// A restored file lists its tables in another order than the app made them in,
// a search table's own ones before it.
func TestSchemaIsTheSameAfterARestore(t *testing.T) {
	c := sqlitestore.Config{Dir: filepath.Join(t.TempDir(), "live"), Version: "1", Files: []sqlitestore.File{{Name: "notes", Parts: []sqlitestore.Part{{
		Name: "app", Steps: []sqlitestore.Step{{SQL: `
			create table z(id integer primary key autoincrement, x text) strict;
			create virtual table words using fts5(x, content='z');
			create table a(x int) strict;
			create index z_x on z(x)`}},
	}}}}}
	open := func(start func(context.Context, sqlitestore.Config) (*sqlitestore.Set, error)) (*sqlitestore.Set, *sqlitestore.DB) {
		t.Helper()
		set, err := start(t.Context(), c)
		if err != nil {
			t.Fatal(err)
		}
		db, err := set.DB("notes")
		if err != nil {
			t.Fatal(err)
		}
		return set, db
	}
	file, backup := filepath.Join(t.TempDir(), "schema.sql"), filepath.Join(t.TempDir(), "notes.db")
	set, db := open(sqlitestore.Create)
	t.Setenv("UPDATE_GOLDEN", "1")
	storetest.Schema(t, db, file)
	t.Setenv("UPDATE_GOLDEN", "")
	if err := db.Backup(t.Context(), backup); err != nil {
		t.Fatal(err)
	}
	if err := set.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := sqlitestore.Restore(t.Context(), c, sqlitestore.Restoring{File: "notes", Backup: backup}); err != nil {
		t.Fatal(err)
	}
	set, db = open(sqlitestore.Open)
	defer func() { _ = set.Close(context.Background()) }()
	storetest.Schema(t, db, file)
}

func TestBackup(t *testing.T) {
	part := sqlitestore.Part{Name: "app", NoBackup: []string{"seen"}, Secret: []string{"keys.key", "users.token"}, Steps: []sqlitestore.Step{{SQL: `
		create table keys(owner text not null, key text, shown text generated always as (case when key is null then owner end) stored) strict;
		create table users(id integer primary key autoincrement, name text not null, token text, note text,
			loud text generated always as (upper(name)) stored) strict;
		create table seen(n int not null) strict;
		create table titles(id integer primary key autoincrement, name text not null) strict;
		create virtual table words using fts5(name, content='titles');
		create virtual table hits using fts5(body);
		create virtual table loose using fts5(body, content='');
		create view names as select name from users;
		create trigger name_added instead of insert on names begin insert into users(name) values(new.name); end`}}}
	db := storetest.DB(t, part)
	file := filepath.Join(t.TempDir(), "backup.txt")
	fill := func(statement string) {
		t.Helper()
		err := db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := tx.ExecContext(ctx, statement)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("UPDATE_GOLDEN", "1")
	fill("insert into users(name, token) values('ann', 'secret'), ('bob', null)")
	fill("insert into keys(owner, key) values('ann', 'secret')")
	fill("insert into hits values('text')")
	fill("insert into loose(rowid, body) values(1, 'text')")
	fill("insert into titles(name) values('a')")
	fill("insert into words(words) values('rebuild')")
	says(t, func(r testing.TB) { storetest.Backup(r, db, file) }, "the table seen is empty")
	fill("insert into seen values(1)")
	storetest.Backup(t, db, file)
	got, err := os.ReadFile(file)
	if want := "hits_content: id, c0\nhits_docsize: id, sz\nkeys: owner, key = NULL, shown\nloose_docsize: id, sz\nseen: no rows\ntitles: id, name\nusers: id, name, token = NULL, note never filled, loud\nwords_docsize: no rows\n"; err != nil || string(got) != want {
		t.Errorf("the backup is written as %q (%v), want %q", got, err, want)
	}
	t.Setenv("UPDATE_GOLDEN", "")
	fill("update users set note = 'x'")
	says(t, func(r testing.TB) { storetest.Backup(r, db, file) }, "differs")
}

// A table whose content nobody here can read is no quiet gap.
func TestBackupNamesAVirtualTableItCannotRead(t *testing.T) {
	t.Setenv("UPDATE_GOLDEN", "1")
	db := storetest.DB(t, sqlitestore.Part{Name: "app", Steps: []sqlitestore.Step{{SQL: "create virtual table loose using fts5(body, content='', columnsize=0)"}}})
	says(t, func(r testing.TB) { storetest.Backup(r, db, filepath.Join(t.TempDir(), "x")) }, "the virtual table loose")
}

// A rule that does not take NULL in a secret column stops the backup.
func TestBackupFindsARuleAgainstNull(t *testing.T) {
	db := storetest.DB(t, sqlitestore.Part{Name: "app", Secret: []string{"a.token"}, Steps: []sqlitestore.Step{{SQL: `
		create table a(token text constraint token_there check(token is not null)) strict;
		insert into a values('secret')`}}})
	says(t, func(r testing.TB) { storetest.Backup(r, db, filepath.Join(t.TempDir(), "x")) }, "token_there")
}

func TestRowsTellsKindsApart(t *testing.T) {
	db := storetest.DB(t, sqlitestore.Part{Name: "app", Steps: []sqlitestore.Step{{SQL: `
		create table a(x any) strict;
		insert into a values(1), (1.0), ('1'), (x'31'), (null), (1e300)`}}})
	file := filepath.Join(t.TempDir(), "rows.txt")
	t.Setenv("UPDATE_GOLDEN", "1")
	storetest.Rows(t, db, file, "a")
	got, err := os.ReadFile(file)
	if want := "# a\nx=\"1\"\nx=1\nx=1.0\nx=1e+300\nx=NULL\nx=x'31'\n"; err != nil || string(got) != want {
		t.Errorf("the rows are %q (%v), want %q", got, err, want)
	}
}

func TestFaultsStandBesideEachOther(t *testing.T) {
	db := storetest.DB(t, notes)
	read, refused := errors.New("read"), errors.New("refused")
	undoRead := storetest.FailReads(t, db, read)
	storetest.RefuseSaves(t, db, refused)
	if err := save(t.Context(), db, "a"); !errors.Is(err, refused) {
		t.Errorf("Save = %v, want the planted refusal beside a failing read", err)
	}
	undoRead()
	if got := bodies(t, db); len(got) != 0 {
		t.Errorf("the notes are %q", got)
	}
	if err := save(t.Context(), db, "a"); !errors.Is(err, refused) {
		t.Errorf("Save = %v after the read's undo, want it still refused", err)
	}
}

// A test that panics before the commit finds the store usable.
func TestAtCommitPanics(t *testing.T) {
	db := storetest.DB(t, notes)
	undo := storetest.AtCommit(t, db, func() { panic("stop") }, nil)
	func() {
		defer func() { _ = recover() }()
		_ = save(t.Context(), db, "lost")
	}()
	undo()
	if err := save(t.Context(), db, "kept"); err != nil {
		t.Errorf("Save after the panic = %v", err)
	}
	if got := bodies(t, db); !slices.Equal(got, []string{"kept"}) {
		t.Errorf("the notes are %q, want the one saved after the panic", got)
	}
}

// TestFolder opens a kept folder with a newer version of the app: its steps run
// on the old rows, and the kept folder stays as it is.
func TestFolder(t *testing.T) {
	kept := filepath.Join(t.TempDir(), "kept")
	file := func(parts ...sqlitestore.Part) sqlitestore.Config {
		return sqlitestore.Config{Dir: kept, Version: "1", Files: []sqlitestore.File{{Name: "notes", Parts: parts}}}
	}
	set, err := sqlitestore.Create(t.Context(), file(notes))
	if err != nil {
		t.Fatal(err)
	}
	db, err := set.DB("notes")
	if err != nil {
		t.Fatal(err)
	}
	if err := save(t.Context(), db, "old"); err != nil {
		t.Fatal(err)
	}
	if err := set.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(kept, "notes.db"), 0o644); err != nil { // as git leaves it
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(kept, "notes.db"))
	if err != nil {
		t.Fatal(err)
	}

	next := notes
	next.Steps = append(slices.Clone(notes.Steps), sqlitestore.Step{SQL: "alter table notes add column done int not null default 0"})
	c := file(next)
	says(t, func(r testing.TB) { storetest.Folder(r, filepath.Dir(kept)) }, "holds no .db file")
	c.Dir, c.Version = storetest.Folder(t, kept), "2"
	if fi, err := os.Stat(filepath.Join(c.Dir, "notes.db")); err != nil || fi.Mode() != 0o600 {
		t.Errorf("the copy has the mode %v (%v), want 0600", fi.Mode(), err)
	}
	set, err = sqlitestore.Open(t.Context(), c)
	if err != nil {
		t.Fatalf("Open the copy: %v", err)
	}
	defer func() { _ = set.Close(context.Background()) }()
	if db, err = set.DB("notes"); err != nil {
		t.Fatal(err)
	}
	if got := bodies(t, db); !slices.Equal(got, []string{"old"}) {
		t.Errorf("the notes are %q, want the old one", got)
	}
	storetest.Compile(t, db, "select done from notes")
	if after, err := os.ReadFile(filepath.Join(kept, "notes.db")); err != nil || string(after) != string(before) {
		t.Errorf("the kept folder changed (%v)", err)
	}
}
