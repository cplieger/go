package sqlitestore_test

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/internal/testhook"
	"golang.org/x/sys/unix"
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
	err = d.Save(t.Context(), func(ctx context.Context, _ *sqlitestore.Tx) error {
		return d.Read(ctx, func(context.Context, *sqlitestore.Tx) error { return nil })
	})
	if !errors.Is(err, sqlitestore.ErrNested) {
		t.Errorf("Read() in Save() error = %v, want %v", err, sqlitestore.ErrNested)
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
	if err := s.Close(ctx); !errors.Is(err, sqlitestore.ErrBusy) || !strings.Contains(err.Error(), "app still has 1 read for ") {
		t.Errorf("Close() beside a read error = %v, want %v and what is open", err, sqlitestore.ErrBusy)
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

func TestSave_rowNobodyRead(t *testing.T) {
	c := config(t, file("app", people...))
	s := create(t, c)
	d := db(t, s, "app")
	if err := d.Save(context.Background(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		tx.QueryRowContext(ctx, "select mail from people union all select 'x'")
		_, err := tx.QueryContext(ctx, "select mail from people union all select 'x' union all select 'y'")
		return err
	}); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	if err := add(d, "a"); err != nil {
		t.Errorf("the next Save() error = %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := s.Close(ctx); err != nil {
		t.Errorf("Close() error = %v", err)
	}
	want(t, db(t, open(t, c), "app"), "a")
}

func TestTx_isDeadAfterAFailure(t *testing.T) {
	d := db(t, create(t, config(t, file("app", people...))), "app")
	err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, first := tx.ExecContext(ctx, "insert into marks(who) values('no number')")
		if first == nil {
			t.Error("a text went into a column of numbers")
		}
		var s string
		if err := tx.QueryRowContext(ctx, "select mail from people").Scan(&s); !errors.Is(err, first) {
			t.Errorf("the next query's error = %v, want %v", err, first)
		}
		return nil
	})
	if err == nil {
		t.Error("Save() saved after a failed statement")
	}
}

func TestSave_rowsReadInPart(t *testing.T) {
	d := db(t, create(t, config(t, file("app", people...))), "app")
	err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		part, cancel := context.WithCancel(ctx)
		defer cancel()
		rows, err := tx.QueryContext(part, "with recursive n(i) as (select 1 union all select i+1 from n) select i from n") // without an end
		if err != nil {
			return err
		}
		rows.Next()
		cancel()
		for rows.Next() { // whoever forgets rows.Err() decides on less than there is
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Save() error = %v, want %v", err, context.Canceled)
	}
}

// SQLite finds an error in the second row, and the app does not ask rows.Err().
func TestSave_rowsThatFailInTheMiddle(t *testing.T) {
	d := db(t, create(t, config(t, file("app", people...))), "app")
	err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		if _, err := tx.ExecContext(ctx, "insert into people(mail) values('a')"); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, "select abs(n) from (select 1 as n union all select -9223372036854775807 - 1)")
		if err != nil {
			return err
		}
		read := 0
		for rows.Next() {
			read++
		}
		if read != 1 {
			t.Errorf("%d rows were read, want the one before the error", read)
		}
		return nil
	})
	if got := mails(t, d); err == nil || len(got) != 0 {
		t.Errorf("Save() error = %v, and %v is saved, want an error and nothing", err, got)
	}
}

func TestSave_bytesStillInHand(t *testing.T) {
	d := db(t, create(t, config(t, file("app", people...))), "app")
	if err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		rows, err := tx.QueryContext(ctx, "select x'01' union all select x'02'")
		if err != nil {
			return err
		}
		if !rows.Next() {
			return errors.New("no row")
		}
		var b sql.RawBytes
		return rows.Scan(&b) // and is never closed
	}); err != nil {
		t.Errorf("Save() error = %v", err)
	}
}

func TestStep_leavesTheStoresTables(t *testing.T) {
	for _, q := range []string{"alter table sqlitestore_parts add column x int", "create index i on sqlitestore_parts(step)", "update sqlitestore_parts set step = 9"} {
		c := config(t, file("app", sqlitestore.Step{SQL: q}))
		if _, err := sqlitestore.Create(t.Context(), c); err == nil {
			t.Errorf("a step was allowed to run %q", q)
		}
	}
}

