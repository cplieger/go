package backup_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/go/sqlitestore/internal/silent"
)

const tables = `create table notes(id integer primary key autoincrement, body text not null) strict;
create table seen(id int primary key) strict;
create table doors(id int primary key, url text not null, key text) strict`

// none is for a file that is not in the way.
var none = backup.Keep{Nightly: backup.None, ByHand: backup.None, ByKey: backup.None}

type app struct {
	c   backup.Config
	set *sqlitestore.Set
	b   *backup.Backups
	log bytes.Buffer
}

func newApp(t *testing.T, change func(*backup.Config)) *app {
	t.Helper()
	data := t.TempDir()
	part := sqlitestore.Part{Name: "app", Steps: []sqlitestore.Step{{SQL: tables}}, NoBackup: []string{"seen"}, Secret: []string{"doors.key"}}
	store := sqlitestore.Config{Dir: filepath.Join(data, "sqlite-live"), Version: "1.2.3", Logger: slog.New(slog.DiscardHandler), Files: []sqlitestore.File{{Name: "notes", Parts: []sqlitestore.Part{part}}, {Name: "accounts", Parts: []sqlitestore.Part{part}}}}
	a := &app{}
	a.c = backup.Config{Store: store, Open: func() *sqlitestore.Set { return a.set }, App: "notes", Dir: filepath.Join(data, "backups"), KeyID: func() string { return "key-1" }, Logger: slog.New(slog.NewTextHandler(&a.log, nil))}
	if change != nil {
		change(&a.c)
	}
	var err error
	if a.set, err = sqlitestore.Create(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if a.set != nil {
			a.set.Close(context.Background())
		}
	})
	a.start(t)
	return a
}

// start is what the app does at its start.
func (a *app) start(t *testing.T) {
	t.Helper()
	b, err := backup.New(a.c)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	a.b = b
}

