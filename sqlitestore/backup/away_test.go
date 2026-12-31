package backup_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/sqlitestore/backup"
)

// Somebody renames the data folder while the app runs, with the backups in it. A new folder in
// its place would take the old one in when they move it back.
func TestRun_theDataFolderIsAway(t *testing.T) {
	a := newApp(t, nil)
	data := filepath.Dir(a.c.Dir) // the live folder and the backups lie in it
	a.start(t)
	a.run(t, backup.ByHand)
	if err := os.Rename(data, data+".old"); err != nil {
		t.Fatal(err)
	}

	a.b.Next(t.Context(), time.Now(), 3)
	if _, err := a.b.Run(t.Context(), backup.Nightly, ""); !errors.Is(err, backup.ErrFolderGone) {
		t.Errorf("Run() error = %v, want %v", err, backup.ErrFolderGone)
	}
	if err := a.b.MoveTo(t.Context(), ""); !errors.Is(err, backup.ErrFolderGone) {
		t.Errorf("MoveTo() error = %v, want %v", err, backup.ErrFolderGone)
	}
	if _, err := os.Lstat(data); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("something was made in the place of the data folder: %v", err)
	}
	if s := a.b.State(time.Now()); !slices.ContainsFunc(s.Conditions, func(c health.Condition) bool { return c.Code == backup.CondFolderGone }) {
		t.Errorf("the backups say %v, want %s", s.Conditions, backup.CondFolderGone)
	}

	if err := os.Rename(data+".old", data); err != nil {
		t.Fatal(err)
	}
	if made := a.run(t, backup.Nightly); len(made) != 2 {
		t.Errorf("a night has made %v with the folder back, want one of each file", made)
	}
}
