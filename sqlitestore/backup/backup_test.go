package backup_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
)

const tables = `create table notes(id integer primary key autoincrement, body text not null) strict;
create table seen(id int primary key) strict;
create table doors(id int primary key, url text not null, key text) strict`

type app struct {
	c   backup.Config
	set *sqlitestore.Set
	b   *backup.Backups
}

func newApp(t *testing.T, change func(*backup.Config)) *app {
	t.Helper()
	data := t.TempDir()
	part := sqlitestore.Part{Name: "app", Steps: []sqlitestore.Step{{SQL: tables}}, NoBackup: []string{"seen"}, Secret: []string{"doors.key"}}
	store := sqlitestore.Config{Dir: filepath.Join(data, "sqlite-live"), Version: "1.2.3", Logger: slog.New(slog.DiscardHandler), Files: []sqlitestore.File{{Name: "notes", Parts: []sqlitestore.Part{part}}, {Name: "accounts", Parts: []sqlitestore.Part{part}}}}
	a := &app{c: backup.Config{Store: store, App: "notes", Dir: filepath.Join(data, "backups"), KeyID: func() string { return "key-1" }, Logger: slog.New(slog.DiscardHandler)}}
	if change != nil {
		change(&a.c)
	}
	var err error
	if a.set, err = sqlitestore.Create(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.set.Close(context.Background()) })
	a.start(t)
	return a
}

// start is what the app does at its start.
func (a *app) start(t *testing.T) {
	t.Helper()
	b, err := backup.New(t.Context(), a.c)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	a.b = b
}

func (a *app) save(t *testing.T, file, query string) {
	t.Helper()
	d, err := a.set.DB(file)
	if err == nil {
		err = d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := tx.ExecContext(ctx, query)
			return err
		})
	}
	if err != nil {
		t.Fatal(err)
	}
}

func (a *app) run(t *testing.T, why backup.Reason) []backup.Backup {
	t.Helper()
	made, err := a.b.Run(t.Context(), a.set, why, "Alice")
	if err != nil {
		t.Fatalf("Run(%s) error = %v", why, err)
	}
	return made
}

func (a *app) list(t *testing.T) []backup.Backup {
	t.Helper()
	f, err := a.b.List(t.Context())
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	return f.Backups
}