// next says when the nightly one is due, with one planned for this hour.
func (a *app) next(t *testing.T) time.Time {
	t.Helper()
	now := time.Now().UTC()
	return a.b.Next(t.Context(), now, now.Hour())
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
	made, err := a.b.Run(t.Context(), why, "Alice")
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

// older puts all backups back by some time, as if they had been made then, and
// starts the app again.
func (a *app) older(t *testing.T, by time.Duration) {
	t.Helper()
	all := a.list(t)
	if by > 0 { // so that none is put over one that has still to move
		slices.Reverse(all)
	}
	const stamp = "20060102T150405Z"
	for _, x := range all {
		if x.Fits == backup.StoreDamaged {
			continue
		}
		p := filepath.Join(a.c.Dir, x.Name)
		start, end := x.Name[:strings.LastIndex(x.Name, "-")+1], x.Name[strings.LastIndex(x.Name, "-")+1:]
		at, err := time.Parse(stamp+".db", end)
		if err != nil {
			t.Fatal(err)
		}
		to := filepath.Join(a.c.Dir, start+at.Add(-by).Format(stamp)+".db")
		b, err := os.ReadFile(p)
		if err == nil {
			text := string(b)
			for _, at := range slices.Compact([]time.Time{x.Made, x.Since}) {
				text = strings.ReplaceAll(text, at.Format(time.RFC3339), at.Add(-by).Format(time.RFC3339))
			}
			err = errors.Join(os.Remove(p), os.WriteFile(to, []byte(text), 0o600))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	a.start(t)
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
	if err := a.set.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := a.b.Restore(t.Context(), backup.Choice{Names: []string{x.Name, made[1].Name}}); err != nil {
		t.Fatalf("Restore() error = %v", err)
	}
	var err error
	if a.set, err = sqlitestore.Open(t.Context(), a.c.Store); err != nil {
		t.Fatal(err)
	}
	if again := a.run(t, backup.ByHand); fmt.Sprint(again[0].Rows) != "map[doors:1 notes:2]" {
		t.Errorf("rows of a backup after the restore = %v", again[0].Rows)
	}
}

func TestRun_nightsWithoutAChange(t *testing.T) {
	a := newApp(t, nil)
	a.save(t, "notes", "insert into notes(body) values('a')")
	first := a.run(t, backup.Nightly)[0].Made
	for range 3 {
		a.older(t, 24*time.Hour)
		first = first.Add(-24 * time.Hour)
		a.save(t, "accounts", "insert into notes(body) values('b')")
		if made := a.run(t, backup.Nightly); len(made) != 2 {
			t.Fatalf("made %d, want 2", len(made))
		}
	}
	var got []string
	for _, x := range a.list(t) {
		if x.File == "notes" {
			got = append(got, x.Name)
			if !x.Since.Equal(first) || time.Since(x.Made) > time.Hour {
				t.Errorf("made %v, unchanged since %v, want tonight and %v", x.Made, x.Since, first)
			}
		}
	}
	if len(got) != 1 || len(a.list(t)) != 5 {
		t.Errorf("of the file that has not changed there are %v, of %d in all", got, len(a.list(t)))
	}
	// A person who asks gets one of their own, and the night keeps its own.
	a.run(t, backup.ByHand)
	if n := len(a.list(t)); n != 7 {
		t.Errorf("after one by hand there are %d, want 7", n)
	}
	a.c.KeyID = func() string { return "key-2" }
	a.older(t, 24*time.Hour)
	a.run(t, backup.Nightly)
	all := a.list(t)
	if x := all[len(all)-1]; !x.OtherKey || all[0].OtherKey || len(all) != 9 {
		t.Errorf("with a new key there are %d, want 9 with the old ones named", len(all))
	}
}

// A newest backup that is broken does not count as good for another night.
func TestRun_brokenNewest(t *testing.T) {
	a := newApp(t, nil)
	a.run(t, backup.Nightly)
	a.older(t, 24*time.Hour)
	for _, x := range a.list(t) {
		f, err := os.OpenFile(filepath.Join(a.c.Dir, x.Name), os.O_RDWR, 0)
		if err == nil {
			_, err = f.WriteAt(make([]byte, 4096), 20480)
			err = errors.Join(err, f.Close())
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	var names []string
	for _, x := range a.run(t, backup.Nightly) {
		names = append(names, x.Name)
	}
	if err := a.set.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := a.b.Restore(t.Context(), backup.Choice{Names: names}); err != nil {
		t.Errorf("tonight's backups do not come back: %v", err)
	}
}

func TestRun_oldOnesGo(t *testing.T) {
	a := newApp(t, func(c *backup.Config) {
		c.Keep = map[string]backup.Keep{"notes": {Nightly: 2, ByHand: 1, ByKey: 1}, "accounts": none}
	})
	foreign := filepath.Join(a.c.Dir, "notes-20200101T000000Z.db")
	empty := filepath.Join(a.c.Dir, "notes-20200102T000000Z.db")
	if err := errors.Join(os.MkdirAll(a.c.Dir, 0o700), os.WriteFile(foreign, []byte("a file of another version"), 0o600), os.WriteFile(empty, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		for _, why := range []backup.Reason{backup.Nightly, backup.ByHand, backup.ByKey} {
			a.save(t, "notes", fmt.Sprintf("insert into notes(body) values('%d')", i))
			a.run(t, why)
			a.older(t, 9*time.Hour) // each night on a day of its own
		}
	}
	var got []string
	for _, x := range a.list(t) {
		got = append(got, fmt.Sprintf("%s:%d:%s", x.Why, x.Rows["notes"], x.Fits))
	}
	// The newest of each kind: 12 rows by a key, 11 by hand, 10 and 7 in the night.
	if want := "[by_key:12: by_hand:11: nightly:10: nightly:7: :0:store_damaged]"; fmt.Sprint(got) != want {
		t.Errorf("kept = %v, want %s", got, want)
	}
	for _, p := range []string{foreign, empty} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("a file that a run may not remove: %v", err)
		}
	}
	if _, err := a.b.Run(t.Context(), "strange", ""); !errors.Is(err, backup.ErrNotKept) {
		t.Errorf("Run() for no known reason: error = %v, want %v", err, backup.ErrNotKept)
	}
}

// The command on the server makes backups by hand and removes none. The app makes none by hand,
// and its night removes those beyond the number, with the nightly backups switched off too.
func TestRun_aNightRemovesWhatTheCommandHasMade(t *testing.T) {
	for name, nightly := range map[string]int{"nightly backups": 2, "none in the night": backup.None} {
		t.Run(name, func(t *testing.T) {
			keep := false
			a := newApp(t, func(c *backup.Config) {
				c.Keep = map[string]backup.Keep{"notes": {Nightly: nightly, ByHand: 2, ByKey: backup.None}, "accounts": none}
				c.KeepAll = func() bool { return keep }
			})
			c := a.c
			c.KeepAll = func() bool { return true }
			command, err := backup.New(c)
			if err != nil {
				t.Fatal(err)
			}
			for range 4 {
				if _, err := command.Run(t.Context(), backup.ByHand, ""); err != nil {
					t.Fatal(err)
				}
			}
			var all []string
			for _, x := range a.list(t) {
				all = append(all, x.Name)
			}
			night := func(want []string) {
				t.Helper()
				if _, err := a.b.Run(t.Context(), backup.Nightly, ""); err != nil {
					t.Fatal(err)
				}
				var got []string
				for _, x := range a.list(t) {
					if x.Why == backup.ByHand {
						got = append(got, x.Name)
					}
				}
				if !slices.Equal(got, want) {
					t.Errorf("a night has left %v by hand, want %v", got, want)
				}
			}
			keep = true
			night(all)
			keep = false
			night(all) // for a day more
			a.start(t) // without a look nothing was written down
			night(all[:2])
			night(all[:2])
		})
	}
}

// Somebody wants no more backups by hand and switches them off. Those that are there stay until
// they remove them: no night may read that as "keep none".
func TestRun_aNightLeavesAKindThatIsSwitchedOff(t *testing.T) {
	a := newApp(t, func(c *backup.Config) {
		c.Keep = map[string]backup.Keep{"notes": {ByHand: 3}, "accounts": none}
	})
	for range 3 {
		a.run(t, backup.ByHand)
	}
	if err := a.b.SetKeep(map[string]backup.Keep{"notes": {Nightly: 1, ByHand: backup.None, ByKey: backup.None}, "accounts": none}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		a.run(t, backup.Nightly)
	}
	n := 0
	for _, x := range a.list(t) {
		if x.Why == backup.ByHand {
			n++
		}
	}
	if n != 3 {
		t.Errorf("%d backups by hand are left, want all 3", n)
	}
}

// Nobody can sign in, so nobody could take a low number back. All backups stay until they can.
func TestRun_keepsAllWhileNobodyCanComeIn(t *testing.T) {
	locked := true
	a := newApp(t, func(c *backup.Config) {
		c.Keep = map[string]backup.Keep{"notes": {ByHand: 1}, "accounts": {ByHand: backup.None}}
		c.KeepAll = func() bool { return locked }
	})
	count := func() int {
		t.Helper()
		f, err := a.b.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return len(f.Backups)
	}
	for range 3 {
		a.run(t, backup.ByHand)
	}
	if n := count(); n != 3 {
		t.Errorf("%d backups are left, want all 3", n)
	}
	locked = false
	a.run(t, backup.ByHand)
	if n := count(); n != 4 {
		t.Errorf("%d backups are left right after somebody can sign in again, want all 4", n)
	}
}

func TestRun_twoStoresInOneFolder(t *testing.T) {
	one := func(c *backup.Config) { c.Keep = map[string]backup.Keep{"notes": {Nightly: 1}, "accounts": none} }
	a, b := newApp(t, one), newApp(t, one)
	b.c.Dir = a.c.Dir
	b.start(t)
	a.save(t, "notes", "insert into notes(body) values('a')")
	for range 3 { // in the same second, as nights begin
		a.run(t, backup.Nightly)
		b.run(t, backup.Nightly)
	}
	got := map[string]int64{}
	for _, x := range a.list(t) {
		got[x.Store] += 1 + x.Rows["notes"]
	}
	if len(got) != 2 || len(a.list(t)) != 2 {
		t.Errorf("%d stores in %d backups, want one of each", len(got), len(a.list(t)))
	}
	// One was switched off for a night: the other's backup is not its own.
	b.older(t, 24*time.Hour)
	a.start(t)
	a.run(t, backup.Nightly)
	b.start(t)
	if next := b.next(t); next.After(time.Now()) {
		t.Errorf("after a missed night Next() = %v, want now", next)
	}
}

func TestRun_aClockThatWasAhead(t *testing.T) {
	a := newApp(t, func(c *backup.Config) {
		c.Keep = map[string]backup.Keep{"notes": {Nightly: 2}, "accounts": none}
	})
	for range 2 {
		a.save(t, "notes", "insert into notes(body) values('ahead')")
		a.run(t, backup.Nightly)
		a.older(t, -30*24*time.Hour)
	}
	if next := a.next(t); next.After(time.Now()) {
		t.Errorf("Next() = %v, want now", next)
	}
	for range 2 {
		a.save(t, "notes", "insert into notes(body) values('right')")
		a.run(t, backup.Nightly)
		a.older(t, 24*time.Hour)
	}
	for _, x := range a.list(t) {
		if x.Made.After(time.Now()) {
			t.Errorf("one from the future has pushed out a right one: %v", x.Made)
		}
	}
}

func TestRun_oneFileFails(t *testing.T) {
	a := newApp(t, nil)
	a.run(t, backup.Nightly)
	a.older(t, 24*time.Hour)
	if err := a.set.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.c.Store.Dir, "notes.db"), []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	var err error
	if a.set, err = sqlitestore.Open(t.Context(), a.c.Store); err != nil {
		t.Fatal(err)
	}
	made := 0
	for range 3 { // again and again
		a.save(t, "accounts", "insert into notes(body) values('a')")
		a.next(t)
		x, err := a.b.Run(t.Context(), backup.Nightly, "")
		if !errors.Is(err, sqlitestore.ErrDamaged) {
			t.Errorf("Run() error = %v, want %v", err, sqlitestore.ErrDamaged)
		}
		made += len(x)
	}
	if made != 1 {
		t.Errorf("the other file was saved %d times in one night, want once", made)
	}
	if s := a.b.State(time.Now()); fmt.Sprint(codes(t, s.Conditions)) != "["+backup.CondFailed+"]" {
		t.Errorf("conditions = %v", s.Conditions)
	}
}

func TestNext(t *testing.T) {
	paris, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		t.Skip(err)
	}
	a := newApp(t, nil)
	next := func(now time.Time, hour int) time.Time { return a.b.Next(t.Context(), now, hour) }
	now := time.Now().In(paris)
	if got := next(now, 2); !got.Equal(now) {
		t.Errorf("with no backup at all Next() = %v, want now", got)
	}
	if s := a.b.State(now); len(s.Conditions) != 0 {
		t.Errorf("right after the first start: %v", s.Conditions)
	}
	for _, later := range []time.Duration{3 * time.Hour, 25 * time.Hour, 49 * time.Hour} { // it does not come and go
		if s := a.b.State(now.Add(later)); fmt.Sprint(codes(t, s.Conditions)) != "["+backup.CondLate+"]" {
			t.Errorf("%v later and still none: %v, want %s", later, s.Conditions, backup.CondLate)
		}
	}
	// One by hand is no reason to leave the night out.
	a.run(t, backup.ByHand)
	if got := next(now, 2); !got.Equal(now) {
		t.Errorf("after one by hand Next() = %v, want now", got)
	}
	made := a.run(t, backup.Nightly)[0].Made.In(paris)
	day := func(d, hour int) time.Time {
		return time.Date(made.Year(), made.Month(), made.Day()+d, hour, 0, 0, 0, paris)
	}
	if got := next(made.Add(time.Second), made.Hour()); !got.Equal(day(1, made.Hour())) {
		t.Errorf("right after it Next() = %v, want tomorrow", got)
	}
	if got, now := next(day(2, 12), 2), day(2, 12); !got.Equal(now) {
		t.Errorf("a night was missed: Next() = %v, want %v", got, now)
	}
	if s := a.b.State(made.Add(time.Minute)); len(s.Conditions) != 0 {
		t.Errorf("right after a backup: %v", s.Conditions)
	}
}

// After a loss a person chooses from the backups that are left. Those of the empty store would
// stand on top of them.
func TestRun_noNightBeforeTheChoiceAfterALoss(t *testing.T) {
	a := newApp(t, nil)
	if err := errors.Join(a.set.Close(t.Context()), os.RemoveAll(a.c.Store.Dir)); err != nil {
		t.Fatal(err)
	}
	a.c.Store.Signs = []string{filepath.Join(filepath.Dir(a.c.Store.Dir), "notes.key")}
	if err := os.WriteFile(a.c.Store.Signs[0], []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var err error
	if a.set, err = sqlitestore.CreateAnew(t.Context(), a.c.Store); err != nil {
		t.Fatal(err)
	}
	a.start(t)
	a.b.Next(t.Context(), time.Now(), 3)
	if made := a.run(t, backup.Nightly); len(made) != 0 {
		t.Errorf("a night has made %v before anybody has chosen", made)
	}
	if _, err := a.b.Run(t.Context(), backup.ByHand, ""); !errors.Is(err, sqlitestore.ErrLost) {
		t.Errorf("Run() by hand before the choice error = %v, want %v", err, sqlitestore.ErrLost)
	}
	if s := a.b.State(time.Now().Add(72 * time.Hour)); len(s.Conditions) != 0 {
		t.Errorf("three days later the backups say %v, want nothing", s.Conditions)
	}
	if err := a.set.StartFresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if made := a.run(t, backup.Nightly); len(made) != 2 {
		t.Errorf("a night has made %v after the choice, want one of each file", made)
	}
}

func TestNights_threeDays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newApp(t, func(c *backup.Config) { c.Keep = map[string]backup.Keep{"accounts": none} })
		ctx, stop := context.WithCancel(t.Context())
		var hour atomic.Int64
		var zone atomic.Pointer[time.Location]
		hour.Store(2)
		done := make(chan struct{})
		go func() {
			defer close(done)
			a.b.Nights(ctx, func() (int, *time.Location) { return int(hour.Load()), zone.Load() })
		}()
		made := func(want ...string) {
			t.Helper()
			var got []string
			for _, x := range a.list(t) {
				got = append(got, x.Made.In(time.Local).Format("02 15:04"))
			}
			if !slices.Equal(got, want) {
				t.Errorf("at %s there are %q, want %q", time.Now().Format("02 15:04"), got, want)
			}
		}
		until := func(day, h, m int) { time.Sleep(time.Until(time.Date(2000, 2, day, h, m, 0, 0, time.Local))) }
		change := func() {
			a.save(t, "notes", "insert into notes(body) values('more')")
		}
		stop() // begin anew on a day of our own
		<-done
		until(1, 12, 0)
		ctx, stop = context.WithCancel(t.Context())
		done = make(chan struct{})
		go func() {
			defer close(done)
			a.b.Nights(ctx, func() (int, *time.Location) { return int(hour.Load()), zone.Load() })
		}()
		change()
		until(1, 12, 1)
		made("01 12:00") // the night that was missed
		change()
		until(2, 2, 30)
		made("02 02:00", "01 12:00")
		change()
		hour.Store(5)
		until(3, 2, 30)
		made("02 05:00", "01 12:00") // a day has one night, whatever its hour
		until(3, 5, 30)
		made("03 05:00", "01 12:00") // nothing has changed since the night before
		change()
		_, off := time.Date(2000, 2, 3, 0, 0, 0, 0, time.Local).Zone()
		zone.Store(time.FixedZone("nine hours ahead", off+9*60*60))
		until(3, 19, 30)
		made("03 05:00", "01 12:00")
		until(3, 20, 30) // five in the morning there
		want := []string{"03 20:00", "03 05:00", "01 12:00"}
		if at := func(h int) time.Time { return time.Date(2000, 2, 3, h, 0, 0, 0, time.Local).UTC() }; at(5).Day() == at(20).Day() {
			want = slices.Delete(want, 1, 2)
		}
		made(want...)
		stop()
		<-done
	})
}

