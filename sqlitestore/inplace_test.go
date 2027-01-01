package sqlitestore_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/internal/testhook"
)

// Somebody deletes the folder of an open store, or puts another file into it. No save may be
// told as saved then, and nothing may come from the other file.
func TestSave_theFileIsNotInItsPlace(t *testing.T) {
	away := func(p string) (back func() error, err error) {
		return func() error { return os.Rename(p+"-away", p) }, os.Rename(p, p+"-away")
	}
	for name, take := range map[string]func(dir, live string) (back func() error, err error){
		"the folder is deleted": func(dir, _ string) (func() error, error) { return nil, os.RemoveAll(dir) },
		"the folder is renamed": func(dir, _ string) (func() error, error) { return away(dir) },
		"the file is away":      func(_, live string) (func() error, error) { return away(live) },
		"the log is deleted":    func(_, live string) (func() error, error) { return nil, os.Remove(live + "-wal") },
		"an empty folder is there": func(dir, _ string) (func() error, error) {
			back, err := away(dir)
			return func() error { return errors.Join(os.Remove(dir), back()) }, errors.Join(err, os.Mkdir(dir, 0o700))
		},
		"another file is in its place": func(_, live string) (func() error, error) {
			b, err := os.ReadFile(live)
			back, e := away(live)
			return back, errors.Join(err, e, os.WriteFile(live, b, 0o600))
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := config(t, file("app", people...))
			var said bytes.Buffer
			c.Logger = slog.New(slog.NewTextHandler(&said, nil))
			d := db(t, create(t, c), "app")
			if err := add(d, "before"); err != nil {
				t.Fatal(err)
			}
			want(t, d, "before")
			back, err := take(c.Dir, filepath.Join(c.Dir, "app.db"))
			if err != nil {
				t.Fatal(err)
			}

			for range 2 {
				if err := add(d, "after"); !errors.Is(err, sqlitestore.ErrGone) {
					t.Errorf("Save() error = %v, want %v", err, sqlitestore.ErrGone)
				}
			}
			want(t, d, "before")
			s, _ := d.State(t.Context())
			if !s.Gone || s.Failed != 2 || !slices.Contains(codes(t, s.Conditions), sqlitestore.CondGone) {
				t.Errorf("State() = %+v, want %s and two saves that failed", s, sqlitestore.CondGone)
			}
			if n := strings.Count(said.String(), "sqlitestore.file.not_in_place"); n != 1 {
				t.Errorf("told %d times, want once: %s", n, said.String())
			}
			// A second read at the same moment needs a connection of its own, which would open what
			// lies there now. It waits for the one that is open.
			err = d.Read(t.Context(), func(context.Context, *sqlitestore.Tx) error {
				ctx, stop := context.WithTimeout(context.Background(), 50*time.Millisecond)
				defer stop()
				return d.Read(ctx, func(context.Context, *sqlitestore.Tx) error { return nil })
			})
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("a second read at once: %v, want that it waits for the first", err)
			}
			if _, err := d.Check(t.Context()); !errors.Is(err, sqlitestore.ErrGone) {
				t.Errorf("Check() error = %v, want %v", err, sqlitestore.ErrGone)
			}
			if err := d.Backup(t.Context(), filepath.Join(t.TempDir(), "b.db")); !errors.Is(err, sqlitestore.ErrGone) {
				t.Errorf("Backup() error = %v, want %v", err, sqlitestore.ErrGone)
			}
			if back == nil {
				return
			}

			if err := back(); err != nil {
				t.Fatal(err)
			}
			if err := add(d, "again"); err != nil {
				t.Errorf("Save() with the file back in its place error = %v", err)
			}
			want(t, d, "before", "again")
			if s := state(t, d); s.Gone || len(s.Conditions) != 0 || !strings.Contains(said.String(), "sqlitestore.file.back") {
				t.Errorf("State() with the file back in its place = %+v, told: %s", s, said.String())
			}
		})
	}
}

// Nobody has read yet, so no connection is open that a read could use.
func TestRead_theFirstOneOfAFileThatIsGone(t *testing.T) {
	c := config(t, file("app", people...))
	d := db(t, create(t, c), "app")
	if err := os.RemoveAll(c.Dir); err != nil {
		t.Fatal(err)
	}
	err := d.Read(t.Context(), func(context.Context, *sqlitestore.Tx) error { return nil })
	if !errors.Is(err, sqlitestore.ErrGone) {
		t.Errorf("Read() error = %v, want %v", err, sqlitestore.ErrGone)
	}
	if _, err := os.Lstat(c.Dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("something was made in the place of the store: %v", err)
	}
}

// The folder goes in the middle of a save, so nobody can say that it was kept, and the store
// still closes.
func TestSave_theFileGoesDuringTheCommit(t *testing.T) {
	for name, end := range map[string]func(commit func() error) error{
		"the save ends well":              func(commit func() error) error { return commit() },
		"nobody knows how the save ended": func(func() error) error { return errors.New("the disk is gone") },
	} {
		t.Run(name, func(t *testing.T) {
			c := config(t, file("app", people...))
			s := create(t, c)
			d := db(t, s, "app")
			defer testhook.Set(d, testhook.Hooks{Commit: func(commit func() error) error {
				return errors.Join(end(commit), os.RemoveAll(c.Dir))
			}})()
			if err := add(d, "a"); !errors.Is(err, sqlitestore.ErrGone) && !errors.Is(err, sqlitestore.ErrUnknown) {
				t.Errorf("Save() error = %v, want that it is not told as saved", err)
			}
			closed(t, s)
		})
	}
}

// A disk that drops out first has no file and then answers with an error. That is no sign that
// the file is back.
func TestSave_theFileIsGoneAndNobodyCanLook(t *testing.T) {
	c := config(t, file("app", people...))
	d := db(t, create(t, c), "app")
	if err := os.Rename(c.Dir, c.Dir+"-away"); err != nil {
		t.Fatal(err)
	}
	if err := add(d, "a"); !errors.Is(err, sqlitestore.ErrGone) {
		t.Fatalf("Save() error = %v, want %v", err, sqlitestore.ErrGone)
	}
	if err := os.Symlink(c.Dir, c.Dir); err != nil { // it leads to itself, so nobody can look
		t.Fatal(err)
	}
	if err := add(d, "a"); !errors.Is(err, sqlitestore.ErrGone) {
		t.Errorf("Save() error = %v while nobody can look, want %v", err, sqlitestore.ErrGone)
	}
	if err := errors.Join(os.Remove(c.Dir), os.Rename(c.Dir+"-away", c.Dir)); err != nil {
		t.Fatal(err)
	}
	if err := add(d, "a"); err != nil {
		t.Errorf("Save() with the file back in its place error = %v", err)
	}
}
