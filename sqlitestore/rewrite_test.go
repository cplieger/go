package sqlitestore_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/cplieger/go/sqlitestore"
)

const notes = `create table notes(id integer primary key autoincrement, body text not null) strict;
create index by_body on notes(body);
create virtual table ft using fts5(body, content='notes', content_rowid='id');
create trigger n after insert on notes begin insert into ft(rowid, body) values(new.id, new.body); end;
create trigger o after delete on notes begin insert into ft(ft, rowid, body) values('delete', old.id, old.body); end`

func saveIn(t *testing.T, d *sqlitestore.DB, query string, args ...any) {
	t.Helper()
	if err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, query, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// remains counts a text in every file of the folder.
func remains(t *testing.T, dir, text string) (n int) {
	t.Helper()
	if err := filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		n += bytes.Count(b, []byte(text))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRewrite_leavesNothingOfWhatWasDeleted(t *testing.T) {
	c := config(t, file("app", sqlitestore.Step{SQL: notes}))
	s := create(t, c)
	d := db(t, s, "app")
	saveIn(t, d, "with recursive n(i) as (select 1 union all select i+1 from n where i < 4000) insert into notes(body) select case i % 2 when 0 then 'privateword' else 'keptword' end || i || hex(randomblob(abs(random() % 200))) from n")
	saveIn(t, d, "delete from notes where body like 'private%'")
	kept := ask(t, d, "select group_concat(id || body) from notes")
	if remains(t, c.Dir, "rivateword") == 0 { // an index keeps only what differs from the entry before
		t.Fatal("nothing was left before, so this shows nothing")
	}
	if err := d.Rewrite(t.Context()); err != nil {
		t.Fatalf("Rewrite() error = %v", err)
	}
	if n := remains(t, c.Dir, "rivateword"); n > 0 {
		t.Errorf("%d deleted texts are still in the folder", n)
	}
	if s := state(t, d); s.FreeBytes != 0 {
		t.Errorf("%d bytes are still free", s.FreeBytes)
	}
	if ask(t, d, "select group_concat(id || body) from notes") != kept {
		t.Error("what was kept is not the same")
	}
	saveIn(t, d, "insert into notes(body) values('afterwards')")
	if got := ask(t, d, "select group_concat(rowid) from ft('afterwards')"); got != "4001" {
		t.Errorf("the search finds %q", got)
	}
	// As if it was killed now: the file is marked as open, and what was saved since is in the log.
	to := copyRunning(t, c, "app.db", "app.db-wal")
	if err := why(t, to, "app"); !errors.Is(err, sqlitestore.ErrCopied) {
		t.Errorf("a copy opens with %v, want %v", err, sqlitestore.ErrCopied)
	}
	if err := sqlitestore.Confirm(t.Context(), to, "app", false); err != nil {
		t.Fatal(err)
	}
	if got := ask(t, db(t, open(t, to), "app"), "select count(*) from notes"); got != "2001" {
		t.Errorf("after a cut there are %s notes, want 2001", got)
	}
	closed(t, s)
}

func TestRewrite_besideSavesAndReads_Concurrent(t *testing.T) {
	s := create(t, config(t, file("app", sqlitestore.Step{SQL: notes})))
	d := db(t, s, "app")
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			for range 40 {
				if err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
					_, err := tx.ExecContext(ctx, "insert into notes(body) values(hex(randomblob(500)))")
					return err
				}); err != nil {
					t.Error(err)
				}
			}
		})
		wg.Go(func() {
			for range 40 {
				if err := d.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
					var n int
					return tx.QueryRowContext(ctx, "select count(*) from notes").Scan(&n)
				}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Go(func() {
		if err := d.Backup(t.Context(), filepath.Join(t.TempDir(), "b.db")); err != nil {
			t.Error(err)
		}
	})
	for range 5 {
		if err := d.Rewrite(t.Context()); err != nil {
			t.Error(err)
		}
	}
	wg.Wait()
	if got := ask(t, d, "select count(*) from notes"); got != "120" {
		t.Errorf("%s notes, want 120", got)
	}
}

func TestRewrite_refuses(t *testing.T) {
	d := db(t, create(t, config(t, file("app", sqlitestore.Step{SQL: notes}))), "app")
	if err := d.Read(t.Context(), func(ctx context.Context, _ *sqlitestore.Tx) error { return d.Rewrite(ctx) }); !errors.Is(err, sqlitestore.ErrNested) {
		t.Errorf("Rewrite() in a read: error = %v, want %v", err, sqlitestore.ErrNested)
	}
	if err := d.Save(t.Context(), func(ctx context.Context, _ *sqlitestore.Tx) error { return d.Rewrite(ctx) }); !errors.Is(err, sqlitestore.ErrNested) {
		t.Errorf("Rewrite() in a save: error = %v, want %v", err, sqlitestore.ErrNested)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := d.Rewrite(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Rewrite() without time: error = %v", err)
	}
	saveIn(t, d, "insert into notes(body) values('and it goes on')")
}

// SQLite may give such rows new numbers when it writes the file anew.
func TestCreate_searchTableOverRowsWithoutANumber(t *testing.T) {
	for name, x := range map[string]struct {
		sql string
		bad bool
	}{
		"no key":                {`create table a(b text not null) strict; create virtual table f using fts5(b, content='a')`, true},
		"a key of text":         {`create table a(b text primary key) strict; create virtual table f using fts5(b, content=a, tokenize='trigram')`, true},
		"a key of two":          {`create table a(i integer, b text, primary key(i, b)) strict; create virtual table f using fts5(b, content="a")`, true},
		"a name with a comma":   {`create table "a,b"(b text not null) strict; create virtual table f using fts5(b, content='a,b')`, true},
		"a name with a capital": {`create table "My A"(b text not null) strict; create virtual table f using fts5(b, content="My A")`, true},
		"a number":              {`create table a(b text, i Integer primary key) strict; create virtual table f using fts5(b, content='a', content_rowid='i')`, false},
		"a view":                {`create table a(b text, i integer primary key) strict; create view v as select i, b from a; create virtual table f using fts5(b, content='v', content_rowid='i')`, false},
		"text of its own":       {`create virtual table f using fts5(b)`, false},
		"no text":               {`create virtual table f using fts5(b, content='')`, false},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := sqlitestore.Create(t.Context(), config(t, file("app", sqlitestore.Step{SQL: x.sql})))
			if err == nil {
				closed(t, s)
			}
			if x.bad != errors.Is(err, sqlitestore.ErrConfig) || !x.bad && err != nil {
				t.Errorf("Create() error = %v, want refused: %v", err, x.bad)
			}
		})
	}
}
