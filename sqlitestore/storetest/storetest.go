// Package storetest helps the tests of an app that keeps its data with
// sqlitestore. It makes stores in the folder of a test, lets a save or a read
// fail when the test says so, and holds the app's tables and queries against the
// rules that no start checks.
//
// Every function reports through the test and returns only what the test goes on
// with. docs/testing.md shows each of them.
package storetest

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cplieger/go/sqlitestore"
)

// Create makes a store with these files in a folder of the test and closes it
// when the test ends. For the app's own opening function, use a folder below
// t.TempDir() instead.
func Create(t testing.TB, files ...sqlitestore.File) *sqlitestore.Set {
	t.Helper()
	set, err := sqlitestore.Create(t.Context(), sqlitestore.Config{
		Dir: filepath.Join(t.TempDir(), "live"), Version: "test", Files: files,
	})
	if err != nil {
		t.Fatalf("storetest: make the store: %v", err)
	}
	t.Cleanup(func() {
		if err := set.Close(context.Background()); err != nil {
			t.Errorf("storetest: close the store: %v", err)
		}
	})
	return set
}

// DB is [Create] for a store of one file.
func DB(t testing.TB, parts ...sqlitestore.Part) *sqlitestore.DB {
	t.Helper()
	db, err := Create(t, sqlitestore.File{Name: "test", Parts: parts}).DB("test")
	if err != nil {
		t.Fatalf("storetest: open the file: %v", err)
	}
	return db
}

// Folder copies the files of a live folder that the last release left, kept in
// the repository, into the test and returns the copy, for the app's own opening
// function. What opens it is this release, so its steps run on the old rows. A
// folder without a .db file fails the test: the app would make a new store.
func Folder(t testing.TB, kept string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "live")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("storetest: %v", err)
	}
	files, err := os.ReadDir(kept)
	if err != nil {
		t.Fatalf("storetest: read the kept folder: %v", err)
	}
	found := false
	for _, f := range files {
		if !f.Type().IsRegular() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(kept, f.Name())) // #nosec G304 -- the test names its own folder
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, f.Name()), b, 0o600) // #nosec G703 -- one name of the folder just listed
		}
		if err != nil {
			t.Fatalf("storetest: copy the kept folder: %v", err)
		}
		found = found || strings.HasSuffix(f.Name(), ".db")
	}
	if !found {
		t.Fatalf("storetest: %s holds no .db file", kept)
	}
	return dir
}