// older puts all backups back by some time, as if they had been made then.
func (a *app) older(t *testing.T, by time.Duration) {
	t.Helper()
	all := a.list(t)
	slices.Reverse(all) // so that none is put over one that has still to move
	for _, x := range all {
		p := filepath.Join(a.c.Dir, x.Name)
		then := x.Made.Add(-by)
		at := strings.LastIndex(x.Name, "-")
		to := filepath.Join(a.c.Dir, x.Name[:at+1]+then.Format("20060102T150405Z")+".db")
		b, err := os.ReadFile(p)
		if err == nil {
			b = []byte(strings.Replace(string(b), x.Made.Format(time.RFC3339), then.Format(time.RFC3339), 1))
			err = errors.Join(os.Remove(p), os.WriteFile(to, b, 0o600), os.Chtimes(to, then, then))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestRun_aBackupSaysWhatItIs(t *testing.T) {
	a := newApp(t, nil)
	a.save(t, "notes", "insert into notes(body) values('a'), ('b'); insert into seen values(1); insert into doors values(1, 'https://x', 'privateword')")
	made := a.run(t, backup.ByHand)
	if len(made) != 2 {
		t.Fatalf("made %d backups, want one of each file", len(made))
	}
	x := made[0]
	stamp := x.Made.Format("20060102T150405Z")
	if x.Name != "notes-"+stamp+".db" || made[1].Name != "notes-accounts-"+stamp+".db" || !made[1].Made.Equal(x.Made) {
		t.Errorf("names = %s, %s", x.Name, made[1].Name)
	}
	if x.File != "notes" || x.Why != backup.ByHand || x.Who != "Alice" || x.Version != "1.2.3" || x.KeyID != "key-1" || x.OtherKey || x.Fits != "" || x.Bytes == 0 {
		t.Errorf("backup = %+v", x)
	}
	if fmt.Sprint(x.Without) != "[doors.key seen]" || fmt.Sprint(x.Rows) != "map[doors:1 notes:2]" {
		t.Errorf("without %v, rows %v", x.Without, x.Rows)
	}
	if got := a.list(t); len(got) != 2 || fmt.Sprint(got[0]) != fmt.Sprint(x) {
		t.Errorf("list = %+v, want what Run returned", got)
	}
	// It comes back, and has no trace of being a backup.
	p, err := a.b.Path(t.Context(), x.Name)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.set.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := sqlitestore.Restore(t.Context(), a.c.Store, sqlitestore.Restoring{File: "notes", Backup: p}); err != nil {
		t.Fatalf("Restore() error = %v", err)
	}
	if a.set, err = sqlitestore.Open(t.Context(), a.c.Store); err != nil {
		t.Fatal(err)
	}
	if again := a.run(t, backup.ByHand); fmt.Sprint(again[0].Rows) != "map[doors:1 notes:2]" {
		t.Errorf("rows of a backup after the restore = %v", again[0].Rows)
	}
}

func TestRun_aNightWithoutAChange(t *testing.T) {
	a := newApp(t, nil)
	a.save(t, "notes", "insert into notes(body) values('a')")
	a.run(t, backup.Nightly)
	a.older(t, 24*time.Hour)
	a.save(t, "accounts", "insert into notes(body) values('b')")
	made := a.run(t, backup.Nightly)
	if len(made) != 1 || made[0].File != "accounts" {
		t.Errorf("made %+v, want one of the file that has changed", made)
	}
	for _, x := range a.list(t) {
		if x.File == "notes" && time.Since(x.Seen) > time.Hour {
			t.Errorf("the one that is still right was seen at %v", x.Seen)
		}
	}
	a.start(t) // and that is so after a start too
	if s := a.b.State(time.Now()); time.Since(s.Files["notes"].LastGood) > time.Hour {
		t.Errorf("last good = %v", s.Files["notes"].LastGood)
	}
	if made := a.run(t, backup.ByHand); len(made) != 2 {
		t.Errorf("by hand %d were made, want 2: a person has asked", len(made))
	}
	a.c.KeyID = func() string { return "key-2" }
	a.start(t)
	a.older(t, 24*time.Hour)
	if made := a.run(t, backup.Nightly); len(made) != 2 {
		t.Errorf("with a new key %d were made, want 2", len(made))
	}
	if x := a.list(t); !x[len(x)-1].OtherKey || x[0].OtherKey {
		t.Error("the list does not tell which were made with another key")
	}
}

func TestRun_oldOnesGo(t *testing.T) {
	a := newApp(t, func(c *backup.Config) {
		c.Keep = map[string]backup.Keep{"notes": {Nightly: 2, ByHand: 1, ByKey: 1}, "accounts": {}}
	})
	foreign := filepath.Join(a.c.Dir, "notes-20200101T000000Z.db")
	if err := errors.Join(os.MkdirAll(a.c.Dir, 0o700), os.WriteFile(foreign, []byte("a file of another version"), 0o600)); err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		for _, why := range []backup.Reason{backup.Nightly, backup.ByHand, backup.ByKey} {
			a.save(t, "notes", fmt.Sprintf("insert into notes(body) values('%d')", i))
			a.run(t, why)
			a.older(t, time.Hour)
		}
	}
	got := map[backup.Reason]int{}
	for _, x := range a.list(t) {
		got[x.Why]++
		if x.File != "notes" {
			t.Errorf("there is one of %s, which keeps none", x.File)
		}
	}
	if fmt.Sprint(got) != "map[by_hand:1 by_key:1 nightly:2]" {
		t.Errorf("kept = %v", got)
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Errorf("a file that is not ours: %v", err)
	}
	if s := a.b.State(time.Now().Add(99 * time.Hour)); slices.Contains(s.Conditions, backup.CondLate) {
		t.Error("late, with no hour planned")
	}
}

func TestNext(t *testing.T) {
	a := newApp(t, nil)
	paris, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		t.Skip(err)
	}
	now := time.Now().In(paris)
	noon := time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, paris)
	if got := a.b.Next(noon, 2); !got.Equal(noon) {
		t.Errorf("with no backup at all Next() = %v, want now", got)
	}
	if s := a.b.State(noon); !slices.Contains(s.Conditions, backup.CondLate) {
		t.Errorf("ten hours after it was planned: %v, want %s", s.Conditions, backup.CondLate)
	}
	a.run(t, backup.Nightly)
	made := a.list(t)[0].Made.In(paris)
	for _, tt := range []struct {
		name string
		now  time.Time
		hour int
		want time.Time
	}{
		{"the same evening", made.Add(time.Minute), made.Add(2 * time.Hour).Hour(), time.Date(made.Year(), made.Month(), made.Day(), made.Hour()+2, 0, 0, 0, paris)},
		{"a night was missed", made.Add(48 * time.Hour), 2, made.Add(48 * time.Hour)},
	} {
		if got := a.b.Next(tt.now, tt.hour); !got.Equal(tt.want) {
			t.Errorf("%s: Next() = %v, want %v", tt.name, got, tt.want)
		}
	}
	// The clocks go forward on 28 March 2027, and 02:00 is not there that night.
	a.b.Next(time.Date(2027, 3, 27, 12, 0, 0, 0, paris), 2)
	if s := a.b.State(made); len(s.Conditions) != 0 {
		t.Errorf("right after a backup: %v", s.Conditions)
	}
}

