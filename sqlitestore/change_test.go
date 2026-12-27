package sqlitestore_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cplieger/go/filesafe"
	"github.com/cplieger/go/sqlitestore"
)

// backupOf adds a row, and makes a backup that has it.
func backupOf(t *testing.T, c sqlitestore.Config, mail string) (to string) {
	t.Helper()
	s := open(t, c)
	defer closed(t, s)
	to = filepath.Join(t.TempDir(), "b.db")
	if err := errors.Join(add(db(t, s, "app"), mail), db(t, s, "app").Backup(t.Context(), to)); err != nil {
		t.Fatal(err)
	}
	return to
}

func restore(t *testing.T, c sqlitestore.Config, from string) {
	t.Helper()
	if err := sqlitestore.Restore(t.Context(), c, sqlitestore.Restoring{File: "app", Backup: from}); err != nil {
		t.Fatalf("Restore() error = %v", err)
	}
}

func earlier(t *testing.T, c sqlitestore.Config) []sqlitestore.Past {
	t.Helper()
	all, err := sqlitestore.Earlier(c)
	if err != nil {
		t.Fatalf("Earlier() error = %v", err)
	}
	return all
}

func holdsNow(t *testing.T, c sqlitestore.Config, all ...string) {
	t.Helper()
	s := open(t, c)
	defer closed(t, s)
	want(t, db(t, s, "app"), all...)
}

func TestBack_toWhatAPersonReplaced(t *testing.T) {
	c := config(t, file("app", people...))
	closed(t, create(t, c))
	if err := sqlitestore.Back(t.Context(), c, ""); !errors.Is(err, sqlitestore.ErrNothingBefore) {
		t.Errorf("Back() after the birth error = %v, want %v", err, sqlitestore.ErrNothingBefore)
	}
	first := backupOf(t, c, "a")
	second := backupOf(t, c, "b")
	s := open(t, c)
	if err := add(db(t, s, "app"), "since the last backup"); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	restore(t, c, first) // the wrong one
	restore(t, c, second)
	holdsNow(t, c, "a", "b")

	all := earlier(t, c)
	if len(all) != 2 || all[0].Name != "before-2" || all[0].By != "restore" || fmt.Sprint(all[1].Files) != "[app]" || !all[1].Until.After(time.Now().Add(29*24*time.Hour)) {
		t.Fatalf("Earlier() = %+v, want both states, the newest first", all)
	}
	if err := sqlitestore.Back(t.Context(), c, all[1].Name); err != nil {
		t.Fatalf("Back() to the first one error = %v", err)
	}
	holdsNow(t, c, "a", "b", "since the last backup")
	if got := earlier(t, c); len(got) != 2 || got[0].By != "back" || got[1].Name != all[0].Name {
		t.Errorf("Earlier() after it = %+v, want the state it left and the other restore's", got)
	}
	for _, name := range []string{all[1].Name, "nobody", "../before-2", "before-", "before-02", "before-0", "before"} {
		if err := sqlitestore.Back(t.Context(), c, name); !errors.Is(err, sqlitestore.ErrNothingBefore) {
			t.Errorf("Back(%q) error = %v, want %v", name, err, sqlitestore.ErrNothingBefore)
		}
	}
	for range 3 { // to and fro makes no more of them
		if err := sqlitestore.Back(t.Context(), c, ""); err != nil {
			t.Fatal(err)
		}
	}
	holdsNow(t, c, "a", "b")
	if got := earlier(t, c); len(got) != 2 {
		t.Errorf("there are %d states after going to and fro, want 2", len(got))
	}
}

func TestBack_whatANewerVersionSavedStays(t *testing.T) {
	old := config(t, file("app", people...))
	closed(t, create(t, old))
	next := old
	next.Files = []sqlitestore.File{file("app", people[0], sqlitestore.Step{SQL: "create table two(x int) strict"})}
	s := open(t, next)
	if err := add(db(t, s, "app"), "weeks of work"); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	if err := sqlitestore.Back(t.Context(), old, ""); err != nil {
		t.Fatal(err)
	}
	closed(t, open(t, next)) // and the newer version is started once more
	holdsNow(t, next)
	all := earlier(t, next)
	if len(all) != 2 || all[0].By != "update" || all[1].By != "back" {
		t.Fatalf("Earlier() = %+v, want the update's and what going back had replaced", all)
	}
	if err := sqlitestore.Back(t.Context(), next, all[1].Name); err != nil {
		t.Fatal(err)
	}
	holdsNow(t, next, "weeks of work")
	if got := earlier(t, next); len(got) != 2 || got[0].By != "back" || got[1].By != "update" {
		t.Errorf("Earlier() = %+v, want what this has replaced, and the update's until the next one", got)
	}
}

