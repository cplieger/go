package toasttest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/storetest"
	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/toasttest/testdata"
)

// TestStopInTheMiddle ends a process at a save whose end nobody knows: after
// the restart the toast is there or not, as the app's own row in the same save
// is, and a push that was not sent yet goes out once.
func TestStopInTheMiddle(t *testing.T) {
	open := func(t *testing.T, how func(context.Context, sqlitestore.Config) (*sqlitestore.Set, error), dir string) (*sqlitestore.DB, func()) {
		t.Helper()
		set, err := how(t.Context(), sqlitestore.Config{Dir: dir, Version: "1", Files: []sqlitestore.File{{Name: "app", Parts: []sqlitestore.Part{toast.Part()}}}})
		if err != nil {
			t.Fatal(err)
		}
		db, err := set.DB("app")
		if err != nil {
			t.Fatal(err)
		}
		return db, func() {
			if err := set.Close(context.WithoutCancel(t.Context())); err != nil {
				t.Error(err)
			}
		}
	}
	for _, c := range []struct {
		name   string
		stored bool
		pushes int
	}{
		{"which is on the disk", storetest.Stored, 1},
		{"which is lost", storetest.Lost, 0},
	} {
		start := func(t *testing.T) (r *rig, f *FakeSender, again func() (*rig, *FakeSender)) {
			t.Helper()
			dir := filepath.Join(t.TempDir(), "live")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			db, stop := open(t, sqlitestore.Create, dir)
			f = &FakeSender{}
			r = &rig{t: t, clock: NewClock(serviceStart), log: newCapture(), db: db}
			r.h = r.harness(testdata.Table(), WithSender(f))
			r.svc = r.h.Service()
			r.readyAt(5)
			r.everything(alice)
			r.subscribe(testdata.Session(alice), subscribeReq(newDevice(t, 1)))
			r.h.Advance(time.Minute)
			return r, f, func() (*rig, *FakeSender) {
				stop()
				db, stop := open(t, sqlitestore.Open, dir)
				t.Cleanup(stop)
				f2 := &FakeSender{}
				next := &rig{t: t, clock: r.clock, log: r.log, db: db}
				next.h = next.harness(testdata.Table(), WithSender(f2))
				next.svc = next.h.Service()
				next.svc.MarkReady()
				next.h.SetHead(5)
				next.h.Advance(time.Minute)
				return next, f2
			}
		}
		t.Run("at the app's raise, "+c.name, func(t *testing.T) {
			r, f, again := start(t)
			storetest.LoseTrack(t, r.db, c.stored)
			err := r.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error { return r.svc.Raise(ctx, tx, itemFailed("item:1")) })
			if !errors.Is(err, sqlitestore.ErrUnknown) {
				t.Fatalf("Save = %v, want ErrUnknown", err)
			}
			r2, f2 := again()
			if _, found := r2.open(alice, "item:1"); found != c.stored {
				t.Errorf("the toast after the restart: %v, want %v", found, c.stored)
			}
			if len(f.Sent()) != 0 || len(f2.Sent()) != c.pushes {
				t.Errorf("pushes = %d before the stop and %d after, want 0 and %d", len(f.Sent()), len(f2.Sent()), c.pushes)
			}
		})
		t.Run("at the pass that decides, "+c.name, func(t *testing.T) {
			r, f, again := start(t)
			r.raiseNow(itemFailed("item:1"))
			storetest.LoseTrack(t, r.db, c.stored)
			_ = r.h.driver.Step(t.Context()) // it ends with the file
			if n := len(f.Sent()); n != 0 {
				t.Fatalf("pushes of a decision nobody knows the end of = %d, want 0", n)
			}
			_, f2 := again()
			if n := len(f2.Sent()); n != 1 {
				t.Errorf("pushes after the restart = %d, want the one", n)
			}
		})
	}
}
