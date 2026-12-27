package sqlitestore_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
)

var people = []sqlitestore.Step{{SQL: `create table people(id integer primary key autoincrement, mail text not null unique) strict;
create table marks(id integer primary key autoincrement, who int not null references people(id) on delete cascade) strict;`}}

func config(t *testing.T, files ...sqlitestore.File) sqlitestore.Config {
	t.Helper()
	return sqlitestore.Config{Dir: filepath.Join(t.TempDir(), "sqlite-live"), Version: "1", Files: files, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func file(name string, steps ...sqlitestore.Step) sqlitestore.File {
	return sqlitestore.File{Name: name, Parts: []sqlitestore.Part{{Name: "app", Steps: steps}}}
}

func create(t *testing.T, c sqlitestore.Config) *sqlitestore.Set {
	t.Helper()
	s, err := sqlitestore.Create(t.Context(), c)
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	t.Cleanup(func() { s.Close(context.Background()) })
	return s
}

func open(t *testing.T, c sqlitestore.Config) *sqlitestore.Set {
	t.Helper()
	s, err := sqlitestore.Open(t.Context(), c)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { s.Close(context.Background()) })
	return s
}

func db(t *testing.T, s *sqlitestore.Set, name string) *sqlitestore.DB {
	t.Helper()
	d, err := s.DB(name)
	if err != nil {
		t.Fatalf("DB(%q) error = %v", name, err)
	}
	return d
}

func closed(t *testing.T, s *sqlitestore.Set) {
	t.Helper()
	if err := s.Close(t.Context()); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
}

func add(d *sqlitestore.DB, mail string) error {
	return d.Save(context.Background(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "insert into people(mail) values(?)", mail)
		return err
	})
}

func mails(t *testing.T, d *sqlitestore.DB) []string {
	t.Helper()
	var all []string
	err := d.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		all, err = sqlitestore.All(ctx, tx, func(r *sql.Rows) (s string, err error) { err = r.Scan(&s); return s, err }, "select mail from people order by id")
		return err
	})
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	return all
}

func want(t *testing.T, d *sqlitestore.DB, all ...string) {
	t.Helper()
	if got := mails(t, d); fmt.Sprint(got) != fmt.Sprint(all) {
		t.Errorf("stored = %v, want %v", got, all)
	}
}

func TestStore_keepsWhatWasSaved(t *testing.T) {
	c := config(t, file("app", people...))
	s := create(t, c)
	if err := add(db(t, s, "app"), "a"); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	closed(t, s)
	want(t, db(t, open(t, c), "app"), "a")
}

func TestSave_savesNothing(t *testing.T) {
	d := db(t, create(t, config(t, file("app", people...))), "app")
	insert := func(ctx context.Context, tx *sqlitestore.Tx) {
		if _, err := tx.ExecContext(ctx, "insert into people(mail) values('gone')"); err != nil {
			t.Errorf("insert error = %v", err)
		}
	}
	refused := errors.New("refused")
	t.Run("when the function returns an error", func(t *testing.T) {
		err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error { insert(ctx, tx); return refused })
		if !errors.Is(err, refused) {
			t.Errorf("Save() error = %v, want %v", err, refused)
		}
	})
	t.Run("when it panics", func(t *testing.T) {
		defer func() {
			if recover() != "fault" {
				t.Error("the panic did not reach the caller")
			}
		}()
		d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error { insert(ctx, tx); panic("fault") })
	})
	t.Run("when its goroutine ends", func(t *testing.T) {
		var wg sync.WaitGroup
		wg.Go(func() {
			d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error { insert(ctx, tx); runtime.Goexit(); return nil })
		})
		wg.Wait()
	})
	t.Run("when the context ends", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		err := d.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error { insert(ctx, tx); cancel(); return nil })
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Save() error = %v, want %v", err, context.Canceled)
		}
	})
	t.Run("when a failed statement is overlooked", func(t *testing.T) {
		var later error
		err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			insert(ctx, tx)
			tx.ExecContext(ctx, "insert or rollback into people(mail) values('gone')")
			_, later = tx.ExecContext(ctx, "insert into people(mail) values('alone')")
			return nil
		})
		if name, ok := sqlitestore.Conflict(err); !ok || name != "people.mail" {
			t.Errorf("Save() error = %v, Conflict() = %q, %v", err, name, ok)
		}
		if later == nil {
			t.Error("a statement ran after the one that failed")
		}
	})
	want(t, d)
	if err := add(d, "a"); err != nil {
		t.Errorf("Save() afterwards error = %v", err)
	}
	want(t, d, "a")
}