func TestEarlier_goesAfterItsTime(t *testing.T) {
	c := config(t, file("app", people...))
	closed(t, create(t, c))
	b := backupOf(t, c, "a")
	restore(t, c, b)
	restore(t, c, b)
	all := earlier(t, c)
	if len(all) != 2 {
		t.Fatalf("Earlier() = %+v, want 2", all)
	}
	then := time.Now().Add(-31 * 24 * time.Hour)
	if err := os.Chtimes(filepath.Join(c.Dir, all[1].Name, "files"), then, then); err != nil {
		t.Fatal(err)
	}
	if got := earlier(t, c); len(got) != 1 {
		t.Errorf("Earlier() = %+v, want none that the next start removes", got)
	}
	// One that was removed only in part has no list any more.
	if err := errors.Join(os.Mkdir(filepath.Join(c.Dir, "before-7"), 0o700), os.WriteFile(filepath.Join(c.Dir, "before-7", "app.db"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	holdsNow(t, c, "a")
	left, err := filepath.Glob(filepath.Join(c.Dir, "before*"))
	if err != nil || len(left) != 1 || filepath.Base(left[0]) != all[0].Name {
		t.Errorf("there is %v, %v, want the newest alone", left, err)
	}
}

// What root made, the app could not open.
func TestRestore_byRootForTheApp(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("only root can give files away")
	}
	c := config(t, file("app", people...))
	closed(t, create(t, c))
	b := backupOf(t, c, "a")
	const app = 1000
	give := func(uid int) {
		t.Helper()
		if err := filepath.WalkDir(c.Dir, func(p string, _ fs.DirEntry, err error) error { return errors.Join(err, os.Chown(p, uid, uid)) }); err != nil {
			t.Fatal(err)
		}
	}
	give(app)
	if err := sqlitestore.Restore(t.Context(), c, sqlitestore.Restoring{File: "app", Backup: b}); !errors.Is(err, filesafe.ErrNotOwned) {
		t.Errorf("Restore() error = %v, want %v", err, filesafe.ErrNotOwned)
	}
	give(0)
	if got := earlier(t, c); len(got) != 0 {
		t.Errorf("Earlier() = %+v, want nothing changed", got)
	}
}

func TestOpen_backupCopiedOverAKilledFile(t *testing.T) {
	c := config(t, file("app", people...))
	closed(t, create(t, c))
	b := backupOf(t, c, "a")
	s := open(t, c)
	for i := range 300 {
		if err := add(db(t, s, "app"), fmt.Sprint("later ", i)); err != nil {
			t.Fatal(err)
		}
	}
	killed := copyRunning(t, c, "app.db", "app.db-wal")
	remark(t, filepath.Join(killed.Dir, "app.db"))
	holdsMore := open(t, copyOf(t, killed))
	if n := len(mails(t, db(t, holdsMore, "app"))); n != 301 {
		t.Fatalf("the killed file has %d rows, want 301", n)
	}
	now, err := os.ReadFile(b)
	if err == nil {
		err = os.WriteFile(filepath.Join(killed.Dir, "app.db"), now, 0o600) // as cp does
	}
	if err != nil {
		t.Fatal(err)
	}
	s = open(t, killed)
	want(t, db(t, s, "app"), "a")
	if problems, err := db(t, s, "app").Check(t.Context()); err != nil || len(problems) > 0 {
		t.Errorf("Check() = %v, %v", problems, err)
	}
}

// copyOf is a second folder with the same files, each with its own mark.
func copyOf(t *testing.T, c sqlitestore.Config) sqlitestore.Config {
	t.Helper()
	to := copyRunning(t, c, "app.db", "app.db-wal")
	remark(t, filepath.Join(to.Dir, "app.db"))
	return to
}

// A file somebody made by hand can hold what a backup leaves out.
func TestRestore_takesNoRowThatStaysOut(t *testing.T) {
	c := config(t, full(nil))
	s := create(t, c)
	fill(t, db(t, s, "app"), 1, 5)
	closed(t, s)
	to := filepath.Join(t.TempDir(), "by-hand.db")
	cp(t, filepath.Join(c.Dir, "app.db"), to)
	restore(t, c, to)
	s = open(t, c)
	if got := ask(t, db(t, s, "app"), "select (select count(*) from films) || ' ' || count(hash) || ' ' || count(*) from users"); got != "0 0 5" {
		t.Errorf("films, secrets, users = %s, want 0 0 5", got)
	}
	if got := ask(t, db(t, s, "app"), "select n from deleted"); got != "0" {
		t.Errorf("the trigger of the app ran %s times, want 0", got)
	}
	if got := ask(t, db(t, s, "app"), "select count(*) from ft where ft match 'word3'"); got != "1" {
		t.Errorf("the search finds %s lines, want 1", got)
	}
}

func TestRestored_takesAlongWhatHangsOnARow(t *testing.T) {
	gone := func(ctx context.Context, today, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "insert into marks(who) values(77); delete from people where mail = 'gone'; insert into people(id, mail) values(77, 'later')")
		return err
	}
	f := file("app", people...)
	c := config(t, f)
	s := create(t, c)
	d := db(t, s, "app")
	to := filepath.Join(t.TempDir(), "b.db")
	if err := errors.Join(add(d, "gone"), add(d, "stays"), d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "insert into marks(who) select id from people")
		return err
	}), d.Backup(t.Context(), to)); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	c.Files[0].Parts[0].Restored, c.Files[0].Parts[0].WentBack = gone, gone
	const query = "select group_concat(mail) || ' ' || (select count(*) from marks) from (select mail from people order by mail)"
	restore(t, c, to)
	s = open(t, c)
	if got := ask(t, db(t, s, "app"), query); got != "later,stays 2" {
		t.Errorf("after Restore() there are %s, want later,stays 2", got)
	}
	closed(t, s)
	if err := sqlitestore.Back(t.Context(), c, ""); err != nil {
		t.Fatalf("Back() error = %v", err)
	}
	s = open(t, c)
	if got := ask(t, db(t, s, "app"), query); got != "later,stays 2" {
		t.Errorf("after Back() there are %s, want later,stays 2", got)
	}
}

