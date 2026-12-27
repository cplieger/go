package sqlitestore_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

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
	s, err := sqlitestore.Open(t.Context(), c)
	if err != nil {
		return err
	}
	defer s.Close(context.Background())
	_, err = s.DB(name)
	return err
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
		if err := sqlitestore.Confirm(t.Context(), to, "app"); err != nil {
			t.Fatalf("Confirm() error = %v", err)
		}
		want(t, db(t, open(t, to), "app"), "a")
	})
	t.Run("a confirmed copy without its log", func(t *testing.T) {
		if err := sqlitestore.Confirm(t.Context(), copyRunning(t, c, "app.db"), "app"); !errors.Is(err, sqlitestore.ErrLogMissing) {
			t.Errorf("Confirm() error = %v, want %v", err, sqlitestore.ErrLogMissing)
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

func TestCreate_fillsInTheSameSave(t *testing.T) {
	f := file("app", people...)
	f.First = func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "insert into people(mail) values('from before')")
		return err
	}
	c := config(t, f)
	want(t, db(t, create(t, c), "app"), "from before")

	f.First = func(context.Context, *sqlitestore.Tx) error { return errors.New("the old file is broken") }
	c = config(t, file("accounts", people...), f)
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
	if err := sqlitestore.Back(t.Context(), next); err != nil {
		t.Fatalf("Back() error = %v", err)
	}
	s = open(t, old)
	want(t, db(t, s, "accounts"), "a", "b")
	want(t, db(t, s, "app"), "a", "b")
	closed(t, s)
	if _, err := os.Stat(filepath.Join(old.Dir, "chats.db")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the file the update brought is still there: %v", err)
	}
	if err := sqlitestore.Back(t.Context(), next); err != nil {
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
		{"older than the program takes", []sqlitestore.Part{{Name: "app", Steps: []sqlitestore.Step{people[0], two, {SQL: "create table three(x int) strict"}}, From: 3}}, sqlitestore.ErrTooOld},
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
