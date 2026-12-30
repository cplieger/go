package backup

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
)

// The app stops right after a backup is in its place.
func TestFinished_afterAStop(t *testing.T) {
	data := t.TempDir()
	quiet := slog.New(slog.DiscardHandler)
	steps := []sqlitestore.Step{{SQL: "create table notes(id integer primary key) strict"}}
	c := Config{App: "notes", Dir: filepath.Join(data, "backups"), Logger: quiet, Store: sqlitestore.Config{
		Dir: filepath.Join(data, "live"), Version: "1", Logger: quiet,
		Files: []sqlitestore.File{{Name: "notes", Parts: []sqlitestore.Part{{Name: "app", Steps: steps}}}},
	}}
	set, err := sqlitestore.Create(t.Context(), c.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close(context.Background())
	c.Open = func() *sqlitestore.Set { return set }
	b, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	made, err := b.Run(t.Context(), ByHand, "")
	if err != nil {
		t.Fatal(err)
	}
	stopped, stop := context.WithCancel(t.Context())
	stop()
	if x, err := b.finished(stopped, c.Dir, made[0].Name); err != nil || x.Name != made[0].Name {
		t.Errorf("finished() = %+v, %v, want the backup", x, err)
	}
	if _, err := os.Stat(filepath.Join(c.Dir, made[0].Name)); err != nil {
		t.Errorf("the backup is gone: %v", err)
	}
}

// While somebody reads how an old wish went, another one is asked for.
func TestSettle_leavesWhatWaits(t *testing.T) {
	data := t.TempDir()
	quiet := slog.New(slog.DiscardHandler)
	store := sqlitestore.Config{Dir: filepath.Join(data, "live"), Version: "1", Logger: quiet, Files: []sqlitestore.File{{Name: "notes"}}}
	b, err := New(Config{App: "notes", Dir: filepath.Join(data, "backups"), Logger: quiet, Store: store, Open: func() *sqlitestore.Set { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(store.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		asked time.Time
		over  bool
	}{{time.Now(), false}, {time.Now().Add(-2 * time.Hour), true}} {
		if err := b.write(t.Context(), wish{Asked: tt.asked}); err != nil {
			t.Fatal(err)
		}
		if w, ok, err := b.settle(t.Context()); err != nil || !ok || w.Ended.IsZero() == tt.over {
			t.Errorf("a wish of %v: settle() = %+v, %v, %v, want it over: %v", tt.asked, w, ok, err, tt.over)
		}
	}
}