func TestTx_cannotBeEnded(t *testing.T) {
	d := db(t, create(t, config(t, file("app", people...))), "app")
	for _, q := range []string{"commit", "end", "rollback", "begin", "savepoint x", "attach ':memory:' as o", "vacuum", "pragma user_version = 9", "select 1; commit", "delete from sqlitestore_parts", "drop table sqlitestore_parts"} {
		t.Run(q, func(t *testing.T) {
			err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
				_, err := tx.ExecContext(ctx, q)
				return err
			})
			if err == nil {
				t.Errorf("%q was carried out", q)
			}
		})
	}
	var kept *sqlitestore.Tx
	if err := d.Save(t.Context(), func(_ context.Context, tx *sqlitestore.Tx) error { kept = tx; return nil }); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	if _, err := kept.ExecContext(t.Context(), "insert into people(mail) values('late')"); err == nil {
		t.Error("the transaction was used after its save")
	}
	if err := kept.QueryRowContext(t.Context(), "select 1").Err(); err == nil {
		t.Error("the transaction was read after its save")
	}
	want(t, d)
}

func TestSave_nested(t *testing.T) {
	d := db(t, create(t, config(t, file("app", people...))), "app")
	err := d.Save(t.Context(), func(ctx context.Context, _ *sqlitestore.Tx) error {
		return d.Save(ctx, func(context.Context, *sqlitestore.Tx) error { return nil })
	})
	if !errors.Is(err, sqlitestore.ErrNested) {
		t.Errorf("Save() in Save() error = %v, want %v", err, sqlitestore.ErrNested)
	}
}

func TestRead_seesOneMoment(t *testing.T) {
	d := db(t, create(t, config(t, file("app", people...))), "app")
	count := func(ctx context.Context, tx *sqlitestore.Tx) (n int) {
		if err := tx.QueryRowContext(ctx, "select count(*) from people").Scan(&n); err != nil {
			t.Errorf("count error = %v", err)
		}
		return n
	}
	err := d.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		before := count(ctx, tx)
		if err := add(d, "a"); err != nil {
			t.Errorf("Save() beside a read error = %v", err)
		}
		if after := count(ctx, tx); after != before {
			t.Errorf("the read saw %d rows, then %d", before, after)
		}
		_, err := tx.ExecContext(ctx, "delete from people")
		if err == nil {
			t.Error("a read deleted rows")
		}
		return nil
	})
	if err == nil {
		t.Error("Read() returned nil after a refused statement")
	}
	want(t, d, "a")
}

func TestSave_manyAtOnce_Concurrent(t *testing.T) {
	d := db(t, create(t, config(t, file("app", people...))), "app")
	const each, at = 60, 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	saved := map[string]bool{}
	for g := range at {
		wg.Go(func() {
			for i := range each {
				name := fmt.Sprint(g, "/", i)
				ctx, cancel := context.WithCancel(context.Background())
				if i%7 == 3 {
					ctx, cancel = context.WithTimeout(ctx, time.Duration(i)*20*time.Microsecond)
				}
				func() {
					defer func() { recover() }()
					err := d.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
						_, err := tx.ExecContext(ctx, "insert into people(mail) values(?)", name)
						if i%10 == 9 {
							panic("fault")
						}
						return err
					})
					if err == nil {
						mu.Lock()
						saved[name] = true
						mu.Unlock()
					}
				}()
				cancel()
			}
		})
	}
	wg.Wait()
	got := mails(t, d)
	for _, m := range got {
		if !saved[m] {
			t.Errorf("%s is stored, but its save did not say so", m)
		}
	}
	if len(got) != len(saved) {
		t.Errorf("%d rows stored, %d saves answered with yes", len(got), len(saved))
	}
}

func TestClose_waits(t *testing.T) {
	c := config(t, file("app", people...))
	s := create(t, c)
	d := db(t, s, "app")
	inside, leave := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		d.Read(context.Background(), func(context.Context, *sqlitestore.Tx) error { close(inside); <-leave; return nil })
	})
	<-inside
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := s.Close(ctx); !errors.Is(err, sqlitestore.ErrBusy) {
		t.Errorf("Close() beside a read error = %v, want %v", err, sqlitestore.ErrBusy)
	}
	if err := add(d, "late"); !errors.Is(err, sqlitestore.ErrClosed) {
		t.Errorf("Save() after Close() error = %v, want %v", err, sqlitestore.ErrClosed)
	}
	if _, err := sqlitestore.Open(t.Context(), c); !errors.Is(err, sqlitestore.ErrLocked) {
		t.Errorf("Open() of a store that is open error = %v, want %v", err, sqlitestore.ErrLocked)
	}
	close(leave)
	wg.Wait()
	closed(t, s)
	open(t, c)
}

func cp(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, b, 0o600); err != nil {
		t.Fatal(err)
	}
}
