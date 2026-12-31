package sqlitestore_test

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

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

func TestCreateAnew(t *testing.T) {
	c := config(t, file("app", people...))
	c.Signs = []string{filepath.Join(filepath.Dir(c.Dir), "notes.key")}
	if err := os.WriteFile(c.Signs[0], []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := sqlitestore.CreateAnew(t.Context(), c)
	if err != nil {
		t.Fatalf("CreateAnew() error = %v", err)
	}
	closed(t, s)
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
