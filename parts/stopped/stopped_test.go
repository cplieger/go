package stopped

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/copies"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/process/command"
)

type note struct {
	Text string `json:"text"`
}

// app is a version of a small app: schema and table.
type app struct {
	schema *bolttable.Schema
	notes  *bolttable.Table[string, note]
}

func version(form int) app {
	schema := bolttable.Must(bolttable.NewSchema("app"))
	ns := bolttable.Must(schema.Namespace("own", bolttable.NamespaceOptions{ID: "app"}))
	a := app{schema, bolttable.Must(bolttable.DefineTable(ns, "notes", bolttable.StringKey{}, bolttable.JSON[note](), bolttable.TableOptions{ID: "app.notes", Form: form}))}
	if form == 2 {
		err := bolttable.DefineStep(a.notes, 1, bolttable.StringKey{}, bolttable.JSON[note](), func(k string, v *note) (string, *note, error) {
			return k, &note{v.Text + " in form 2"}, nil
		})
		if err != nil {
			panic(err)
		}
	}
	return a
}

var options = bolttable.Options{Name: "app", Logger: slog.New(slog.DiscardHandler)}

// with opens the store, writes text unless it is empty, calls do, and
// returns what stood there before.
func (a app) with(t *testing.T, path, text string, do func(*bolttable.DB)) (was string) {
	t.Helper()
	db, err := bolttable.Open(t.Context(), path, a.schema, options)
	if err != nil {
		t.Fatal(err)
	}
	err = db.Update(t.Context(), func(tx *bolttable.Tx) error {
		old, _, err := a.notes.Get(tx.Read(), "k")
		was = old.Text
		if err != nil || text == "" {
			return err
		}
		return a.notes.Put(tx, "k", &note{text})
	})
	if err != nil {
		t.Fatal(err)
	}
	if do != nil {
		do(db)
	}
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	if err := db.Close(ctx); err != nil {
		t.Fatal(err)
	}
	return was
}

func run(c command.Stopped, args ...string) (int, string) {
	var out bytes.Buffer
	env := command.Env{In: strings.NewReader(""), Out: &out, Err: &out, Describe: []byte("{}"), Stopped: []command.Stopped{c}}
	code := command.Run(context.Background(), env, append([]string{c.Name}, args...))
	return code, out.String()
}

func TestRestore(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.db")
	a := version(1)
	set := &copies.Set{App: "app", Version: "1.2", Folder: filepath.Join(dir, "copies")}
	c := Restore("restore", "Brings it back.", set, File{"app.db", func(ctx context.Context, from string) error {
		_, err := bolttable.Restore(ctx, path, from, a.schema, options)
		return err
	}})
	if code, out := run(c); code != command.Refused || !strings.Contains(out, "there is no copy") {
		t.Errorf("without a copy: %d %q", code, out)
	}
	var name string
	a.with(t, path, "first", func(db *bolttable.DB) {
		made := &copies.Set{App: set.App, Version: set.Version, Folder: set.Folder, Stores: []copies.Store{{DB: db, Name: "app.db"}}}
		got, err := made.Make(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		name = got.Name
	})
	a.with(t, path, "second", func(*bolttable.DB) {
		if code, out := run(c, name); code != command.Refused || !strings.Contains(out, "app.db: ") {
			t.Errorf("while the app runs: %d %q", code, out)
		}
	})
	if code, out := run(c); code != command.Done || !strings.Contains(out, name) || !strings.Contains(out, "1.2") {
		t.Errorf("the list: %d %q", code, out)
	}
	if code, out := run(c, "../"+name); code != command.Refused || !strings.Contains(out, "no complete copy") {
		t.Errorf("a wrong name: %d %q", code, out)
	}
	if code, out := run(c, name); code != command.Done || out != "app.db is back as of "+name+"\n" {
		t.Errorf("restore: %d %q", code, out)
	}
	if got := a.with(t, path, "", nil); got != "first" {
		t.Errorf("the store says %q, want the copy's first", got)
	}
}

func TestGoBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.db")
	c := GoBack("go-back", "Goes back.", path)
	older, newer := version(1), version(2)
	older.with(t, path, "first", nil)
	if code, out := run(c); code != command.Refused {
		t.Errorf("without an update: %d %q", code, out)
	}
	if got := newer.with(t, path, "", func(*bolttable.DB) {
		if code, out := run(c); code != command.Refused || !strings.Contains(out, "stop it first") {
			t.Errorf("while the app runs: %d %q", code, out)
		}
	}); got != "first in form 2" {
		t.Fatalf("after the update: %q", got)
	}
	if code, out := run(c, "x"); code != command.WrongUse {
		t.Errorf("with an argument: %d %q", code, out)
	}
	if code, out := run(c); code != command.Done || !strings.HasPrefix(out, "app.db is back as of ") {
		t.Errorf("go back: %d %q", code, out)
	}
	if got := older.with(t, path, "", nil); got != "first" {
		t.Errorf("the older version reads %q, want first", got)
	}
}