// A disk has changed some bytes of an index. The app has to say so, also when it makes no
// backup in the night.
func TestRun_theNightChecksTheLiveFile(t *testing.T) {
	for name, keep := range map[string]map[string]backup.Keep{"every night": nil, "never": {"notes": none, "accounts": none}} {
		t.Run(name, func(t *testing.T) {
			a := newApp(t, func(c *backup.Config) { c.Keep = keep })
			a.save(t, "notes", "with recursive n(i) as (select 1 union all select i + 1 from n where i < 2000) insert into doors(id, url) select i * 1000000007, 'x' from n")
			if err := a.set.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			a.set = nil
			p := filepath.Join(a.c.Store.Dir, "notes.db")
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			const page, leafOfAnIndex = 4096, 0x0a
			for at := page; at < len(b); at += page {
				if b[at] == leafOfAnIndex { // a small one is empty in the middle, such as the store's own
					copy(b[at+page/2:], "zzzzzzzz")
				}
			}
			if err := os.WriteFile(p, b, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := a.restart(t); err != nil {
				t.Fatal(err)
			}
			_, err = a.b.Run(t.Context(), backup.Nightly, "")
			if errors.Is(err, sqlitestore.ErrDamaged) != (keep == nil) {
				t.Errorf("Run() error = %v", err)
			}
			for file, want := range map[string]bool{"notes": true, "accounts": false} {
				d, err := a.set.DB(file)
				if err != nil {
					t.Fatal(err)
				}
				s, err := d.State(t.Context())
				if got := slices.ContainsFunc(s.Conditions, func(c health.Condition) bool { return c.Code == sqlitestore.CondDamaged }); err != nil || got != want {
					t.Errorf("%s is damaged: %t, %v, want %t", file, got, err, want)
				}
			}
		})
	}
}

// The nightly backups are off, and the store is away for a moment in the night.
func TestNext_whatCouldNotBeChecked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newApp(t, func(c *backup.Config) { c.Keep = map[string]backup.Keep{"notes": none, "accounts": none} })
		until := func(h, m int) { time.Sleep(time.Until(time.Date(2000, 3, 1, h, m, 0, 0, time.Local))) }
		until(2, 0)
		set := a.set
		a.set = nil
		a.next(t)
		if _, err := a.b.Run(t.Context(), backup.Nightly, ""); err != nil {
			t.Fatal(err)
		}
		a.set = set
		if at := a.b.Next(t.Context(), time.Now(), 2).In(time.Local); at.Format("02 15:04") != "01 02:15" {
			t.Errorf("the check is due again at %v, want a quarter of an hour later", at)
		}
		until(2, 15)
		if _, err := a.b.Run(t.Context(), backup.Nightly, ""); err != nil {
			t.Fatal(err)
		}
		if at := a.b.Next(t.Context(), time.Now(), 2).In(time.Local); at.Format("02 15:04") != "02 02:00" {
			t.Errorf("after the check the next one is due at %v, want the next night", at)
		}
	})
}

// Somebody who may set the hour spoils the data, and moves the hour on and on.
func TestNights_theHourPushesOutNoOther(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newApp(t, func(c *backup.Config) { c.Keep = map[string]backup.Keep{"accounts": none} })
		until := func(day, h int) { time.Sleep(time.Until(time.Date(2000, 3, day, h, 0, 0, 0, time.Local))) }
		night := func(day, hour int) {
			t.Helper()
			until(day, hour)
			a.save(t, "notes", "insert into notes(body) values('more')")
			if at := a.b.Next(t.Context(), time.Now(), hour); at.After(time.Now()) {
				t.Fatalf("on day %d at %d the backup is due at %v", day, hour, at)
			}
			if _, err := a.b.Run(t.Context(), backup.Nightly, ""); err != nil {
				t.Fatal(err)
			}
		}
		for day := 1; day <= 7; day++ {
			night(day, 2)
		}
		for hour := 3; hour <= 12; hour++ {
			night(7, hour)
		}
		for n := range 10 { // each hour in a time zone where a day has just begun
			time.Sleep(time.Hour)
			a.save(t, "notes", "insert into notes(body) values('more')")
			now := time.Now().UTC()
			there := now.In(time.FixedZone("", -now.Hour()*60*60))
			if at := a.b.Next(t.Context(), there, 0); at.After(there) {
				t.Fatalf("in time zone %d the backup is due at %v", n, at)
			}
			if _, err := a.b.Run(t.Context(), backup.Nightly, ""); err != nil {
				t.Fatal(err)
			}
		}
		got := map[string]bool{}
		for _, x := range a.list(t) {
			got[x.Made.In(time.Local).Format("02 15:04")] = true
		}
		for _, want := range []string{"06 02:00", "05 02:00", "04 02:00", "03 02:00"} { // two more dates have begun at most
			if !got[want] {
				t.Errorf("the backup of %s is gone, there are %v", want, slices.Sorted(maps.Keys(got)))
			}
		}
	})
}

// The app ends while the share is silent: at the look for what is due, or in a run.
func TestNights_silentShare(t *testing.T) {
	there := t.TempDir()
	a := newApp(t, nil)
	if err := a.b.MoveTo(t.Context(), there); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(there, ".backups-of-notes")
	// Nobody writes into this pipe, so opening it ends for nobody.
	if err := errors.Join(os.Remove(marker), syscall.Mkfifo(marker, 0o600)); err != nil {
		t.Fatal(err)
	}
	defer func(d time.Duration) { silent.Grace = d }(silent.Grace)
	silent.Grace = 50 * time.Millisecond
	for name, do := range map[string]func(context.Context) error{
		"Nights": func(ctx context.Context) error {
			a.b.Nights(ctx, func() (int, *time.Location) { return 2, nil })
			return ctx.Err()
		},
		"Run": func(ctx context.Context) error { _, err := a.b.Run(ctx, backup.ByHand, "Ann"); return err },
	} {
		ctx, stop := context.WithTimeout(t.Context(), 100*time.Millisecond)
		ended := make(chan error, 1)
		go func() { ended <- do(ctx) }()
		select {
		case err := <-ended:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s ended with %v, want %v", name, err, context.DeadlineExceeded)
			}
		case <-time.After(10 * time.Second):
			t.Errorf("%s still waits for the share", name)
		}
		stop()
	}
	if f, err := os.OpenFile(marker, os.O_RDWR, 0); err == nil { // whoever still waits goes on
		defer f.Close()
	}
}

