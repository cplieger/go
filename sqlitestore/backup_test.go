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
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/internal/silent"
	"github.com/cplieger/go/sqlitestore/internal/testhook"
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

	if err := sqlitestore.Back(t.Context(), c, ""); err != nil {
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

func TestRestore_backupOfAnotherFile(t *testing.T) {
	c := config(t, file("accounts", people...), file("app", people...))
	s := create(t, c)
	to := filepath.Join(t.TempDir(), "b.db")
	if err := db(t, s, "accounts").Backup(t.Context(), to); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	if err := sqlitestore.Restore(t.Context(), c, sqlitestore.Restoring{File: "app", Backup: to}); !errors.Is(err, sqlitestore.ErrOther) {
		t.Errorf("Restore() error = %v, want %v", err, sqlitestore.ErrOther)
	}
}

func TestRestore_checksWhatAPartTookOver(t *testing.T) {
	f := file("app", people...)
	f.Parts[0].Restored = func(ctx context.Context, _, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "insert into marks(who) values(99)")
		return err
	}
	c := config(t, f)
	s := create(t, c)
	if err := add(db(t, s, "app"), "a"); err != nil {
		t.Fatal(err)
	}
	to := filepath.Join(t.TempDir(), "b.db")
	if err := db(t, s, "app").Backup(t.Context(), to); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	if err := sqlitestore.Restore(t.Context(), c, sqlitestore.Restoring{File: "app", Backup: to}); !errors.Is(err, sqlitestore.ErrRule) {
		t.Errorf("Restore() with a link to nobody error = %v, want %v", err, sqlitestore.ErrRule)
	}
	want(t, db(t, open(t, c), "app"), "a") // nothing has changed
}

// The share takes the backup no more, and says nothing either.
func TestBackup_silentShareWhenTheStoreCloses(t *testing.T) {
	c := config(t, file("app", people...))
	s := create(t, c)
	to := filepath.Join(t.TempDir(), "b.db")
	begun, hold, ended := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	asked := 0
	room := func() int64 {
		if asked++; asked == 3 { // twice of the app's own disk
			close(begun)
			<-hold
		}
		return 1 << 40
	}
	testhook.FreeRoom.Store(&room)
	defer testhook.FreeRoom.Store(nil)
	defer close(hold)
	defer func(d time.Duration) { silent.Grace = d }(silent.Grace)
	silent.Grace = 50 * time.Millisecond
	go func() { ended <- db(t, s, "app").Backup(t.Context(), to) }()
	<-begun
	soon, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := s.Close(soon); err != nil {
		t.Errorf("Close() beside a silent share error = %v", err)
	}
	if err := <-ended; !errors.Is(err, sqlitestore.ErrClosed) {
		t.Errorf("Backup() error = %v, want %v", err, sqlitestore.ErrClosed)
	}
}

// An app that opens its store anew cannot wait for a backup of some gigabytes.
func TestBackup_endsWhenTheStoreCloses(t *testing.T) {
	c := config(t, file("app", people...))
	s := create(t, c)
	to := filepath.Join(t.TempDir(), "b.db")
	begun, ended := make(chan struct{}), make(chan error, 1)
	go func() {
		ended <- db(t, s, "app").BackupWith(t.Context(), to, func(ctx context.Context, _ string, _ sqlitestore.Queryer) (string, error) {
			close(begun)
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(20 * time.Second):
				return "", nil
			}
		})
	}()
	<-begun
	soon, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := s.Close(soon); err != nil {
		t.Errorf("Close() beside a backup error = %v", err)
	}
	if err := <-ended; !errors.Is(err, sqlitestore.ErrClosed) {
		t.Errorf("Backup() error = %v, want %v", err, sqlitestore.ErrClosed)
	}
	if left, err := os.ReadDir(filepath.Dir(to)); err != nil || len(left) != 0 {
		t.Errorf("it has left %v, %v", left, err)
	}
	closed(t, open(t, c))
}

