package stopped

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/copies"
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