// The share is silent when the app starts, and answers again a while later.
func TestNights_silentFromTheStart(t *testing.T) {
	there := t.TempDir()
	a := newApp(t, nil)
	if err := a.b.MoveTo(t.Context(), there); err != nil {
		t.Fatal(err)
	}
	a.start(t)
	marker := filepath.Join(there, ".backups-of-notes")
	word, err := os.ReadFile(marker)
	if err := errors.Join(err, os.Remove(marker), syscall.Mkfifo(marker, 0o600)); err != nil {
		t.Fatal(err)
	}
	defer func(d time.Duration) { silent.Look = d }(silent.Look)
	silent.Look = 50 * time.Millisecond

	now := time.Now().UTC()
	if got := a.b.Next(t.Context(), now, now.Hour()); !got.Equal(now) {
		t.Errorf("Next() = %v, want now", got)
	}
	if _, err := a.b.Run(t.Context(), backup.Nightly, ""); !errors.Is(err, backup.ErrFolderGone) || !errors.Is(err, sqlitestore.ErrSilent) {
		t.Errorf("Run() error = %v, want %v and %v", err, backup.ErrFolderGone, sqlitestore.ErrSilent)
	}
	if s := a.b.State(time.Now()); fmt.Sprint(codes(t, s.Conditions)) != "["+backup.CondFolderGone+"]" {
		t.Errorf("conditions = %v, want %s", s.Conditions, backup.CondFolderGone)
	}
	if got := a.b.Next(t.Context(), now, now.Hour()); got.Sub(now) < 14*time.Minute || got.Sub(now) > 16*time.Minute {
		t.Errorf("after a failed night Next() is %v later, want a quarter of an hour", got.Sub(now))
	}

	// One look alone waits there, and it goes on when the share answers.
	if err := os.WriteFile(marker, word, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Remove(marker), os.WriteFile(marker, word, 0o600)); err != nil {
		t.Fatal(err)
	}
	silent.Look = time.Minute
	a.run(t, backup.Nightly)
	if s := a.b.State(time.Now()); len(s.Conditions) != 0 || len(a.list(t)) != 2 {
		t.Errorf("with the share again: %v and %d backups, want none and 2", s.Conditions, len(a.list(t)))
	}
}

// Whoever chooses another folder does not wait for the silent one.
func TestMoveTo_awayFromASilentShare(t *testing.T) {
	there := t.TempDir()
	a := newApp(t, nil)
	if err := a.b.MoveTo(t.Context(), there); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(there, ".backups-of-notes")
	if err := errors.Join(os.Remove(marker), syscall.Mkfifo(marker, 0o600)); err != nil {
		t.Fatal(err)
	}
	defer func(d time.Duration) { silent.Look = d }(silent.Look)
	silent.Look = 50 * time.Millisecond
	if f, err := a.b.List(t.Context()); !errors.Is(err, backup.ErrFolderGone) || f.Dir != there {
		t.Errorf("List() = %q, %v, want the folder by its name and %v", f.Dir, err, backup.ErrFolderGone)
	}
	// One look still waits there, and ends as a failure after the person has moved on.
	silent.Look = 2 * time.Second
	late := make(chan struct{})
	go func() {
		defer close(late)
		now := time.Now().UTC()
		a.b.Next(t.Context(), now, now.Hour())
	}()
	time.Sleep(100 * time.Millisecond)
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	if err := a.b.MoveTo(ctx, ""); err != nil {
		t.Errorf("MoveTo() error = %v", err)
	}
	a.run(t, backup.ByHand)
	<-late
	if s := a.b.State(time.Now()); len(s.Conditions) != 0 || s.Files["notes"].LastGood.IsZero() {
		t.Errorf("the look into the old folder has written over the new one: %+v", s)
	}
	if f, err := os.OpenFile(marker, os.O_RDWR, 0); err == nil { // whoever still waits goes on
		defer f.Close()
	}
}

func TestNext_whenTheClocksChange(t *testing.T) {
	paris, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		t.Skip(err)
	}
	synctest.Test(t, func(t *testing.T) {
		a := newApp(t, nil)
		for _, tt := range []struct {
			now  time.Time
			want []string // either is right
		}{
			{time.Date(2027, 3, 27, 12, 0, 0, 0, paris), []string{"2027-03-28T01:00:00+01:00", "2027-03-28T03:00:00+02:00"}},  // 02:00 is not there that night
			{time.Date(2027, 10, 30, 12, 0, 0, 0, paris), []string{"2027-10-31T02:00:00+02:00", "2027-10-31T02:00:00+01:00"}}, // it is there twice
		} {
			time.Sleep(time.Until(tt.now))
			a.run(t, backup.Nightly)
			if got := a.b.Next(t.Context(), tt.now, 2).Format(time.RFC3339); !slices.Contains(tt.want, got) {
				t.Errorf("Next(%v) = %s, want one of %v", tt.now, got, tt.want)
			}
		}
	})
}

// A person has switched the nightly backups off. The room of what was deleted comes back
// at night all the same.
func TestSetKeep_switchedOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newApp(t, nil)
		at := func(day, h int) time.Time { return time.Date(2001, 5, day, h, 0, 0, 0, time.UTC) }
		time.Sleep(time.Until(at(1, 12)))
		if err := a.b.SetKeep(map[string]backup.Keep{"notes": {Nightly: backup.None}, "accounts": {Nightly: backup.None}}); err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			a.b.Nights(ctx, func() (int, *time.Location) { return at(1, 2).Local().Hour(), nil })
		}()
		before := len(a.list(t))
		time.Sleep(time.Until(at(3, 12)))
		if n := len(a.list(t)); n != before {
			t.Errorf("%d backups after two nights without, want the %d there were", n, before)
		}
		if s := a.b.State(time.Now()); len(s.Conditions) != 0 {
			t.Errorf("conditions = %v, want none", s.Conditions)
		}
		if made := a.run(t, backup.ByHand); len(made) != 2 {
			t.Errorf("by hand there are %d, want 2", len(made))
		}
		if err := a.b.SetKeep(nil); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Until(at(3, 14)))
		if n := len(a.list(t)); n != before+4 {
			t.Errorf("%d backups after it was switched on again, want %d", n, before+4)
		}
		stop()
		<-done

		if err := a.b.SetKeep(map[string]backup.Keep{"notes": none, "accounts": none}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Until(at(4, 12)))
		now, hour := time.Now().UTC(), 2
		if got := a.b.Next(t.Context(), now, hour); !got.Equal(now) {
			t.Errorf("nobody has looked for room that night: Next() = %v, want now", got)
		}
		if made, err := a.b.Run(t.Context(), backup.Nightly, ""); err != nil || len(made) != 0 {
			t.Errorf("Run() = %v, %v, want none", made, err)
		}
		if got := a.b.Next(t.Context(), now, hour); !got.Equal(at(5, 2)) {
			t.Errorf("after that Next() = %v, want %v", got, at(5, 2))
		}
	})
}

// An app closes its store and opens it again while the night's backup runs.
func TestRun_endedByAClose(t *testing.T) {
	a := newApp(t, func(c *backup.Config) { c.Keep = map[string]backup.Keep{"accounts": none} })
	a.save(t, "notes", "with recursive n(i) as (select 1 union all select i+1 from n where i < 60) insert into notes(body) select printf('%.*c', 1000000, 'x') from n")
	set, ended := a.set, make(chan error, 1)
	go func() {
		_, err := a.b.Run(t.Context(), backup.Nightly, "")
		ended <- err
	}()
	for a.b.State(time.Now()).Running == nil {
		time.Sleep(time.Millisecond)
	}
	if err := set.Close(t.Context()); err != nil {
		t.Fatalf("Close() beside a backup error = %v", err)
	}
	if err := <-ended; !errors.Is(err, sqlitestore.ErrClosed) {
		t.Fatalf("Run() error = %v, want %v", err, sqlitestore.ErrClosed)
	}
	if !strings.Contains(a.log.String(), "backup.ended_by_close file=notes") {
		t.Errorf("nothing says so:\n%s", a.log.String())
	}
	if left, err := os.ReadDir(a.c.Dir); err != nil || len(left) != 0 {
		t.Errorf("it has left %v, %v", left, err)
	}
	var err error
	if a.set, err = sqlitestore.Open(t.Context(), a.c.Store); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if at := a.b.Next(t.Context(), now, now.Hour()); at.After(now.Add(time.Hour)) {
		t.Errorf("the next try is at %v, want one within the hour", at)
	}
	if made := a.run(t, backup.Nightly); len(made) != 1 {
		t.Errorf("the night was made up for with %d backups, want 1", len(made))
	}
}

// Nobody can be late with what was switched on a minute ago.
func TestSetKeep_onAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newApp(t, nil)
		off := map[string]backup.Keep{"notes": none, "accounts": none}
		a.next(t)
		if err := a.b.SetKeep(off); err != nil {
			t.Fatal(err)
		}
		time.Sleep(72 * time.Hour)
		if err := a.b.SetKeep(map[string]backup.Keep{"accounts": none}); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		if s := a.b.State(now.Add(time.Hour)); len(s.Conditions) != 0 {
			t.Errorf("an hour after they were switched on: %v, want none", s.Conditions)
		}
		if s := a.b.State(now.Add(3 * time.Hour)); fmt.Sprint(codes(t, s.Conditions)) != "["+backup.CondLate+"]" {
			t.Errorf("three hours after it and still none: %v, want %s", s.Conditions, backup.CondLate)
		}
	})
}