// A save in one file keeps the close waiting. The backup of the other must not go on.
func TestBackup_endsWithAllFiles(t *testing.T) {
	s := create(t, config(t, file("accounts", people...), file("app", people...)))
	app, accounts, to := db(t, s, "app"), db(t, s, "accounts"), filepath.Join(t.TempDir(), "b.db")
	begun, saving, goOn := make(chan struct{}), make(chan struct{}), make(chan struct{})
	ended, saved := make(chan error, 1), make(chan error, 1)
	go func() {
		ended <- app.BackupWith(t.Context(), to, func(ctx context.Context, _ string, _ sqlitestore.Queryer) (string, error) {
			close(begun)
			<-ctx.Done()
			return "", ctx.Err()
		})
	}()
	go func() {
		saved <- accounts.Save(t.Context(), func(context.Context, *sqlitestore.Tx) error {
			close(saving)
			<-goOn
			return nil
		})
	}()
	<-begun
	<-saving
	soon, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := s.Close(soon); !errors.Is(err, sqlitestore.ErrBusy) {
		t.Errorf("Close() beside a save error = %v, want %v", err, sqlitestore.ErrBusy)
	}
	if err := <-ended; !errors.Is(err, sqlitestore.ErrClosed) {
		t.Errorf("Backup() error = %v, want %v", err, sqlitestore.ErrClosed)
	}
	close(goOn)
	if err := errors.Join(<-saved, s.Close(t.Context())); err != nil {
		t.Errorf("the save and the close after it error = %v", err)
	}
}

func TestBackup_searchTableHoweverItIsWritten(t *testing.T) {
	steps := sqlitestore.Step{SQL: "create table notes(id integer primary key autoincrement, body text not null) strict; create virtual table ft\nUSING\tfts5 (body, content = notes, content_rowid = id);\ncreate trigger n after insert on notes begin insert into ft(rowid, body) values(new.id, new.body); end; create virtual table own using fts5(body); create virtual table none using fts5(body, content=''); create virtual table gone using fts5(content, body, content='', contentless_delete=1); create virtual table porter using fts5(content, title, tokenize='porter')"}
	f := file("app", steps)
	f.Parts[0].NoBackup = []string{"notes", "own", "none", "gone", "porter"}
	c := config(t, f)
	s := create(t, c)
	d := db(t, s, "app")
	if err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "insert into notes(body) values('privateword'); insert into own values('privateword'); insert into none values('privateword'); insert into gone values('privateword', 'x'); insert into porter values('privateword', 'x')")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	to := filepath.Join(t.TempDir(), "b.db")
	if err := d.Backup(t.Context(), to); err != nil {
		t.Fatalf("Backup() error = %v", err)
	}
	b, err := os.ReadFile(to)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte("privateword")) {
		t.Error("a word of a table that is left out is in the backup")
	}
}

func TestRestore_todayOfAnotherVersion(t *testing.T) {
	c := config(t, file("app", people...))
	s := create(t, c)
	backup := filepath.Join(t.TempDir(), "b.db")
	if err := db(t, s, "app").Backup(t.Context(), backup); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	c.Files = []sqlitestore.File{file("app", people[0], sqlitestore.Step{SQL: "create table two(x int) strict"})}
	r := sqlitestore.Restoring{File: "app", Backup: backup}
	if err := sqlitestore.Restore(t.Context(), c, r); !errors.Is(err, sqlitestore.ErrToday) {
		t.Errorf("Restore() over a file without the newest step error = %v, want %v", err, sqlitestore.ErrToday)
	}
	r.WithoutToday = true
	if err := sqlitestore.Restore(t.Context(), c, r); err != nil {
		t.Errorf("Restore() without the file of today error = %v", err)
	}
}

func TestCreate_looksAtWhatBackupsLeaveOut(t *testing.T) {
	for _, tt := range []struct {
		name string
		p    sqlitestore.Part
	}{
		{"a table that is not there", sqlitestore.Part{NoBackup: []string{"nobody"}}},
		{"a table to empty that a backup brings back", sqlitestore.Part{NotBack: []string{"marks"}}},
		{"a column that is not there", sqlitestore.Part{Secret: []string{"people.hash"}}},
		{"a column that cannot be empty", sqlitestore.Part{Secret: []string{"people.mail"}}},
		{"a table others point at", sqlitestore.Part{NoBackup: []string{"people"}}},
		{"a search table nobody can read", sqlitestore.Part{Steps: []sqlitestore.Step{{SQL: "create virtual table ft using /* words */ fts5(body)"}}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.p.Name = "app"
			if tt.p.Steps == nil {
				tt.p.Steps = people
			}
			if _, err := sqlitestore.Create(t.Context(), config(t, sqlitestore.File{Name: "app", Parts: []sqlitestore.Part{tt.p}})); err == nil {
				t.Error("Create() took it")
			}
		})
	}
}