func TestSave_insideAnotherFilesSave(t *testing.T) {
	s := create(t, config(t, file("accounts", people...), file("app", people...)))
	accounts, app := db(t, s, "accounts"), db(t, s, "app")
	err := accounts.Save(t.Context(), func(ctx context.Context, _ *sqlitestore.Tx) error {
		if err := app.Read(ctx, func(context.Context, *sqlitestore.Tx) error { return nil }); err != nil {
			t.Errorf("Read() of the other file error = %v", err)
		}
		if err := accounts.Limit(ctx, 1<<20); !errors.Is(err, sqlitestore.ErrNested) {
			t.Errorf("Limit() in Save() error = %v, want %v", err, sqlitestore.ErrNested)
		}
		return app.Save(ctx, func(context.Context, *sqlitestore.Tx) error { return nil })
	})
	if !errors.Is(err, sqlitestore.ErrNested) {
		t.Errorf("Save() in the other file's Save() error = %v, want %v", err, sqlitestore.ErrNested)
	}
	err = app.Read(t.Context(), func(ctx context.Context, _ *sqlitestore.Tx) error {
		return app.Read(ctx, func(context.Context, *sqlitestore.Tx) error { return nil })
	})
	if !errors.Is(err, sqlitestore.ErrNested) {
		t.Errorf("Read() in Read() error = %v, want %v", err, sqlitestore.ErrNested)
	}
}

func TestClose_whenTheTimeIsOver(t *testing.T) {
	c := config(t, file("app", people...))
	s := create(t, c)
	over, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.Close(over); err != nil {
		t.Errorf("Close() with nobody inside error = %v", err)
	}
	if err := why(t, copyRunning(t, c, "app.db"), "app"); err != nil {
		t.Errorf("a moved file after that error = %v", err)
	}
	if _, err := s.DB("app"); !errors.Is(err, sqlitestore.ErrClosed) {
		t.Errorf("DB() after Close() error = %v, want %v", err, sqlitestore.ErrClosed)
	}
}

// One file is busy for longer than the app can wait. The others must not go on alone.
func TestClose_oneFileIsBusy(t *testing.T) {
	names := []string{"accounts", "app", "chats", "logs"}
	var files []sqlitestore.File
	for _, name := range names {
		files = append(files, file(name, people...))
	}
	s := create(t, config(t, files...))
	var all []*sqlitestore.DB
	for _, name := range names {
		all = append(all, db(t, s, name))
	}
	nothing := func(context.Context, *sqlitestore.Tx) error { return nil }
	err := all[0].Read(t.Context(), func(context.Context, *sqlitestore.Tx) error {
		over, cancel := context.WithCancel(context.Background())
		cancel()
		if err := s.Close(over); !errors.Is(err, sqlitestore.ErrBusy) {
			t.Errorf("Close() beside a read error = %v, want %v", err, sqlitestore.ErrBusy)
		}
		for i, d := range all[1:] {
			if err := d.Save(context.Background(), nothing); !errors.Is(err, sqlitestore.ErrClosed) {
				t.Errorf("Save() in %s after that error = %v, want %v", names[i+1], err, sqlitestore.ErrClosed)
			}
		}
		return nil
	})
	if err != nil {
		t.Errorf("Read() that was there before error = %v", err)
	}
	closed(t, s)
}

func TestSet_closeBesideDB_Concurrent(t *testing.T) {
	s := create(t, config(t, file("accounts", people...), file("app", people...)))
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for {
				if _, err := s.DB("app"); err != nil {
					return
				}
			}
		})
	}
	for range 2 {
		wg.Go(func() {
			if err := s.Close(context.Background()); err != nil {
				t.Errorf("Close() error = %v", err)
			}
		})
	}
	wg.Wait()
}

func TestCreate_partsWithOneName(t *testing.T) {
	c := config(t, file("app", people...))
	c.Files[0].Parts = append(c.Files[0].Parts, sqlitestore.Part{Name: "app"})
	if _, err := sqlitestore.Create(t.Context(), c); err == nil {
		t.Error("Create() took two parts of one name")
	}
}

