package sqlitestore_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/internal/testhook"
)

// backupOf adds a row, and makes a backup that has it.
func backupOf(t *testing.T, c sqlitestore.Config, mail string, birth ...func(*testing.T, sqlitestore.Config) *sqlitestore.Set) (to string) {
	t.Helper()
	if len(birth) > 0 {
		closed(t, birth[0](t, c))
	}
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
	all, err := sqlitestore.Earlier(t.Context(), c)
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
	if got := earlier(t, c); len(got) != 3 || got[0].By != "back" || got[1].Name != all[0].Name || got[2].Name != all[1].Name {
		t.Errorf("Earlier() after it = %+v, want the state it left before the others", got)
	}
	for _, name := range []string{"before-9", "nobody", "../before-2", "before-", "before-02", "before-0", "before"} {
		if err := sqlitestore.Back(t.Context(), c, name); !errors.Is(err, sqlitestore.ErrNothingBefore) {
			t.Errorf("Back(%q) error = %v, want %v", name, err, sqlitestore.ErrNothingBefore)
		}
	}
	for range 3 { // to and fro
		if err := sqlitestore.Back(t.Context(), c, ""); err != nil {
			t.Fatal(err)
		}
	}
	holdsNow(t, c, "a", "b")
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
	if len(all) != 3 || all[0].By != "update" || all[1].By != "back" {
		t.Fatalf("Earlier() = %+v, want the update's, what going back had replaced, and the first update's", all)
	}
	if err := sqlitestore.Back(t.Context(), next, all[1].Name); err != nil {
		t.Fatal(err)
	}
	holdsNow(t, next, "weeks of work")
	if got := earlier(t, next); len(got) != 4 || got[0].By != "back" || got[1].By != "update" {
		t.Errorf("Earlier() = %+v, want what this has replaced before all others", got)
	}
}

// A page offers only what works, and asks while the app has the store open.
func TestEarlier_saysWhatFits(t *testing.T) {
	old := config(t, file("app", people...))
	closed(t, create(t, old))
	next := old
	next.Files = []sqlitestore.File{file("app", people[0], sqlitestore.Step{SQL: "create table two(x int) strict"})}
	from := backupOf(t, next, "a") // the first start of the newer version updates
	restore(t, next, from)
	s := open(t, next)
	for _, tt := range []struct {
		c                sqlitestore.Config
		restored, before error // what the restore has replaced, and the update
	}{{next, nil, sqlitestore.ErrOlder}, {old, sqlitestore.ErrNewer, nil}} {
		all := earlier(t, tt.c)
		if len(all) != 2 || !errors.Is(all[0].Fits, tt.restored) || !errors.Is(all[1].Fits, tt.before) {
			t.Fatalf("Earlier() = %+v, want %v and %v", all, tt.restored, tt.before)
		}
		for _, p := range all {
			if p.Fits != nil && sqlitestore.FileOf(p.Fits) != "app" {
				t.Errorf("FileOf(%v) = %q, want app", p.Fits, sqlitestore.FileOf(p.Fits))
			}
		}
	}
	closed(t, s)
	for _, p := range earlier(t, next) { // and it says what Back does
		if err := sqlitestore.Back(t.Context(), next, p.Name); fmt.Sprint(err) != fmt.Sprint(p.Fits) {
			t.Errorf("Back(%s) error = %v, and Fits = %v", p.Name, err, p.Fits)
		}
	}
}

