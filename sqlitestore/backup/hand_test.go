package backup_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/go/sqlitestore/internal/testhook"
)

// A share is away for a minute, and somebody presses "Back up now". The container is red while the
// folder takes nothing, and not until the night.
func TestState_aFailedOneByHandIsRedWhileTheFolderTakesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		away := errors.New("the share is away")
		var fails atomic.Pointer[error]
		a := newApp(t, func(c *backup.Config) {
			c.Before = func(context.Context) error {
				if err := fails.Load(); err != nil {
					return *err
				}
				return nil
			}
		})
		full := func() error { return syscall.ENOSPC }
		defer testhook.SmallFile.Store(nil)
		ctx, stop := context.WithCancel(t.Context())
		defer synctest.Wait()
		defer stop()
		a.run(t, backup.Nightly)
		hour := time.Now().Add(12 * time.Hour).UTC().Hour()
		go a.b.Nights(ctx, func() (int, *time.Location) { return hour, time.UTC })
		synctest.Wait()
		is := func(when string, want, red bool) {
			t.Helper()
			s := a.b.State(time.Now())
			if got := len(s.Conditions) == 1 && s.Conditions[0].Code == backup.CondFailed; got != want || len(s.Conditions) > 1 || got && s.Conditions[0].Unhealthy != red {
				t.Errorf("%s: the backups say %+v, want %s %t, red %t", when, s.Conditions, backup.CondFailed, want, red)
			}
		}
		try := func(why backup.Reason) {
			t.Helper()
			if _, err := a.b.Run(ctx, why, ""); !errors.Is(err, away) {
				t.Fatalf("Run() error = %v, want %v", err, away)
			}
		}

		is("a good night", false, false)
		fails.Store(&away)
		testhook.SmallFile.Store(&full)
		try(backup.ByHand)
		is("one by hand has failed", true, true)
		time.Sleep(3 * time.Hour)
		is("the folder still takes nothing", true, true)
		testhook.SmallFile.Store(nil)
		time.Sleep(time.Hour)
		synctest.Wait()
		is("the folder takes files again", true, false)
		if left, err := filepath.Glob(filepath.Join(a.c.Dir, "*.try*")); err != nil || len(left) > 0 {
			t.Errorf("the folder has %v, %v, want no small file", left, err)
		}
		time.Sleep(20 * time.Minute)
		try(backup.ByHand) // the next look was to come in more than half an hour
		is("one more has failed", true, true)
		time.Sleep(16 * time.Minute)
		synctest.Wait()
		is("a quarter of an hour later", true, false)

		time.Sleep(8*time.Hour + 30*time.Minute)
		synctest.Wait()
		is("a night has failed", true, true)
		try(backup.ByHand)
		time.Sleep(30 * time.Minute)
		synctest.Wait()
		is("another one by hand has failed after it", true, true)
		fails.Store(nil)
		time.Sleep(time.Hour)
		synctest.Wait()
		is("the night was made later", false, false)
	})
}