func TestRun_failures(t *testing.T) {
	share := t.TempDir()
	a := newApp(t, nil)
	if err := a.b.MoveTo(t.Context(), filepath.Join(share, "nobody")); !errors.Is(err, backup.ErrFolderGone) {
		t.Errorf("MoveTo() a folder that is not there: %v", err)
	}
	if err := a.b.MoveTo(t.Context(), filepath.Join(a.c.Store.Dir, "x")); err == nil {
		t.Error("MoveTo() took a folder in the live one")
	}
	there := filepath.Join(share, "backups")
	if err := errors.Join(os.Mkdir(there, 0o700), a.b.MoveTo(t.Context(), there)); err != nil {
		t.Fatal(err)
	}
	a.run(t, backup.Nightly)
	if es, err := os.ReadDir(there); err != nil || len(es) != 2 {
		t.Errorf("in the chosen folder: %v, %v", es, err)
	}

	// The share is gone.
	if err := os.Rename(there, there+"-off"); err != nil {
		t.Fatal(err)
	}
	a.start(t)
	start := time.Now()
	if _, err := a.b.Run(t.Context(), a.set, backup.Nightly, ""); !errors.Is(err, backup.ErrFolderGone) {
		t.Errorf("Run() error = %v, want %v", err, backup.ErrFolderGone)
	}
	if s := a.b.State(time.Now()); fmt.Sprint(s.Conditions) != "["+backup.CondFolderGone+"]" {
		t.Errorf("conditions = %v", s.Conditions)
	}
	if next := a.b.Next(time.Now(), time.Now().Hour()); next.Before(start.Add(59*time.Minute)) || next.After(time.Now().Add(time.Hour)) {
		t.Errorf("after a failure Next() = %v, want an hour later", next)
	}
	if es, err := os.ReadDir(a.c.Dir); err != nil || len(es) != 1 {
		t.Errorf("something was written elsewhere: %v, %v", es, err)
	}

	// And back again.
	if err := a.b.MoveTo(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	a.run(t, backup.Nightly)
	if s := a.b.State(time.Now()); len(s.Conditions) != 0 || len(a.list(t)) != 2 {
		t.Errorf("conditions = %v, %d backups", s.Conditions, len(a.list(t)))
	}
}

func TestRun_stoppedByAPerson(t *testing.T) {
	a := newApp(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.b.Run(ctx, a.set, backup.ByHand, ""); !errors.Is(err, context.Canceled) {
		t.Errorf("Run() error = %v, want %v", err, context.Canceled)
	}
	es, err := os.ReadDir(a.c.Dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) || len(es) != 0 {
		t.Errorf("left behind: %v, %v", es, err)
	}
}

func TestRun_oneAtATime_Concurrent(t *testing.T) {
	a := newApp(t, nil)
	a.save(t, "notes", "with recursive n(i) as (select 1 union all select i+1 from n where i < 60000) insert into notes(body) select hex(randomblob(200)) from n")
	done := make(chan error, 1)
	go func() {
		_, err := a.b.Run(context.Background(), a.set, backup.ByHand, "")
		done <- err
	}()
	for a.b.State(time.Now()).Running == nil {
		select {
		case err := <-done:
			t.Fatalf("it ended before it was seen: %v", err)
		case <-time.After(time.Millisecond):
		}
	}
	if s := a.b.State(time.Now()); s.Running == nil || s.Running.File != "notes" || s.Running.Since.IsZero() {
		t.Errorf("running = %+v", s.Running)
	}
	if _, err := a.b.Run(t.Context(), a.set, backup.ByHand, ""); !errors.Is(err, backup.ErrRunning) {
		t.Errorf("a second Run() error = %v, want %v", err, backup.ErrRunning)
	}
	if err := <-done; err != nil {
		t.Error(err)
	}
	if s := a.b.State(time.Now()); s.Running != nil || s.Files["notes"].Took == 0 {
		t.Errorf("state = %+v", s)
	}
}

func TestList_whatFits(t *testing.T) {
	a := newApp(t, nil)
	a.run(t, backup.ByHand)
	name := a.list(t)[0].Name
	older := a.c
	older.Store.Files = []sqlitestore.File{{Name: "notes", Parts: []sqlitestore.Part{{Name: "app"}}}, a.c.Store.Files[1]}
	b, err := backup.New(t.Context(), older)
	if err != nil {
		t.Fatal(err)
	}
	f, err := b.List(t.Context())
	if err != nil || f.Backups[0].Fits != backup.StoreNewer || f.Backups[1].Fits != "" {
		t.Errorf("for an older version: %+v, %v", f.Backups, err)
	}
	good, err := os.ReadFile(filepath.Join(a.c.Dir, name))
	if err == nil {
		err = os.WriteFile(filepath.Join(filepath.Dir(a.c.Dir), name), good, 0o600) // right in all but its place
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"", "..", "../" + name, "/etc/passwd", "nobody.db", "elsewhere"} {
		if _, err := a.b.Path(t.Context(), n); !errors.Is(err, backup.ErrNotOurs) {
			t.Errorf("Path(%q) error = %v, want %v", n, err, backup.ErrNotOurs)
		}
	}
	if err := a.b.Remove(t.Context(), name); err != nil || len(a.list(t)) != 1 {
		t.Errorf("after Remove(): %d, %v", len(a.list(t)), err)
	}
}

func TestNew_refuses(t *testing.T) {
	for name, change := range map[string]func(*backup.Config){
		"no name":               func(c *backup.Config) { c.App = "" },
		"a name with a slash":   func(c *backup.Config) { c.App = "a/b" },
		"a folder without root": func(c *backup.Config) { c.Dir = "backups" },
		"a file nobody has":     func(c *backup.Config) { c.Keep = map[string]backup.Keep{"nobody": {}} },
	} {
		a := newApp(t, nil)
		change(&a.c)
		if _, err := backup.New(t.Context(), a.c); err == nil {
			t.Errorf("New() took %s", name)
		}
	}
}
