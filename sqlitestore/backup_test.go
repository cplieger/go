package sqlitestore_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cplieger/go/sqlitestore"
)

// every kind of table SQLite has, with a search table over one of them.
const kinds = `create table films(id integer primary key autoincrement, title text not null, up text generated always as (upper(title)) stored) strict;
create index films_title on films(title);
create table users(id integer primary key autoincrement, mail text not null unique, hash text) strict;
create table marks(who int not null references users(id) on delete cascade, k text not null, primary key(who, k)) strict, without rowid;
create table lines(id integer primary key autoincrement, body text not null) strict;
create virtual table ft using fts5(body, content='lines', content_rowid='id');
insert into ft(ft, rank) values('secure-delete', 1);
create trigger lines_in after insert on lines begin insert into ft(rowid, body) values(new.id, new.body); end;
create trigger lines_out after delete on lines begin insert into ft(ft, rowid, body) values('delete', old.id, old.body); end;
create table deleted(n int not null) strict; insert into deleted values(0);
create trigger films_out after delete on films begin update deleted set n = n + 1; end;
create view titles as select title from films;`

func full(restored func(ctx context.Context, today, tx *sqlitestore.Tx) error) sqlitestore.File {
	return sqlitestore.File{Name: "app", Parts: []sqlitestore.Part{{Name: "app", Steps: []sqlitestore.Step{{SQL: kinds}}, NoBackup: []string{"films"}, Secret: []string{"users.hash"}, Restored: restored}}}
}

func fill(t *testing.T, d *sqlitestore.DB, from, to int) {
	t.Helper()
	err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		for i := from; i <= to; i++ {
			for _, q := range []string{"insert into films(title) values('film ' || ?1)", "insert into users(mail, hash) values('u' || ?1, 'geheim' || ?1)", "insert into marks select max(id), 'k' from users where ?1 > 0", "insert into lines(body) values('word' || ?1 || ' hello')"} {
				if _, err := tx.ExecContext(ctx, q, i); err != nil {
					return fmt.Errorf("%s: %w", q, err)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func ask(t *testing.T, d *sqlitestore.DB, query string) string {
	t.Helper()
	var all []string
	err := d.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		all, err = sqlitestore.All(ctx, tx, func(r *sql.Rows) (string, error) {
			var s sql.NullString
			err := r.Scan(&s)
			return s.String, err
		}, query)
		return err
	})
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return strings.Join(all, ",")
}

func TestBackup_comesBack(t *testing.T) {
	c := config(t, full(func(ctx context.Context, today, tx *sqlitestore.Tx) error {
		if today == nil {
			return nil
		}
		return sqlitestore.Each(ctx, today, func(r *sql.Rows) error {
			var mail, hash string
			if err := r.Scan(&mail, &hash); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, "update users set hash = ? where mail = ?", hash, mail)
			return err
		}, "select mail, hash from users where hash is not null")
	}))
	s := create(t, c)
	d := db(t, s, "app")
	fill(t, d, 1, 30)
	to := filepath.Join(t.TempDir(), "app-1.db")
	if err := d.Backup(t.Context(), to); err != nil {
		t.Fatalf("Backup() error = %v", err)
	}
	b, err := os.ReadFile(to)
	if err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"geheim", "film 7", "FILM 7"} {
		if bytes.Contains(b, []byte(gone)) {
			t.Errorf("the backup holds %q", gone)
		}
	}
	if st, err := os.Stat(to); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("the backup's mode is %v, %v", st.Mode(), err)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(to), ".partial-*")); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
	if err := d.Backup(t.Context(), to); !errors.Is(err, sqlitestore.ErrExists) {
		t.Errorf("Backup() over a file error = %v, want %v", err, sqlitestore.ErrExists)
	}

	fill(t, d, 31, 40) // given after the backup, and lost by going back to it
	if err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "delete from users where mail = 'u3'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	if err := sqlitestore.Restore(t.Context(), c, sqlitestore.Restoring{File: "app", Backup: to}); err != nil {
		t.Fatalf("Restore() error = %v", err)
	}
	s = open(t, c)
	d = db(t, s, "app")
	for q, want := range map[string]string{
		"select count(*) from films":                                      "0",
		"select n from deleted":                                           "0", // the triggers have not run on the way
		"select count(*) from users":                                      "30",
		"select hash from users where mail in ('u2', 'u3') order by mail": "geheim2,", // u3 is gone today, so its key is
		"select count(*) from marks":                                      "30",
		"select rowid from ft where ft match 'word7'":                     "7",
		"select count(*) from titles":                                     "0",
	} {
		if got := ask(t, d, q); got != want {
			t.Errorf("%s = %q, want %q", q, got, want)
		}
	}
	fill(t, d, 41, 41)
	if got := ask(t, d, "select max(id) from users union all select max(id) from films"); got != "41,41" {
		t.Errorf("the next numbers are %s, want 41,41", got)
	}
	if err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "delete from lines where id = 7")
		return err
	}); err != nil {
		t.Errorf("deleting from a restored search table: %v", err)
	}
	if problems, err := d.Check(t.Context()); err != nil || len(problems) > 0 {
		t.Errorf("Check() = %v, %v", problems, err)
	}
	closed(t, s)

	if err := sqlitestore.Back(t.Context(), c); err != nil {
		t.Fatalf("Back() from a restore error = %v", err)
	}
	if got := ask(t, db(t, open(t, c), "app"), "select count(*) from films union all select max(id) from users"); got != "40,40" {
		t.Errorf("before the restore there were %s, want 40,40", got)
	}
}

