package backup_test

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/sqlitestore/backup"
)

// Nobody can sign in, and meanwhile somebody's stolen key has set the number of backups to one. They put
// the key file back and start the app again: the night after it must not remove the good ones.
func TestKeepAll_holdsForADayAfterARestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var locked atomic.Bool
		a := newApp(t, func(c *backup.Config) {
			c.Keep = map[string]backup.Keep{"notes": {Nightly: backup.None, ByHand: 1}, "accounts": {Nightly: backup.None, ByHand: backup.None}}
			c.KeepAll = locked.Load
		})
		count := func(when string, want int) {
			t.Helper()
			if got := len(a.list(t)); got != want {
				t.Errorf("%s: there are %d backups, want %d", when, got, want)
			}
		}
		note := filepath.Join(a.c.Store.Dir, "keep-all.json")
		runs := func() (stop func()) {
			ctx, cancel := context.WithCancel(t.Context())
			go a.b.Nights(ctx, func() (int, *time.Location) { return 3, time.UTC })
			return func() {
				cancel()
				synctest.Wait()
			}
		}
		more := func(n int) {
			t.Helper()
			for range n {
				time.Sleep(time.Second)
				a.run(t, backup.ByHand)
			}
		}

		stop := runs()
		more(2)
		count("a plain start", 1)
		if _, err := os.Stat(note); err == nil {
			t.Error("a start without trouble has written a note")
		}
		locked.Store(true)
		time.Sleep(2 * time.Minute)
		more(2)
		count("nobody can sign in", 3)
		stop()

		locked.Store(false)
		a.start(t)
		more(1)
		count("before the first look of the next start", 4)
		stop = runs()
		time.Sleep(23 * time.Hour)
		more(1)
		count("23 hours after somebody could sign in again", 5)
		stop()
		a.start(t)
		stop = runs()
		time.Sleep(2 * time.Hour)
		more(1)
		count("a day later, with one more start between", 1)
		if _, err := os.Stat(note); err == nil {
			t.Error("the note has outlived its day")
		}
		stop()
	})
}

// A note that nobody can read, and a folder that takes none, keep more and never less.
func TestKeepAll_inDoubt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newApp(t, func(c *backup.Config) {
			c.Keep = map[string]backup.Keep{"notes": {ByHand: 1}, "accounts": {ByHand: backup.None}}
		})
		if err := os.WriteFile(filepath.Join(a.c.Store.Dir, "keep-all.json"), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		a.start(t)
		for range 2 {
			a.run(t, backup.ByHand)
			a.b.Next(t.Context(), time.Now(), 3)
			time.Sleep(time.Hour)
		}
		if got := len(a.list(t)); got != 2 {
			t.Errorf("there are %d backups beside a note that nobody can read, want both", got)
		}
		time.Sleep(25 * time.Hour)
		a.b.Next(t.Context(), time.Now(), 3)
		a.run(t, backup.ByHand)
		if got := len(a.list(t)); got != 1 {
			t.Errorf("there are %d backups a day later, want 1", got)
		}

		// Only a run has heard of it, between two looks an hour apart.
		locked := true
		a.c.KeepAll = func() bool { return locked }
		a.start(t)
		a.run(t, backup.ByHand)
		note := filepath.Join(a.c.Store.Dir, "keep-all.json")
		if _, err := os.Stat(note); err == nil {
			t.Error("a run has written the note, which the command on the server would do as well")
		}
		locked = false
		if err := os.Mkdir(note, 0o700); err != nil { // nothing can be written there
			t.Fatal(err)
		}
		a.b.Next(t.Context(), time.Now(), 3)
		if err := os.Remove(note); err != nil {
			t.Fatal(err)
		}
		a.b.Next(t.Context(), time.Now(), 3)
		a.start(t)
		a.run(t, backup.ByHand)
		if got := len(a.list(t)); got != 3 {
			t.Errorf("there are %d backups after a restart, want all 3 of them", got)
		}
	})
}