func TestBack_eachPartHasTodayByItsOwnSteps(t *testing.T) {
	told := map[string]bool{}
	part := func(name string, steps ...sqlitestore.Step) sqlitestore.Part {
		return sqlitestore.Part{Name: name, Steps: steps, WentBack: func(_ context.Context, today, _ *sqlitestore.Tx) error {
			told[name] = today != nil
			return nil
		}}
	}
	lib := part("lib", sqlitestore.Step{SQL: "create table lib_keys(x int) strict"})
	old := config(t, sqlitestore.File{Name: "app", Parts: []sqlitestore.Part{lib, part("app", people...)}})
	closed(t, create(t, old))
	next := old
	next.Files = []sqlitestore.File{{Name: "app", Parts: []sqlitestore.Part{lib, part("app", people[0], sqlitestore.Step{SQL: "create table two(x int) strict"})}}}
	closed(t, open(t, next))
	if err := sqlitestore.Back(t.Context(), old, ""); err != nil {
		t.Fatal(err)
	}
	if !told["lib"] || told["app"] {
		t.Errorf("who can read today's file: %v, want lib alone", told)
	}
}

func TestConfirm_leavesADamagedFileAsItIs(t *testing.T) {
	c := config(t, file("app", people...))
	s := create(t, c)
	for i := range 300 {
		if err := add(db(t, s, "app"), fmt.Sprint("a rather long line ", i)); err != nil {
			t.Fatal(err)
		}
	}
	closed(t, s)
	s = open(t, c)
	if err := add(db(t, s, "app"), "last"); err != nil {
		t.Fatal(err)
	}
	moved := copyRunning(t, c, "app.db", "app.db-wal")
	p := filepath.Join(moved.Dir, "app.db")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	copy(b[len(b)-3*4096:], make([]byte, 2*4096))
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sqlitestore.Confirm(t.Context(), moved, "app", false); !errors.Is(err, sqlitestore.ErrDamaged) {
		t.Errorf("Confirm() error = %v, want %v", err, sqlitestore.ErrDamaged)
	}
	if now, err := os.ReadFile(p); err != nil || !bytes.Equal(now, b) {
		t.Errorf("the file was changed, %v", err)
	}
	if err := why(t, moved, "app"); !errors.Is(err, sqlitestore.ErrCopied) {
		t.Errorf("a start after it: error = %v, want %v", err, sqlitestore.ErrCopied)
	}
}