func TestBackup_oneMomentBesideSaves_Concurrent(t *testing.T) {
	two := sqlitestore.Step{SQL: "create table a(n int not null) strict; create table b(n int not null) strict; insert into a values(0); insert into b values(0)"}
	c := config(t, file("app", two))
	s := create(t, c)
	d := db(t, s, "app")
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			if err := d.Save(context.Background(), func(ctx context.Context, tx *sqlitestore.Tx) error {
				_, e1 := tx.ExecContext(ctx, "update a set n = n + 1")
				_, e2 := tx.ExecContext(ctx, "update b set n = n + 1")
				return errors.Join(e1, e2)
			}); err != nil {
				t.Error(err)
				return
			}
		}
	})
	dir := t.TempDir()
	for i := range 10 {
		to := filepath.Join(dir, fmt.Sprint(i, ".db"))
		if err := d.Backup(t.Context(), to); err != nil {
			t.Errorf("Backup() error = %v", err)
			continue
		}
		o := config(t, c.Files...)
		if err := sqlitestore.Restore(t.Context(), o, sqlitestore.Restoring{File: "app", Backup: to}); err != nil {
			t.Errorf("Restore() into an empty folder error = %v", err)
			continue
		}
		r := open(t, o)
		if got := ask(t, db(t, r, "app"), "select a.n - b.n from a, b"); got != "0" {
			t.Errorf("a backup holds two moments, %s apart", got)
		}
		closed(t, r)
	}
	close(stop)
	wg.Wait()
}

func TestRestore_refuses(t *testing.T) {
	c := config(t, full(nil))
	s := create(t, c)
	d := db(t, s, "app")
	fill(t, d, 1, 3)
	to := filepath.Join(t.TempDir(), "b.db")
	if err := d.Backup(t.Context(), to); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(t.TempDir(), "live.db")
	cp(t, filepath.Join(c.Dir, "app.db"), live)
	closed(t, s)
	if err := sqlitestore.Restore(t.Context(), c, sqlitestore.Restoring{File: "app", Backup: live}); !errors.Is(err, sqlitestore.ErrCopied) {
		t.Errorf("Restore() of a live file error = %v, want %v", err, sqlitestore.ErrCopied)
	}
	if err := os.WriteFile(filepath.Join(c.Dir, "app.db"), []byte(strings.Repeat("broken", 1000)), 0o600); err != nil {
		t.Fatal(err)
	}
	r := sqlitestore.Restoring{File: "app", Backup: to}
	if err := sqlitestore.Restore(t.Context(), c, r); !errors.Is(err, sqlitestore.ErrToday) {
		t.Errorf("Restore() over a damaged file error = %v, want %v", err, sqlitestore.ErrToday)
	}
	r.WithoutToday = true
	if err := sqlitestore.Restore(t.Context(), c, r); err != nil {
		t.Fatalf("Restore() without today error = %v", err)
	}
	if got := ask(t, db(t, open(t, c), "app"), "select count(*) from users"); got != "3" {
		t.Errorf("restored %s users, want 3", got)
	}
}
