package sqlitestore_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/sqlitestore"
)

// copyRunning copies the files of an open store as a backup tool would, into a
// folder of its own.
func copyRunning(t *testing.T, c sqlitestore.Config, names ...string) sqlitestore.Config {
	t.Helper()
	to := c
	to.Dir = filepath.Join(t.TempDir(), "sqlite-live")
	if err := os.MkdirAll(to.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		cp(t, filepath.Join(c.Dir, n), filepath.Join(to.Dir, n))
	}
	return to
}

func why(t *testing.T, c sqlitestore.Config, name string) error {
	t.Helper()
	return whyNot(c, name)
}

func TestOpen_refusesWhatIsNotWhole(t *testing.T) {
	c := config(t, file("app", people...))
	s := create(t, c)
	if err := add(db(t, s, "app"), "a"); err != nil {
		t.Fatal(err)
	}
	t.Run("a copy of a running app", func(t *testing.T) {
		if err := why(t, copyRunning(t, c, "app.db", "app.db-wal"), "app"); !errors.Is(err, sqlitestore.ErrCopied) {
			t.Errorf("error = %v, want %v", err, sqlitestore.ErrCopied)
		}
	})
	t.Run("a copy a person confirms", func(t *testing.T) {
		to := copyRunning(t, c, "app.db", "app.db-wal")
		if err := sqlitestore.Confirm(t.Context(), to, "app", false); err != nil {
			t.Fatalf("Confirm() error = %v", err)
		}
		want(t, db(t, open(t, to), "app"), "a")
	})
	t.Run("a confirmed copy without its log", func(t *testing.T) {
		if err := sqlitestore.Confirm(t.Context(), copyRunning(t, c, "app.db"), "app", false); !errors.Is(err, sqlitestore.ErrLogMissing) {
			t.Errorf("Confirm() error = %v, want %v", err, sqlitestore.ErrLogMissing)
		}
	})
	t.Run("a file of no store", func(t *testing.T) {
		if err := sqlitestore.Confirm(t.Context(), copyRunning(t, c, "app.db"), "../app", false); err == nil || errors.Is(err, sqlitestore.ErrMissing) {
			t.Errorf("Confirm() error = %v, want one of the name", err)
		}
	})
	t.Run("no database", func(t *testing.T) {
		to := copyRunning(t, c)
		if err := os.WriteFile(filepath.Join(to.Dir, "app.db"), []byte("something else"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := why(t, to, "app"); !errors.Is(err, sqlitestore.ErrDamaged) {
			t.Errorf("error = %v, want %v", err, sqlitestore.ErrDamaged)
		}
	})
	t.Run("nothing there", func(t *testing.T) {
		if err := why(t, copyRunning(t, c), "app"); !errors.Is(err, sqlitestore.ErrMissing) {
			t.Errorf("error = %v, want %v", err, sqlitestore.ErrMissing)
		}
	})
}

func TestOpen_logDeletedAfterAnOrderlyClose(t *testing.T) {
	c := config(t, file("app", people...))
	s := create(t, c)
	if err := add(db(t, s, "app"), "a"); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	if err := os.Remove(filepath.Join(c.Dir, "app.db-wal")); err != nil {
		t.Fatal(err)
	}
	want(t, db(t, open(t, c), "app"), "a")
}

func TestCreate_overAStore(t *testing.T) {
	c := config(t, file("app", people...))
	closed(t, create(t, c))
	if _, err := sqlitestore.Create(t.Context(), c); !errors.Is(err, sqlitestore.ErrExists) {
		t.Errorf("Create() error = %v, want %v", err, sqlitestore.ErrExists)
	}
}

func TestCreate_failsWhole(t *testing.T) {
	c := config(t, file("accounts", people...), file("app", sqlitestore.Step{SQL: "create table t(x int) strict"}, sqlitestore.Step{SQL: "no sql"}))
	if _, err := sqlitestore.Create(t.Context(), c); err == nil {
		t.Fatal("Create() returned nil")
	}
	if err := why(t, c, "accounts"); !errors.Is(err, sqlitestore.ErrMissing) {
		t.Errorf("after a birth that failed: %v, want %v", err, sqlitestore.ErrMissing)
	}
}

func TestOpen_updatesAllFilesOrNone(t *testing.T) {
	old := config(t, file("accounts", people...), file("app", people...))
	s := create(t, old)
	for _, m := range []string{"a", "b"} {
		if err := errors.Join(add(db(t, s, "accounts"), m), add(db(t, s, "app"), m)); err != nil {
			t.Fatal(err)
		}
	}
	closed(t, s)

	next := old
	next.Version = "2"
	step := sqlitestore.Step{SQL: "alter table people add column name text not null default ''"}
	bad := sqlitestore.Step{SQL: "create table one(x int primary key) strict; insert into one select 1 from people"}
	next.Files = []sqlitestore.File{file("accounts", people[0], step), file("app", people[0], step, bad), file("chats", people...)}
	if _, err := sqlitestore.Open(t.Context(), next); !errors.Is(err, sqlitestore.ErrRule) {
		t.Fatalf("Open() error = %v, want %v", err, sqlitestore.ErrRule)
	}
	s = open(t, old)
	want(t, db(t, s, "accounts"), "a", "b")
	want(t, db(t, s, "app"), "a", "b")
	closed(t, s)

	next.Files[1] = file("app", people[0], step)
	s = open(t, next)
	want(t, db(t, s, "accounts"), "a", "b")
	want(t, db(t, s, "app"), "a", "b")
	want(t, db(t, s, "chats"))
	if err := add(db(t, s, "app"), "c"); err != nil {
		t.Fatal(err)
	}
	closed(t, s)

	for _, n := range []string{"accounts", "app"} {
		if err := why(t, old, n); !errors.Is(err, sqlitestore.ErrNewer) {
			t.Errorf("the older version opens %s: %v, want %v", n, err, sqlitestore.ErrNewer)
		}
	}
	if err := sqlitestore.Back(t.Context(), next, ""); !errors.Is(err, sqlitestore.ErrOlder) {
		t.Errorf("Back() by the version that updated error = %v, want %v", err, sqlitestore.ErrOlder)
	}
	if err := sqlitestore.Back(t.Context(), old, ""); err != nil {
		t.Fatalf("Back() error = %v", err)
	}
	s = open(t, old)
	want(t, db(t, s, "accounts"), "a", "b")
	want(t, db(t, s, "app"), "a", "b")
	closed(t, s)
	if _, err := os.Stat(filepath.Join(old.Dir, "chats.db")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the file the update brought is still there: %v", err)
	}
	if err := sqlitestore.Back(t.Context(), next, ""); err != nil {
		t.Fatalf("Back() of Back() error = %v", err)
	}
	want(t, db(t, open(t, next), "app"), "a", "b", "c")
}

func TestOpen_lostFileIsNoFirstStart(t *testing.T) {
	c := config(t, file("accounts", people...), file("app", people...))
	closed(t, create(t, c))
	if err := os.Remove(filepath.Join(c.Dir, "app.db")); err != nil {
		t.Fatal(err)
	}
	s := open(t, c)
	if _, err := s.DB("app"); !errors.Is(err, sqlitestore.ErrMissing) {
		t.Errorf("DB(app) error = %v, want %v", err, sqlitestore.ErrMissing)
	}
	db(t, s, "accounts")
}

func TestOpen_refusesSteps(t *testing.T) {
	two := sqlitestore.Step{SQL: "create table two(x int) strict"}
	c := config(t, file("app", people...))
	closed(t, create(t, c))
	c.Files = []sqlitestore.File{file("app", people[0], two)}
	closed(t, open(t, c))
	for _, tc := range []struct {
		name  string
		parts []sqlitestore.Part
		want  error
	}{
		{"changed afterwards", []sqlitestore.Part{{Name: "app", Steps: []sqlitestore.Step{people[0], {SQL: "create table two(y int) strict"}}}}, sqlitestore.ErrEdited},
		{"fewer than the file has", []sqlitestore.Part{{Name: "app", Steps: people}}, sqlitestore.ErrNewer},
		{"a part the program does not know", []sqlitestore.Part{{Name: "other", Steps: people}}, sqlitestore.ErrNewer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := c
			n.Files = []sqlitestore.File{{Name: "app", Parts: tc.parts}}
			if err := why(t, n, "app"); !errors.Is(err, tc.want) {
				t.Errorf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestOpen_linkToNoTable(t *testing.T) {
	c := config(t, file("app", people...))
	closed(t, create(t, c))
	c.Files = []sqlitestore.File{file("app", people[0], sqlitestore.Step{SQL: "create table child(x int references nobody(id)) strict"})}
	if _, err := sqlitestore.Open(t.Context(), c); !errors.Is(err, sqlitestore.ErrRule) {
		t.Errorf("Open() error = %v, want %v", err, sqlitestore.ErrRule)
	}
}

func TestOpen_namesTheRowsThatBreakARule(t *testing.T) {
	first := sqlitestore.Step{SQL: "create table t(id integer primary key autoincrement, a text not null, b int not null) strict; insert into t(a, b) values('geheim', 1), ('geheim', 2), ('other', 1), ('geheim', 1), ('more', 4), ('more', 4)"}
	c := config(t, file("app", first))
	closed(t, create(t, c))
	c.Files = []sqlitestore.File{file("app", first, sqlitestore.Step{SQL: "create unique index t_ab on t(a, b)"})}
	_, err := sqlitestore.Open(t.Context(), c)
	if !errors.Is(err, sqlitestore.ErrRule) || !strings.Contains(err.Error(), "rows 1, 4, 5, 6") || strings.Contains(err.Error(), "geheim") {
		t.Errorf("Open() error = %v, want %v with rows 1, 4, 5, 6 and no value", err, sqlitestore.ErrRule)
	}
}

func TestOpen_newFileNeedsEvidence(t *testing.T) {
	old := config(t, file("accounts", people...))
	closed(t, create(t, old))
	next := old
	next.Files = append(next.Files, file("app", people...))
	closed(t, open(t, next))
	if err := why(t, old, "accounts"); !errors.Is(err, sqlitestore.ErrNewer) {
		t.Errorf("the version without the new file: %v, want %v", err, sqlitestore.ErrNewer)
	}
	// One file lost, the other damaged: nobody can tell that the first was there.
	if err := errors.Join(os.Remove(filepath.Join(next.Dir, "app.db")), os.WriteFile(filepath.Join(next.Dir, "accounts.db"), []byte("broken"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := why(t, next, "app"); !errors.Is(err, sqlitestore.ErrMissing) {
		t.Errorf("the lost file: %v, want %v", err, sqlitestore.ErrMissing)
	}
}

func TestOpen_replacedTableGoesOnCounting(t *testing.T) {
	c := config(t, file("app", people...))
	s := create(t, c)
	d := db(t, s, "app")
	for _, m := range []string{"a", "b", "c"} {
		if err := add(d, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "delete from people where mail = 'c'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	c.Files = []sqlitestore.File{file("app", people[0], sqlitestore.Step{SQL: "create table new(id integer primary key autoincrement, mail text not null) strict; insert into new select id, mail from people; drop table people; alter table new rename to people"})}
	d = db(t, open(t, c), "app")
	if err := add(d, "d"); err != nil {
		t.Fatal(err)
	}
	if got := ask(t, d, "select id from people where mail = 'd'"); got != "4" {
		t.Errorf("the next number is %s, want 4", got)
	}
}

func TestBack_locksOutWhoWasLockedOut(t *testing.T) {
	var told []string
	f := file("app", people...)
	f.Parts[0].WentBack = func(ctx context.Context, today, tx *sqlitestore.Tx) error {
		if today == nil {
			told = append(told, "nothing is known")
			_, err := tx.ExecContext(ctx, "delete from people where mail <> 'owner'")
			return err
		}
		mails, err := sqlitestore.All(ctx, today, func(r *sql.Rows) (s string, err error) { err = r.Scan(&s); return s, err }, "select mail from people order by id")
		told = append(told, mails...)
		return err
	}
	old := config(t, f)
	s := create(t, old)
	for _, m := range []string{"owner", "guest"} {
		if err := add(db(t, s, "app"), m); err != nil {
			t.Fatal(err)
		}
	}
	backup := filepath.Join(t.TempDir(), "b.db")
	if err := db(t, s, "app").Backup(t.Context(), backup); err != nil {
		t.Fatal(err)
	}
	closed(t, s)

	next := old
	g := file("app", people[0], sqlitestore.Step{SQL: "create table two(x int) strict"})
	next.Files = []sqlitestore.File{g}
	closed(t, open(t, next))
	if err := sqlitestore.Back(t.Context(), old, ""); !errors.Is(err, sqlitestore.ErrToday) || sqlitestore.FileOf(err) != "app" {
		t.Fatalf("Back() from an update of that part error = %v, want %v of app", err, sqlitestore.ErrToday)
	}
	closed(t, open(t, next)) // nothing has changed
	if err := sqlitestore.Back(t.Context(), old, "", "app"); err != nil {
		t.Fatalf("Back() from an update error = %v", err)
	}
	s = open(t, old)
	want(t, db(t, s, "app"), "owner")
	if err := add(db(t, s, "app"), "new"); err != nil {
		t.Fatal(err)
	}
	if got := ask(t, db(t, s, "app"), "select id from people where mail = 'new'"); got != "3" {
		t.Errorf("the next number is %s, want 3", got)
	}
	closed(t, s)

	if err := sqlitestore.Restore(t.Context(), old, sqlitestore.Restoring{File: "app", Backup: backup}); err != nil {
		t.Fatal(err)
	}
	if err := sqlitestore.Back(t.Context(), old, ""); err != nil {
		t.Fatalf("Back() from a restore error = %v", err)
	}
	if got := fmt.Sprint(told); got != "[nothing is known owner guest]" {
		t.Errorf("the part was told %s", got)
	}
}

func TestOpen_oldFilesGo(t *testing.T) {
	c := config(t, file("app", people...))
	closed(t, create(t, c))
	c.Files = []sqlitestore.File{file("app", people[0], sqlitestore.Step{SQL: "create table two(x int) strict"})}
	closed(t, open(t, c))
	for _, tt := range []struct {
		age  time.Duration
		here bool
	}{{29 * 24 * time.Hour, true}, {31 * 24 * time.Hour, false}} {
		then := time.Now().Add(-tt.age)
		if err := os.Chtimes(filepath.Join(c.Dir, "before-1", "files"), then, then); err != nil {
			t.Fatal(err)
		}
		closed(t, open(t, c))
		if _, err := os.Stat(filepath.Join(c.Dir, "before-1", "app.db")); (err == nil) != tt.here {
			t.Errorf("after %v the old file is there: %v, want %v", tt.age, err == nil, tt.here)
		}
	}
}

// Somebody's file is gone, or has gone bad, and what the last update has replaced is older than it
// is kept. The start that finds it out leaves that there: it is the last copy.
func TestOpen_oldFilesStayWhileOneIsMissing(t *testing.T) {
	one := config(t, file("app", people...), file("chats", people...))
	closed(t, create(t, one))
	two := one
	more := sqlitestore.Step{SQL: "create table more(x int) strict"}
	two.Files = []sqlitestore.File{file("app", append(slices.Clone(people), more)...), file("chats", append(slices.Clone(people), more)...)}
	closed(t, open(t, two))
	then := time.Now().Add(-60 * 24 * time.Hour)
	if err := os.Chtimes(filepath.Join(one.Dir, "before-1", "files"), then, then); err != nil {
		t.Fatal(err)
	}
	there := func(when string, want bool) {
		t.Helper()
		_, err := os.Stat(filepath.Join(one.Dir, "before-1", "app.db"))
		if listed := earlier(t, two); (err == nil) != want || (len(listed) == 1) != want {
			t.Errorf("%s: the old file: %v, listed: %v, want it there %t", when, err, listed, want)
		}
	}
	app, chats, aside := filepath.Join(one.Dir, "app.db"), filepath.Join(one.Dir, "chats.db"), t.TempDir()
	move := func(from, to string) {
		t.Helper()
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
	}
	move(app, filepath.Join(aside, "app.db"))
	closed(t, open(t, two))
	there("one of two is gone", true)
	move(chats, filepath.Join(aside, "chats.db"))
	if _, err := sqlitestore.Open(t.Context(), two); !errors.Is(err, sqlitestore.ErrMissing) {
		t.Errorf("Open() without a file error = %v, want %v", err, sqlitestore.ErrMissing)
	}
	there("both are gone", true)
	move(filepath.Join(aside, "chats.db"), chats)
	if err := os.WriteFile(app, bytes.Repeat([]byte("bad "), 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	closed(t, open(t, two))
	there("one of two is damaged", true)
	move(filepath.Join(aside, "app.db"), app)
	closed(t, open(t, two))
	there("both are back", false)
}

func TestOpen_partGivenUp(t *testing.T) {
	lib := sqlitestore.Part{Name: "lib", Steps: []sqlitestore.Step{{SQL: "create table lib_rows(x int) strict"}}}
	f := file("app", people...)
	f.Parts = append([]sqlitestore.Part{lib}, f.Parts...)
	old := config(t, f)
	closed(t, create(t, old))
	next := old
	g := file("app", people[0], sqlitestore.Step{SQL: "drop table if exists lib_rows"})
	next.Files = []sqlitestore.File{g}
	if err := why(t, next, "app"); !errors.Is(err, sqlitestore.ErrNewer) {
		t.Errorf("without a word about the part: %v, want %v", err, sqlitestore.ErrNewer)
	}
	g.Gone = []string{"lib"}
	next.Files = []sqlitestore.File{g}
	for range 2 {
		s := open(t, next)
		if got := ask(t, db(t, s, "app"), "select count(*) from sqlite_schema where name = 'lib_rows'"); got != "0" {
			t.Errorf("there are %s tables of the part, want 0", got)
		}
		closed(t, s)
	}
	if err := why(t, old, "app"); !errors.Is(err, sqlitestore.ErrNewer) {
		t.Errorf("the older version: %v, want %v", err, sqlitestore.ErrNewer)
	}
}

func TestOpen_logCarriedInByAnotherProgram(t *testing.T) {
	c := config(t, file("app", people...))
	s := create(t, c)
	if err := add(db(t, s, "app"), "a"); err != nil {
		t.Fatal(err)
	}
	// Killed, and then the file looked at with SQLite itself.
	killed := copyRunning(t, c, "app.db", "app.db-wal")
	if err := os.Rename(filepath.Join(killed.Dir, "app.db"), filepath.Join(killed.Dir, "x")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(killed.Dir, "x"), filepath.Join(killed.Dir, "app.db")); err != nil {
		t.Fatal(err)
	}
	remark(t, filepath.Join(killed.Dir, "app.db"))
	p, err := sql.Open("sqlite", filepath.Join(killed.Dir, "app.db"))
	if err == nil {
		_, err = p.Exec("select count(*) from people")
	}
	if err = errors.Join(err, p.Close()); err != nil {
		t.Fatal(err)
	}
	if err := why(t, killed, "app"); !errors.Is(err, sqlitestore.ErrLogMissing) {
		t.Errorf("error = %v, want %v", err, sqlitestore.ErrLogMissing)
	}
	if err := sqlitestore.Confirm(t.Context(), killed, "app", false); !errors.Is(err, sqlitestore.ErrLogMissing) {
		t.Errorf("Confirm() with its log error = %v, want %v", err, sqlitestore.ErrLogMissing)
	}
	moved := copyRunning(t, killed, "app.db") // and then moved
	for _, c := range []sqlitestore.Config{killed, moved} {
		if err := sqlitestore.Confirm(t.Context(), c, "app", true); err != nil {
			t.Errorf("Confirm() without its log error = %v", err)
		}
		want(t, db(t, open(t, c), "app"), "a")
	}
}

// remark gives a file the mark it would have if an app had it open.
func remark(t *testing.T, p string) {
	t.Helper()
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	st, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(st.Sys().(*syscall.Stat_t).Ino&0x3fffffff|0x40000000))
	_, err = f.WriteAt(b[:], 68)
	if err = errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
}

func TestOpen_copyPutOverTheFile(t *testing.T) {
	c := config(t, file("app", people...))
	s := create(t, c)
	if err := add(db(t, s, "app"), "old"); err != nil {
		t.Fatal(err)
	}
	running, err := os.ReadFile(filepath.Join(c.Dir, "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := add(db(t, s, "app"), "new"); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	if err := os.WriteFile(filepath.Join(c.Dir, "app.db"), running, 0o600); err != nil { // as cp does
		t.Fatal(err)
	}
	if err := why(t, c, "app"); !errors.Is(err, sqlitestore.ErrLogMissing) {
		t.Errorf("error = %v, want %v", err, sqlitestore.ErrLogMissing)
	}
}

func TestOpen_nothingIsUpdatedWithoutAll(t *testing.T) {
	step := sqlitestore.Step{SQL: "create table two(x int) strict"}
	c := config(t, file("accounts", people[0], step), file("app", people...))
	closed(t, create(t, c))
	next := c
	next.Files = []sqlitestore.File{file("accounts", people...), file("app", people[0], step)} // knows less of one, more of the other
	if _, err := sqlitestore.Open(t.Context(), next); !errors.Is(err, sqlitestore.ErrNewer) {
		t.Errorf("Open() error = %v, want %v", err, sqlitestore.ErrNewer)
	}
	want(t, db(t, open(t, c), "app"))
}

func TestCreate_besideFilesFromBefore(t *testing.T) {
	c := config(t, file("app", people...))
	closed(t, create(t, c))
	c.Files = []sqlitestore.File{file("app", people[0], sqlitestore.Step{SQL: "create table two(x int) strict"})}
	closed(t, open(t, c))
	if err := os.Remove(filepath.Join(c.Dir, "app.db")); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlitestore.Create(t.Context(), c); !errors.Is(err, sqlitestore.ErrExists) {
		t.Errorf("Create() error = %v, want %v", err, sqlitestore.ErrExists)
	}
}

func TestOpen_panicInAStep(t *testing.T) {
	old := config(t, file("app", people...))
	closed(t, create(t, old))
	next := old
	next.Files = []sqlitestore.File{file("app", people[0], sqlitestore.Step{Do: func(ctx context.Context, tx *sqlitestore.Tx) error {
		if _, err := tx.QueryContext(ctx, "select 1 union all select 2"); err != nil {
			return err
		}
		panic("a stored value")
	}})}
	var log bytes.Buffer
	next.Logger = slog.New(slog.NewTextHandler(&log, nil))
	if _, err := sqlitestore.Open(t.Context(), next); err == nil || !strings.Contains(err.Error(), "panic") {
		t.Errorf("Open() error = %v, want one of the panic", err)
	}
	if got := log.String(); !strings.Contains(got, "panic_type=string") || !strings.Contains(got, "open_test.go") || strings.Contains(got, "a stored value") {
		t.Errorf("the log has %s, want the type and the place, and never the value", got)
	}
	want(t, db(t, open(t, old), "app"))
}

func TestOpen_folderOfAnotherUser(t *testing.T) {
	c := config(t, file("app", people...))
	if os.Geteuid() == 0 {
		closed(t, create(t, c))
		if err := os.Chown(c.Dir, 1000, 1000); err != nil {
			t.Fatal(err)
		}
	} else {
		c.Dir = "/usr" // of root on every Linux
	}
	if _, err := sqlitestore.Open(t.Context(), c); !errors.Is(err, filesafe.ErrNotOwned) {
		t.Errorf("Open() error = %v, want %v", err, filesafe.ErrNotOwned)
	}
}

// Whoever can change the link can have the app open another store.
func TestOpen_saysWhoElseCanChangeTheLink(t *testing.T) {
	var log bytes.Buffer
	c := config(t, file("app", people...))
	c.Logger = slog.New(slog.NewTextHandler(&log, nil))
	closed(t, create(t, c))
	at := t.TempDir()
	link := filepath.Join(at, "live")
	if err := os.Symlink(c.Dir, link); err != nil {
		t.Fatal(err)
	}
	target := filepath.Dir(c.Dir)
	for _, tt := range []struct {
		dir          string
		link, target os.FileMode
		want         bool
	}{{link, 0o700, 0o700, false}, {link, 0o777, 0o700, true}, {link, 0o700, 0o777, false}, {c.Dir, 0o777, 0o700, false}} {
		log.Reset()
		if err := errors.Join(os.Chmod(at, tt.link), os.Chmod(target, tt.target)); err != nil {
			t.Fatal(err)
		}
		c.Dir = tt.dir
		closed(t, open(t, c))
		if got := strings.Contains(log.String(), "sqlitestore.folder.link_not_safe"); got != tt.want {
			t.Errorf("%+v: the log warns: %v", tt, got)
		}
	}
}

func TestOpen_saysWhoElseCanReadTheFolder(t *testing.T) {
	var log bytes.Buffer
	c := config(t, file("app", people...))
	c.Logger = slog.New(slog.NewTextHandler(&log, nil))
	closed(t, create(t, c))
	for _, tt := range []struct {
		mode os.FileMode
		want bool
	}{{0o700, false}, {0o755, true}} {
		log.Reset()
		if err := os.Chmod(c.Dir, tt.mode); err != nil {
			t.Fatal(err)
		}
		closed(t, open(t, c))
		if got := strings.Contains(log.String(), "sqlitestore.folder.reach_wide"); got != tt.want {
			t.Errorf("with %o the log warns: %v, want %v", tt.mode, got, tt.want)
		}
	}
}

func TestOpen_folderBehindALink(t *testing.T) {
	c := config(t, file("app", people...))
	real := c.Dir
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	c.Dir = filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, c.Dir); err != nil {
		t.Fatal(err)
	}
	closed(t, create(t, c))
	if _, err := os.Stat(filepath.Join(real, "app.db")); err != nil {
		t.Error(err)
	}
}

func TestOpen_unreadableIsNotMissing(t *testing.T) {
	c := config(t, file("app", people...))
	c.Files[0].Name = strings.Repeat("n", 300) // the system refuses to look for it
	if err := os.Mkdir(c.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlitestore.Open(t.Context(), c); errors.Is(err, sqlitestore.ErrMissing) {
		t.Errorf("Open() error = %v, but nobody has seen that it is missing", err)
	}
}

func TestOpen_namesLikeTheStoresOwn(t *testing.T) {
	names := []string{"scratch-notes", "scratch", "before-1", "changing", "lock", "notes_2"}
	c := config(t)
	for _, n := range names {
		c.Files = append(c.Files, file(n, people...))
	}
	s := create(t, c)
	for _, n := range names {
		if err := add(db(t, s, n), n); err != nil {
			t.Fatal(err)
		}
	}
	closed(t, s)
	s = open(t, c)
	for _, n := range names {
		want(t, db(t, s, n), n)
	}
	for _, n := range []string{"", "a.b", "a/b", "..", "a b", "Notes"} {
		if _, err := sqlitestore.Create(t.Context(), config(t, file(n, people...))); err == nil {
			t.Errorf("Create() took a file named %q", n)
		}
	}
}

func TestBack_keepsAFileThatOnlyTheNewVersionHas(t *testing.T) {
	old := config(t, file("app", people...))
	closed(t, create(t, old))
	next := old
	next.Files = append(next.Files, file("chats", people...)) // and no new step for the first one
	s := open(t, next)
	if err := add(db(t, s, "chats"), "a"); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	if err := sqlitestore.Back(t.Context(), next, ""); !errors.Is(err, sqlitestore.ErrOlder) {
		t.Errorf("Back() by the version that updated error = %v, want %v", err, sqlitestore.ErrOlder)
	}
	want(t, db(t, open(t, next), "chats"), "a")
}

func TestStore_folderWithSignsOfAPattern(t *testing.T) {
	c := config(t, file("app", people...))
	c.Dir = filepath.Join(t.TempDir(), "live[2026", "a*?%#")
	s := create(t, c)
	if err := add(db(t, s, "app"), "a"); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(filepath.Dir(c.Dir), "backups [")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	id := ask(t, db(t, s, "app"), "select id from sqlitestore_store")
	mine, other := filepath.Join(dir, ".partial-app."+id+".X"), filepath.Join(dir, ".partial-app.OTHER.X") // of the same app elsewhere
	if err := errors.Join(os.WriteFile(mine, nil, 0o600), os.WriteFile(other, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := db(t, s, "app").Backup(t.Context(), filepath.Join(dir, "b.db")); err != nil {
		t.Errorf("Backup() error = %v", err)
	}
	if _, err := os.Stat(mine); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the rest of a backup cut short is still there: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("the backup of another file is gone: %v", err)
	}
	closed(t, s)
	if err := os.Remove(filepath.Join(c.Dir, "app.db")); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlitestore.Create(t.Context(), c); !errors.Is(err, sqlitestore.ErrExists) {
		t.Errorf("Create() beside a log error = %v, want %v", err, sqlitestore.ErrExists)
	}
}

func TestConfig_wrongInTheProgram(t *testing.T) {
	part := func(change func(*sqlitestore.Part)) sqlitestore.Config {
		f := file("app", people...)
		change(&f.Parts[0])
		return config(t, f)
	}
	for name, c := range map[string]sqlitestore.Config{
		"no file":                   config(t),
		"a name with a dot":         config(t, file("app.db", people...)),
		"a secret without a column": part(func(p *sqlitestore.Part) { p.Secret = []string{"people"} }),
		"a secret nobody has":       part(func(p *sqlitestore.Part) { p.Secret = []string{"people.token"} }),
		"a table nobody has":        part(func(p *sqlitestore.Part) { p.NoBackup = []string{"seen"} }),
		"a link to what stays out":  part(func(p *sqlitestore.Part) { p.NoBackup = []string{"people"} }),
	} {
		if s, err := sqlitestore.Create(t.Context(), c); !errors.Is(err, sqlitestore.ErrConfig) {
			t.Errorf("%s: Create() = %v, %v, want %v", name, s, err, sqlitestore.ErrConfig)
		}
	}
}

// A step writes the first row, and the table grows. SQLite must not go on as if the
// table had that one row.
func TestOpen_tableThatGrows(t *testing.T) {
	step := func(rows int) sqlitestore.Step {
		return sqlitestore.Step{SQL: fmt.Sprintf(`create table items_%[1]d(id integer primary key, root int not null, body text not null) strict;
			create index items_%[1]d_root on items_%[1]d(root);
			with n(i) as (select 1 union all select i + 1 from n where i < %[1]d) insert into items_%[1]d select i, i, 'a' from n`, rows)}
	}
	c := config(t, file("app", step(1), step(2000)))
	closed(t, create(t, c))
	s := open(t, c)
	if err := db(t, s, "app").Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		for _, rows := range []int{1, 2000} {
			plan, err := sqlitestore.All(ctx, tx, func(r *sql.Rows) (line string, err error) {
				var skip any
				err = r.Scan(&skip, &skip, &skip, &line)
				return line, err
			}, fmt.Sprintf("explain query plan select body from items_%d where root = ?", rows), 1)
			if err != nil {
				return err
			}
			if want := fmt.Sprintf("USING INDEX items_%d_root", rows); !strings.Contains(fmt.Sprint(plan), want) {
				t.Errorf("with %d rows the plan is %q, want %s", rows, plan, want)
			}
		}
		known, _, err := sqlitestore.One(ctx, tx, func(r *sql.Rows) (all string, err error) { err = r.Scan(&all); return all, err }, "select group_concat(tbl) from sqlite_stat1")
		if err == nil && known != "items_2000" {
			t.Errorf("SQLite has numbers of %q, want those of the large table alone", known)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
}