// Switching the backups off while one is made must not take the others away.
func TestSetKeep_duringARun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var a *app
		off := false
		a = newApp(t, func(c *backup.Config) {
			c.Keep = map[string]backup.Keep{"accounts": none}
			c.Before = func(context.Context) error {
				if !off {
					return nil
				}
				return a.b.SetKeep(map[string]backup.Keep{"notes": none, "accounts": none})
			}
		})
		for night := range 3 {
			off = night == 2
			a.save(t, "notes", "insert into notes(body) values('more')")
			a.run(t, backup.Nightly)
			time.Sleep(24 * time.Hour)
		}
		if n := len(a.list(t)); n != 3 {
			t.Errorf("%d backups are left, want all 3", n)
		}
	})
}

func TestSetKeep_forgetsWhatHasFailed(t *testing.T) {
	a := newApp(t, func(c *backup.Config) { c.Before = func(context.Context) error { return errors.New("no") } })
	if _, err := a.b.Run(t.Context(), backup.Nightly, ""); err == nil {
		t.Fatal("Run() error = nil")
	}
	if err := a.b.SetKeep(map[string]backup.Keep{"notes": {Nightly: backup.None}}); err != nil {
		t.Fatal(err)
	}
	if s := a.b.State(time.Now()); fmt.Sprint(codes(t, s.Conditions)) != "["+backup.CondFailed+"]" {
		t.Errorf("one file still has nightly ones: %v, want %s", s.Conditions, backup.CondFailed)
	}
	if err := a.b.SetKeep(map[string]backup.Keep{"notes": none, "accounts": none}); err != nil {
		t.Fatal(err)
	}
	if s := a.b.State(time.Now()); len(s.Conditions) != 0 {
		t.Errorf("conditions = %v after they were switched off, want none", s.Conditions)
	}
	if err := a.b.SetKeep(map[string]backup.Keep{"nobody": none}); !errors.Is(err, backup.ErrConfig) {
		t.Errorf("SetKeep() of a file nobody has: error = %v, want %v", err, backup.ErrConfig)
	}
}