// What a restore has replaced because it was damaged is no state for a page to offer.
func TestEarlier_saysWhatIsDamaged(t *testing.T) {
	c := config(t, file("app", people...))
	from := backupOf(t, c, "a", create)
	p := filepath.Join(c.Dir, "app.db")
	if err := os.WriteFile(p, []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sqlitestore.Restore(t.Context(), c, sqlitestore.Restoring{File: "app", Backup: from, WithoutToday: true}); err != nil {
		t.Fatal(err)
	}
	all := earlier(t, c)
	if len(all) != 1 || !errors.Is(all[0].Fits, sqlitestore.ErrDamaged) || sqlitestore.FileOf(all[0].Fits) != "app" {
		t.Fatalf("Earlier() = %+v, want %v of app", all, sqlitestore.ErrDamaged)
	}
	holdsNow(t, c, "a")
	if err := sqlitestore.Back(t.Context(), c, all[0].Name); err != nil {
		t.Fatalf("Back() to it error = %v", err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "broken" {
		t.Errorf("the file has %q, %v, want what a person may still rescue", b, err)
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
	if got := earlier(t, c); len(got) != 2 || !got[1].Until.Before(time.Now()) {
		t.Errorf("Earlier() = %+v, want both, since a person can go back before the next start", got)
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

// The file is gone, and its log can hold the newest saves. It is set aside with the rest.
func TestBack_asksBeforeItSetsALogAside(t *testing.T) {
	c := config(t, file("app", people...))
	closed(t, create(t, c))
	restore(t, c, backupOf(t, c, "a"))
	s := open(t, c)
	if err := add(db(t, s, "app"), "newest"); err != nil {
		t.Fatal(err)
	}
	left := copyRunning(t, c, "app.db-wal")
	if err := os.CopyFS(filepath.Join(left.Dir, "before-1"), os.DirFS(filepath.Join(c.Dir, "before-1"))); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	if err := sqlitestore.Back(t.Context(), left, ""); !errors.Is(err, sqlitestore.ErrToday) || !errors.Is(err, sqlitestore.ErrLogAlone) || sqlitestore.FileOf(err) != "app" {
		t.Fatalf("Back() error = %v, want %v and %v", err, sqlitestore.ErrToday, sqlitestore.ErrLogAlone)
	}
	if err := sqlitestore.Back(t.Context(), left, "", "app"); err != nil {
		t.Fatalf("Back() after a yes error = %v", err)
	}
	holdsNow(t, left, "a")
	if st, err := os.Stat(filepath.Join(left.Dir, "before-2", "app.db-wal")); err != nil || st.Size() == 0 {
		t.Errorf("the log is not set aside: %v", err)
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
	if err := sqlitestore.Back(t.Context(), old, "", "app"); err != nil {
		t.Fatal(err)
	}
	if !told["lib"] || told["app"] {
		t.Errorf("who can read today's file: %v, want lib alone", told)
	}
}

// A person said yes to a deletion, for the data of then. Weeks later it comes back, and has grown
// old: nobody has said yes to that.
func TestNotBack_asksAgain(t *testing.T) {
	yes := sqlitestore.Part{Name: "yes", Steps: []sqlitestore.Step{{SQL: "create table confirmed(what text primary key) strict"}}, NoBackup: []string{"confirmed"}, NotBack: []string{"confirmed"}}
	f := file("app", people...)
	f.Parts = append(f.Parts, yes)
	c := config(t, f)
	confirmed := func(when, want string) {
		t.Helper()
		s := open(t, c)
		defer closed(t, s)
		if got := ask(t, db(t, s, "app"), "select (select count(*) from confirmed) || ' ' || (select count(*) from people)"); got != want {
			t.Errorf("%s: confirmed and people = %s, want %s", when, got, want)
		}
	}
	s := create(t, c)
	if err := add(db(t, s, "app"), "a"); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	b := backupOf(t, c, "b")
	s = open(t, c)
	run(t, db(t, s, "app"), "insert into confirmed values('delete after 60 days')")
	closed(t, s)
	confirmed("before", "1 2")

	restore(t, c, b)
	c.Files[0].Parts[1].Steps = append(c.Files[0].Parts[1].Steps, sqlitestore.Step{SQL: "create table waits(what text primary key) strict"})
	confirmed("after an update of the part", "0 2")
	if err := sqlitestore.Back(t.Context(), c, "before-1"); err != nil {
		t.Fatalf("Back() error = %v", err)
	}
	confirmed("after going back", "0 2")

	s = open(t, c)
	run(t, db(t, s, "app"), "insert into confirmed values('delete after 60 days')")
	moved := copyRunning(t, c, "app.db", "app.db-wal")
	closed(t, s)
	c.Dir = moved.Dir
	if err := sqlitestore.Confirm(t.Context(), c, "app", false); err != nil {
		t.Fatalf("Confirm() error = %v", err)
	}
	confirmed("after a person has confirmed the file", "0 2")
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

// versions of an app with two files. Each has one step more, and the third brings a
// file.
func versions(t *testing.T) (one, two, three sqlitestore.Config) {
	t.Helper()
	steps := []sqlitestore.Step{people[0], {SQL: "create table two(x int) strict"}, {SQL: "create table three(x int) strict"}}
	one = config(t, file("accounts", steps[:1]...), file("app", steps[:1]...))
	two, three = one, one
	two.Files = []sqlitestore.File{file("accounts", steps[:2]...), file("app", steps[:2]...)}
	three.Files = []sqlitestore.File{file("accounts", steps...), file("app", steps...), file("chats", steps[:1]...)}
	return one, two, three
}

func TestRestore_onANewServerWithANewerVersion(t *testing.T) {
	one, _, three := versions(t)
	s := create(t, one)
	var both []sqlitestore.Restoring
	for _, n := range []string{"accounts", "app"} {
		to := filepath.Join(t.TempDir(), n)
		if err := errors.Join(add(db(t, s, n), "a"), db(t, s, n).Backup(t.Context(), to)); err != nil {
			t.Fatal(err)
		}
		both = append(both, sqlitestore.Restoring{File: n, Backup: to})
	}
	three.Dir = filepath.Join(t.TempDir(), "sqlite-live")
	for range 2 { // the second one before any start
		if err := sqlitestore.Restore(t.Context(), three, both...); err != nil {
			t.Fatal(err)
		}
	}
	s = open(t, three)
	want(t, db(t, s, "app"), "a")
	want(t, db(t, s, "chats"))
	closed(t, s)
	if err := os.Remove(filepath.Join(three.Dir, "chats.db")); err != nil {
		t.Fatal(err)
	}
	if err := why(t, three, "chats"); !errors.Is(err, sqlitestore.ErrMissing) { // and from then on it is lost, not new
		t.Errorf("error = %v, want %v", err, sqlitestore.ErrMissing)
	}
}

func TestBack_overTwoUpdates(t *testing.T) {
	one, two, three := versions(t)
	closed(t, create(t, one))
	b := backupOf(t, one, "a")
	s := open(t, one)
	if err := add(db(t, s, "app"), "a week of work"); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	restore(t, one, b) // the wrong one
	holdsNow(t, two, "a")
	holdsNow(t, three, "a")
	all := earlier(t, three)
	if len(all) != 3 || all[0].By != "update" || all[1].By != "update" || all[2].By != "restore" {
		t.Fatalf("Earlier() = %+v, want both updates' and the restore's", all)
	}
	if err := sqlitestore.Back(t.Context(), three, all[2].Name); err != nil {
		t.Fatalf("Back() over two updates error = %v", err)
	}
	holdsNow(t, three, "a", "a week of work")
	if got := earlier(t, three); len(got) != 4 || got[3].Name != all[2].Name {
		t.Errorf("Earlier() = %+v, want the state itself too, since steps have changed what came back", got)
	}
	if err := sqlitestore.Back(t.Context(), three, all[0].Name); !errors.Is(err, sqlitestore.ErrOlder) {
		t.Errorf("Back() to before an update by the version that updated: %v, want %v", err, sqlitestore.ErrOlder)
	}
	// An update that went wrong, and one the next night to repair it: the only good
	// copy is still there.
	if err := sqlitestore.Back(t.Context(), one, all[1].Name); err != nil {
		t.Fatalf("Back() to before the first update error = %v", err)
	}
	holdsNow(t, one, "a")
}

func TestBack_toWhatThisVersionCanRead(t *testing.T) {
	one, two, _ := versions(t)
	closed(t, create(t, one))
	b := backupOf(t, one, "a")
	holdsNow(t, two, "a")
	restore(t, two, b)
	// The newest state is of the newer version, and the older one runs this.
	if err := sqlitestore.Back(t.Context(), one, ""); err != nil {
		t.Fatalf("Back() error = %v", err)
	}
	holdsNow(t, one, "a")
}

func TestOpen_damageFurtherIn(t *testing.T) {
	one, two, _ := versions(t)
	s := create(t, one)
	for i := range 400 {
		if err := add(db(t, s, "app"), fmt.Sprint("a rather long address ", i)); err != nil {
			t.Fatal(err)
		}
	}
	closed(t, s)
	two.Files[1] = file("app", people[0], sqlitestore.Step{SQL: "create table two(x int) strict; update people set mail = mail || '.'"})
	p := filepath.Join(one.Dir, "app.db")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	for at := len(b) / 8192 * 4096; at < len(b); at += 4096 { // it opens all the same
		copy(b[at:], bytes.Repeat([]byte{0xff}, 100))
	}
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		s, err := sqlitestore.Open(t.Context(), two)
		if err != nil {
			t.Fatalf("Open() error = %v, want the other file at least", err)
		}
		if err := add(db(t, s, "accounts"), fmt.Sprint(time.Now().UnixNano())); err != nil {
			t.Error(err)
		}
		if _, err := s.DB("app"); !errors.Is(err, sqlitestore.ErrDamaged) {
			t.Errorf("DB() of the damaged one error = %v, want %v", err, sqlitestore.ErrDamaged)
		}
		closed(t, s)
	}
	if now, err := os.ReadFile(p); err != nil || len(now) != len(b) {
		t.Errorf("the damaged file is another one now, %v", err)
	}
}

// A machine whose clock stood still for years restores before the time is set.
func TestEarlier_clockThatWasBehind(t *testing.T) {
	c := config(t, file("app", people...))
	closed(t, create(t, c))
	b := backupOf(t, c, "a")
	live, list := filepath.Join(c.Dir, "app.db"), filepath.Join(c.Dir, "before-1", "files")
	at := func(p string, when time.Time) {
		t.Helper()
		if err := os.Chtimes(p, when, when); err != nil {
			t.Fatal(err)
		}
	}
	next, longAgo := time.Now().AddDate(1, 0, 0), time.Now().AddDate(-7, 0, 0)
	at(live, next)      // the files are of a time that the clock has still to reach
	holdsNow(t, c, "a") // and a start writes them anew
	restore(t, c, b)
	at(list, longAgo) // as that clock had it
	holdsNow(t, c, "a")
	if all := earlier(t, c); len(all) != 1 || !all[0].Until.After(time.Now().AddDate(0, 0, 29)) {
		t.Errorf("Earlier() while the clock is behind = %+v, want its days not begun", all)
	}
	// And then the clock has reached it.
	text, err := os.ReadFile(list)
	if err == nil {
		err = os.WriteFile(list, bytes.Replace(text, []byte(next.Format("2006-")), []byte(next.AddDate(-2, 0, 0).Format("2006-")), 1), 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	at(list, longAgo)
	holdsNow(t, c, "a")
	if all := earlier(t, c); len(all) != 1 || time.Since(all[0].At) > time.Minute {
		t.Errorf("Earlier() once it is right = %+v, want its days to begin now", all)
	}
}

func TestRestore_undoneLeavesNothingBeside(t *testing.T) {
	c := config(t, file("app", people...))
	closed(t, create(t, c))
	b := backupOf(t, c, "a")
	s := open(t, c)
	if err := add(db(t, s, "app"), "today"); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	c.Files[0].Parts[0].Restored = func(context.Context, *sqlitestore.Tx, *sqlitestore.Tx) error { return errors.New("no") }
	if err := sqlitestore.Restore(t.Context(), c, sqlitestore.Restoring{File: "app", Backup: b}); err == nil {
		t.Fatal("Restore() went well")
	}
	st, err := os.Stat(filepath.Join(c.Dir, "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	if n := st.Sys().(*syscall.Stat_t).Nlink; n != 1 {
		t.Errorf("the file has %d names, want its own alone", n)
	}
	if left, err := filepath.Glob(filepath.Join(c.Dir, "before-*")); err != nil || len(left) != 0 {
		t.Errorf("there is %v, %v, want the room given back", left, err)
	}
	holdsNow(t, c, "a", "today")
}

// counted waits until the file system says what the copies take: ZFS counts what was
// written some seconds later.
func counted(t *testing.T, dir string) {
	t.Helper()
	copies, err := filepath.Glob(filepath.Join(dir, "before-*", "*.db"))
	if err != nil || len(copies) == 0 {
		t.Fatalf("no copies in %s: %v", dir, err)
	}
	for end := time.Now().Add(time.Minute); ; time.Sleep(50 * time.Millisecond) {
		if !slices.ContainsFunc(copies, func(p string) bool {
			st, err := os.Stat(p)
			return err != nil || st.Sys().(*syscall.Stat_t).Blocks < 2
		}) {
			return
		}
		if time.Now().After(end) {
			t.Fatal("the file system does not say what the copies take")
		}
	}
}

func TestOpen_olderUpdatesMakeRoom(t *testing.T) {
	one, two, three := versions(t)
	four := three
	four.Files = []sqlitestore.File{file("accounts", append(three.Files[0].Parts[0].Steps, sqlitestore.Step{SQL: "create table four(x int) strict"})...), three.Files[1], three.Files[2]}
	closed(t, create(t, one))
	restore(t, one, backupOf(t, one, "a"))
	holdsNow(t, two, "a")
	holdsNow(t, three, "a")
	names := func() (all []string) {
		for _, p := range earlier(t, one) {
			all = append(all, p.Name+" "+p.By)
		}
		return all
	}
	var disk int64 // what the folders with replaced files and the free room are together
	taken := func(dir string) (n int64) {
		if err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || filepath.Dir(p) == one.Dir {
				return err
			}
			st, err := d.Info()
			if err == nil {
				n += min(st.Size(), st.Sys().(*syscall.Stat_t).Blocks*512)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	counted(t, one.Dir)
	free := func() int64 { return disk - taken(one.Dir) }
	testhook.FreeRoom.Store(&free)
	defer testhook.FreeRoom.Store(nil)
	st, err := os.Stat(filepath.Join(one.Dir, "accounts.db"))
	if err != nil {
		t.Fatal(err)
	}
	if got, all := fmt.Sprint(names()), "[before-3 update before-2 update before-1 restore]"; got != all {
		t.Fatalf("Earlier() has %s, want %s", got, all)
	}
	disk = taken(one.Dir) - 100*st.Size() // nothing that could go would help
	if _, err := sqlitestore.Open(t.Context(), four); !errors.Is(err, sqlitestore.ErrNoRoom) {
		t.Errorf("Open() error = %v, want %v", err, sqlitestore.ErrNoRoom)
	}
	if got := len(names()); got != 3 {
		t.Errorf("there are %d states, want all of them when they do not help", got)
	}
	// Half of what the older update has replaced is missing.
	disk = taken(one.Dir) + 2*st.Size() - taken(filepath.Join(one.Dir, "before-2"))/2
	holdsNow(t, four, "a")
	if got, want := fmt.Sprint(names()), "[before-4 update before-3 update before-1 restore]"; got != want {
		t.Errorf("Earlier() has %s, want the oldest update's gone and the restore's there: %s", got, want)
	}
}

// One file of two is gone, and somebody brings it or the other one back on a disk that is nearly full.
// What could make room has the last copy of the one that is gone, and a backup can still turn out to be bad.
func TestRestore_leavesTheLastCopy(t *testing.T) {
	t.Run("the other one", func(t *testing.T) { leavesTheLastCopy(t, "accounts") })
	t.Run("the one that is gone", func(t *testing.T) { leavesTheLastCopy(t, "app") })
}

func leavesTheLastCopy(t *testing.T, name string) {
	t.Helper()
	one, two, three := versions(t)
	s := create(t, one)
	b := filepath.Join(t.TempDir(), "b.db")
	if err := errors.Join(add(db(t, s, name), "a"), db(t, s, name).Backup(t.Context(), b)); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	closed(t, open(t, two))
	closed(t, open(t, three))
	last := filepath.Join(one.Dir, "before-1", "app.db")
	large := make([]byte, 1<<20)
	if _, err := rand.Read(large); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.WriteFile(last, large, 0o600), os.Remove(filepath.Join(one.Dir, "app.db"))); err != nil {
		t.Fatal(err)
	}
	counted(t, one.Dir)
	defer testhook.FreeRoom.Store(nil)
	for free := int64(4096); ; free *= 2 {
		has := func() int64 { return free }
		testhook.FreeRoom.Store(&has)
		err := sqlitestore.Restore(t.Context(), three, sqlitestore.Restoring{File: name, Backup: b})
		if _, gone := os.Stat(last); gone != nil {
			t.Fatalf("with %d bytes free the last copy has made room: %v", free, gone)
		}
		if err == nil {
			return
		}
		if !errors.Is(err, sqlitestore.ErrNoRoom) || free > 1<<30 {
			t.Fatalf("Restore() with %d bytes free error = %v", free, err)
		}
	}
}

// A file that is lost is not one that never was, even when the only other file goes
// back to a time before it.
func TestRestore_besideALostFile(t *testing.T) {
	one := config(t, file("app", people...))
	closed(t, create(t, one))
	b := backupOf(t, one, "a")
	two := one
	two.Files = []sqlitestore.File{one.Files[0], file("chats", people...)}
	s := open(t, two)
	if err := add(db(t, s, "chats"), "said"); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	if err := os.Remove(filepath.Join(two.Dir, "chats.db")); err != nil {
		t.Fatal(err)
	}
	restore(t, two, b)
	if err := why(t, two, "chats"); !errors.Is(err, sqlitestore.ErrMissing) {
		t.Errorf("error = %v, want %v", err, sqlitestore.ErrMissing)
	}
}

func TestBack_takesAFileAwayThatIsMadeAgain(t *testing.T) {
	one := config(t, file("app", people...))
	closed(t, create(t, one))
	two := one
	two.Files = []sqlitestore.File{one.Files[0], file("chats", people...)}
	other := two
	other.Dir = filepath.Join(t.TempDir(), "sqlite-live")
	s := create(t, other)
	var both []sqlitestore.Restoring
	for _, n := range []string{"app", "chats"} {
		to := filepath.Join(t.TempDir(), n)
		if err := errors.Join(add(db(t, s, n), "other"), db(t, s, n).Backup(t.Context(), to)); err != nil {
			t.Fatal(err)
		}
		both = append(both, sqlitestore.Restoring{File: n, Backup: to})
	}
	closed(t, s)
	if err := sqlitestore.Restore(t.Context(), two, both...); err != nil {
		t.Fatal(err)
	}
	if err := sqlitestore.Back(t.Context(), two, ""); err != nil {
		t.Fatal(err)
	}
	s = open(t, two)
	want(t, db(t, s, "app"))
	want(t, db(t, s, "chats"))
}

func TestBack_pastAStateThatWouldNotDo(t *testing.T) {
	one := config(t, file("accounts", people...), file("app", people...))
	closed(t, create(t, one))
	two := one
	two.Files = []sqlitestore.File{one.Files[0], file("app", people[0], sqlitestore.Step{SQL: "create table two(x int) strict"})}
	s := open(t, two)
	to := filepath.Join(t.TempDir(), "b.db")
	if err := db(t, s, "accounts").Backup(t.Context(), to); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	if err := sqlitestore.Restore(t.Context(), two, sqlitestore.Restoring{File: "accounts", Backup: to}); err != nil {
		t.Fatal(err)
	}
	// The newest state is one of accounts, which has the same form in both versions.
	if err := sqlitestore.Back(t.Context(), one, ""); err != nil {
		t.Fatalf("Back() error = %v", err)
	}
	holdsNow(t, one)
}

func TestOpen_fileThatCameBackDuringTheUpdate(t *testing.T) {
	one, two, _ := versions(t)
	closed(t, create(t, one))
	p := filepath.Join(one.Dir, "app.db")
	if err := os.Rename(p, p+".away"); err != nil {
		t.Fatal(err)
	}
	two.Files[0] = file("accounts", people[0], sqlitestore.Step{Do: func(context.Context, *sqlitestore.Tx) error { return os.Rename(p+".away", p) }})
	s := open(t, two)
	if d, err := s.DB("app"); err == nil {
		t.Errorf("DB() = %v, want none that lacks the steps", d)
	}
	closed(t, s)
	holdsNow(t, two)
}

// A file that does not open for a moment must not be updated on another day than the
// rest, or no version could go back to before.
func TestOpen_updateWaitsForAFileThatWillOpen(t *testing.T) {
	one, two, _ := versions(t)
	closed(t, create(t, one))
	shm := filepath.Join(one.Dir, "app.db-shm")
	if err := errors.Join(os.RemoveAll(shm), os.MkdirAll(filepath.Join(shm, "in the way"), 0o700)); err != nil {
		t.Fatal(err)
	}
	if s, err := sqlitestore.Open(t.Context(), two); err == nil {
		t.Errorf("Open() = %v, want an error and nothing updated", s)
	}
	if err := os.RemoveAll(shm); err != nil {
		t.Fatal(err)
	}
	holdsNow(t, one)
	holdsNow(t, two)
	if err := sqlitestore.Back(t.Context(), one, ""); err != nil {
		t.Fatal(err)
	}
	holdsNow(t, one)
}

// A store was moved while its app ran. Nobody has confirmed the one file yet.
func TestOpen_updateWaitsForConfirm(t *testing.T) {
	one, two, _ := versions(t)
	s := create(t, one)
	if err := add(db(t, s, "app"), "a"); err != nil {
		t.Fatal(err)
	}
	old := copyRunning(t, one, "accounts.db", "accounts.db-wal", "app.db", "app.db-wal")
	closed(t, s)
	two.Dir = old.Dir
	if err := sqlitestore.Confirm(t.Context(), old, "accounts", false); err != nil {
		t.Fatal(err)
	}
	if s, err := sqlitestore.Open(t.Context(), two); !errors.Is(err, sqlitestore.ErrCopied) {
		t.Errorf("Open() = %v, %v, want %v and nothing updated", s, err, sqlitestore.ErrCopied)
	}
	if err := sqlitestore.Confirm(t.Context(), two, "app", false); err != nil {
		t.Fatal(err)
	}
	holdsNow(t, two, "a")
	if err := sqlitestore.Back(t.Context(), old, ""); err != nil {
		t.Fatal(err)
	}
	holdsNow(t, old, "a")
}

// What came back is used and changed, and its state stays what it was.
func TestBack_stateStaysAsItWas(t *testing.T) {
	c := config(t, file("app", people...))
	b := backupOf(t, c, "a", create)
	s := open(t, c)
	moved := copyRunning(t, c, "app.db", "app.db-wal")
	closed(t, s)
	if err := sqlitestore.Restore(t.Context(), moved, sqlitestore.Restoring{File: "app", Backup: b, WithoutToday: true}); err != nil {
		t.Fatal(err)
	}
	state := earlier(t, moved)[0].Name
	replaced := filepath.Join(moved.Dir, state, "app.db")
	was, err := os.ReadFile(replaced)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(sqlitestore.Back(t.Context(), moved, state), sqlitestore.Confirm(t.Context(), moved, "app", false)); err != nil {
		t.Fatal(err)
	}
	s = open(t, moved)
	if err := add(db(t, s, "app"), "since then"); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	if now, err := os.ReadFile(replaced); err != nil || !bytes.Equal(now, was) {
		t.Errorf("the state has changed with the app, %v", err)
	}
}

// Somebody has moved the file away after the app was cut off. The newest saves are only
// in the log, and nothing may remove it but a person who says so.
func TestRestore_logThatIsStillThere(t *testing.T) {
	c := config(t, file("app", people...))
	b := backupOf(t, c, "a", create)
	s := open(t, c)
	if err := add(db(t, s, "app"), "only in the log"); err != nil {
		t.Fatal(err)
	}
	cut := copyRunning(t, c, "app.db-wal")
	closed(t, s)
	want := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, sqlitestore.ErrLogAlone) {
			t.Errorf("%s error = %v, want %v", what, err, sqlitestore.ErrLogAlone)
		}
		if st, err := os.Stat(filepath.Join(cut.Dir, "app.db-wal")); err != nil || st.Size() == 0 {
			t.Fatalf("after %s the log is gone: %v", what, err)
		}
	}
	_, err := sqlitestore.Open(t.Context(), cut)
	want("Open()", err)
	from := sqlitestore.Restoring{File: "app", Backup: b}
	err = sqlitestore.Restore(t.Context(), cut, from)
	if !errors.Is(err, sqlitestore.ErrToday) {
		t.Errorf("Restore() error = %v, want %v", err, sqlitestore.ErrToday)
	}
	want("Restore()", err)
	from.WithoutToday = true
	if err := sqlitestore.Restore(t.Context(), cut, from); err != nil {
		t.Fatal(err)
	}
	holdsNow(t, cut, "a")
}

// Somebody's file is gone and its log is there. They have an older copy, and put it beside the log. The
// app starts with the copy, and what only the log has is set aside.
func TestOpen_anOlderCopyBesideTheLog(t *testing.T) {
	c := config(t, file("app", people...))
	s := create(t, c)
	if err := add(db(t, s, "app"), "a"); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	older := filepath.Join(t.TempDir(), "older.db")
	cp(t, filepath.Join(c.Dir, "app.db"), older)
	s = open(t, c)
	if err := add(db(t, s, "app"), "only in the log"); err != nil {
		t.Fatal(err)
	}
	cut := copyRunning(t, c, "app.db-wal")
	closed(t, s)
	log, err := os.ReadFile(filepath.Join(cut.Dir, "app.db-wal"))
	if err != nil || len(log) == 0 {
		t.Fatal(len(log), err)
	}
	cp(t, older, filepath.Join(cut.Dir, "app.db"))
	kept := filepath.Join(cut.Dir, "before-1", "app.db-wal")
	for range 2 {
		holdsNow(t, cut, "a")
		if got, err := os.ReadFile(kept); err != nil || !bytes.Equal(got, log) {
			t.Fatalf("the log that was there is set aside with %d bytes, %v, want %d", len(got), err, len(log))
		}
	}
	if all := earlier(t, cut); len(all) != 0 {
		t.Errorf("Earlier() = %+v, want none to go back to", all)
	}
	if es, err := os.ReadDir(filepath.Dir(kept)); err != nil || len(es) != 2 {
		t.Errorf("beside the log there is %v, %v, want the list alone", es, err)
	}
	then := time.Now().Add(-31 * 24 * time.Hour)
	if err := os.Chtimes(filepath.Join(cut.Dir, "before-1", "files"), then, then); err != nil {
		t.Fatal(err)
	}
	holdsNow(t, cut, "a")
	if _, err := os.Stat(kept); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("after its time the log is still there: %v", err)
	}
}

// The log of a lost file is as it was after a restore that has failed.
func TestRestore_undoneBesideALogAlone(t *testing.T) {
	c := config(t, file("app", people...))
	b := backupOf(t, c, "a", create)
	s := open(t, c)
	if err := add(db(t, s, "app"), "only in the log"); err != nil {
		t.Fatal(err)
	}
	cut := copyRunning(t, c, "app.db-wal")
	closed(t, s)
	before, err := os.ReadFile(filepath.Join(cut.Dir, "app.db-wal"))
	if err != nil || len(before) == 0 {
		t.Fatal(len(before), err)
	}
	refused := errors.New("refused by a part")
	parts := slices.Clone(cut.Files[0].Parts)
	parts[0].Restored = func(context.Context, *sqlitestore.Tx, *sqlitestore.Tx) error { return refused }
	cut.Files = []sqlitestore.File{{Name: "app", Parts: parts}}
	if err := sqlitestore.Restore(t.Context(), cut, sqlitestore.Restoring{File: "app", Backup: b, WithoutToday: true}); !errors.Is(err, refused) {
		t.Fatalf("Restore() error = %v, want %v", err, refused)
	}
	if after, err := os.ReadFile(filepath.Join(cut.Dir, "app.db-wal")); err != nil || !bytes.Equal(after, before) {
		t.Errorf("the log has %d bytes (%v), it had %d", len(after), err, len(before))
	}
}

// There and back again, as often as a person wants, also when the log of a lost file was
// there before.
func TestBack_overALogAlone(t *testing.T) {
	c := config(t, file("app", people...), file("accounts", people...))
	b := backupOf(t, c, "a", create)
	s := open(t, c)
	other := filepath.Join(filepath.Dir(c.Dir), "accounts-backup.db")
	if err := errors.Join(add(db(t, s, "app"), "only in the log"), db(t, s, "accounts").Backup(t.Context(), other)); err != nil {
		t.Fatal(err)
	}
	cut := copyRunning(t, c, "app.db-wal")
	closed(t, s)
	cp(t, filepath.Join(c.Dir, "accounts.db"), filepath.Join(cut.Dir, "accounts.db"))
	if err := sqlitestore.Restore(t.Context(), cut, sqlitestore.Restoring{File: "app", Backup: b, WithoutToday: true}, sqlitestore.Restoring{File: "accounts", Backup: other}); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if err := sqlitestore.Back(t.Context(), cut, ""); err != nil {
			t.Fatalf("Back(), time %d: error = %v", i+1, err)
		}
	}
	if err := why(t, cut, "app"); !errors.Is(err, sqlitestore.ErrMissing) || errors.Is(err, sqlitestore.ErrLogAlone) {
		t.Errorf("after going back three times the file opens with %v, want %v", err, sqlitestore.ErrMissing)
	}
	kept, err := filepath.Glob(filepath.Join(cut.Dir, "before-*", "app.db-wal"))
	if err != nil || len(kept) == 0 {
		t.Errorf("no state has the log any more: %v, %v", kept, err)
	}
}

// Without the file that knew of it, a lost one looks like one that never was.
func TestOpen_logOfAFileNobodyKnows(t *testing.T) {
	one, two, three := versions(t)
	closed(t, create(t, two))
	log := filepath.Join(one.Dir, "chats.db-wal")
	if err := os.WriteFile(log, []byte("saves"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, err := sqlitestore.Open(t.Context(), three); !errors.Is(err, sqlitestore.ErrLogAlone) {
		t.Errorf("Open() = %v, %v, want %v", s, err, sqlitestore.ErrLogAlone)
	}
	if got, err := os.ReadFile(log); err != nil || string(got) != "saves" {
		t.Errorf("the log is %q, %v", got, err)
	}
	holdsNow(t, two) // and nothing was updated
}

// One file is restored, another is well, and the third is lost.
func TestRestore_oneOfThree(t *testing.T) {
	_, two, three := versions(t)
	closed(t, create(t, two))
	other := three
	other.Dir = filepath.Join(t.TempDir(), "sqlite-live")
	b := backupOf(t, other, "a", create)
	if err := os.Remove(filepath.Join(two.Dir, "app.db")); err != nil {
		t.Fatal(err)
	}
	restore(t, three, b)
	for range 2 {
		s := open(t, three)
		want(t, db(t, s, "accounts"))
		want(t, db(t, s, "app"), "a")
		if _, err := s.DB("chats"); !errors.Is(err, sqlitestore.ErrMissing) {
			t.Errorf("DB() of the lost one error = %v, want %v", err, sqlitestore.ErrMissing)
		}
		closed(t, s)
	}
}