// closing is a logger of an app that ends its store at an error.
type closing struct {
	slog.Handler
	do func()
}

func (c closing) Handle(context.Context, slog.Record) error { c.do(); return nil }

func TestSave_loggerThatClosesTheStore(t *testing.T) {
	c := config(t, file("app", people...))
	var s *sqlitestore.Set
	told := 0
	c.Logger = slog.New(closing{slog.NewTextHandler(io.Discard, nil), func() {
		told++
		if err := s.Close(context.Background()); err != nil {
			t.Errorf("Close() in the logger error = %v", err)
		}
	}})
	s = create(t, c)
	d := db(t, s, "app")
	defer testhook.Set(d, testhook.Hooks{Commit: func(func() error) error { return errors.New("the disk is gone") }})()
	done := make(chan error)
	go func() { done <- add(d, "a") }()
	select {
	case err := <-done:
		if !errors.Is(err, sqlitestore.ErrUnknown) || told != 1 {
			t.Errorf("Save() error = %v, told %d times, want %v and once", err, told, sqlitestore.ErrUnknown)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the logger waits for the save, and the save for the logger")
	}
}

// An image can have a root that takes no file, and no /tmp.
func TestStore_needsNoOtherFolder(t *testing.T) {
	const alone = "SQLITESTORE_TEST_ALONE"
	if os.Getenv(alone) == "" { // the first store of a process names the folder for all of them
		cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1")
		cmd.Env = append(os.Environ(), alone+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%v: %s", err, out)
		}
		return
	}
	c := config(t, file("app", people...))
	c.Dir = filepath.Join(filepath.Dir(c.Dir), "it's here")
	s := create(t, c)
	d := db(t, s, "app")
	if err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "with recursive n(i) as (select 1 union all select i+1 from n where i < 40000) insert into people(mail) select hex(randomblob(60)) from n")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		before := deletedFiles(t)
		rows, err := tx.QueryContext(ctx, "select mail from people order by mail || ''")
		if err != nil {
			return err
		}
		defer rows.Close()
		if at := slices.DeleteFunc(deletedFiles(t), func(p string) bool { return slices.Contains(before, p) }); len(at) == 0 || slices.ContainsFunc(at, func(p string) bool { return filepath.Dir(p) != c.Dir }) {
			t.Errorf("a large sort uses %q, want files in %q", at, c.Dir)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
}

// deletedFiles are those this process has open. SQLite's temporary files have no name.
func deletedFiles(t *testing.T) (all []string) {
	t.Helper()
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	for _, fd := range fds {
		p, _ := os.Readlink("/proc/self/fd/" + fd.Name())
		if p, is := strings.CutSuffix(p, " (deleted)"); is {
			all = append(all, p)
		}
	}
	return all
}

// A folder can hand rights down to all that is made in it, as homes and shares do.
func TestStore_filesArePrivate(t *testing.T) {
	c := config(t, file("app", people...))
	// Version 2, then kind, rights and id: the owner, one other person, the group, the mask, everybody.
	rights := []byte{2, 0, 0, 0}
	for _, e := range [][3]uint32{{1, 7, math.MaxUint32}, {2, 7, 12345}, {4, 7, math.MaxUint32}, {16, 7, math.MaxUint32}, {32, 7, math.MaxUint32}} {
		rights = binary.LittleEndian.AppendUint16(rights, uint16(e[0]))
		rights = binary.LittleEndian.AppendUint16(rights, uint16(e[1]))
		rights = binary.LittleEndian.AppendUint32(rights, e[2])
	}
	if err := unix.Setxattr(filepath.Dir(c.Dir), "system.posix_acl_default", rights, 0); err != nil {
		t.Logf("no rights to hand down on this file system: %v", err)
	}
	s := create(t, c)
	d := db(t, s, "app")
	if err := add(d, "a"); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(filepath.Dir(c.Dir), "b.db")
	if err := d.Backup(t.Context(), backup); err != nil {
		t.Fatal(err)
	}
	private := func(p string, e fs.DirEntry, err error) error {
		if err != nil || p == filepath.Dir(c.Dir) {
			return err
		}
		st, err := e.Info()
		if err == nil && st.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s is open to others: %v", e.Name(), st.Mode())
		}
		return err
	}
	if err := filepath.WalkDir(filepath.Dir(c.Dir), private); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	c.Files[0].Parts[0].Steps = append(slices.Clone(people), sqlitestore.Step{SQL: "create table more(id int) strict"})
	closed(t, open(t, c)) // and what an update sets aside
	if err := filepath.WalkDir(filepath.Dir(c.Dir), private); err != nil {
		t.Fatal(err)
	}
}

