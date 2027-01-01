package sqlitestore_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
)

// The disk with the live files is gone, and something else of the app is still there.
func TestCreate_afterALoss(t *testing.T) {
	const keyFile, share, all = "notes.key", "share", "all"
	for name, tt := range map[string]struct {
		left []string // below the folder that has the live one
		lost bool
	}{
		"nothing":                           {nil, false},
		"an empty folder for the backups":   {[]string{"backups/"}, false},
		"what each new disk has":            {[]string{"backups/lost+found/"}, false},
		"a backup":                          {[]string{"backups/notes-20261227T010000Z.db"}, true},
		"the name of the folder with them":  {[]string{"backups/elsewhere"}, true},
		"a backup in a folder of the app's": {[]string{share + "/notes-20261227T010000Z.db"}, true},
		"the key":                           {[]string{keyFile}, true},
		"a backup in a folder of all apps":  {[]string{all + "/other-20261227T010000Z.db", all + "/notes-20261227T010000Z.db"}, true},
		"only one of another app there":     {[]string{all + "/other-20261227T010000Z.db"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			c := config(t, file("app", people...))
			at := filepath.Dir(c.Dir)
			c.Signs = []string{filepath.Join(at, keyFile), filepath.Join(at, share), filepath.Join(at, all, "notes-*.db")}
			for _, p := range tt.left {
				isFile := p[len(p)-1] != '/'
				dir := filepath.Join(at, p)
				if isFile {
					dir = filepath.Dir(dir)
				}
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if isFile {
					if err := os.WriteFile(filepath.Join(at, p), []byte("SQLite format 3\x00..."), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			s, err := sqlitestore.Create(t.Context(), c)
			if errors.Is(err, sqlitestore.ErrLost) != tt.lost || (err == nil) == tt.lost {
				t.Fatalf("Create() error = %v, want that something is lost: %t", err, tt.lost)
			}
			if !tt.lost {
				closed(t, s)
				return
			}
			if left, err := filepath.Glob(filepath.Join(c.Dir, "*.db*")); err != nil || len(left) > 0 {
				t.Errorf("a refused Create() has made %v, %v", left, err)
			}
			// A person has said that it begins with nothing.
			if err := sqlitestore.Reset(t.Context(), c, "app"); err != nil {
				t.Fatalf("Reset() error = %v", err)
			}
			closed(t, open(t, c))
			if _, err := sqlitestore.Create(t.Context(), c); !errors.Is(err, sqlitestore.ErrExists) {
				t.Errorf("Create() beside a store error = %v, want %v", err, sqlitestore.ErrExists)
			}
		})
	}
}

// Somebody starts the app twice after a loss, and the second start still knows of it.
func TestCreateAnew_remembersTheLoss(t *testing.T) {
	keyed := func(t *testing.T) sqlitestore.Config {
		t.Helper()
		c := config(t, file("app", people...), file("accounts", people...))
		c.Signs = []string{filepath.Join(filepath.Dir(c.Dir), "notes.key")}
		return c
	}
	lost := func(t *testing.T, when string, s *sqlitestore.Set, want bool) (since time.Time) {
		t.Helper()
		if s.Lost() != want {
			t.Errorf("%s: Lost() = %t, want %t", when, s.Lost(), want)
		}
		for _, name := range []string{"app", "accounts"} {
			all := state(t, db(t, s, name)).Conditions
			if slices.Contains(codes(t, all), sqlitestore.CondLost) != want {
				t.Errorf("%s: the conditions of %s are %v, want %s among them: %t", when, name, all, sqlitestore.CondLost, want)
			}
			if want && len(all) > 0 {
				since = all[0].Since
			}
		}
		return since
	}
	c := keyed(t)
	if err := os.WriteFile(c.Signs[0], []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := sqlitestore.CreateAnew(t.Context(), c)
	if err != nil {
		t.Fatalf("CreateAnew() error = %v", err)
	}
	since := lost(t, "at the first start", s, true)
	copied := filepath.Join(t.TempDir(), "b.db")
	if err := db(t, s, "app").Backup(t.Context(), copied); err != nil {
		t.Fatal(err)
	}
	closed(t, s)

	s = open(t, c)
	if again := lost(t, "at the second", s, true); !again.Equal(since) {
		t.Errorf("lost since %v, want %v as at the first start", again, since)
	}
	if err := s.StartFresh(t.Context()); err != nil {
		t.Fatalf("StartFresh() error = %v", err)
	}
	lost(t, "after the choice", s, false)
	closed(t, s)
	s = open(t, c)
	lost(t, "at the start after it", s, false)
	closed(t, s)

	// A new version brings another file before anybody has chosen. Then a backup ends it, also
	// for the files that had none.
	c = keyed(t)
	if err := os.WriteFile(c.Signs[0], []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, err = sqlitestore.CreateAnew(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	c.Files = append(c.Files, file("more", people...))
	s = open(t, c)
	lost(t, "with a file more", s, true)
	closed(t, s)
	if err := sqlitestore.Restore(t.Context(), c, sqlitestore.Restoring{File: "app", Backup: copied}); err != nil {
		t.Fatalf("Restore() error = %v", err)
	}
	s = open(t, c)
	lost(t, "with a backup", s, false)
	closed(t, s)

	if s, err = sqlitestore.CreateAnew(t.Context(), keyed(t)); err != nil {
		t.Fatal(err)
	}
	lost(t, "where nothing was lost", s, false)
	closed(t, s)
}

// The key lies on another disk, which is not there yet either.
func TestCreate_besideALinkToADiskThatIsAway(t *testing.T) {
	c := config(t, file("app", people...))
	c.Signs = []string{filepath.Join(filepath.Dir(c.Dir), "notes.key")}
	if err := os.Symlink(filepath.Join(t.TempDir(), "disk", "notes.key"), c.Signs[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlitestore.Create(t.Context(), c); !errors.Is(err, sqlitestore.ErrLost) {
		t.Errorf("Create() error = %v, want %v", err, sqlitestore.ErrLost)
	}
	s, err := sqlitestore.CreateAnew(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	if s = open(t, c); !s.Lost() {
		t.Error("the next start knows nothing of the loss")
	}
}

// One of two files is damaged, and a person makes it anew. The other has all it had, so nothing
// may ask for a backup in its place.
func TestReset_ofOneFileIsNoLoss(t *testing.T) {
	c := config(t, file("app", people...), file("accounts", people...))
	c.Signs = []string{filepath.Join(filepath.Dir(c.Dir), "notes.key")}
	s := create(t, c)
	closed(t, s)
	if err := errors.Join(os.WriteFile(c.Signs[0], []byte("x"), 0o600), os.WriteFile(filepath.Join(c.Dir, "accounts.db"), []byte("no database"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := sqlitestore.Reset(t.Context(), c, "accounts"); err != nil {
		t.Fatal(err)
	}
	s = open(t, c)
	for _, name := range []string{"app", "accounts"} {
		if all := state(t, db(t, s, name)).Conditions; s.Lost() || len(all) > 0 {
			t.Errorf("after the reset of one file: Lost() = %t, and %s has %v, want nothing", s.Lost(), name, all)
		}
	}
}

// Somebody has mounted two folders below the one for backups, and the data is gone. What others
// have there is no sign.
func TestLeft(t *testing.T) {
	c := config(t, file("app", people...))
	s := create(t, c)
	place := t.TempDir()
	for _, dir := range []string{"nas", "stick", "others", "lost+found"} {
		if err := os.Mkdir(filepath.Join(place, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"nas/notes-1.db", "nas/notes-2.db", "others/films-1.db", "lost+found/notes-3.db"} {
		if err := db(t, s, "app").Backup(t.Context(), filepath.Join(place, name)); err != nil {
			t.Fatal(err)
		}
	}
	closed(t, s)
	key := filepath.Join(place, "notes.key")
	if err := errors.Join(os.WriteFile(key, []byte("x"), 0o600), os.WriteFile(filepath.Join(place, "others", "elsewhere"), []byte("/backups/films"), 0o600),
		os.Mkdir(filepath.Join(place, "nas", "notes-0.db"), 0o700), // nobody can read it as a file
		os.Symlink(filepath.Join(place, "gone"), filepath.Join(place, "link")), os.RemoveAll(c.Dir)); err != nil {
		t.Fatal(err)
	}
	star := filepath.Join(place, "*", "notes-*.db")
	c.Signs = []string{key, filepath.Join(place, "notes-*.db"), star, filepath.Join(place, "nobody", "*", "notes-*.db")}
	if at, err := sqlitestore.Left(t.Context(), c); err != nil || !slices.Equal(at, []string{key, filepath.Join(place, "nas")}) {
		t.Errorf("Left() = %v, %v, want the key and the one folder with backups of the app", at, err)
	}
	c.Signs = []string{star}
	if _, err := sqlitestore.Create(t.Context(), c); !errors.Is(err, sqlitestore.ErrLost) {
		t.Errorf("Create() error = %v, want %v", err, sqlitestore.ErrLost)
	}
	if err := os.RemoveAll(filepath.Join(place, "nas")); err != nil {
		t.Fatal(err)
	}
	if at, err := sqlitestore.Left(t.Context(), c); err != nil || at != nil {
		t.Errorf("Left() = %v, %v, want nothing", at, err)
	}
	closed(t, create(t, c))
}

// Somebody has put a copy of the backups into a folder of its own, or only the smallest of SQLite's
// three files is left.
func TestCreate_besideTheLastTraces(t *testing.T) {
	c := config(t, file("app", people...))
	backups := filepath.Join(filepath.Dir(c.Dir), "backups")
	apart := filepath.Join(backups, "before the update")
	if err := errors.Join(os.MkdirAll(apart, 0o700), os.Mkdir(filepath.Join(backups, "lost+found"), 0o700), os.Mkdir(filepath.Join(apart, "app.db"), 0o700), os.MkdirAll(c.Dir, 0o700)); err != nil {
		t.Fatal(err)
	}
	closed(t, create(t, c))
	s := open(t, c)
	if err := db(t, s, "app").Backup(t.Context(), filepath.Join(apart, "app-1.db")); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	if err := os.RemoveAll(c.Dir); err != nil {
		t.Fatal(err)
	}
	if at, err := sqlitestore.Left(t.Context(), c); err != nil || !slices.Equal(at, []string{apart}) {
		t.Errorf("Left() = %v, %v, want %s", at, err, apart)
	}
	if _, err := sqlitestore.Create(t.Context(), c); !errors.Is(err, sqlitestore.ErrLost) {
		t.Errorf("Create() error = %v, want %v", err, sqlitestore.ErrLost)
	}
	if err := errors.Join(os.RemoveAll(apart), os.MkdirAll(c.Dir, 0o700), os.WriteFile(filepath.Join(c.Dir, "app.db-shm"), make([]byte, 32768), 0o600)); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlitestore.Create(t.Context(), c); !errors.Is(err, sqlitestore.ErrExists) {
		t.Errorf("Create() beside a -shm alone error = %v, want %v", err, sqlitestore.ErrExists)
	}
	if err := sqlitestore.Reset(t.Context(), c, "app"); err != nil {
		t.Errorf("Reset() error = %v", err)
	}
	closed(t, open(t, c))
}

// What cannot be read is no sign that nothing is there.
func TestCreate_besideWhatNobodyCanRead(t *testing.T) {
	c := config(t, file("app", people...))
	loop := filepath.Join(filepath.Dir(c.Dir), "loop") // it leads to itself, so nobody can look
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	c.Signs = []string{loop}
	if _, err := sqlitestore.Create(t.Context(), c); !errors.Is(err, syscall.ELOOP) {
		t.Errorf("Create() error = %v, want %v", err, syscall.ELOOP)
	} else if got := sqlitestore.PlaceOf(err); got != loop {
		t.Errorf("PlaceOf() = %q, want %q", got, loop)
	}
	c.Signs = []string{filepath.Join(loop, "*", "app-*.db")}
	if _, err := sqlitestore.Create(t.Context(), c); sqlitestore.PlaceOf(err) != loop {
		t.Errorf("PlaceOf() = %q, want the folder above the star, %q", sqlitestore.PlaceOf(err), loop)
	}
	if got := sqlitestore.PlaceOf(sqlitestore.ErrLost); got != "" {
		t.Errorf("PlaceOf() of another error = %q, want nothing", got)
	}
}

// An app that kept its data in another database before has copies of that one there.
func TestCreate_besideAnotherDatabase(t *testing.T) {
	c := config(t, file("app", people...))
	old := filepath.Join(filepath.Dir(c.Dir), "backups")
	if err := errors.Join(os.Mkdir(old, 0o700), os.WriteFile(filepath.Join(old, "app-20261101.db"), []byte("another database, with some text"), 0o600)); err != nil {
		t.Fatal(err)
	}
	s, err := sqlitestore.Create(t.Context(), c)
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	closed(t, s)
}
