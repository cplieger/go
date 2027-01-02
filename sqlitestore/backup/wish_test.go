package backup_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/go/sqlitestore/internal/silent"
)

// restart is what an app does at its end and at its next start.
func (a *app) restart(t *testing.T) error {
	t.Helper()
	if a.set != nil {
		if err := a.set.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	a.set = nil
	a.start(t)
	carried := a.b.CarryOut(t.Context())
	var err error
	if a.set, err = sqlitestore.Open(t.Context(), a.c.Store); err != nil {
		t.Fatal(err)
	}
	return carried
}

func (a *app) notes(t *testing.T) (n int) {
	t.Helper()
	d, err := a.set.DB("notes")
	if err == nil {
		err = d.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			return tx.QueryRowContext(ctx, "select count(*) from notes").Scan(&n)
		})
	}
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (a *app) last(t *testing.T) backup.Change {
	t.Helper()
	c, ok, err := a.b.Last(t.Context())
	if err != nil || !ok {
		t.Fatalf("Last() = %+v, %v, %v", c, ok, err)
	}
	return c
}

// wish changes the file with the wish, as if it had been written at another time.
func (a *app) wish(t *testing.T, change func(map[string]any)) {
	t.Helper()
	p := filepath.Join(a.c.Store.Dir, "restore.json")
	text, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var w map[string]any
	if err := json.Unmarshal(text, &w); err != nil {
		t.Fatal(err)
	}
	change(w)
	if text, err = json.Marshal(w); err == nil {
		err = os.WriteFile(p, text, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// empty takes the store away and leaves the wish.
func (a *app) empty(t *testing.T) {
	t.Helper()
	all, err := os.ReadDir(a.c.Store.Dir)
	for _, e := range all {
		if e.Name() != "restore.json" {
			err = errors.Join(err, os.RemoveAll(filepath.Join(a.c.Store.Dir, e.Name())))
		}
	}
	if err != nil {
		t.Fatal(err)
	}
}

const oneNote = "insert into notes(body) values('x')"

func TestCarryOut_whatWasAskedFor(t *testing.T) {
	a := newApp(t, nil)
	if _, ok, err := a.b.Last(t.Context()); ok || err != nil {
		t.Errorf("Last() = %v, %v before anybody has asked", ok, err)
	}
	a.save(t, "notes", oneNote)
	made := a.run(t, backup.ByHand)
	a.save(t, "notes", oneNote)
	if err := a.b.Ask(t.Context(), backup.Choice{Names: []string{made[0].Name, made[1].Name}, Who: "Alice"}); err != nil {
		t.Fatalf("Ask() error = %v", err)
	}
	if err := a.b.Ask(t.Context(), backup.Choice{Names: []string{made[0].Name}, Who: "Bob"}); !errors.Is(err, backup.ErrAsked) {
		t.Errorf("a second Ask() while one waits: error = %v, want %v", err, backup.ErrAsked)
	}
	if n, c := a.notes(t), a.last(t); n != 2 || !c.Ended.IsZero() || c.Refused != "" || c.Asked.IsZero() {
		t.Errorf("asking alone has done something: %d notes, %+v", n, c)
	}
	if err := a.restart(t); err != nil {
		t.Fatalf("CarryOut() error = %v", err)
	}
	if n, c := a.notes(t), a.last(t); n != 1 || c.Ended.IsZero() || c.Refused != "" || c.Who != "Alice" || len(c.Names) != 2 {
		t.Errorf("after the start: %d notes, %+v", n, c)
	}
	// It is done once and never again.
	a.save(t, "notes", oneNote)
	a.save(t, "notes", oneNote)
	if err := a.restart(t); err != nil || a.notes(t) != 3 {
		t.Errorf("the next start: %d notes, %v, want 3", a.notes(t), err)
	}
	if err := a.b.Ask(t.Context(), backup.Choice{Back: backup.Newest, Who: "Bob"}); err != nil {
		t.Fatalf("Ask() for the way back error = %v", err)
	}
	if err := a.restart(t); err != nil {
		t.Fatalf("CarryOut() of the way back error = %v", err)
	}
	if n, c := a.notes(t), a.last(t); n != 2 || c.Back != backup.Newest || c.Who != "Bob" || c.Refused != "" {
		t.Errorf("after going back: %d notes, %+v", n, c)
	}
}

// Somebody has deleted the folder with the key, and brings a backup back to repair it. The app still
// has the key, and would lose it with the start that carries this out.
func TestAsk_whileTheKeyIsInMemoryAlone(t *testing.T) {
	gone := true
	a := newApp(t, func(c *backup.Config) {
		c.Keep = map[string]backup.Keep{"notes": {ByHand: 1}, "accounts": {ByHand: backup.None}}
		c.KeyGone = func() bool { return gone }
	})
	a.run(t, backup.ByHand)
	made := a.run(t, backup.ByHand)
	if got := len(a.list(t)); got != 2 {
		t.Errorf("there are %d backups, want both while nobody can sign in", got)
	}
	c := backup.Choice{Names: []string{made[0].Name}}
	if err := a.b.Ask(t.Context(), c); !errors.Is(err, backup.ErrKeyGone) {
		t.Errorf("Ask() error = %v, want %v", err, backup.ErrKeyGone)
	}
	if _, ok, err := a.b.Last(t.Context()); ok || err != nil {
		t.Errorf("the next start finds a wish: %v, %v", ok, err)
	}
	gone = false
	if err := a.b.Ask(t.Context(), c); err != nil {
		t.Errorf("Ask() with the file back error = %v", err)
	}
}

func TestAsk_refusesWhatCanBeSeen(t *testing.T) {
	a := newApp(t, nil)
	made := a.run(t, backup.ByHand)
	if err := os.Truncate(filepath.Join(a.c.Dir, made[1].Name), 600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		c    backup.Choice
		want error
	}{
		{backup.Choice{}, backup.ErrNotOurs},
		{backup.Choice{Names: []string{"../live/notes.db"}}, backup.ErrNotOurs},
		{backup.Choice{Names: []string{"nothing.db"}}, backup.ErrNotOurs},
		{backup.Choice{Names: []string{made[1].Name}}, sqlitestore.ErrDamaged},
		{backup.Choice{Back: backup.Newest}, sqlitestore.ErrNothingBefore},
		{backup.Choice{Back: "before-99"}, sqlitestore.ErrNothingBefore},
	} {
		if err := a.b.Ask(t.Context(), tt.c); !errors.Is(err, tt.want) {
			t.Errorf("Ask(%+v) error = %v, want %v", tt.c, err, tt.want)
		}
	}
	if _, ok, err := a.b.Last(t.Context()); ok || err != nil {
		t.Errorf("a refused wish was written down: %v, %v", ok, err)
	}
}

// The folder of the backups can be a share that others write to.
func TestCarryOut_heedsNoWishAmongTheBackups(t *testing.T) {
	a := newApp(t, nil)
	made := a.run(t, backup.ByHand)
	a.save(t, "notes", oneNote)
	if err := a.b.Ask(t.Context(), backup.Choice{Names: []string{made[0].Name}}); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(a.c.Store.Dir, "restore.json"), filepath.Join(a.c.Dir, "restore.json")); err != nil {
		t.Fatal(err)
	}
	if err := a.restart(t); err != nil || a.notes(t) != 1 {
		t.Errorf("%d notes, %v, want the one that was there", a.notes(t), err)
	}
}

// A server that was switched off must not replace its data days later, nor one whose
// clock says nothing.
func TestCarryOut_countsForAnHour(t *testing.T) {
	for name, ago := range map[string]time.Duration{"two hours old": 2 * time.Hour, "from the future": -time.Minute} {
		t.Run(name, func(t *testing.T) {
			a := newApp(t, nil)
			made := a.run(t, backup.ByHand)
			a.save(t, "notes", oneNote)
			if err := a.b.Ask(t.Context(), backup.Choice{Names: []string{made[0].Name}}); err != nil {
				t.Fatal(err)
			}
			a.wish(t, func(w map[string]any) { w["Asked"] = time.Now().Add(-ago) })
			if c := a.last(t); c.Refused != backup.RefusedLate {
				t.Errorf("before the start: %+v, want %s", c, backup.RefusedLate)
			}
			if err := a.restart(t); err != nil {
				t.Errorf("CarryOut() error = %v", err)
			}
			if n, c := a.notes(t), a.last(t); n != 1 || c.Refused != backup.RefusedLate || c.Ended.IsZero() {
				t.Errorf("%d notes, %+v, want 1 and %s", n, c, backup.RefusedLate)
			}
		})
	}
}

// The machine went off after the wish was begun. Whether it was done shows in the store.
func TestLast_afterACut(t *testing.T) {
	for _, done := range []bool{false, true} {
		for _, empty := range []bool{false, true} { // with nothing there, nothing was set aside either
			a := newApp(t, nil)
			a.save(t, "notes", oneNote)
			made := a.run(t, backup.ByHand)
			names := []string{made[0].Name, made[1].Name}
			if err := errors.Join(a.b.Ask(t.Context(), backup.Choice{Names: names}), a.set.Close(t.Context())); err != nil {
				t.Fatal(err)
			}
			a.set = nil
			a.wish(t, func(w map[string]any) { w["Begun"] = time.Now() })
			if empty {
				a.empty(t)
			}
			if done {
				all := []sqlitestore.Restoring{{File: made[0].File, Backup: filepath.Join(a.c.Dir, names[0])}, {File: made[1].File, Backup: filepath.Join(a.c.Dir, names[1])}}
				if err := sqlitestore.Restore(t.Context(), a.c.Store, all...); err != nil {
					t.Fatal(err)
				}
			}
			a.start(t)
			if err := a.b.CarryOut(t.Context()); err != nil {
				t.Errorf("CarryOut() of one that was begun error = %v", err)
			}
			set, err := sqlitestore.Open(t.Context(), a.c.Store)
			if err != nil && (done || !empty) {
				t.Fatal(err)
			}
			a.set = set
			want := backup.RefusedCut
			if done {
				want = ""
			}
			if c := a.last(t); c.Refused != want || c.Ended.IsZero() {
				t.Errorf("done %v, empty %v: %+v, want %q", done, empty, c, want)
			}
		}
	}
}

// The app has not ended yet when its next start is there already.
func TestCarryOut_whileTheAppStillRuns(t *testing.T) {
	a := newApp(t, nil)
	made := a.run(t, backup.ByHand)
	a.save(t, "notes", oneNote)
	if err := a.b.Ask(t.Context(), backup.Choice{Names: []string{made[0].Name}}); err != nil {
		t.Fatal(err)
	}
	soon, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if err := a.b.CarryOut(soon); !errors.Is(err, sqlitestore.ErrLocked) {
		t.Fatalf("CarryOut() error = %v, want %v", err, sqlitestore.ErrLocked)
	}
	if c := a.last(t); !c.Ended.IsZero() || c.Refused != "" {
		t.Errorf("Last() = %+v, want that it waits", c)
	}
	if err := a.restart(t); err != nil || a.notes(t) != 0 || a.last(t).Ended.IsZero() {
		t.Errorf("the next start: %d notes, %+v, %v, want what was asked for", a.notes(t), a.last(t), err)
	}
}

// A way back that is done twice is none.
func TestCarryOut_twoStarts_Concurrent(t *testing.T) {
	a := newApp(t, nil)
	made := a.run(t, backup.ByHand)
	a.save(t, "notes", oneNote)
	if err := errors.Join(a.set.Close(t.Context()), a.b.Restore(t.Context(), backup.Choice{Names: []string{made[0].Name}})); err != nil {
		t.Fatal(err)
	}
	a.set = nil
	for range 5 {
		if err := a.b.Ask(t.Context(), backup.Choice{Back: backup.Newest}); err != nil {
			t.Fatal(err)
		}
		before, err := sqlitestore.Earlier(t.Context(), a.c.Store)
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for range 4 {
			b, err := backup.New(a.c)
			if err != nil {
				t.Fatal(err)
			}
			wg.Go(func() {
				if err := b.CarryOut(t.Context()); err != nil {
					t.Errorf("CarryOut() error = %v", err)
				}
			})
		}
		wg.Wait()
		if after, err := sqlitestore.Earlier(t.Context(), a.c.Store); err != nil || len(after) != len(before)+1 {
			t.Fatalf("%d states before and %d after four starts, %v, want one more", len(before), len(after), err)
		}
	}
}

// What a page has said stays so, whatever the clock does and however old it gets.
func TestLast_staysAsItWasSaid(t *testing.T) {
	a := newApp(t, nil)
	made := a.run(t, backup.ByHand)
	a.save(t, "notes", oneNote)
	if err := a.b.Ask(t.Context(), backup.Choice{Names: []string{made[0].Name}}); err != nil {
		t.Fatal(err)
	}
	a.wish(t, func(w map[string]any) { w["Asked"] = time.Now().Add(-2 * time.Hour) })
	if c := a.last(t); c.Refused != backup.RefusedLate {
		t.Fatalf("Last() = %+v, want %s", c, backup.RefusedLate)
	}
	a.wish(t, func(w map[string]any) { w["Asked"] = time.Now() }) // the clock goes back
	if err := a.restart(t); err != nil || a.notes(t) != 1 || a.last(t).Refused != backup.RefusedLate {
		t.Errorf("after that: %d notes, %+v, %v", a.notes(t), a.last(t), err)
	}
}

// One restore follows another at once, and the machine goes off in the second.
func TestLast_afterACutBehindAnother(t *testing.T) {
	a := newApp(t, nil)
	made := a.run(t, backup.ByHand)
	names := []string{made[0].Name}
	if err := errors.Join(a.set.Close(t.Context()), a.b.Restore(t.Context(), backup.Choice{Names: names})); err != nil {
		t.Fatal(err)
	}
	a.set = nil
	all, err := sqlitestore.Earlier(t.Context(), a.c.Store)
	if err != nil || len(all) != 1 {
		t.Fatal(all, err)
	}
	if err := a.b.Ask(t.Context(), backup.Choice{Names: names}); err != nil {
		t.Fatal(err)
	}
	a.wish(t, func(w map[string]any) { w["Begun"], w["Had"] = time.Now(), all[0].At })
	if err := a.restart(t); err != nil || a.last(t).Refused != backup.RefusedCut {
		t.Errorf("Last() = %+v, %v, want %s", a.last(t), err, backup.RefusedCut)
	}
}

func TestCarryOut_asksForMore(t *testing.T) {
	a := newApp(t, nil)
	made := a.run(t, backup.ByHand)
	names := []string{made[0].Name}
	if err := errors.Join(a.b.Ask(t.Context(), backup.Choice{Names: names}), a.set.Close(t.Context())); err != nil {
		t.Fatal(err)
	}
	a.set = nil
	if err := os.WriteFile(filepath.Join(a.c.Store.Dir, made[0].File+".db"), []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.b.CarryOut(t.Context()); !errors.Is(err, sqlitestore.ErrToday) {
		t.Errorf("CarryOut() error = %v, want %v", err, sqlitestore.ErrToday)
	}
	if c := a.last(t); c.Refused != backup.RefusedToday || c.File != made[0].File {
		t.Errorf("Last() = %+v, want %s of %s", c, backup.RefusedToday, made[0].File)
	}
	if err := a.b.Ask(t.Context(), backup.Choice{Names: names, WithoutToday: []string{"accounts"}}); err != nil {
		t.Fatal(err)
	}
	if err := a.b.CarryOut(t.Context()); !errors.Is(err, sqlitestore.ErrToday) {
		t.Errorf("with a yes to another file: error = %v, want %v", err, sqlitestore.ErrToday)
	}
	if err := a.b.Ask(t.Context(), backup.Choice{Names: names, WithoutToday: []string{made[0].File}}); err != nil {
		t.Fatal(err)
	}
	if err := a.restart(t); err != nil || a.last(t).Refused != "" {
		t.Errorf("with a yes to it: %v, %+v", err, a.last(t))
	}
}

func TestConfig_before(t *testing.T) {
	var a *app
	var refused error
	a = newApp(t, func(c *backup.Config) {
		c.Keep = map[string]backup.Keep{"accounts": none}
		c.Before = func(context.Context) error {
			a.save(t, "notes", oneNote)
			return refused
		}
	})
	if made := a.run(t, backup.ByHand); made[0].Rows["notes"] != 1 {
		t.Errorf("the backup has %d notes, want the one that was put in for it", made[0].Rows["notes"])
	}
	refused = errors.New("the file cannot be read")
	if made, err := a.b.Run(t.Context(), backup.Nightly, ""); !errors.Is(err, refused) || len(made) != 0 {
		t.Errorf("Run() = %v, %v, want none and %v", made, err, refused)
	}
	if got := codes(t, a.b.State(time.Now()).Conditions); len(got) != 1 || got[0] != backup.CondFailed {
		t.Errorf("conditions = %v, want %s", got, backup.CondFailed)
	}
	refused = nil
	a.run(t, backup.Nightly)
	if got := codes(t, a.b.State(time.Now()).Conditions); len(got) != 0 { // also none of the file that keeps no backups
		t.Errorf("conditions = %v after a good run, want none", got)
	}
}

// The night was good, and the app starts again by day.
func TestConfig_beforeOnlyForABackup(t *testing.T) {
	var full error
	asked := 0
	a := newApp(t, func(c *backup.Config) {
		c.Before = func(context.Context) error {
			asked++
			return full
		}
	})
	now := time.Now().UTC()
	a.b.Next(t.Context(), now, now.Hour())
	a.run(t, backup.Nightly)
	full = errors.New("the disk is full")
	a.start(t)
	a.b.Next(t.Context(), now, now.Hour())
	if made, err := a.b.Run(t.Context(), backup.Nightly, ""); err != nil || len(made) != 0 || asked != 1 {
		t.Errorf("Run() = %v, %v, and Before was called %d times, want nothing to do and 1", made, err, asked)
	}
	if got := codes(t, a.b.State(time.Now()).Conditions); len(got) != 0 {
		t.Errorf("conditions = %v after a good night, want none", got)
	}
}

// wayBack gives an app that was restored once, has no note and waits for the way back to
// one. During is called in the middle of that.
func wayBack(t *testing.T, during func()) *app {
	t.Helper()
	a := newApp(t, func(c *backup.Config) {
		c.Store.Files[0].Parts[0].WentBack = func(context.Context, *sqlitestore.Tx, *sqlitestore.Tx) error {
			during()
			return nil
		}
	})
	made := a.run(t, backup.ByHand)
	a.save(t, "notes", oneNote)
	if err := a.b.Ask(t.Context(), backup.Choice{Names: []string{made[0].Name}}); err != nil {
		t.Fatal(err)
	}
	if err := a.restart(t); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(a.b.Ask(t.Context(), backup.Choice{Back: backup.Newest}), a.set.Close(t.Context())); err != nil {
		t.Fatal(err)
	}
	a.set = nil
	return a
}

func TestCarryOut_stoppedInTheMiddle(t *testing.T) {
	stop := func() {}
	a := wayBack(t, func() { stop() })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stop = cancel
	if err := a.b.CarryOut(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("CarryOut() error = %v, want %v", err, context.Canceled)
	}
	if c := a.last(t); !c.Ended.IsZero() || c.Refused != "" {
		t.Errorf("Last() = %+v, want that it waits", c)
	}
	if err := a.restart(t); err != nil || a.notes(t) != 1 || a.last(t).Ended.IsZero() || a.last(t).Refused != "" {
		t.Errorf("the next start: %d notes, %+v, %v, want what was asked for", a.notes(t), a.last(t), err)
	}
}

// Something ends each start before a restore can come to its end.
func TestCarryOut_stoppedEachTime(t *testing.T) {
	stop := func() {}
	a := wayBack(t, func() { stop() })
	for range 2 {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stop = cancel
		if err := a.b.CarryOut(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("CarryOut() error = %v, want %v", err, context.Canceled)
		}
	}
	stop = func() { t.Error("it was tried a third time") }
	if err := a.restart(t); err != nil || a.notes(t) != 0 || a.last(t).Refused != backup.RefusedCut {
		t.Errorf("the next start: %d notes, %+v, %v, want nothing done and %s", a.notes(t), a.last(t), err, backup.RefusedCut)
	}
}

func TestWithdraw(t *testing.T) {
	a := newApp(t, nil)
	if err := a.b.Withdraw(t.Context()); err != nil {
		t.Errorf("Withdraw() without a wish: error = %v", err)
	}
	made := a.run(t, backup.ByHand)
	a.save(t, "notes", oneNote)
	ask := backup.Choice{Names: []string{made[0].Name}, Who: "Alice", Wish: "w-1"}
	if err := errors.Join(a.b.Ask(t.Context(), ask), a.b.Withdraw(t.Context())); err != nil {
		t.Fatal(err)
	}
	if c := a.last(t); c.Refused != backup.RefusedWithdrawn || c.Ended.IsZero() || c.Who != "Alice" || c.Wish != "w-1" {
		t.Errorf("Last() = %+v, want %s", c, backup.RefusedWithdrawn)
	}
	if err := a.restart(t); err != nil || a.notes(t) != 1 {
		t.Errorf("the next start: %d notes, %v, want nothing done", a.notes(t), err)
	}
	ask.Wish = "w-2"
	if err := errors.Join(a.b.Ask(t.Context(), ask), a.restart(t)); err != nil || a.notes(t) != 0 || a.last(t).Wish != "w-2" {
		t.Fatalf("a new wish: %d notes, %+v, %v, want it done", a.notes(t), a.last(t), err)
	}
	if err := a.b.Withdraw(t.Context()); err != nil || a.last(t).Refused != "" {
		t.Errorf("Withdraw() of what is done: %v, %+v, want no change", err, a.last(t))
	}
	if err := os.WriteFile(filepath.Join(a.c.Store.Dir, "restore.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.b.Withdraw(t.Context()); err != nil {
		t.Errorf("Withdraw() of one that cannot be read: error = %v", err)
	}
	if _, ok, err := a.b.Last(t.Context()); ok || err != nil {
		t.Errorf("Last() = %v, %v, want that nobody has asked", ok, err)
	}
}

// Somebody brings a backup back on the server while another one waits, and the machine ends
// before that is noted.
func TestRestore_inPlaceOfWhatWaits(t *testing.T) {
	a := newApp(t, nil)
	made := a.run(t, backup.ByHand)
	a.save(t, "notes", oneNote)
	names := []string{made[0].Name}
	if err := errors.Join(a.b.Ask(t.Context(), backup.Choice{Names: names, Who: "Alice"}), a.set.Close(t.Context())); err != nil {
		t.Fatal(err)
	}
	a.set = nil
	if err := a.b.Restore(t.Context(), backup.Choice{Names: []string{"nothing.db"}}); !errors.Is(err, backup.ErrNotOurs) {
		t.Fatalf("Restore() error = %v, want %v", err, backup.ErrNotOurs)
	}
	if c := a.last(t); !c.Ended.IsZero() || c.Who != "Alice" {
		t.Errorf("after a refusal Last() = %+v, want that Alice's wish waits", c)
	}
	seen := ""
	a.c.Store.Files[0].Parts[0].Restored = func(context.Context, *sqlitestore.Tx, *sqlitestore.Tx) error {
		text, err := os.ReadFile(filepath.Join(a.c.Store.Dir, "restore.json"))
		seen = string(text)
		return err
	}
	a.start(t)
	if err := a.b.Restore(t.Context(), backup.Choice{Names: names, Who: "Bob"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(seen, string(backup.RefusedWithdrawn)) {
		t.Errorf("while the files are replaced the wish is %s, want it withdrawn", seen)
	}
	if c := a.last(t); c.Who != "Bob" || c.Refused != "" {
		t.Errorf("Last() = %+v, want what Bob has done", c)
	}
}

// The share with the backup is there when somebody asks, and silent at the next start.
func TestCarryOut_silentShare(t *testing.T) {
	there := t.TempDir()
	a := newApp(t, nil)
	if err := a.b.MoveTo(t.Context(), there); err != nil {
		t.Fatal(err)
	}
	made := a.run(t, backup.ByHand)
	a.save(t, "notes", oneNote)
	if err := a.b.Ask(t.Context(), backup.Choice{Names: []string{made[0].Name}}); err != nil {
		t.Fatal(err)
	}
	// Nobody writes into this pipe, so opening it ends for nobody.
	marker := filepath.Join(there, ".backups-of-notes")
	if err := errors.Join(os.Remove(marker), syscall.Mkfifo(marker, 0o600)); err != nil {
		t.Fatal(err)
	}
	defer func(d time.Duration) { silent.Look = d }(silent.Look)
	silent.Look = 50 * time.Millisecond
	err := a.restart(t)
	if f, e := os.OpenFile(marker, os.O_RDWR, 0); e == nil { // whoever still waits goes on
		defer f.Close()
	}
	if !errors.Is(err, sqlitestore.ErrSilent) || a.notes(t) != 1 {
		t.Errorf("the start: %d notes, %v, want what was there and %v", a.notes(t), err, sqlitestore.ErrSilent)
	}
	if c := a.last(t); c.Refused != backup.RefusedFolderGone {
		t.Errorf("Last() = %+v, want %s", c, backup.RefusedFolderGone)
	}
}