// A connection keeps the statements of an app prepared.
func TestTx_sameStatementAgain(t *testing.T) {
	d := db(t, create(t, config(t, file("app", people...))), "app")
	for _, mail := range []string{"a", "b", "c"} {
		if err := add(d, mail); err != nil {
			t.Fatal(err)
		}
	}
	if err := add(d, "a"); err == nil {
		t.Fatal("a mail address is there twice")
	}
	if err := add(d, "d"); err != nil {
		t.Errorf("the same statement after a failure: %v", err)
	}
	t.Run("while its rows are read", func(t *testing.T) {
		var pairs []string
		each := func(ctx context.Context, tx *sqlitestore.Tx, do func(string) error) error {
			return sqlitestore.Each(ctx, tx, func(r *sql.Rows) error {
				var mail string
				return errors.Join(r.Scan(&mail), do(mail))
			}, "select mail from people where mail < ? order by mail", "c")
		}
		if err := d.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			return each(ctx, tx, func(one string) error {
				return each(ctx, tx, func(other string) error { pairs = append(pairs, one+other); return nil })
			})
		}); err != nil || fmt.Sprint(pairs) != "[aa ab ba bb]" {
			t.Errorf("pairs = %v, %v", pairs, err)
		}
	})
	t.Run("after it was broken off", func(t *testing.T) {
		const all = "select mail from people order by mail"
		for range 2 {
			ctx, cancel := context.WithCancel(t.Context())
			err := d.Read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
				return sqlitestore.Each(ctx, tx, func(*sql.Rows) error { cancel(); return ctx.Err() }, all)
			})
			if !errors.Is(err, context.Canceled) {
				t.Errorf("Read() that was given up error = %v, want %v", err, context.Canceled)
			}
			var mails []string
			if err := d.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
				return sqlitestore.Each(ctx, tx, func(r *sql.Rows) error {
					var mail string
					err := r.Scan(&mail)
					mails = append(mails, mail)
					return err
				}, all)
			}); err != nil || fmt.Sprint(mails) != "[a b c d]" {
				t.Errorf("the next one has %v, %v, want all four", mails, err)
			}
		}
	})
	t.Run("after the file was written anew", func(t *testing.T) {
		if err := d.Rewrite(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := add(d, "e"); err != nil {
			t.Errorf("Save() with a kept statement error = %v", err)
		}
	})
	t.Run("after its table is another one", func(t *testing.T) {
		for _, columns := range []string{"x", "x, y"} {
			if err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
				_, err := tx.ExecContext(ctx, "create temp table own("+columns+")")
				if err != nil {
					return err
				}
				rows, err := tx.QueryContext(ctx, "select * from own")
				if err != nil {
					return err
				}
				if got, err := rows.Columns(); err != nil || strings.Join(got, ", ") != columns {
					t.Errorf("columns = %v, %v, want %s", got, err, columns)
				}
				if err := rows.Close(); err != nil {
					return err
				}
				_, err = tx.ExecContext(ctx, "drop table temp.own")
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
	})
	t.Run("more of them than it keeps", func(t *testing.T) {
		if err := d.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			for i := range 150 { // all of them open at once
				rows, err := tx.QueryContext(ctx, fmt.Sprintf("select %d + ?", 1000+i), 1)
				if err != nil {
					return err
				}
				defer rows.Close()
			}
			for range 2 {
				for i := range 250 {
					var got int
					if err := tx.QueryRowContext(ctx, fmt.Sprintf("select %d + ?", i), 1).Scan(&got); err != nil || got != i+1 {
						return fmt.Errorf("%d + 1 = %d: %w", i, got, err)
					}
				}
			}
			return nil
		}); err != nil {
			t.Error(err)
		}
	})
}
