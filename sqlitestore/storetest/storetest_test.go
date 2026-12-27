package storetest_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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

func (r *report) Helper()                        {}
func (r *report) Errorf(format string, a ...any) { r.said = append(r.said, fmt.Sprintf(format, a...)) }

// says checks that check reports exactly the lines that hold each of want.
func says(t *testing.T, check func(testing.TB), want ...string) {
	t.Helper()
	r := &report{TB: t}
	check(r)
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
	code := `package app

const list = "select id, body from notes where body = :body and id > ?2 order by id"

var put = ` + "`" + `
	insert into notes(body) values(?)
	on conflict do update set body = excluded.body` + "`" + `

const both = "select body " +
	"from nots"

var words = []string{"with love", "replace the disk", "selected"}
`
	if err := os.WriteFile(filepath.Join(dir, "app.go"), []byte(code), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "app_test.go"), []byte("package app\n\nconst wrong = \"select x from y\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	says(t, func(r testing.TB) { storetest.Queries(r, db, dir) },
		"no such table: nots", "with love", "replace the disk")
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
			"insert into notes(body) values(?) returning id")
	})
	says(t, func(r testing.TB) {
		storetest.Compile(r, db,
			"insert or replace into notes(id, body) values(?, ?)",
			"REPLACE into notes(id, body) values(?, ?)",
			"select title from notes",
			"select body frm notes",
			"delete from sqlitestore_numbers")
	}, "on conflict do update", "on conflict do update", "no such column: title", "syntax error", "not authorized")
}

func TestNoScan(t *testing.T) {
	db := storetest.DB(t, notes, sqlitestore.Part{Name: "more", Steps: []sqlitestore.Step{{SQL: `create table more_notes(id integer primary key autoincrement, n int not null) strict`}}})
	says(t, func(r testing.TB) {
		storetest.NoScan(r, db, "select id from notes where body = ?", "notes")
		storetest.NoScan(r, db, "select n from more_notes where id = ?", "more_notes")
		storetest.NoScan(r, db, "select n from more_notes", "notes")
	})
	says(t, func(r testing.TB) {
		storetest.NoScan(r, db, "select body from notes where body like ?", "notes")
		storetest.NoScan(r, db, "select n from more_notes where n = ?", "notes", "more_notes")
		storetest.NoScan(r, db, "select body from notes order by body", "notes") // all of its index
		storetest.NoScan(r, db, "select x from more_notes", "more_notes")
	}, "SCAN notes\n", "INDEX notes_body", "all of more_notes", "no such column: x")
}

func TestRules(t *testing.T) {
	lib := func(sql string) sqlitestore.Part {
		return sqlitestore.Part{Name: "lib", Steps: []sqlitestore.Step{{SQL: sql}}}
	}
	app := func(sql string) sqlitestore.Part {
		return sqlitestore.Part{Name: "app", Steps: []sqlitestore.Step{{SQL: sql}}}
	}
	good := app(`
		create table users(id integer primary key autoincrement, name text not null, token text) strict;
		create table titles(tmdb integer primary key, name text not null) strict;
		create table roles(user int not null references users(id), role text not null, primary key(user, role)) strict, without rowid;
		create virtual table words using fts5(name, content='titles', content_rowid='tmdb');
		insert into words(words, rank) values('secure-delete', 1);
		create view named as select name from users`)
	good.Secret, good.NoBackup = []string{"users.token"}, []string{"titles"}
	says(t, func(r testing.TB) { storetest.Rules(r, lib("create table lib_a(x int) strict"), good) })

	for name, tc := range map[string]struct {
		parts []sqlitestore.Part
		want  string
	}{
		"not strict":       {[]sqlitestore.Part{app("create table a(x int)")}, "a is not strict"},
		"a library's name": {[]sqlitestore.Part{lib("create table other(x int) strict"), app("create table lib2(x int) strict")}, "other of the part lib"},
		"a number reused":  {[]sqlitestore.Part{app("create table a(id integer primary key, x int) strict")}, "a.id is not autoincrement"},
		"no such table":    {[]sqlitestore.Part{{Name: "app", NoBackup: []string{"b"}, Steps: []sqlitestore.Step{{SQL: "create table a(x int) strict"}}}}, "NoBackup names b"},
		"no such column":   {[]sqlitestore.Part{{Name: "app", Secret: []string{"a.y"}, Steps: []sqlitestore.Step{{SQL: "create table a(x int) strict"}}}}, "Secret names a.y"},
		"a secret not null": {
			[]sqlitestore.Part{{Name: "app", Secret: []string{"a.x"}, Steps: []sqlitestore.Step{{SQL: "create table a(x text not null) strict"}}}},
			"a.x is a secret and may not be NULL",
		},
		"a link to what is left out": {[]sqlitestore.Part{{Name: "app", NoBackup: []string{"a"}, Steps: []sqlitestore.Step{{SQL: `
			create table a(id integer primary key autoincrement) strict;
			create table b(a int references a(id)) strict`}}}}, "b points at a"},
		"a search table with text": {[]sqlitestore.Part{app(`
			create virtual table w using fts5(x);
			insert into w(w, rank) values('secure-delete', 1)`)}, "w keeps its own text"},
		"deleted words": {[]sqlitestore.Part{app(`
			create table a(x text) strict;
			create virtual table w using fts5(x, content='a')`)}, "w keeps deleted words"},
	} {
		t.Run(name, func(t *testing.T) {
			says(t, func(r testing.TB) { storetest.Rules(r, tc.parts...) }, tc.want)
		})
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