func TestRun_failures(t *testing.T) {
	share := t.TempDir()
	a := newApp(t, nil)
	if err := a.b.MoveTo(t.Context(), filepath.Join(share, "nobody")); !errors.Is(err, backup.ErrFolderGone) {
		t.Errorf("MoveTo() a folder that is not there: %v", err)
	}
	link := filepath.Join(share, "link")
	if err := os.Symlink(a.c.Store.Dir, link); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{a.c.Store.Dir, link} {
		if err := a.b.MoveTo(t.Context(), dir); err == nil {
			t.Error("MoveTo() took the live folder")
		}
	}
	there := filepath.Join(share, "backups")
	if err := errors.Join(os.Mkdir(there, 0o700), a.b.MoveTo(t.Context(), there)); err != nil {
		t.Fatal(err)
	}
	a.run(t, backup.Nightly)
	if n := len(a.list(t)); n != 2 {
		t.Errorf("in the chosen folder there are %d, want 2", n)
	}

	// The share is gone, and its empty folder is there.
	if err := errors.Join(os.Rename(there, there+"-off"), os.Mkdir(there, 0o700)); err != nil {
		t.Fatal(err)
	}
	a.start(t)
	start := time.Now()
	if _, err := a.b.Run(t.Context(), backup.Nightly, ""); !errors.Is(err, backup.ErrFolderGone) {
		t.Errorf("Run() error = %v, want %v", err, backup.ErrFolderGone)
	}
	if s := a.b.State(time.Now()); fmt.Sprint(codes(t, s.Conditions)) != "["+backup.CondFolderGone+"]" {
		t.Errorf("conditions = %v", s.Conditions)
	}
	if next := a.next(t); next.Before(start.Add(14*time.Minute)) || next.After(time.Now().Add(15*time.Minute)) {
		t.Errorf("after a failure Next() = %v, want a quarter of an hour later", next)
	}
	own, e1 := os.ReadDir(a.c.Dir)
	empty, e2 := os.ReadDir(there)
	if err := errors.Join(e1, e2); err != nil || len(own) != 1 || len(empty) != 0 {
		t.Errorf("something was written elsewhere: %v, %v, %v", own, empty, err)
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

// The share goes after the run has looked at it, and leaves its empty folder.
func TestRun_shareGoesInTheMiddle(t *testing.T) {
	there := filepath.Join(t.TempDir(), "nas")
	away := false
	a := newApp(t, func(c *backup.Config) {
		c.KeyID = func() string { // asked while a backup is made
			if away {
				away = false
				if err := errors.Join(os.Rename(there, there+"-off"), os.Mkdir(there, 0o700)); err != nil {
					t.Error(err)
				}
			}
			return "key-1"
		}
	})
	if err := errors.Join(os.Mkdir(there, 0o700), a.b.MoveTo(t.Context(), there)); err != nil {
		t.Fatal(err)
	}
	away = true
	if made, err := a.b.Run(t.Context(), backup.ByHand, ""); !errors.Is(err, backup.ErrFolderGone) || len(made) != 0 {
		t.Errorf("Run() = %v, %v, want %v", made, err, backup.ErrFolderGone)
	}
	if s := a.b.State(time.Now()); fmt.Sprint(codes(t, s.Conditions)) != "["+backup.CondFolderGone+"]" {
		t.Errorf("conditions = %v", s.Conditions)
	}
	if left, err := os.ReadDir(there); err != nil || len(left) != 0 {
		t.Errorf("below the share there is %v, %v", left, err)
	}
}

// The share answers with an error for a moment. The backup may lie there, so it stays.
func TestRun_shareThatFailsInTheMiddle(t *testing.T) {
	there := t.TempDir()
	fails := false
	a := newApp(t, func(c *backup.Config) {
		c.KeyID = func() string {
			if marker := filepath.Join(there, ".backups-of-notes"); fails {
				fails = false
				if err := errors.Join(os.Rename(marker, marker+"-off"), os.Mkdir(marker, 0o700)); err != nil {
					t.Error(err)
				}
			}
			return "key-1"
		}
	})
	if err := a.b.MoveTo(t.Context(), there); err != nil {
		t.Fatal(err)
	}
	fails = true
	if made, err := a.b.Run(t.Context(), backup.ByHand, ""); !errors.Is(err, backup.ErrFolderGone) || len(made) != 0 {
		t.Errorf("Run() = %v, %v, want %v", made, err, backup.ErrFolderGone)
	}
	if left, err := filepath.Glob(filepath.Join(there, "*.db")); err != nil || len(left) != 2 {
		t.Errorf("there is %v, %v, want both backups", left, err)
	}
}

// The clock is half an hour behind the last backup, and the next one fails.
func TestState_failedWhileTheClockIsBehind(t *testing.T) {
	a := newApp(t, nil)
	a.run(t, backup.ByHand)
	a.older(t, -30*time.Minute)
	open := a.set
	a.set = nil
	if _, err := a.b.Run(t.Context(), backup.ByHand, ""); err == nil {
		t.Error("Run() without a store has made a backup")
	}
	a.set = open
	if s := a.b.State(time.Now()); fmt.Sprint(codes(t, s.Conditions)) != "["+backup.CondFailed+"]" {
		t.Errorf("conditions = %v, want the failure", s.Conditions)
	}
	a.run(t, backup.ByHand)
	if s := a.b.State(time.Now()); len(s.Conditions) != 0 {
		t.Errorf("conditions after a good one = %v", s.Conditions)
	}
}

// A folder that was chosen while the share was away is that of the disk below it.
func TestMoveTo_whileTheShareWasAway(t *testing.T) {
	a := newApp(t, nil)
	there := filepath.Join(t.TempDir(), "nas")
	below, share := there+"-below", there+"-share"
	swap := func(in, out string) {
		t.Helper()
		if err := errors.Join(os.Rename(there, out), os.Rename(in, there)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(os.Mkdir(there, 0o700), os.Mkdir(share, 0o700), a.b.MoveTo(t.Context(), there)); err != nil {
		t.Fatal(err)
	}
	swap(share, below) // it is mounted
	if _, err := a.b.Run(t.Context(), backup.Nightly, ""); !errors.Is(err, backup.ErrFolderGone) {
		t.Errorf("Run() into a folder nobody has chosen: %v", err)
	}
	if err := a.b.MoveTo(t.Context(), there); err != nil {
		t.Fatal(err)
	}
	a.run(t, backup.Nightly)

	// A second machine takes the same folder, and the first goes on.
	other := newApp(t, nil)
	if err := other.b.MoveTo(t.Context(), there); err != nil {
		t.Fatal(err)
	}
	other.run(t, backup.ByHand)
	a.run(t, backup.ByHand)

	swap(below, share) // and one night it is away
	if _, err := a.b.Run(t.Context(), backup.ByHand, ""); !errors.Is(err, backup.ErrFolderGone) {
		t.Errorf("Run() while the share is away: error = %v, want %v", err, backup.ErrFolderGone)
	}
}

func TestMoveTo_twoMachinesAtOnce_Concurrent(t *testing.T) {
	a, b := newApp(t, nil), newApp(t, nil)
	for range 20 {
		dir := t.TempDir()
		var both sync.WaitGroup
		for _, x := range []*app{a, b} {
			both.Go(func() {
				if err := x.b.MoveTo(t.Context(), dir); err != nil && !errors.Is(err, backup.ErrFolderGone) {
					t.Error(err)
				}
			})
		}
		both.Wait()
		for _, x := range []*app{a, b} {
			if _, err := x.b.List(t.Context()); err != nil {
				t.Fatalf("List() error = %v, want both to know the folder", err)
			}
		}
	}
}

func TestFrom_anotherFolder(t *testing.T) {
	a := newApp(t, nil)
	a.run(t, backup.ByHand)
	gone := filepath.Join(t.TempDir(), "nas")
	if err := errors.Join(os.Mkdir(gone, 0o700), a.b.MoveTo(t.Context(), gone), os.RemoveAll(gone)); err != nil {
		t.Fatal(err)
	}
	if f, err := a.b.List(t.Context()); !errors.Is(err, backup.ErrFolderGone) || f.Dir != gone {
		t.Errorf("List() = %q, %v, want the folder that is gone", f.Dir, err)
	}
	own := a.b.From(a.c.Dir)
	f, err := own.List(t.Context())
	if err != nil || len(f.Backups) != 2 {
		t.Fatalf("List() of the app's own folder = %+v, %v", f, err)
	}
	a.save(t, f.Backups[0].File, "insert into notes(body) values('since')")
	if err := a.set.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := own.Restore(t.Context(), backup.Choice{Names: []string{f.Backups[0].Name}}); err != nil {
		t.Errorf("Restore() from it error = %v", err)
	}
	if _, err := a.b.From(gone).List(t.Context()); !errors.Is(err, backup.ErrFolderGone) {
		t.Errorf("List() of a folder nobody has: error = %v", err)
	}
}

// One that this version cannot read is no backup, and pushes out no good one.
func TestRun_whatWasMadeCannotBeRead(t *testing.T) {
	a := newApp(t, func(c *backup.Config) { c.Keep = map[string]backup.Keep{"notes": {ByHand: 1}, "accounts": {ByHand: 1}} })
	a.run(t, backup.ByHand)
	good := a.list(t)
	next := sqlitestore.Part{Name: "app", Steps: []sqlitestore.Step{{SQL: "create table another(x int) strict"}}}
	a.c.Store.Files = []sqlitestore.File{{Name: "notes", Parts: []sqlitestore.Part{next}}, {Name: "accounts", Parts: []sqlitestore.Part{next}}}
	a.start(t)
	time.Sleep(1100 * time.Millisecond) // its name has the second
	if made, err := a.b.Run(t.Context(), backup.ByHand, ""); err == nil || len(made) != 0 {
		t.Errorf("Run() = %v, %v, want an error", made, err)
	}
	if s := a.b.State(time.Now()); fmt.Sprint(codes(t, s.Conditions)) != "["+backup.CondFailed+"]" {
		t.Errorf("conditions = %v, want the failure", s.Conditions)
	}
	var names []string
	for _, x := range a.list(t) {
		names = append(names, x.Name)
	}
	if len(names) != 2 || names[0] != good[0].Name || names[1] != good[1].Name {
		t.Errorf("there are %v, want the good ones, %s and %s", names, good[0].Name, good[1].Name)
	}
}

func TestRestore_aDamagedOne(t *testing.T) {
	a := newApp(t, nil)
	made := a.run(t, backup.ByHand)
	p := filepath.Join(a.c.Dir, made[0].Name)
	if err := errors.Join(os.Truncate(p, 600), a.set.Close(t.Context())); err != nil {
		t.Fatal(err)
	}
	if err := a.b.Restore(t.Context(), backup.Choice{Names: []string{made[0].Name}}); !errors.Is(err, sqlitestore.ErrDamaged) {
		t.Errorf("Restore() error = %v, want %v", err, sqlitestore.ErrDamaged)
	}
}

func TestRun_stoppedByAPerson(t *testing.T) {
	a := newApp(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.b.Run(ctx, backup.ByHand, ""); !errors.Is(err, context.Canceled) {
		t.Errorf("Run() error = %v, want %v", err, context.Canceled)
	}
	es, err := os.ReadDir(a.c.Dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) || len(es) != 0 {
		t.Errorf("left behind: %v, %v", es, err)
	}
	if s := a.b.State(time.Now()); len(s.Conditions) != 0 {
		t.Errorf("a person has stopped it: %v", s.Conditions)
	}
}

func TestRun_oneAtATime_Concurrent(t *testing.T) {
	a := newApp(t, nil)
	a.save(t, "notes", "with recursive n(i) as (select 1 union all select i+1 from n where i < 60000) insert into notes(body) select hex(randomblob(200)) from n")
	done := make(chan error, 1)
	go func() {
		_, err := a.b.Run(context.Background(), backup.ByHand, "")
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
	if _, err := a.b.Run(t.Context(), backup.ByHand, ""); !errors.Is(err, backup.ErrRunning) {
		t.Errorf("a second Run() error = %v, want %v", err, backup.ErrRunning)
	}
	if made, err := a.b.Run(t.Context(), backup.Nightly, ""); err != nil || len(made) != 2 { // the night waits
		t.Errorf("the nightly Run() made %d, %v", len(made), err)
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
	b, err := backup.New(older)
	if err != nil {
		t.Fatal(err)
	}
	f, err := b.List(t.Context())
	if err != nil || f.Backups[0].Fits != backup.StoreNewer || f.Backups[1].Fits != "" {
		t.Errorf("for an older version: %+v, %v", f.Backups, err)
	}

	in := func(n string) string { return filepath.Join(a.c.Dir, n) }
	good, err := os.ReadFile(in(name))
	if err == nil {
		err = errors.Join(
			os.WriteFile(filepath.Join(filepath.Dir(a.c.Dir), name), good, 0o600), // right in all but its place
			os.WriteFile(in("notes-20200101T000000Z.db"), good[:5000], 0o600),
			os.Rename(in(name), in("before the holiday.db")),
			os.Symlink(in("before the holiday.db"), in("notes-20200102T000000Z.db")),
			os.WriteFile(in("other-20200101T000000Z.db"), []byte(strings.ReplaceAll(string(good), `"app":"notes"`, `"app":"other"`)), 0o600),
		)
	}
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, x := range a.list(t) {
		got = append(got, fmt.Sprintf("%s %s|", x.Name, x.Fits))
	}
	slices.Sort(got)
	if len(got) != 3 || got[0] != "before the holiday.db |" || got[1] != "notes-20200101T000000Z.db store_damaged|" {
		t.Errorf("list = %v", got)
	}
	for _, n := range []string{"", "..", "../" + name, "/etc/passwd", "nobody.db", "elsewhere", "other-20200101T000000Z.db"} {
		if err := a.b.Restore(t.Context(), backup.Choice{Names: []string{n}}); !errors.Is(err, backup.ErrNotOurs) {
			t.Errorf("Restore(%q) error = %v, want %v", n, err, backup.ErrNotOurs)
		}
		if err := a.b.Remove(t.Context(), n); !errors.Is(err, backup.ErrNotOurs) {
			t.Errorf("Remove(%q) error = %v, want %v", n, err, backup.ErrNotOurs)
		}
	}
	if err := a.b.Remove(t.Context(), "before the holiday.db"); err != nil || len(a.list(t)) != 2 {
		t.Errorf("after Remove(): %d, %v", len(a.list(t)), err)
	}
	if s := a.b.State(time.Now()); !s.Files["notes"].LastGood.IsZero() {
		t.Error("the last one of the file is gone, and it still counts as good")
	}
}

// Who can change or read a backup is said, and is no reason to refuse it.
func TestList_whatOthersCanDo(t *testing.T) {
	a := newApp(t, func(c *backup.Config) { c.Keep = map[string]backup.Keep{"accounts": none} })
	x := a.run(t, backup.ByHand)[0]
	if err := a.set.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name                string
		above, folder, file os.FileMode
		change, read        bool
	}{
		{"nobody", 0o700, 0o700, 0o600, false, false},
		{"others see the names alone", 0o755, 0o755, 0o600, false, false},
		{"others can read", 0o755, 0o755, 0o644, false, true},
		{"others can write the file", 0o755, 0o755, 0o666, true, true},
		{"others can put another in its place", 0o755, 0o777, 0o600, true, false},
		{"or another folder in the place of this one", 0o777, 0o700, 0o600, true, false},
		{"everybody keeps their own", 0o755, 0o777 | os.ModeSticky, 0o600, false, false},
	} {
		if err := errors.Join(os.Chmod(filepath.Dir(a.c.Dir), tt.above), os.Chmod(a.c.Dir, tt.folder), os.Chmod(filepath.Join(a.c.Dir, x.Name), tt.file)); err != nil {
			t.Fatal(err)
		}
		if got := a.list(t)[0]; got.OthersCanChange != tt.change || got.OthersCanRead != tt.read {
			t.Errorf("%s: change %v, read %v, want %v and %v", tt.name, got.OthersCanChange, got.OthersCanRead, tt.change, tt.read)
		}
		if err := a.b.Restore(t.Context(), backup.Choice{Names: []string{x.Name}}); err != nil {
			t.Errorf("%s: Restore() error = %v", tt.name, err)
		}
	}
}

func TestNew_refuses(t *testing.T) {
	for name, change := range map[string]func(*backup.Config){
		"no name":               func(c *backup.Config) { c.App = "" },
		"a name with a slash":   func(c *backup.Config) { c.App = "a/b" },
		"a folder without root": func(c *backup.Config) { c.Dir = "backups" },
		"a file nobody has":     func(c *backup.Config) { c.Keep = map[string]backup.Keep{"nobody": none} },
		"fewer than none":       func(c *backup.Config) { c.Keep = map[string]backup.Keep{"notes": {Nightly: -2}} },
		"no store":              func(c *backup.Config) { c.Open = nil },
		"the live folder":       func(c *backup.Config) { c.Dir = filepath.Join(c.Store.Dir, "scratch") },
	} {
		a := newApp(t, nil)
		change(&a.c)
		if _, err := backup.New(a.c); !errors.Is(err, backup.ErrConfig) {
			t.Errorf("New() with %s: error = %v, want %v", name, err, backup.ErrConfig)
		}
	}
}

// The folder is a share, and somebody else puts files into it. A list of what is there
// must not run or end the app.
func TestList_sameDisk(t *testing.T) {
	a := newApp(t, nil)
	if f, err := a.b.List(t.Context()); err != nil || !f.SameDisk {
		t.Errorf("List() beside the live folder = %+v, %v", f, err)
	}
	memory, err := os.MkdirTemp("/dev/shm", "backups-")
	if err != nil {
		t.Skip("no second file system here:", err)
	}
	t.Cleanup(func() { os.RemoveAll(memory) })
	if f, err := a.b.From(memory).List(t.Context()); err != nil || f.SameDisk {
		t.Errorf("List() of a folder in memory = %+v, %v", f, err)
	}
}

func TestNew_folderOfItsOwn(t *testing.T) {
	a := newApp(t, func(c *backup.Config) { c.Dir = "" })
	want := filepath.Join(filepath.Dir(a.c.Store.Dir), "backups")
	if f, err := a.b.List(t.Context()); err != nil || f.Dir != want {
		t.Errorf("List() without a folder of the app's = %q, %v, want %q", f.Dir, err, want)
	}
}

func TestList_filesOfAStranger(t *testing.T) {
	a := newApp(t, nil)
	good := a.run(t, backup.ByHand)[0]
	b, err := os.ReadFile(filepath.Join(a.c.Dir, good.Name))
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]string{
		"notes-20200101T000001Z.db": "update sqlitestore_parts set step = -1",
		"notes-20200101T000002Z.db": "drop table sqlitestore_parts; create view sqlitestore_parts as with recursive n(i) as (select 1 union all select i + 1 from n) select 'app' as name, max(i) as step, '' as sums, '' as version from n",
		"notes-20200101T000003Z.db": "drop table sqlitestore_about; create view sqlitestore_about as with recursive n(i) as (select 1 union all select i + 1 from n) select max(i) as text from n",
	} {
		p := filepath.Join(a.c.Dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		d, err := sql.Open("sqlite", p)
		if err != nil {
			t.Fatal(err)
		}
		_, err = d.ExecContext(t.Context(), change)
		if err := errors.Join(err, d.Close()); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	f, err := a.b.List(ctx)
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	for _, x := range f.Backups {
		if own := x.File != "" && x.Fits == ""; own != (x.Name == good.Name || x.File == "accounts") {
			t.Errorf("%s fits: %v, %q", x.Name, own, x.Fits)
		}
	}
}

// The room of deleted rows goes back to the disk at night, when it is worth that the
// saves wait.
func TestRun_givesRoomBack(t *testing.T) {
	a := newApp(t, nil)
	free := func() int64 {
		t.Helper()
		d, err := a.set.DB("notes")
		if err != nil {
			t.Fatal(err)
		}
		s, err := d.State(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return s.FreeBytes
	}
	freed := func(megabytes int) {
		t.Helper()
		a.save(t, "notes", fmt.Sprintf("with recursive n(i) as (select 1 union all select i+1 from n where i < %d) insert into notes(body) select printf('%%.*c', 1000000, 'x') from n", megabytes))
		a.save(t, "notes", "delete from notes")
	}
	freed(20)
	a.run(t, backup.Nightly)
	if n := free(); n < 19_000_000 {
		t.Errorf("a nightly run has given back less than it is worth: %d bytes are free", n)
	}
	freed(70)
	a.run(t, backup.ByHand)
	if n := free(); n < 69_000_000 {
		t.Errorf("a run by hand has given room back: %d bytes are free", n)
	}
	a.run(t, backup.Nightly)
	if n := free(); n != 0 {
		t.Errorf("after the night %d bytes are free", n)
	}
	if !strings.Contains(a.log.String(), "backup.room_given_back file=notes") {
		t.Errorf("nothing says so:\n%s", a.log.String())
	}
	freed(70)
	if err := a.b.SetKeep(map[string]backup.Keep{"notes": none, "accounts": none}); err != nil {
		t.Fatal(err)
	}
	if made, err := a.b.Run(t.Context(), backup.Nightly, ""); err != nil || len(made) != 0 || free() != 0 {
		t.Errorf("with nightly backups switched off: %d made, %v, %d bytes are free", len(made), err, free())
	}
}

// swap puts a folder that is not empty in the place of a backup when the next one is
// made, so that it cannot be removed.
type swap struct {
	slog.Handler
	old string
}

func (s *swap) Handle(ctx context.Context, r slog.Record) error {
	if s.old != "" && r.Message == "backup.made" {
		if err := errors.Join(os.Remove(s.old), os.MkdirAll(filepath.Join(s.old, "inside"), 0o700)); err != nil {
			return err
		}
		s.old = ""
	}
	return s.Handler.Handle(ctx, r)
}

func TestState_oldOnesThatStay(t *testing.T) {
	s := &swap{Handler: slog.NewTextHandler(io.Discard, nil)}
	a := newApp(t, func(c *backup.Config) {
		c.Keep = map[string]backup.Keep{"notes": {ByHand: 1}, "accounts": none}
		c.Logger = slog.New(s)
	})
	made := a.run(t, backup.ByHand)
	s.old = filepath.Join(a.c.Dir, made[0].Name)
	a.save(t, "notes", "insert into notes(body) values('x')")
	if made, err := a.b.Run(t.Context(), backup.ByHand, ""); err == nil || len(made) != 1 {
		t.Fatalf("Run() = %v, %v, want one made and an error", made, err)
	}
	if got := codes(t, a.b.State(time.Now()).Conditions); fmt.Sprint(got) != "["+backup.CondOldStay+"]" {
		t.Errorf("conditions = %v, want %s alone", got, backup.CondOldStay)
	}
	a.run(t, backup.ByHand)
	if got := codes(t, a.b.State(time.Now()).Conditions); fmt.Sprint(got) != "["+backup.CondOldStay+"]" {
		t.Errorf("a run that went well has made it forget: %v", got)
	}
	if err := os.RemoveAll(filepath.Join(a.c.Dir, made[0].Name)); err != nil {
		t.Fatal(err)
	}
	a.next(t) // it looks, also when no backup is made any more
	if got := codes(t, a.b.State(time.Now()).Conditions); len(got) != 0 {
		t.Errorf("after a person has removed it: %v", got)
	}
}

func TestFrom_makesOneToo(t *testing.T) {
	a := newApp(t, nil)
	a.run(t, backup.ByHand)
	if made, err := a.b.From(a.c.Dir).Run(t.Context(), backup.ByHand, "Alice"); err != nil || len(made) != 2 {
		t.Errorf("From().Run() = %d made, %v, want 2", len(made), err)
	}
}

func TestSource(t *testing.T) {
	a := newApp(t, nil)
	source := func() (backup.Backup, time.Time, bool) {
		t.Helper()
		from, at, ok, err := a.b.Source(t.Context(), "notes")
		if err != nil {
			t.Fatal(err)
		}
		return from, at, ok
	}
	if from, _, ok := source(); ok {
		t.Errorf("Source() of a new store = %+v", from)
	}
	made := a.run(t, backup.ByHand)[0]
	closeAndOpen := func(between func() error) {
		t.Helper()
		if err := errors.Join(a.set.Close(t.Context()), between()); err != nil {
			t.Fatal(err)
		}
		set, err := sqlitestore.Open(t.Context(), a.c.Store)
		if err != nil {
			t.Fatal(err)
		}
		a.set = set
	}
	before := time.Now().Add(-time.Second)
	closeAndOpen(func() error { return a.b.Restore(t.Context(), backup.Choice{Names: []string{made.Name}}) })
	from, at, ok := source()
	if !ok || from.File != "notes" || !from.Made.Equal(made.Made) || from.Who != "Alice" || from.Why != backup.ByHand || at.Before(before) {
		t.Errorf("Source() = %+v at %v, %v, want that of %+v", from, at, ok, made)
	}
	// Neither the next backup nor a copy of the closed file goes on saying so.
	a.save(t, "notes", "insert into notes(body) values('x')")
	next := a.run(t, backup.ByHand)[0]
	closeAndOpen(func() error {
		b, err := os.ReadFile(filepath.Join(a.c.Store.Dir, "notes.db"))
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(a.c.Dir, "copy.db"), b, 0o600)
	})
	for _, x := range a.list(t) {
		if x.Name == "copy.db" {
			t.Errorf("a copy of the live file is in the list: %+v", x)
		}
	}
	closeAndOpen(func() error { return a.b.Restore(t.Context(), backup.Choice{Names: []string{next.Name}}) })
	if from, _, ok := source(); !ok || !from.Made.Equal(next.Made) {
		t.Errorf("Source() after the second restore = %+v, %v, want that of %+v", from, ok, next)
	}
	closeAndOpen(func() error { return sqlitestore.Back(t.Context(), a.c.Store, "") })
	if from, _, ok := source(); !ok || !from.Made.Equal(made.Made) {
		t.Errorf("Source() after going back = %+v, %v, want that of %+v", from, ok, made)
	}
	// A version that did not know of it yet has left it in a backup.
	d, err := sql.Open("sqlite", filepath.Join(a.c.Dir, next.Name))
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.ExecContext(t.Context(), "create table sqlitestore_from(text text not null, at int not null) strict; insert into sqlitestore_from values('of an earlier one', 1)")
	if err := errors.Join(err, d.Close()); err != nil {
		t.Fatal(err)
	}
	closeAndOpen(func() error { return a.b.Restore(t.Context(), backup.Choice{Names: []string{next.Name}}) })
	if from, at, ok := source(); !ok || !from.Made.Equal(next.Made) || at.Before(before) {
		t.Errorf("Source() from such a backup = %+v at %v, %v, want that of %+v", from, at, ok, next)
	}
}

func TestConfig_changed(t *testing.T) {
	var a *app
	var seen []string
	a = newApp(t, func(c *backup.Config) {
		c.Keep = map[string]backup.Keep{"accounts": none}
		c.Changed = func() {
			s := a.b.State(time.Now()) // it may ask
			seen = append(seen, fmt.Sprint(s.Running != nil, !s.Files["notes"].LastGood.IsZero()))
		}
	})
	a.run(t, backup.ByHand)
	if seen[0] != "true false" || seen[len(seen)-1] != "false true" {
		t.Errorf("seen = %v, want first a run and at the end a good backup", seen)
	}
}

func TestState_reach(t *testing.T) {
	a := newApp(t, nil)
	a.run(t, backup.ByHand)
	for _, tt := range []struct {
		mode   os.FileMode
		anyone bool
	}{{0o755, true}, {0o700, false}} {
		if err := os.Chmod(a.c.Dir, tt.mode); err != nil {
			t.Fatal(err)
		}
		a.next(t) // it looks
		if got := a.b.State(time.Now()).Reach; got.Anyone() != tt.anyone {
			t.Errorf("Reach of a folder with %o = %v, want anyone: %v", tt.mode, got, tt.anyone)
		}
	}

	// Docker makes a folder as root, and somebody helps themselves with its rights.
	if os.Geteuid() == 0 {
		if err := os.Chown(a.c.Dir, 1000, 1000); err != nil {
			t.Fatal(err)
		}
	} else {
		a.c.Dir = "/usr"
	}
	a.start(t)
	a.next(t)
	if got := a.b.State(time.Now()).Reach; !got.Anyone() {
		t.Errorf("Reach of a folder of another user = %v, want that nobody can say it", got)
	}
}

// The command on the server does not know the key.
func TestList_noKeyIsNoOtherKey(t *testing.T) {
	key := ""
	a := newApp(t, func(c *backup.Config) { c.KeyID = func() string { return key } })
	a.run(t, backup.ByHand)
	key = "key-1"
	for _, x := range a.list(t) {
		if x.KeyID != "" || x.OtherKey {
			t.Errorf("a backup without a key: %+v, want no other key", x)
		}
	}
}

// Two servers make theirs in one folder in the same second.
func TestRun_filesOfOneRun(t *testing.T) {
	a := newApp(t, nil)
	first := a.run(t, backup.ByHand)
	second := a.run(t, backup.ByHand)
	if len(first) != 2 || first[0].Run == "" || first[0].Run != first[1].Run {
		t.Errorf("Run of the files of one run = %q and %q, want the same", first[0].Run, first[1].Run)
	}
	if second[0].Run == first[0].Run {
		t.Errorf("two runs have the same Run %q", first[0].Run)
	}
	for _, x := range a.list(t) {
		if x.Run != first[0].Run && x.Run != second[0].Run {
			t.Errorf("the list has Run %q of %s, want one of the two", x.Run, x.Name)
		}
	}
}

func TestState_runningFromTheBegin(t *testing.T) {
	var a *app
	var seen []string
	look := func() {
		if r := a.b.State(time.Now()).Running; r == nil {
			seen = append(seen, "nothing")
		} else if since := time.Since(r.Since); since < 0 || since > time.Minute {
			t.Errorf("Running.Since is %v ago", since)
		} else {
			seen = append(seen, r.File)
		}
	}
	a = newApp(t, func(c *backup.Config) {
		c.Before = func(context.Context) error { look(); return nil }
		c.KeyID = func() string { look(); return "key-1" } // asked while a file is made
	})
	a.run(t, backup.ByHand)
	if len(seen) == 0 || seen[0] != "" || slices.Contains(seen, "nothing") || !slices.Contains(seen, "notes") || !slices.Contains(seen, "accounts") {
		t.Errorf("Running was %q, want no file first and then both", seen)
	}
	if r := a.b.State(time.Now()).Running; r != nil {
		t.Errorf("Running = %+v after the run", r)
	}
}

// The night was good. By day the app starts while the share is away, and then it is back.
func TestState_shareAwayAfterAGoodNight(t *testing.T) {
	there := filepath.Join(t.TempDir(), "nas")
	a := newApp(t, nil)
	if err := errors.Join(os.Mkdir(there, 0o700), a.b.MoveTo(t.Context(), there)); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	a.b.Next(t.Context(), now, now.Hour())
	a.run(t, backup.Nightly)
	if err := os.Rename(there, there+"-off"); err != nil {
		t.Fatal(err)
	}
	a.start(t)
	a.b.Next(t.Context(), now, now.Hour())
	if _, err := a.b.Run(t.Context(), backup.Nightly, ""); !errors.Is(err, backup.ErrFolderGone) {
		t.Fatalf("Run() error = %v, want %v", err, backup.ErrFolderGone)
	}
	if err := os.Rename(there+"-off", there); err != nil {
		t.Fatal(err)
	}
	a.b.Next(t.Context(), now, now.Hour())
	if s := a.b.State(time.Now()); len(s.Conditions) != 0 {
		t.Errorf("conditions = %v with the share and its backups back, want none", s.Conditions)
	}

	// A failure by hand stays until one goes well.
	open := a.set
	a.set = nil
	if _, err := a.b.Run(t.Context(), backup.ByHand, ""); err == nil {
		t.Error("Run() without a store has made a backup")
	}
	a.set = open
	a.b.Next(t.Context(), now, now.Hour())
	if s := a.b.State(time.Now()); fmt.Sprint(codes(t, s.Conditions)) != "["+backup.CondFailed+"]" {
		t.Errorf("conditions = %v after a failure by hand, want %s", s.Conditions, backup.CondFailed)
	}
}

func TestNext_afterARestart(t *testing.T) {
	a := newApp(t, nil)
	now := time.Now().UTC()
	a.b.Next(t.Context(), now, now.Hour())
	a.run(t, backup.Nightly)
	a.start(t)
	want := time.Date(now.Year(), now.Month(), now.Day()+1, now.Hour(), 0, 0, 0, time.UTC)
	if got := a.b.Next(t.Context(), now, now.Hour()); !got.Equal(want) {
		t.Errorf("Next() = %v with the backup of this night there, want %v", got, want)
	}
}
