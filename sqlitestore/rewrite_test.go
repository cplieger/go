package sqlitestore_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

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

// onlyTheLogIsLeft waits until a rewrite has written the file anew and waits for the reads.
// It may have taken the connections of all others by then, so the question has little time.
func onlyTheLogIsLeft(t *testing.T, d *sqlitestore.DB) {
	t.Helper()
	for {
		soon, cancel := context.WithTimeout(t.Context(), time.Second)
		s, err := d.State(soon)
		cancel()
		if errors.Is(err, context.DeadlineExceeded) || err == nil && s.FreeBytes == 0 {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
}

// A read that saves something itself would wait for the rewrite, and that for the read.
func TestRewrite_besideAReadThatSaves(t *testing.T) {
	d := db(t, create(t, config(t, file("app", sqlitestore.Step{SQL: notes}))), "app")
	saveIn(t, d, "with recursive c(n) as (select 1 union all select n + 1 from c where n < 2000) insert into notes(body) select hex(randomblob(500)) from c")
	saveIn(t, d, "delete from notes")
	rewritten := make(chan error, 1)
	if err := d.Read(t.Context(), func(ctx context.Context, _ *sqlitestore.Tx) error {
		go func() { rewritten <- d.Rewrite(t.Context()) }()
		onlyTheLogIsLeft(t, d)
		soon, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		return d.Save(soon, func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := tx.ExecContext(ctx, "insert into notes(body) values('beside')")
			return err
		})
	}); err != nil {
		t.Errorf("a save inside the read error = %v", err)
	}
	if err := <-rewritten; err != nil {
		t.Errorf("Rewrite() error = %v", err)
	}
	if got := ask(t, d, "select group_concat(body) from notes"); got != "beside" {
		t.Errorf("stored = %q, want what was saved beside", got)
	}
}

// The store begins to close while a rewrite waits for the last read.
func TestRewrite_whileTheStoreCloses(t *testing.T) {
	c := config(t, file("app", sqlitestore.Step{SQL: notes}))
	s := create(t, c)
	d := db(t, s, "app")
	saveIn(t, d, "insert into notes(body) values(hex(randomblob(100000)))")
	saveIn(t, d, "delete from notes")
	rewritten, over := make(chan error, 1), make(chan error, 1)
	if err := d.Read(t.Context(), func(ctx context.Context, _ *sqlitestore.Tx) error {
		go func() { rewritten <- d.Rewrite(t.Context()) }()
		onlyTheLogIsLeft(t, d)
		go func() { over <- s.Close(t.Context()) }()
		for !errors.Is(d.Save(ctx, func(context.Context, *sqlitestore.Tx) error { return nil }), sqlitestore.ErrClosed) && ctx.Err() == nil {
			time.Sleep(time.Millisecond)
		}
		return ctx.Err()
	}); err != nil {
		t.Errorf("Read() error = %v", err)
	}
	if r, o := <-rewritten, <-over; !errors.Is(r, sqlitestore.ErrClosed) || o != nil {
		t.Errorf("Rewrite() error = %v and Close() error = %v, want %v and none", r, o, sqlitestore.ErrClosed)
	}
	closed(t, open(t, c))
}

// What a read or a save asks of its own file must not wait for a rewrite that waits for it.
func TestRewrite_whileAReadAsks(t *testing.T) {
	d := db(t, create(t, config(t, file("app", sqlitestore.Step{SQL: notes}))), "app")
	asks := func(ctx context.Context, name string, backup error) {
		t.Helper()
		s, err := d.State(ctx)
		if err != nil || s.Bytes == 0 {
			t.Errorf("State() in %s = %+v, %v", name, s, err)
		}
		if _, _, err := d.From(ctx); err != nil {
			t.Errorf("From() in %s error = %v", name, err)
		}
		if err := d.Backup(ctx, filepath.Join(t.TempDir(), "b.db")); !errors.Is(err, backup) {
			t.Errorf("Backup() in %s error = %v, want %v", name, err, backup)
		}
	}
	saveIn(t, d, "insert into notes(body) values(hex(randomblob(100000)))")
	saveIn(t, d, "delete from notes")
	// One who asks too late is told so, and the save goes on.
	saveIn(t, d, "insert into notes(body) values('kept')")
	if err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		if _, err := tx.ExecContext(ctx, "update notes set body = 'saved'"); err != nil {
			return err
		}
		gone, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := d.State(gone); !errors.Is(err, context.Canceled) {
			t.Errorf("State() that was given up error = %v, want %v", err, context.Canceled)
		}
		if _, err := tx.ExecContext(ctx, "select page_size from pragma_page_size(8192)"); err == nil {
			t.Error("a save has changed the size of the pages")
		}
		return nil
	}); err == nil {
		t.Error("Save() after a refused statement error = nil")
	}
	if err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "update notes set body = 'saved'")
		gone, cancel := context.WithCancel(ctx)
		cancel()
		_, _ = d.State(gone)
		return err
	}); err != nil || ask(t, d, "select body from notes") != "saved" {
		t.Errorf("Save() beside a question that was given up: %v", err)
	}
	rewritten := make(chan error, 1)
	if err := errors.Join(
		d.Read(t.Context(), func(ctx context.Context, _ *sqlitestore.Tx) error { asks(ctx, "a read", nil); return nil }),
		d.Save(t.Context(), func(ctx context.Context, _ *sqlitestore.Tx) error { asks(ctx, "a save", nil); return nil }),
		d.Read(t.Context(), func(ctx context.Context, _ *sqlitestore.Tx) error {
			go func() { rewritten <- d.Rewrite(t.Context()) }()
			onlyTheLogIsLeft(t, d)
			asks(ctx, "a read that a rewrite waits for", sqlitestore.ErrBusy)
			return ctx.Err()
		}),
	); err != nil {
		t.Error(err)
	}
	if err := <-rewritten; err != nil {
		t.Errorf("Rewrite() error = %v", err)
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
