package copies_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/copies"
	"github.com/cplieger/go/api"
	calls "github.com/cplieger/go/parts/copies"
)

type note struct {
	Text string `json:"text"`
}

// A day of an app: a copy, a check, a restore that restarts it, and a copy
// somebody damaged.
func TestCopies(t *testing.T) {
	dir := t.TempDir()
	schema := bolttable.Must(bolttable.NewSchema("t"))
	notes := bolttable.Must(bolttable.DefineTable(bolttable.Must(schema.Namespace("app", bolttable.NamespaceOptions{ID: "app"})), "notes", bolttable.Uint64Key{}, bolttable.JSON[note](), bolttable.TableOptions{ID: "app.notes"}))
	open := func() *bolttable.DB {
		db, err := bolttable.Open(t.Context(), filepath.Join(dir, "t.db"), schema, bolttable.Options{Name: "t"})
		if err != nil {
			t.Fatal(err)
		}
		return db
	}
	shut := func(db *bolttable.DB) {
		ctx, end := context.WithTimeout(context.Background(), 5*time.Second)
		defer end()
		if err := db.Close(ctx); err != nil {
			t.Error(err)
		}
	}
	write := func(db *bolttable.DB, text string) {
		if err := db.Update(t.Context(), func(tx *bolttable.Tx) error { return notes.Put(tx, 1, &note{text}) }); err != nil {
			t.Fatal(err)
		}
	}
	read := func(db *bolttable.DB) (text string) {
		if err := db.View(t.Context(), func(r *bolttable.ReadTx) error {
			n, _, err := notes.Get(r, 1)
			text = n.Text
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return text
	}
	db := open()
	write(db, "before")
	set := &copies.Set{App: "t", Version: "1", Folder: filepath.Join(dir, "copies"), Stores: []copies.Store{{DB: db, Name: "t.db"}}}
	made, err := set.Make(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	write(db, "between")
	time.Sleep(1100 * time.Millisecond) // a copy is named by its second
	second, err := set.Make(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	write(db, "after")

	ended := make(chan struct{})
	h, err := api.New(api.Config{
		Title: "t", Version: "1.0", Permissions: []api.Permission{calls.Read, calls.Make, calls.Restore},
		Calls: calls.Calls(calls.Config{Set: set, DB: db, Restart: func() { close(ended) }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}),
		Guard: func(*http.Request, string) (*api.Who, error) {
			return &api.Who{Context: context.Background(), ID: "1", Name: "ann"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ask := func(method, path string) (int, string) {
		w := httptest.NewRecorder()
		h.Bare().ServeHTTP(w, httptest.NewRequest(method, "/api/copies"+path, nil))
		if strings.Contains(w.Body.String(), dir) {
			t.Errorf("%s %s shows where the files lie: %s", method, path, w.Body)
		}
		return w.Code, w.Body.String()
	}
	if s, b := ask("GET", ""); s != 200 || !strings.Contains(b, `"name":"`+made.Name+`"`) || strings.Contains(b, "last_restore") || strings.Contains(b, "failed") {
		t.Error(s, b)
	}
	if s, b := ask("POST", "/"+made.Name+"/check"); s != 200 || !strings.Contains(b, `"id":"app.notes"`) || !strings.Contains(b, `"records":1`) {
		t.Error(s, b)
	}
	for _, name := range []string{"20200101T000000Z", "..", "%2e%2e", "waiting"} {
		if s, _ := ask("POST", "/"+name+"/restore"); s != 404 && s != 307 && s != 400 {
			t.Error("a copy that is none:", name, s)
		}
	}
	if s, b := ask("DELETE", "/waiting"); s != 409 || !strings.Contains(b, "nothing_to_take_back") {
		t.Error(s, b)
	}

	// Laid ready, taken back, laid ready again.
	if s, b := ask("POST", "/"+made.Name+"/restore"); s != 200 || !strings.Contains(b, `"until"`) {
		t.Fatal(s, b)
	}
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the app does not restart")
	}
	if s, b := ask("GET", ""); s != 200 || !strings.Contains(b, `"last_restore":{"state":"`) || !strings.Contains(b, `"copy":"`+made.Name+`"`) {
		t.Error(s, b)
	}
	// Nobody undoes an accepted one by asking for another, good or bad.
	if err := os.WriteFile(filepath.Join(set.Path(second.Name), "t.db"), []byte("rubbish"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{second.Name, made.Name} {
		if s, b := ask("POST", "/"+name+"/restore"); s != 409 || !strings.Contains(b, "copy_waits") {
			t.Error("a second restore:", s, b)
		}
	}
	if s, b := ask("DELETE", "/waiting"); s != 204 {
		t.Error(s, b)
	}
	// One that fails leaves the way free.
	if s, b := ask("POST", "/"+second.Name+"/restore"); s != 409 || !strings.Contains(b, "copy_damaged") {
		t.Error("a damaged one:", s, b)
	}
	if s, b := ask("POST", "/"+made.Name+"/restore"); s != 200 {
		t.Fatal(s, b)
	}
	shut(db)
	db = open()
	defer func() { shut(db) }()
	if got := read(db); got != "before" {
		t.Error("after the restart it holds", got)
	}

	// Somebody changed the copy.
	file := filepath.Join(set.Path(made.Name), "t.db")
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	b[len(b)/2] ^= 1
	if err := os.WriteFile(file, b, 0o600); err != nil {
		t.Fatal(err)
	}
	s, body := ask("POST", "/"+made.Name+"/check")
	var e struct{ Code string }
	if _ = json.Unmarshal([]byte(body), &e); s != 409 || e.Code != "copy_damaged" {
		t.Error(s, body)
	}
}

// What a person can act on has a code; the rest stays the app's own error.
func TestWith(t *testing.T) {
	schema := bolttable.Must(bolttable.NewSchema("t"))
	db, err := bolttable.Open(t.Context(), filepath.Join(t.TempDir(), "t.db"), schema, bolttable.Options{Name: "t"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(context.Background()) }()
	other, err := bolttable.Open(t.Context(), filepath.Join(t.TempDir(), "o.db"), schema, bolttable.Options{Name: "o"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close(context.Background()) }()
	c := calls.Config{Set: &copies.Set{App: "t", Folder: t.TempDir(), Stores: []copies.Store{{DB: db, Name: "t.db"}, {DB: other, Name: "other.db"}}}, DB: db, Log: slog.New(slog.DiscardHandler)}
	made, err := c.Set.Make(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// Another file of the copy is damaged: that is no matter of this one.
	if err := os.WriteFile(filepath.Join(c.Set.Path(made.Name), "other.db"), []byte("rubbish"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.With(t.Context(), made.Name, func(file string) error { _, err := os.Stat(file); return err }); err != nil {
		t.Error("beside a damaged file:", err)
	}
	strange := errors.New("something else")
	for want, given := range map[string]error{
		"copy_other_key": bolttable.ErrWrongKey, "copy_too_new": bolttable.ErrNewerBuild, "copy_damaged": bolttable.ErrUpgradeBlocked, "no_space": bolttable.ErrNoSpace, "": strange,
	} {
		var no *api.Error
		err := c.With(t.Context(), made.Name, func(string) error { return fmt.Errorf("x: %w", given) })
		if want == "" && !errors.Is(err, strange) || want != "" && (!errors.As(err, &no) || no.Code.Name != want) {
			t.Errorf("%v: %v, want %q", given, err, want)
		}
	}
	c.Set.Stores[0].DB = nil
	if err := c.With(t.Context(), made.Name, func(string) error { return nil }); err == nil {
		t.Error("a store the set does not have")
	}
}