// Only what the last update changed goes back, however old what the others
// keep from an earlier one is.
func TestGoBackLeavesTheOthersAlone(t *testing.T) {
	dir := t.TempDir()
	store, accounts := filepath.Join(dir, "app.db"), filepath.Join(dir, "accounts.db")
	c := GoBack("go-back", "Goes back.", store, accounts)
	older, newer := version(1), version(2)
	older.with(t, store, "first", nil)
	older.with(t, accounts, "ann", nil)
	if code, out := run(c); code != command.Refused || !strings.Contains(out, "nothing from before an update") {
		t.Errorf("without an update: %d %q", code, out)
	}
	newer.with(t, store, "second", nil)
	if code, out := run(c); code != command.Done || !strings.Contains(out, "app.db is back as of ") || !strings.Contains(out, "accounts.db stays as it is") {
		t.Errorf("the accounts were never updated: %d %q", code, out)
	}
	if got := older.with(t, store, "", nil); got != "first" {
		t.Errorf("the store says %q, want first", got)
	}

	// Both updated, the accounts a year before.
	newer.with(t, store, "third", nil)
	newer.with(t, accounts, "ann and bob", nil)
	kept := func() string {
		all, err := bolttable.Copies(accounts)
		if err != nil || len(all) != 1 {
			t.Fatalf("%+v, %v", all, err)
		}
		return all[0].Path
	}
	was := kept()
	if err := os.Rename(was, filepath.Join(filepath.Dir(was), "old-1-20250101T000000Z")); err != nil {
		t.Fatal(err)
	}
	if code, out := run(c); code != command.Done || !strings.Contains(out, "app.db is back as of ") || !strings.Contains(out, "accounts.db stays as it is") {
		t.Errorf("the accounts were updated long ago: %d %q", code, out)
	}
	if got := newer.with(t, accounts, "", nil); got != "ann and bob" {
		t.Errorf("the accounts say %q, want them untouched", got)
	}

	// Both in the same start, and one of them in use.
	newer.with(t, store, "fourth", nil)
	if err := os.Rename(kept(), was); err != nil {
		t.Fatal(err)
	}
	newer.with(t, accounts, "", func(*bolttable.DB) {
		if code, out := run(c); code != command.Refused || !strings.Contains(out, "accounts.db: the app is running") || strings.Contains(out, "is back") {
			t.Errorf("while the accounts are in use: %d %q", code, out)
		}
	})
	if code, out := run(c); code != command.Done || strings.Count(out, "is back as of ") != 2 {
		t.Errorf("both in one update: %d %q", code, out)
	}
	if got := older.with(t, accounts, "", nil); got != "ann" {
		t.Errorf("the accounts say %q, want ann", got)
	}
}

func TestNewKey(t *testing.T) {
	dir := t.TempDir()
	path, keyFile := filepath.Join(dir, "app.db"), filepath.Join(dir, "keys", "app.key")
	key, err := sealed.CreateKeyFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	a := version(1)
	secret, err := key.Sealer().Seal("note", []byte("geheim"))
	if err != nil {
		t.Fatal(err)
	}
	a.with(t, path, secret, nil)
	away := errors.New("the disk is away")
	c := NewKey("new-key", "Changes the key.", keyFile, Sealed{Path: path, Change: func(_ context.Context, both, fresh *sealed.Sealer) error {
		if away != nil {
			return away
		}
		text, err := both.Open("note", a.with(t, path, "", nil))
		if err != nil {
			return err
		}
		again, err := fresh.Seal("note", text)
		if err == nil {
			a.with(t, path, again, nil)
		}
		return err
	}})
	a.with(t, path, "", func(*bolttable.DB) {
		if code, out := run(c); code != command.Refused || !strings.Contains(out, "stop it first") {
			t.Errorf("while the app runs: %d %q", code, out)
		}
	})
	if now, err := sealed.OpenKeyFile(keyFile); err != nil || now.ID() != key.ID() || now.Changing() {
		t.Errorf("the key changed although the app runs: %v", err)
	}
	if code, out := run(c); code != command.Refused || !strings.Contains(out, "app.db: the disk is away") {
		t.Errorf("cut short: %d %q", code, out)
	}
	away = nil
	if code, out := run(c); code != command.Done || !strings.HasPrefix(out, "finishing the change that was begun\napp.db is sealed with the new key\n") {
		t.Errorf("the second time: %d %q", code, out)
	}
	now, err := sealed.OpenKeyFile(keyFile)
	if err != nil || now.Has(key.ID()) || now.Changing() {
		t.Fatalf("the old key is still there: %v", err)
	}
	if got, err := now.Sealer().Open("note", a.with(t, path, "", nil)); err != nil || string(got) != "geheim" {
		t.Errorf("the value = %q, %v", got, err)
	}
}
