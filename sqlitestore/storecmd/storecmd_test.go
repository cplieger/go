package storecmd_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/go/sqlitestore/settings"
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
	if want != storecmd.Done {
		return out.String() + errs.String()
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
	store(t, c, storecmd.Done, "What was there before stays until", "back")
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

// The app keeps one backup by hand of a file, and none of the other. The command does not go by
// the number, for it can be one from before a person has chosen another.
func TestRun_aBackupRemovesNone(t *testing.T) {
	c := config(t)
	c.Keep = map[string]backup.Keep{"notes": {ByHand: 1}, "accounts": {ByHand: backup.None}}
	with(t, c, sqlitestore.Create, "a")
	for range 3 {
		store(t, c, storecmd.Done, "by_hand", "backup")
	}
	all, err := filepath.Glob(filepath.Join(c.Dir, "*.db"))
	if err != nil || len(all) != 3 {
		t.Errorf("three times store backup have left %d backups, %v, want 3 of the one file", len(all), err)
	}
}

func TestRun_whatAPersonHasToKnow(t *testing.T) {
	c := config(t)
	store(t, c, storecmd.Failed, "Is the disk mounted?", "check")
	with(t, c, sqlitestore.Create, "a")
	store(t, c, storecmd.Failed, "nothing to go back to", "back")
	store(t, c, storecmd.Failed, "no such backup", "restore", "nobody.db")
	store(t, c, storecmd.Done, "There is no backup in", "backups")
	if said := store(t, c, storecmd.Usage, "no such command", "s3cret"); strings.Contains(said, "s3cret") {
		t.Errorf("a word that is no command is repeated, and can be a secret: %s", said)
	}
	store(t, c, storecmd.Usage, "check does not take one of these options. Write it as: notes store check", "check", "--force")
	store(t, c, storecmd.Usage, "restore NAME... [--from=FOLDER] [--without-today=FILE]", "restore")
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
	store(t, c, storecmd.Failed, "add --without-today=notes", "restore", name)
	if err := os.Chmod(filepath.Join(c.Dir, name), 0o666); err != nil {
		t.Fatal(err)
	}
	store(t, c, storecmd.Done, "Taken back", "restore", name, "--without-today=notes")
	store(t, c, storecmd.Done, "notes: in order.", "check")
}

// first is the first word of each line.
func first(out string) (all []string) {
	for l := range strings.Lines(out) {
		w, _, _ := strings.Cut(strings.TrimSpace(l), " ")
		all = append(all, w)
	}
	return all
}

func TestRun_theWrongBackupFirst(t *testing.T) {
	c := config(t)
	with(t, c, sqlitestore.Create, "a")
	name := first(store(t, c, storecmd.Done, "", "backup"))[0]
	with(t, c, sqlitestore.Open, "since the backup")
	for range 2 {
		store(t, c, storecmd.Done, "What was there before stays until", "restore", name)
	}
	list := first(store(t, c, storecmd.Done, "by: restore  notes", "backups"))
	if len(list) != 4 || list[2] != "before-2" {
		t.Fatalf("backups lists %v, want two backups and two states", list)
	}
	store(t, c, storecmd.Done, "Done", "back", list[3])
	if n := with(t, c, sqlitestore.Open, ""); n != 2 {
		t.Errorf("there are %d rows, want what was saved since the backup too", n)
	}
	store(t, c, storecmd.Failed, "nothing to go back to", "back", "nobody")
}

func TestRun_theShareIsGone(t *testing.T) {
	c := config(t)
	own := c.Dir
	c.Dir = "" // it is the same one
	with(t, c, sqlitestore.Create, "a")
	name := first(store(t, c, storecmd.Done, "", "backup"))[0]
	b, err := backup.New(backup.Config{App: c.App, Store: c.Store, Open: func() *sqlitestore.Set { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	nas := filepath.Join(t.TempDir(), "nas")
	if err := errors.Join(os.Mkdir(nas, 0o700), b.MoveTo(t.Context(), nas), os.RemoveAll(nas)); err != nil {
		t.Fatal(err)
	}
	store(t, c, storecmd.Failed, nas+", is not there", "backups")
	store(t, c, storecmd.Failed, "store backups --from="+own, "restore", name)
	store(t, c, storecmd.Done, name, "backups", "--from="+own)
	store(t, c, storecmd.Done, "Taken back", "restore", name, "--from="+own)
	store(t, c, storecmd.Usage, "backups does not take one of these options. Write it as: notes store backups [--from=FOLDER]", "backups", "--from=")
}

// The disk with the data is gone, and the backups are on a stick. The app says "store backups lists
// the backups", and that has to be true.
func TestRun_listsWhatOtherFoldersHave(t *testing.T) {
	c := config(t)
	mounts := filepath.Join(filepath.Dir(c.Dir), "mounted")
	usb := filepath.Join(mounts, "my book")
	if err := errors.Join(os.MkdirAll(usb, 0o700), os.Mkdir(filepath.Join(mounts, "empty"), 0o700)); err != nil {
		t.Fatal(err)
	}
	c.Store.Signs = []string{filepath.Join(mounts, "*", "notes-*.db")}
	with(t, c, sqlitestore.Create, "a")
	name := first(store(t, c, storecmd.Done, "", "backup"))[0]
	store(t, c, storecmd.Done, name, "backups")
	if out := store(t, c, storecmd.Done, "", "backups"); strings.Contains(out, "--from") {
		t.Errorf("with backups in its own folder the command speaks of others: %s", out)
	}
	all, err := filepath.Glob(filepath.Join(c.Dir, "*.db"))
	if err != nil || len(all) != 2 {
		t.Fatalf("there are %v, %v, want two backups", all, err)
	}
	for _, p := range all {
		if err := os.Rename(p, filepath.Join(usb, filepath.Base(p))); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.RemoveAll(c.Store.Dir); err != nil {
		t.Fatal(err)
	}
	out := store(t, c, storecmd.Done, "In "+usb+". To take one back, add '--from="+usb+"':\n"+name, "backups")
	if strings.Contains(out, "empty") {
		t.Errorf("a folder without backups is named: %s", out)
	}
	store(t, c, storecmd.Done, "Taken back", "restore", name, "--from="+usb)
}

func TestRun_otherVersions(t *testing.T) {
	c := config(t)
	with(t, c, sqlitestore.Create, "a")
	name := first(store(t, c, storecmd.Done, "", "backup"))[0]
	next := at(filepath.Dir(c.Dir), "create table two(x int) strict")
	with(t, next, sqlitestore.Open, "b")
	// It is the file of today that is newer, not the backup.
	store(t, c, storecmd.Failed, "cannot read today's file", "restore", name)
	store(t, c, storecmd.Done, "Taken back", "restore", name, "--without-today=notes")
}

// The app alone has the key then, and whoever stops it has lost every stored secret.
func TestRun_noStopWhileTheKeyFileIsGone(t *testing.T) {
	c := config(t)
	with(t, c, sqlitestore.Create, "a")
	name := first(store(t, c, storecmd.Done, "by_hand", "backup"))[0]
	gone := false
	c.KeyGone = func() bool { return gone }
	s, err := sqlitestore.Open(t.Context(), c.Store)
	if err != nil {
		t.Fatal(err)
	}
	store(t, c, storecmd.Failed, "notes is running. Stop it first.", "restore", name)
	store(t, c, storecmd.Done, "Stop notes before", "help")
	gone = true
	store(t, c, storecmd.Failed, "a stop would lose it: put the file back first. If it says that the file was missing at its start, stop it.", "restore", name)
	store(t, c, storecmd.Done, "put the file back before you stop it", "help")
	if err := s.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	store(t, c, storecmd.Done, "Taken back", "restore", name) // the app is stopped, and its key is lost already
}

func TestRun_openedElsewhereAndMoved(t *testing.T) {
	c := config(t)
	with(t, c, sqlitestore.Create, "a")
	s, err := sqlitestore.Open(t.Context(), c.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(t.Context())
	moved := at(t.TempDir())
	if err := os.MkdirAll(moved.Store.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"notes.db", "accounts.db"} { // of a store that is in use, without the logs
		b, err := os.ReadFile(filepath.Join(c.Store.Dir, f))
		if err == nil {
			err = os.WriteFile(filepath.Join(moved.Store.Dir, f), b, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	store(t, moved, storecmd.Failed, "store confirm FILE.", "check")
	store(t, moved, storecmd.Failed, "store confirm FILE --without-log", "confirm", "notes")
	store(t, moved, storecmd.Done, "newest entries", "confirm", "notes", "--without-log")
	store(t, moved, storecmd.Failed, "notes: in order.", "check")
}

// The app was cut off, and then somebody moved one file away without its log.
func TestRun_onlyTheLogIsLeft(t *testing.T) {
	c := config(t)
	with(t, c, sqlitestore.Create, "a")
	store(t, c, storecmd.Done, "by_hand", "backup")
	log := filepath.Join(c.Store.Dir, "notes.db-wal")
	if err := errors.Join(os.Remove(filepath.Join(c.Store.Dir, "notes.db")), os.WriteFile(log, []byte("saves"), 0o600)); err != nil {
		t.Fatal(err)
	}
	store(t, c, storecmd.Failed, "Put the very file back that was there", "check")
	store(t, c, storecmd.Failed, "Put the very file back that was there", "reset", "notes")
	if b, err := os.ReadFile(log); err != nil || string(b) != "saves" {
		t.Errorf("the log is %q, %v", b, err)
	}
}

// The whole folder can be lost, and a person wants to begin anew.
func TestRun_resetWithoutAFolder(t *testing.T) {
	c := config(t)
	with(t, c, sqlitestore.Create, "a")
	if err := os.RemoveAll(c.Store.Dir); err != nil {
		t.Fatal(err)
	}
	store(t, c, storecmd.Done, "new and empty", "reset", "notes", "accounts")
	if n := with(t, c, sqlitestore.Open, "b"); n != 1 {
		t.Errorf("the new store has %d rows, want 1", n)
	}
}

// The program on the server has another name than the app.
func TestRun_namesTheProgram(t *testing.T) {
	c := config(t)
	c.Program = "notesd"
	for _, args := range [][]string{{"help"}, {"nonsense"}, {"restore"}, {"restore", "none.db"}} {
		var out, errs bytes.Buffer
		storecmd.Run(t.Context(), c, args, &out, &errs)
		if said := out.String() + errs.String(); !strings.Contains(said, "notesd store") || strings.Contains(said, "notes store") {
			t.Errorf("store %s says %q", strings.Join(args, " "), said)
		}
	}
}

// Without a shell in the image the whole line stands before "store". A sentence about the app has
// its name alone.
func TestRun_namesTheAppWithoutTheWayToIt(t *testing.T) {
	c := config(t)
	c.Program = "docker compose run --rm notes"
	with(t, c, sqlitestore.Create, "a")
	store(t, c, storecmd.Done, "Stop notes before you use these commands.", "help")
	store(t, c, storecmd.Done, "docker compose run --rm notes store check", "help")
	name, _, _ := strings.Cut(store(t, c, storecmd.Done, "by_hand", "backup"), " ")
	store(t, c, storecmd.Done, "Start notes. What was there before", "restore", name)
}

// An app without passwords asks for none after a restore, so nobody has to wait for that.
func TestRun_speaksOfPasswordsWhereThereAreSome(t *testing.T) {
	for name, says := range map[string]string{"an app with none": "Start notes.", "one with some": "Start notes: it says which passwords"} {
		t.Run(name, func(t *testing.T) {
			c := config(t, "create table keys(id text primary key, value text) strict")
			if says != "Start notes." {
				c.Store.Files[0].Parts[0].Secret = []string{"keys.value"}
			}
			with(t, c, sqlitestore.Create, "a")
			made, _, _ := strings.Cut(store(t, c, storecmd.Done, "by_hand", "backup"), " ")
			store(t, c, storecmd.Done, says, "restore", made)
		})
	}
}

func TestExplain(t *testing.T) {
	_, err := sqlitestore.Open(t.Context(), config(t).Store)
	if got := storecmd.Explain("notes", err); !strings.Contains(got, "notes store backups lists them") {
		t.Errorf("Explain(%v) = %q", err, got)
	}
	forgotten := fmt.Errorf("%w: /data/live is a part of the container", sqlitestore.ErrNotMounted)
	if got := storecmd.Explain("notes", forgotten); !strings.Contains(got, "what notes saves would be gone") || !strings.Contains(got, "/data/live") {
		t.Errorf("Explain(%v) = %q", forgotten, got)
	}
	// The app is no command that somebody could run as another user.
	for _, err := range []error{filesafe.ErrNotOwned, fs.ErrPermission} {
		if got := storecmd.Explain("notes", err); strings.Contains(got, "command") || !strings.Contains(got, strconv.Itoa(os.Getuid())) {
			t.Errorf("Explain(%v) = %q", err, got)
		}
	}
	if got := storecmd.Explain("notes", sqlitestore.ErrExists); !strings.Contains(got, "store backups lists what can come back") || !strings.Contains(got, "store reset FILE") {
		t.Errorf("Explain(%v) = %q", sqlitestore.ErrExists, got)
	}
	// A second server with the same share finds the backups of the first one.
	if got := storecmd.Explain("notes", sqlitestore.ErrLost); !strings.Contains(got, "only when no other one uses them: move the folder") {
		t.Errorf("Explain(%v) = %q", sqlitestore.ErrLost, got)
	}
	other := errors.New("of somebody else")
	if got := storecmd.Explain("notes", other); got != other.Error() {
		t.Errorf("Explain(%v) = %q", other, got)
	}
}

// Somebody has brought the backups to a new server with sudo, so the copies belong to root. They are
// as good as before, and a person has to hear what to do.
func TestRun_aCopyMadeByRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	c := config(t)
	with(t, c, sqlitestore.Create, "a")
	name := first(store(t, c, storecmd.Done, "", "backup"))[0]
	p := filepath.Join(c.Dir, name)
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	me := strconv.Itoa(os.Getuid())
	store(t, c, storecmd.Done, name+"  ", "backups")
	store(t, c, storecmd.Done, "cannot be taken back yet: user "+me+" may not read it", "backups")
	store(t, c, storecmd.Failed, "user "+me+" may not read it. Nothing was changed. On the host, give that user the file", "restore", name)
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
	store(t, c, storecmd.Done, "Taken back", "restore", name)

	closed := filepath.Join(filepath.Dir(c.Dir), "closed")
	if err := errors.Join(os.Mkdir(closed, 0), os.RemoveAll(c.Store.Dir), os.RemoveAll(c.Dir)); err != nil {
		t.Fatal(err)
	}
	c.Store.Signs = []string{filepath.Join(closed, "notes-*.db")}
	_, err := sqlitestore.Create(t.Context(), c.Store)
	if got := storecmd.Explain("notes", err); !strings.Contains(got, "user "+me+", who may not look into "+closed) || strings.Contains(got, "data folder") {
		t.Errorf("Explain(%v) = %q", err, got)
	}
}

// Behind an update that has changed the part with the people, nobody knows who was removed.
func TestRun_goingBackAsksFirst(t *testing.T) {
	data := t.TempDir()
	c, next := at(data), at(data, "create table two(x int) strict")
	c.Store.Files[0].Parts[0].WentBack = func(context.Context, *sqlitestore.Tx, *sqlitestore.Tx) error { return nil }
	with(t, c, sqlitestore.Create, "a")
	with(t, next, sqlitestore.Open, "b")
	store(t, next, storecmd.Done, "only the version from before that update goes back to it", "backups")
	store(t, c, storecmd.Failed, "would be there again. If that is fine: add --without-today=notes", "back")
	if n := with(t, next, sqlitestore.Open, ""); n != 2 {
		t.Errorf("%d notes after the refusal, want both", n)
	}
	store(t, c, storecmd.Done, "Done.", "back", "--without-today=notes")
	if n := with(t, c, sqlitestore.Open, ""); n != 1 {
		t.Errorf("%d notes after going back, want 1", n)
	}
}

// The app can tell afterwards what somebody has done on the server.
func TestRun_leavesWordForTheApp(t *testing.T) {
	c := config(t)
	with(t, c, sqlitestore.Create, "a")
	made := store(t, c, storecmd.Done, "by_hand", "backup")
	name, _, _ := strings.Cut(made, " ")
	b, err := backup.New(backup.Config{Store: c.Store, App: c.App, Dir: c.Dir, Logger: c.Logger, Open: func() *sqlitestore.Set { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	last := func() backup.Change {
		t.Helper()
		x, ok, err := b.Last(t.Context())
		if err != nil || !ok || x.Ended.IsZero() {
			t.Fatalf("Last() = %+v, %v, %v", x, ok, err)
		}
		return x
	}
	store(t, c, storecmd.Done, "Taken back", "restore", name)
	if x := last(); len(x.Names) != 1 || x.Names[0] != name || x.Refused != "" {
		t.Errorf("after a restore: %+v", x)
	}
	store(t, c, storecmd.Done, "Done.", "back")
	if x := last(); x.Back != backup.Newest || x.Refused != "" {
		t.Errorf("after going back: %+v", x)
	}
	store(t, c, storecmd.Failed, "there is no such backup", "restore", "nothing.db")
	if x := last(); x.Back != backup.Newest || x.Refused != "" { // whoever sits there has read it
		t.Errorf("after a refusal: %+v", x)
	}
}

// Somebody has asked for a backup in the app, and begins anew on the server instead.
func TestRun_resetTakesAWishBack(t *testing.T) {
	c := config(t)
	with(t, c, sqlitestore.Create, "a")
	name, _, _ := strings.Cut(store(t, c, storecmd.Done, "by_hand", "backup"), " ")
	c.Open = func() *sqlitestore.Set { return nil }
	b, err := backup.New(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Ask(t.Context(), backup.Choice{Names: []string{name}}); err != nil {
		t.Fatal(err)
	}
	store(t, c, storecmd.Failed, "", "reset", "nothing")
	if x, ok, err := b.Last(t.Context()); err != nil || !ok || !x.Ended.IsZero() {
		t.Errorf("after a refused reset: Last() = %+v, %v, %v, want that it waits", x, ok, err)
	}
	store(t, c, storecmd.Done, "new and empty", "reset", "notes", "accounts")
	if x, _, err := b.Last(t.Context()); err != nil || x.Refused != backup.RefusedWithdrawn {
		t.Errorf("Last() = %+v, %v, want %s", x, err, backup.RefusedWithdrawn)
	}
	if err := b.CarryOut(t.Context()); err != nil {
		t.Errorf("CarryOut() error = %v", err)
	}
	if n := with(t, c, sqlitestore.Open, "b"); n != 1 {
		t.Errorf("the new store has %d rows, want 1", n)
	}
}

type languages struct {
	Default []string `json:"default"`
}

type relay struct {
	Host string `json:"host"`
}

// Somebody brings back a backup from before they had changed a setting, and sees at once what
// the app goes by from then on.
func TestRun_endsWithTheSettings(t *testing.T) {
	c := config(t)
	words := &settings.Section[languages]{Name: "languages", Default: func() languages { return languages{Default: []string{"en"}} }}
	mail := &settings.Section[relay]{Name: "relay", Local: true, Secrets: []settings.Secret{{Name: "password", For: []string{"host"}}}}
	keep := &settings.Section[languages]{Name: "never_saved"}
	all, err := settings.New("notes", sealed.New([32]byte{1}), nil, words, mail, keep)
	if err != nil {
		t.Fatal(err)
	}
	c.Settings = map[string]*settings.Settings{"notes": all}
	c.Store.Files[0].Parts = append(c.Store.Files[0].Parts, all.Part())
	set := func(open func(context.Context, sqlitestore.Config) (*sqlitestore.Set, error), language, host string) {
		t.Helper()
		s, err := open(t.Context(), c.Store)
		if err != nil {
			t.Fatal(err)
		}
		d, err := s.DB("notes")
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, e1 := words.Change(ctx, tx, "ada", func(v *languages) error { v.Default = []string{language}; return nil })
			_, e2 := mail.Change(ctx, tx, "ada", func(v *relay) error { v.Host = host; return nil })
			return errors.Join(e1, e2)
		}), s.Close(t.Context())); err != nil {
			t.Fatal(err)
		}
	}
	set(sqlitestore.Create, "de", "https://ada:x@old.example:8080/hook/y?z=1")
	store(t, c, storecmd.Done, "by_hand", "backup")
	set(sqlitestore.Open, "fr", "https://new.example/")

	name := first(store(t, c, storecmd.Done, "notes-", "backups"))[0]
	const ends = `
The settings that count from the next start on. You change them in notes:
  languages: {"default":["de"]}
  relay: {"host":"https://new.example/"}
    the backup has {"host":"https://old.example:8080/..."}, which does not count
  never_saved: {"default":null} (as it comes with the app)
`
	if said := store(t, c, storecmd.Done, "Taken back", "restore", name); !strings.HasSuffix(said, ends) {
		t.Errorf("restore says\n%s\nand should end with%s", said, ends)
	}
	store(t, c, storecmd.Done, `languages: {"default":["fr"]}`, "back")

	// Another file comes back with the command of a newer version, which has not started yet.
	c.Store.Files[0].Parts[0].Steps = append(c.Store.Files[0].Parts[0].Steps, sqlitestore.Step{SQL: "create table more(id integer primary key) strict"})
	accounts := first(store(t, c, storecmd.Done, "notes-accounts-", "backups"))[1]
	store(t, c, storecmd.Done, "the settings in notes cannot be shown here: "+sqlitestore.ErrBehind.Error(), "restore", accounts)
	store(t, c, storecmd.Done, "The next start of this version updates it", "check")
}

// The sign-in keeps its settings in the file with the accounts, which comes first, and the app its
// own in another one. Each is read where it is.
func TestRun_endsWithTheSettingsOfBothFiles(t *testing.T) {
	c := config(t)
	words := &settings.Section[languages]{Name: "languages", Default: func() languages { return languages{Default: []string{"en"}} }}
	mail := &settings.Section[relay]{Name: "relay"}
	own, err := settings.New("notes", sealed.NewEphemeral(), nil, words)
	if err != nil {
		t.Fatal(err)
	}
	signIn, err := settings.New("notes", sealed.NewEphemeral(), nil, mail)
	if err != nil {
		t.Fatal(err)
	}
	c.Store.Files[0].Parts = append(c.Store.Files[0].Parts, own.Part())
	c.Store.Files[1].Parts = append(c.Store.Files[1].Parts, signIn.Part())
	slices.Reverse(c.Store.Files)
	s, err := sqlitestore.Create(t.Context(), c.Store)
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.DB("notes")
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(d.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := words.Change(ctx, tx, "ada", func(v *languages) error { v.Default = []string{"de"}; return nil })
		return err
	}), s.Close(t.Context())); err != nil {
		t.Fatal(err)
	}
	name, _, _ := strings.Cut(store(t, c, storecmd.Done, "by_hand", "backup"), "  ")
	const mine, both = "\n  languages: {\"default\":[\"de\"]}\n", "in notes:\n  relay: {\"host\":\"\"} (as it comes with the app)\n  languages: {\"default\":[\"de\"]}\n"
	c.Settings = map[string]*settings.Settings{"notes": own}
	store(t, c, storecmd.Done, mine, "restore", name)
	c.Settings["accounts"] = signIn
	store(t, c, storecmd.Done, both, "back")

	c.Settings["films"] = own
	store(t, c, storecmd.Failed, "no file with settings", "backup")
}