func TestRestore_overAFileNobodyCanRead(t *testing.T) {
	for _, tt := range []struct {
		name    string
		breakIt func(t *testing.T, c sqlitestore.Config)
	}{
		{"a copy of a running app's file", func(t *testing.T, c sqlitestore.Config) {
			other := config(t, c.Files...)
			create(t, other)
			b, err := os.ReadFile(filepath.Join(other.Dir, "app.db"))
			if err == nil {
				err = os.WriteFile(filepath.Join(c.Dir, "app.db"), b, 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
		}},
		{"a disk that does not give its bytes", func(t *testing.T, c sqlitestore.Config) {
			p := filepath.Join(c.Dir, "app.db")
			if err := errors.Join(os.Remove(p), os.Symlink("/proc/self/mem", p)); err != nil { // reading its start is EIO
				t.Fatal(err)
			}
		}},
		{"damage further in", func(t *testing.T, c sqlitestore.Config) {
			f, err := os.OpenFile(filepath.Join(c.Dir, "app.db"), os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			root := rootOf(t, c, "people")
			_, err = f.WriteAt(bytes.Repeat([]byte{0xff}, 4096), int64(root-1)*4096)
			if err = errors.Join(err, f.Close()); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := file("app", people...)
			last := "nothing"
			f.Parts[0].Restored = func(ctx context.Context, today, _ *sqlitestore.Tx) error {
				last = fmt.Sprint(today != nil)
				if today == nil {
					return nil
				}
				var n int
				return today.QueryRowContext(ctx, "select count(mail) from people").Scan(&n)
			}
			c := config(t, f)
			s := create(t, c)
			if err := add(db(t, s, "app"), "a"); err != nil {
				t.Fatal(err)
			}
			to := filepath.Join(t.TempDir(), "b.db")
			if err := db(t, s, "app").Backup(t.Context(), to); err != nil {
				t.Fatal(err)
			}
			closed(t, s)
			tt.breakIt(t, c)
			r := sqlitestore.Restoring{File: "app", Backup: to}
			if err := sqlitestore.Restore(t.Context(), c, r); !errors.Is(err, sqlitestore.ErrToday) {
				t.Fatalf("Restore() error = %v, want %v", err, sqlitestore.ErrToday)
			}
			r.WithoutToday = true
			if err := sqlitestore.Restore(t.Context(), c, r); err != nil {
				t.Fatalf("Restore() without the file of today error = %v", err)
			}
			if last != "false" {
				t.Errorf("the part was called at last with today's file: %s, want without it", last)
			}
			s = open(t, c)
			want(t, db(t, s, "app"), "a")
			closed(t, s)
			if err := sqlitestore.Back(t.Context(), c, ""); err != nil && tt.name != "damage further in" {
				t.Errorf("Back() to the file nobody can read error = %v", err)
			}
		})
	}
}

func rootOf(t *testing.T, c sqlitestore.Config, table string) (page int) {
	t.Helper()
	s := open(t, c)
	defer closed(t, s)
	if _, err := fmt.Sscan(ask(t, db(t, s, "app"), "select rootpage from sqlite_schema where name = '"+table+"'"), &page); err != nil {
		t.Fatal(err)
	}
	return page
}

func TestRestore_refusesWhatIsNoBackup(t *testing.T) {
	c := config(t, file("app", people...))
	s := create(t, c)
	running := filepath.Join(c.Dir, "app.db")
	b, err := os.ReadFile(running)
	if err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for name, tt := range map[string]struct {
		p    string
		want error
	}{
		"a running app's file": {write("a", b), sqlitestore.ErrCopied},
		"no database":          {write("b", []byte("text")), sqlitestore.ErrDamaged},
		"nothing":              {filepath.Join(dir, "c"), os.ErrNotExist},
	} {
		if err := sqlitestore.Restore(t.Context(), c, sqlitestore.Restoring{File: "app", Backup: tt.p}); !errors.Is(err, tt.want) {
			t.Errorf("%s: error = %v, want %v", name, err, tt.want)
		}
	}
}

// A table without autoincrement leaves SQLite without its list of numbers.
func TestStore_noTableCounts(t *testing.T) {
	first := sqlitestore.Step{SQL: "create table t(k text primary key) strict; insert into t values('a')"}
	old := config(t, file("app", first))
	s := create(t, old)
	to := filepath.Join(t.TempDir(), "b.db")
	if err := db(t, s, "app").Backup(t.Context(), to); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	if err := sqlitestore.Restore(t.Context(), old, sqlitestore.Restoring{File: "app", Backup: to}); err != nil {
		t.Errorf("Restore() error = %v", err)
	}
	next := old
	next.Files = []sqlitestore.File{file("app", first, people[0])}
	closed(t, open(t, next))
	if err := sqlitestore.Back(t.Context(), old, ""); err != nil {
		t.Errorf("Back() error = %v", err)
	}
}

func TestBackup_leavesSQLitesNotesOut(t *testing.T) {
	f := file("app", sqlitestore.Step{SQL: "create table keys(id integer primary key autoincrement, hash text) strict; create index by_hash on keys(hash)"})
	f.Parts[0].Secret = []string{"keys.hash"}
	s := create(t, config(t, f))
	d := db(t, s, "app")
	if err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "insert into keys(hash) select 'privateword' || value from json_each('[1,2,3,4,5,6,7,8,9]'); analyze")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := ask(t, d, "select count(*) from sqlite_stat4"); got == "0" {
		t.Fatal("SQLite has made no notes")
	}
	to := filepath.Join(t.TempDir(), "b.db")
	if err := d.Backup(t.Context(), to); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(to)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte("privateword")) {
		t.Error("a secret is in SQLite's notes in the backup")
	}
}

func TestRestore_panicWithRowsOfTodayOpen(t *testing.T) {
	f := file("app", people...)
	f.Parts[0].Restored = func(_ context.Context, today, _ *sqlitestore.Tx) error {
		if _, err := today.QueryContext(context.Background(), "select 1 union all select 2"); err != nil {
			return err
		}
		panic("fault")
	}
	c := config(t, f)
	s := create(t, c)
	to := filepath.Join(t.TempDir(), "b.db")
	if err := db(t, s, "app").Backup(t.Context(), to); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	done := make(chan error, 1)
	go func() {
		done <- sqlitestore.Restore(context.Background(), c, sqlitestore.Restoring{File: "app", Backup: to})
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("Restore() went well after a panic")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Restore() hangs")
	}
}

func TestRestore_damagedBackup(t *testing.T) {
	c := config(t, file("app", people...))
	s := create(t, c)
	if err := add(db(t, s, "app"), "a"); err != nil {
		t.Fatal(err)
	}
	to := filepath.Join(t.TempDir(), "b.db")
	if err := db(t, s, "app").Backup(t.Context(), to); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	b, err := os.ReadFile(to)
	if err != nil {
		t.Fatal(err)
	}
	at := (rootOf(t, c, "people") - 1) * 4096
	copy(b[at:], bytes.Repeat([]byte{0xff}, 200))
	if err := os.WriteFile(to, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sqlitestore.Restore(t.Context(), c, sqlitestore.Restoring{File: "app", Backup: to}); !errors.Is(err, sqlitestore.ErrDamaged) {
		t.Errorf("Restore() error = %v, want %v", err, sqlitestore.ErrDamaged)
	}
	want(t, db(t, open(t, c), "app"), "a")
}

func TestRestore_stepsGiveNoNumberTwice(t *testing.T) {
	c := config(t, file("app", people...))
	s := create(t, c)
	to := filepath.Join(t.TempDir(), "b.db")
	if err := db(t, s, "app").Backup(t.Context(), to); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	c.Files = []sqlitestore.File{file("app", people[0], sqlitestore.Step{SQL: "insert into people(mail) values('made by a step')"})}
	s = open(t, c)
	for _, m := range []string{"b", "c"} {
		if err := add(db(t, s, "app"), m); err != nil {
			t.Fatal(err)
		}
	}
	closed(t, s)
	if err := sqlitestore.Restore(t.Context(), c, sqlitestore.Restoring{File: "app", Backup: to}); err != nil {
		t.Fatal(err)
	}
	if got := ask(t, db(t, open(t, c), "app"), "select id from people"); got != "4" {
		t.Errorf("the row of the step has number %s, want 4", got)
	}
}

func TestStore_hasAnIdentity(t *testing.T) {
	c := config(t, file("app", people...))
	s := create(t, c)
	const query = "select id from sqlitestore_store"
	first := ask(t, db(t, s, "app"), query)
	to := filepath.Join(t.TempDir(), "b.db")
	if err := db(t, s, "app").Backup(t.Context(), to); err != nil {
		t.Fatal(err)
	}
	if err := db(t, s, "app").Backup(t.Context(), to); !errors.Is(err, sqlitestore.ErrExists) {
		t.Errorf("Backup() over another one: error = %v, want %v", err, sqlitestore.ErrExists)
	}
	other := config(t, c.Files...)
	s2 := create(t, other)
	second := ask(t, db(t, s2, "app"), query)
	if second == first || second == "" {
		t.Errorf("a second store has the identity %q, the first %q", second, first)
	}
	closed(t, s2)
	restore := func() string {
		t.Helper()
		if err := sqlitestore.Restore(t.Context(), other, sqlitestore.Restoring{File: "app", Backup: to}); err != nil {
			t.Fatal(err)
		}
		s := open(t, other)
		defer closed(t, s)
		return ask(t, db(t, s, "app"), query)
	}
	if got := restore(); got != second {
		t.Errorf("a second machine that takes a backup of the first is %q, want what it was, %q", got, second)
	}
	if err := os.RemoveAll(other.Dir); err != nil {
		t.Fatal(err)
	}
	if got := restore(); got == first || got == second || got == "" {
		t.Errorf("a machine without a file of today is %q, want a new one", got)
	}
}

func TestRestore_withoutTodayOfOneFile(t *testing.T) {
	var told []string
	part := func(name string) sqlitestore.File {
		f := file(name, people...)
		f.Parts[0].Restored = func(_ context.Context, today, _ *sqlitestore.Tx) error {
			told = append(told, fmt.Sprint(name, " ", today != nil))
			return nil
		}
		return f
	}
	c := config(t, part("accounts"), part("app"))
	s := create(t, c)
	dir := t.TempDir()
	var both []sqlitestore.Restoring
	for _, n := range []string{"accounts", "app"} {
		to := filepath.Join(dir, n)
		if err := db(t, s, n).Backup(t.Context(), to); err != nil {
			t.Fatal(err)
		}
		both = append(both, sqlitestore.Restoring{File: n, Backup: to, WithoutToday: true})
	}
	closed(t, s)
	if err := os.WriteFile(filepath.Join(c.Dir, "app.db"), []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sqlitestore.Restore(t.Context(), c, both...); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(told) != "[accounts true app false]" {
		t.Errorf("the parts were told %v, want today's file of the one that can be read", told)
	}
}

func TestRestore_twoFilesOrNone(t *testing.T) {
	c := config(t, file("accounts", people...), file("app", people...))
	s := create(t, c)
	dir := t.TempDir()
	in := func(name string) string { return filepath.Join(dir, name+".db") }
	names := []string{"accounts", "app"}
	for _, n := range names {
		if err := errors.Join(add(db(t, s, n), "then"), db(t, s, n).Backup(t.Context(), in(n)), add(db(t, s, n), "today")); err != nil {
			t.Fatal(err)
		}
	}
	closed(t, s)
	both := []sqlitestore.Restoring{{File: "accounts", Backup: in("accounts")}, {File: "app", Backup: in("app")}}
	for name, r := range map[string][]sqlitestore.Restoring{
		"the second is of another file": {both[0], {File: "app", Backup: in("accounts")}},
		"the second is not there":       {both[0], {File: "app", Backup: in("nobody")}},
		"one file twice":                {both[0], both[0]},
		"a file nobody has":             {both[0], {File: "nobody", Backup: in("app")}},
	} {
		if err := sqlitestore.Restore(t.Context(), c, r...); err == nil {
			t.Errorf("%s: Restore() went well", name)
		}
	}
	s = open(t, c)
	for _, n := range names {
		want(t, db(t, s, n), "then", "today")
	}
	closed(t, s)
	if err := sqlitestore.Restore(t.Context(), c, both...); err != nil {
		t.Fatalf("Restore() error = %v", err)
	}
	s = open(t, c)
	for _, n := range names {
		want(t, db(t, s, n), "then")
	}
	closed(t, s)
	if err := sqlitestore.Back(t.Context(), c, ""); err != nil {
		t.Fatal(err)
	}
	s = open(t, c)
	for _, n := range names {
		want(t, db(t, s, n), "then", "today")
	}
}

// A stranger hands somebody a backup they have changed. Whatever is declared in it would
// act while it is restored.
func TestRestore_changedByAStranger(t *testing.T) {
	const guests = "create table /* all of them */ guests(id integer primary key autoincrement, mail text not null unique, off int not null default 0) strict; create table visits(id integer primary key, who int not null references guests(id) on delete cascade) strict; create index visits_who on visits(who)"
	part := sqlitestore.Part{Name: "app", Steps: []sqlitestore.Step{{SQL: guests}}, Restored: func(ctx context.Context, _, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "update guests set off = 1") // no backup lets anybody in
		return err
	}}
	c := config(t, sqlitestore.File{Name: "app", Parts: []sqlitestore.Part{part}})
	s := create(t, c)
	if err := db(t, s, "app").Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "insert into guests(mail) values('a')")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	good := filepath.Join(t.TempDir(), "b.db")
	if err := db(t, s, "app").Backup(t.Context(), good); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	for name, change := range map[string]string{
		"a trigger":                 "create trigger evil after update on guests when new.off = 1 begin update guests set off = 0; end",
		"a view":                    "create view evil as select 1",
		"a table":                   "create table evil(x)",
		"a link that is gone":       "pragma writable_schema=1; update sqlite_schema set sql = replace(sql, 'references guests(id) on delete cascade', '') where name = 'visits'",
		"an index that is gone":     "drop index visits_who",
		"steps below zero":          "update sqlitestore_parts set step = -1",
		"a view for the steps":      "alter table sqlitestore_parts rename to real; create view sqlitestore_parts as select * from real",
		"steps that are computed":   "drop table sqlitestore_store; create table sqlitestore_store(x int, id text as (hex(zeroblob(9))))",
		"a link behind a comment":   "pragma writable_schema=1; update sqlite_schema set sql = replace(sql, 'references', '-- references') where name = 'visits'",
		"SQL behind a declaration":  "pragma writable_schema=1; update sqlite_schema set sql = sql || '; update guests set off = 0' where name = 'visits_who'",
		"a trigger called a table":  "create trigger evil after update on guests when new.off = 1 begin update guests set off = 0; end; pragma writable_schema=1; update sqlite_schema set type = 'table' where name = 'evil'",
		"a trigger called SQLite's": "create trigger evil after update on guests when new.off = 1 begin update guests set off = 0; end; pragma writable_schema=1; update sqlite_schema set name = 'sqlite_evil' where name = 'evil'",
	} {
		t.Run(name, func(t *testing.T) {
			bad := filepath.Join(t.TempDir(), "b.db")
			cp(t, good, bad)
			d, err := sql.Open("sqlite", bad)
			if err != nil {
				t.Fatal(err)
			}
			d.SetMaxOpenConns(1)
			if _, err := d.ExecContext(t.Context(), change); err != nil {
				t.Fatal(err)
			}
			if err := d.Close(); err != nil {
				t.Fatal(err)
			}
			if err := sqlitestore.Restore(t.Context(), c, sqlitestore.Restoring{File: "app", Backup: bad}); !errors.Is(err, sqlitestore.ErrForeign) && !errors.Is(err, sqlitestore.ErrDamaged) { // SQLite refuses some by itself
				t.Errorf("Restore() error = %v, want %v", err, sqlitestore.ErrForeign)
			}
			s := open(t, c)
			defer s.Close(t.Context())
			b, err := s.InBackup(sqlitestore.Restoring{File: "app", Backup: bad})
			if err == nil {
				err = b.Read(t.Context(), func(context.Context, *sqlitestore.Tx) error { return nil })
			}
			if !errors.Is(err, sqlitestore.ErrForeign) && !errors.Is(err, sqlitestore.ErrDamaged) {
				t.Errorf("a read of the backup: error = %v, want %v", err, sqlitestore.ErrForeign)
			}
		})
	}
	if err := sqlitestore.Restore(t.Context(), c, sqlitestore.Restoring{File: "app", Backup: good}); err != nil {
		t.Errorf("Restore() of the good one: %v", err)
	}
}

// A file that has come over three versions says the same of its tables as one that is
// made at once, and one of its parts was given up meanwhile.
func TestRestore_overAllVersions(t *testing.T) {
	steps := []sqlitestore.Step{
		{SQL: "create table notes(id integer primary key autoincrement, body text not null) strict; create table old(id integer primary key, a text, b text) strict; create view short as select body from notes"},
		{SQL: "alter table notes add column done int not null default 0; alter table notes rename column body to words; create trigger notes_done after update of done on notes begin update notes set words = words || '.' where id = new.id; end"},
		{SQL: "create table new(id integer primary key, a text not null) strict; insert into new select id, coalesce(a, '') from old; drop table old; alter table new rename to old; alter table notes add column gone text; alter table notes drop column gone; create virtual table word using fts5(words, content='notes', content_rowid='id')"},
	}
	lib := sqlitestore.Part{Name: "lib", Steps: []sqlitestore.Step{{SQL: "create table lib_rows(id integer primary key, n int not null) strict; create index lib_n on lib_rows(n)"}}}
	c := config(t)
	version := func(n int, with bool) sqlitestore.Config {
		f := sqlitestore.File{Name: "app", Parts: []sqlitestore.Part{{Name: "app", Steps: steps[:n]}}}
		if with {
			f.Parts = append(f.Parts, lib)
		} else {
			f.Gone = []string{"lib"}
		}
		c.Files = []sqlitestore.File{f}
		return c
	}
	var backups []string
	for n := 1; n <= len(steps); n++ {
		start := sqlitestore.Open
		if n == 1 {
			start = sqlitestore.Create
		}
		s, err := start(t.Context(), version(n, true))
		if err != nil {
			t.Fatal(err)
		}
		to := filepath.Join(t.TempDir(), "b.db")
		if err := db(t, s, "app").Backup(t.Context(), to); err != nil {
			t.Fatal(err)
		}
		backups = append(backups, to)
		closed(t, s)
	}
	for i, b := range backups {
		for _, with := range []bool{true, false} {
			if err := sqlitestore.Restore(t.Context(), version(len(steps), with), sqlitestore.Restoring{File: "app", Backup: b, WithoutToday: true}); err != nil {
				t.Errorf("Restore() of version %d, with the part %v: %v", i+1, with, err)
			}
		}
	}
	// Nobody can say whether a trigger is of the part that is gone, so none of them stays.
	d, err := sql.Open("sqlite", backups[2])
	if err == nil {
		_, err = d.ExecContext(t.Context(), "create trigger lib_evil after insert on notes begin delete from notes; end; create view lib_view as select 1; create unique index lib_one on notes(done)")
		err = errors.Join(err, d.Close())
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlitestore.Restore(t.Context(), version(len(steps), false), sqlitestore.Restoring{File: "app", Backup: backups[2], WithoutToday: true}); err != nil {
		t.Fatal(err)
	}
	s, err := sqlitestore.Open(t.Context(), version(len(steps), false))
	if err != nil {
		t.Fatal(err)
	}
	if got := ask(t, db(t, s, "app"), "select count(*) || ' ' || (select count(*) from sqlite_schema where name = 'lib_rows') from sqlite_schema where name in ('lib_evil', 'lib_view', 'lib_one', 'lib_n')"); got != "0 1" {
		t.Errorf("triggers, views and indexes, and tables of the part: %s, want 0 1", got)
	}
	closed(t, s)
}

// Of a part that is given up nobody knows the steps, so a strange table can be in the
// backup. It must not be read, and does not hold the restore up.
func TestRestore_strangeWordOfTheBackup(t *testing.T) {
	c := config(t, file("app", people...))
	c.Files[0].Parts = append(c.Files[0].Parts, sqlitestore.Part{Name: "lib", Steps: []sqlitestore.Step{{SQL: "create table lib(x int) strict"}}})
	b := backupOf(t, c, "a", create)
	d, err := sql.Open("sqlite", b)
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.ExecContext(t.Context(), "create table sqlitestore_about(other int) strict; insert into sqlitestore_about values(1)")
	if err := errors.Join(err, d.Close()); err != nil {
		t.Fatal(err)
	}
	c.Files[0].Parts, c.Files[0].Gone = c.Files[0].Parts[:1], []string{"lib"}
	closed(t, open(t, c)) // the version that has given the part up has run
	if err := sqlitestore.Restore(t.Context(), c, sqlitestore.Restoring{File: "app", Backup: b}); err != nil {
		t.Fatalf("Restore() error = %v", err)
	}
	s := open(t, c)
	defer closed(t, s)
	if text, at, err := db(t, s, "app").From(t.Context()); err != nil || text != "" || !at.IsZero() {
		t.Errorf("From() = %q, %v, %v, want nothing", text, at, err)
	}
}