// Whoever restores onto an empty server and goes back would have nothing at all.
func TestRestore_ontoAnEmptyServer(t *testing.T) {
	c := config(t, file("app", people...))
	closed(t, create(t, c))
	b := backupOf(t, c, "a")
	c.Dir = filepath.Join(t.TempDir(), "sqlite-live")
	restore(t, c, b)
	if got := earlier(t, c); len(got) != 0 {
		t.Errorf("Earlier() = %+v, want nothing", got)
	}
	if err := sqlitestore.Back(t.Context(), c, ""); !errors.Is(err, sqlitestore.ErrNothingBefore) {
		t.Errorf("Back() error = %v, want %v", err, sqlitestore.ErrNothingBefore)
	}
	holdsNow(t, c, "a")
}

func TestOpen_besideAStateNobodyCanRead(t *testing.T) {
	c := config(t, file("app", people...))
	closed(t, create(t, c))
	b := backupOf(t, c, "a")
	restore(t, c, b)
	list := filepath.Join(c.Dir, "before-1", "files")
	if err := errors.Join(os.WriteFile(filepath.Join(c.Dir, "before-1", "list"), nil, 0o600), os.Remove(list), os.Symlink("files", list)); err != nil {
		t.Fatal(err)
	}
	holdsNow(t, c, "a")
	restore(t, c, b)
	if _, err := os.Lstat(list); err != nil {
		t.Errorf("what nobody could judge is gone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(c.Dir, "before-2", "app.db")); err != nil {
		t.Errorf("the next change has not kept its files: %v", err)
	}
}

func TestBack_besideAFileOfANewerVersion(t *testing.T) {
	old := config(t, file("accounts", people...), file("app", people...))
	closed(t, create(t, old))
	b := backupOf(t, old, "a")
	restore(t, old, b) // of one file
	next := old
	next.Files = []sqlitestore.File{file("accounts", people[0], sqlitestore.Step{SQL: "create table two(x int) strict"}), file("app", people[0], sqlitestore.Step{SQL: "create table two(x int) strict"})}
	closed(t, open(t, next))
	if err := sqlitestore.Back(t.Context(), old, "before-1"); !errors.Is(err, sqlitestore.ErrNewer) {
		t.Errorf("Back() of one file alone error = %v, want %v", err, sqlitestore.ErrNewer)
	}
	holdsNow(t, next, "a")
	for _, name := range []string{"", "before-1"} { // first the update, then it
		if err := sqlitestore.Back(t.Context(), old, name); err != nil {
			t.Fatalf("Back(%q) error = %v", name, err)
		}
		holdsNow(t, old, "a")
	}
}

func TestEarlier_whatAnUpdateReplacedStaysBesideARestore(t *testing.T) {
	old := config(t, file("accounts", people...), file("app", people...))
	closed(t, create(t, old))
	next := old
	next.Files = []sqlitestore.File{file("accounts", people[0], sqlitestore.Step{SQL: "create table two(x int) strict"}), file("app", people[0], sqlitestore.Step{SQL: "create table two(x int) strict"})}
	closed(t, open(t, next))
	restore(t, next, backupOf(t, next, "a"))
	if err := sqlitestore.Restore(t.Context(), next); err != nil { // of nothing
		t.Fatal(err)
	}
	if all := earlier(t, next); len(all) != 2 || all[0].By != "restore" || all[1].By != "update" {
		t.Errorf("Earlier() = %+v, want the restore's and the update's", all)
	}
}
