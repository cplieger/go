package sqlitestore_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
)

// A disk has changed some bytes of an index. The app opens and saves, and a search finds
// less than there is.
func TestCheck_isRemembered(t *testing.T) {
	c := config(t, file("app", people...))
	s := create(t, c)
	for i := range 400 {
		if err := add(db(t, s, "app"), fmt.Sprint("a rather long address ", i)); err != nil {
			t.Fatal(err)
		}
	}
	made := filepath.Join(t.TempDir(), "b.db")
	if err := db(t, s, "app").Backup(t.Context(), made); err != nil {
		t.Fatal(err)
	}
	closed(t, s)
	restore(t, c, made)
	closed(t, open(t, c))
	p := filepath.Join(c.Dir, "app.db")
	good, b := spoil(t, p)

	damaged := func(d *sqlitestore.DB) bool {
		t.Helper()
		return slices.Contains(codes(t, state(t, d).Conditions), sqlitestore.CondDamaged)
	}
	s = open(t, c)
	d := db(t, s, "app")
	if damaged(d) {
		t.Error("before a check nobody can know it")
	}
	if problems, err := d.Check(t.Context()); err != nil || len(problems) == 0 || !damaged(d) {
		t.Errorf("Check() = %v, %v, and State has it: %t", problems, err, damaged(d))
	}
	since := state(t, d).DamagedSince
	closed(t, s)
	kept := filepath.Join(c.Dir, "before-1", "files")
	then := time.Now().Add(-60 * 24 * time.Hour)
	if err := os.Chtimes(kept, then, then); err != nil {
		t.Fatal(err)
	}
	s = open(t, c)
	if _, err := os.Stat(kept); err != nil {
		t.Errorf("a start has removed what can have the last good copy: %v", err)
	}
	d = db(t, s, "app")
	if _, err := d.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := state(t, d).DamagedSince; got.UnixMilli() != since.UnixMilli() {
		t.Errorf("after a restart and another check it is damaged since %v, want %v", got, since)
	}
	closed(t, s)

	// Another file that takes its place is none that was found damaged.
	other := p + ".other"
	cp(t, p, other)
	if err := os.Rename(p, p+".away"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(other, p); err != nil {
		t.Fatal(err)
	}
	s = open(t, c)
	d = db(t, s, "app")
	if damaged(d) {
		t.Error("a file that nobody has checked counts as damaged")
	}
	if _, err := d.Check(t.Context()); err != nil || !damaged(d) {
		t.Errorf("Check() error = %v, and State has it: %t", err, damaged(d))
	}
	closed(t, s)
	if err := os.WriteFile(p, good, 0o600); err != nil { // in the same file, so the note is about it
		t.Fatal(err)
	}
	s = open(t, c)
	if d = db(t, s, "app"); !damaged(d) {
		t.Error("the note is gone before a check has found nothing")
	}
	if problems, err := d.Check(t.Context()); err != nil || len(problems) != 0 || damaged(d) {
		t.Errorf("after the repair: Check() = %v, %v, and State has it: %t", problems, err, damaged(d))
	}
	closed(t, s)
	if s = open(t, c); damaged(db(t, s, "app")) {
		t.Error("the note has outlived the damage")
	}
	closed(t, s)

	// A backup takes the place of a damaged file, on many disks under the number of that one.
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	s = open(t, c)
	if _, err := db(t, s, "app").Check(t.Context()); err != nil || !damaged(db(t, s, "app")) {
		t.Fatalf("Check() error = %v, and State has it: %t", err, damaged(db(t, s, "app")))
	}
	closed(t, s)
	if err := sqlitestore.Restore(t.Context(), c, sqlitestore.Restoring{File: "app", Backup: made}); err != nil {
		t.Fatal(err)
	}
	if s = open(t, c); damaged(db(t, s, "app")) {
		t.Error("a backup that came back counts as damaged")
	}
}

// spoil damages a file where only a check finds it, and returns what was in it and what is.
func spoil(t *testing.T, p string) (good, bad []byte) {
	t.Helper()
	good, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	bad = bytes.Clone(good)
	const page, leafOfAnIndex = 4096, 0x0a
	for at := page; at < len(bad); at += page {
		if bad[at] == leafOfAnIndex {
			copy(bad[at+page/2:], "zzzz")
		}
	}
	if err := os.WriteFile(p, bad, 0o600); err != nil {
		t.Fatal(err)
	}
	return good, bad
}

// The command on the server reads the whole store before it makes a backup. What it finds has to be
// known to the start after it, and still when a restore has failed and the damaged file is back.
func TestExamine_isRemembered(t *testing.T) {
	c := config(t, file("app", people...))
	s := create(t, c)
	for i := range 300 {
		if err := add(db(t, s, "app"), fmt.Sprint("a rather long address ", i)); err != nil {
			t.Fatal(err)
		}
	}
	closed(t, s)
	b := backupOf(t, c, "a")
	spoil(t, filepath.Join(c.Dir, "app.db"))
	all, err := sqlitestore.Examine(t.Context(), c)
	if err != nil || len(all) != 1 || len(all[0].Problems) == 0 {
		t.Fatalf("Examine() = %+v, %v, want problems", all, err)
	}
	known := func(when string) {
		t.Helper()
		s := open(t, c)
		defer closed(t, s)
		if state(t, db(t, s, "app")).DamagedSince.IsZero() {
			t.Errorf("%s: the next start does not know of the damage", when)
		}
	}
	known("after Examine")
	no := errors.New("the app says no")
	bad := c
	bad.Files = []sqlitestore.File{file("app", people...)}
	bad.Files[0].Parts[0].Restored = func(context.Context, *sqlitestore.Tx, *sqlitestore.Tx) error { return no }
	if err := sqlitestore.Restore(t.Context(), bad, sqlitestore.Restoring{File: "app", Backup: b}); !errors.Is(err, no) {
		t.Fatalf("Restore() error = %v, want %v", err, no)
	}
	known("after a restore that failed")
	restore(t, c, b)
	s = open(t, c)
	if got := state(t, db(t, s, "app")).DamagedSince; !got.IsZero() {
		t.Errorf("the file from the backup counts as damaged since %v", got)
	}
	closed(t, s)
}
