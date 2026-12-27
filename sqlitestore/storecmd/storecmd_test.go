package storecmd_test

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/go/sqlitestore/storecmd"
)

func config(t *testing.T, steps ...string) backup.Config {
	t.Helper()
	data := t.TempDir()
	return at(data, steps...)
}

func at(data string, steps ...string) backup.Config {
	all := []sqlitestore.Step{{SQL: "create table notes(id integer primary key autoincrement, body text not null) strict"}}
	for _, s := range steps {
		all = append(all, sqlitestore.Step{SQL: s})
	}
	files := []sqlitestore.File{{Name: "notes", Parts: []sqlitestore.Part{{Name: "app", Steps: all}}}, {Name: "accounts", Parts: []sqlitestore.Part{{Name: "app", Steps: all[:1]}}}}
	log := slog.New(slog.DiscardHandler)
	return backup.Config{App: "notes", Dir: filepath.Join(data, "backups"), Logger: log, Store: sqlitestore.Config{Dir: filepath.Join(data, "live"), Version: "1", Files: files, Logger: log}}
}

// with opens the store, runs do and closes it, as the app does.
func with(t *testing.T, c backup.Config, open func(context.Context, sqlitestore.Config) (*sqlitestore.Set, error), body string) (rows int) {
	t.Helper()
	s, err := open(t.Context(), c.Store)
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.DB("notes")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		if body != "" {
			if _, err := tx.ExecContext(ctx, "insert into notes(body) values(?)", body); err != nil {
				return err
			}
		}
		return tx.QueryRowContext(ctx, "select count(*) from notes").Scan(&rows)
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	return rows
}

func store(t *testing.T, c backup.Config, want int, says string, args ...string) string {
	t.Helper()
	var out, errs bytes.Buffer
	if got := storecmd.Run(t.Context(), c, args, &out, &errs); got != want {
		t.Errorf("store %v = %d, want %d\n%s%s", args, got, want, out.String(), errs.String())
	}
	if all := out.String() + errs.String(); !strings.Contains(all, says) {
		t.Errorf("store %v says\n%swant %q in it", args, all, says)
	}
	if want == storecmd.Done && errs.Len() > 0 {
		t.Errorf("store %v went well and says to the errors: %s", args, errs.String())
	}
	return out.String()
}

func TestRun_aDayWithTheStore(t *testing.T) {
	c := config(t)
	with(t, c, sqlitestore.Create, "a")
	store(t, c, storecmd.Done, "accounts: in order.", "check")
	made := store(t, c, storecmd.Done, "by_hand", "backup")
	if n := strings.Count(made, "\n"); n != 2 {
		t.Errorf("a backup says %d lines, want one for each file:\n%s", n, made)
	}
	with(t, c, sqlitestore.Open, "b")
	list := strings.Split(store(t, c, storecmd.Done, "notes-accounts-", "backups"), "\n")
	name, _, _ := strings.Cut(list[0], " ")
	store(t, c, storecmd.Done, "Taken back", "restore", name)
	if n := with(t, c, sqlitestore.Open, ""); n != 1 {
		t.Errorf("after the restore there are %d rows, want 1", n)
	}
	store(t, c, storecmd.Done, "To undo this", "back")
	if n := with(t, c, sqlitestore.Open, ""); n != 2 {
		t.Errorf("after going back there are %d rows, want 2", n)
	}
	store(t, c, storecmd.Done, "new and empty", "reset", "notes")
	if n := with(t, c, sqlitestore.Open, ""); n != 0 {
		t.Errorf("after the reset there are %d rows, want 0", n)
	}
	store(t, c, storecmd.Done, "Done", "back")
	if n := with(t, c, sqlitestore.Open, ""); n != 2 {
		t.Errorf("after going back from the reset there are %d rows, want 2", n)
	}
}

func TestRun_whatAPersonHasToKnow(t *testing.T) {
	c := config(t)
	store(t, c, storecmd.Failed, "Is the disk mounted?", "check")
	with(t, c, sqlitestore.Create, "a")
	store(t, c, storecmd.Failed, "nothing to go back to", "back")
	store(t, c, storecmd.Failed, "no such backup", "restore", "nobody.db")
	store(t, c, storecmd.Done, "There is no backup in", "backups")
	store(t, c, storecmd.Usage, "no command", "repair")
	store(t, c, storecmd.Usage, "takes no --force", "check", "--force")
	store(t, c, storecmd.Usage, "restore NAME... [--trusted] [--without-today]", "restore")
	store(t, c, storecmd.Failed, "no file", "reset", "nobody")
	store(t, c, storecmd.Done, "The files of the store are: notes, accounts.")

	s, err := sqlitestore.Open(t.Context(), c.Store)
	if err != nil {
		t.Fatal(err)
	}
	store(t, c, storecmd.Failed, "Stop it first", "check")
	if err := s.Close(t.Context()); err != nil {
		t.Fatal(err)
	}

	// The next version looks and changes nothing.
	next := at(filepath.Dir(c.Dir), "create table two(x int) strict")
	store(t, next, storecmd.Done, "The next start of this version updates it", "check")
	store(t, next, storecmd.Failed, "would update the store first", "backup")
	store(t, c, storecmd.Done, "notes: in order.\n", "check")
	with(t, next, sqlitestore.Open, "")
	store(t, c, storecmd.Failed, "a newer version of notes wrote it", "check")
	made := store(t, next, storecmd.Done, "", "backup")
	newer, _, _ := strings.Cut(made, " ")
	store(t, next, storecmd.Failed, "Run this command with that version", "back")
	store(t, c, storecmd.Done, "Done", "back")
	store(t, c, storecmd.Done, "notes: in order.", "check")

	store(t, c, storecmd.Failed, "Install that version, then take it back", "restore", newer)
	made = store(t, c, storecmd.Done, "", "backup")
	name, _, _ := strings.Cut(made, " ")
	if err := os.WriteFile(filepath.Join(c.Store.Dir, "notes.db"), []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	store(t, c, storecmd.Failed, "notes: damaged", "check")
	store(t, c, storecmd.Failed, "add --without-today", "restore", name)
	if err := os.Chmod(filepath.Join(c.Dir, name), 0o666); err != nil {
		t.Fatal(err)
	}
	store(t, c, storecmd.Failed, "add --trusted", "restore", name, "--without-today")
	store(t, c, storecmd.Done, "Taken back", "restore", name, "--without-today", "--trusted")
	store(t, c, storecmd.Done, "notes: in order.", "check")
}
