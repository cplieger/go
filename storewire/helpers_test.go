package storewire_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/storewire"
)

type (
	none = httpwire.None
	text string
	note struct {
		Text text `json:"text"`
	}
	made struct {
		Number int `json:"number"`
	}
	guard struct{}
)

func (text) Bytes() (lo, hi int) { return 0, 64 }

func (guard) Admit(r *http.Request, _ string, _ httpwire.Access, _ bool) httpwire.Admission {
	return httpwire.Admitted(r.Context(), httpwire.SessionPrincipal("s:1", strings.Repeat("A", 22), "u:1"), "session")
}

func (guard) Codes(httpwire.Access) []errcode.Code { return []errcode.Code{"auth_required"} }

func appPart() sqlitestore.Part {
	return sqlitestore.Part{Name: "app", Steps: []sqlitestore.Step{{
		SQL: "create table notes(number integer primary key autoincrement, body text not null) strict",
	}}}
}

// app is a program with one table and a call that never runs twice, notes.add.
type app struct {
	set *sqlitestore.Set
	api *httpwire.API
	dir string
	// first runs before the save of a note.
	first func()
	// refusal is what the call answers after its save, nil for the note.
	refusal error
}

func config(dir string) sqlitestore.Config {
	return sqlitestore.Config{Dir: dir, Version: "test", Files: []sqlitestore.File{{Name: "app", Parts: []sqlitestore.Part{storewire.Part(), appPart()}}}}
}

func newApp(t testing.TB) *app {
	t.Helper()
	return appIn(t, filepath.Join(t.TempDir(), "live"), sqlitestore.Create)
}

func appIn(t testing.TB, dir string, open func(context.Context, sqlitestore.Config) (*sqlitestore.Set, error)) *app {
	t.Helper()
	set, err := open(t.Context(), config(dir))
	if err != nil {
		t.Fatal(err)
	}
	a := &app{set: set, dir: dir}
	a.serve(t)
	t.Cleanup(func() { _ = a.set.Close(context.Background()) })
	return a
}

// again closes the files and opens them, as a restart does.
func (a *app) again(t testing.TB) {
	t.Helper()
	_ = a.set.Close(t.Context()) // after a lost save it says so
	set, err := sqlitestore.Open(t.Context(), config(a.dir))
	if err != nil {
		t.Fatal(err)
	}
	a.set = set
	a.serve(t)
}

func (a *app) db(t testing.TB) *sqlitestore.DB {
	t.Helper()
	db, err := a.set.DB("app")
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func (a *app) add(ctx context.Context, c httpwire.Call[none, none, note, none]) (made, error) {
	db, err := a.set.DB("app")
	if err != nil {
		return made{}, err
	}
	if a.first != nil {
		a.first()
	}
	var m made
	err = db.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
		if err := tx.QueryRowContext(ctx, "insert into notes(body) values(?) returning number", string(c.Body.Text)).Scan(&m.Number); err != nil {
			return err
		}
		return storewire.Keep(ctx, tx, m, a.refusal)
	})
	return m, err
}

func (a *app) serve(t testing.TB) {
	t.Helper()
	catalog, err := httpwire.NewCatalog(map[errcode.Code]httpwire.Spec{
		"auth_required": {Status: http.StatusUnauthorized, Remediation: "Sign in.", NoEffect: true, PreLookup: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	table := &httpwire.Table{
		Prefix: "/api", Catalog: catalog, Areas: []httpwire.Area{{Name: "notes", Description: "Notes."}},
		Schemes: []httpwire.Scheme{{Name: "session", Kind: httpwire.SchemeAPIKeyCookie, Param: "sid"}},
		Endpoints: []httpwire.Endpoint{{
			Name: "notes.add", Method: http.MethodPost, Path: "/notes/add", Summary: "Add a note", Description: "Adds a note.",
			Request: reflect.TypeFor[note](), Response: reflect.TypeFor[made](), Keyed: true,
			Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}}, Owners: []*httpwire.Owner{storewire.Owner()},
		}},
	}
	doc, err := json.Marshal(map[string]any{
		"openapi": "3.1.0", "info": map[string]string{"title": "notes", "version": "1"},
		"paths": map[string]any{"/api/notes/add": map[string]any{"post": map[string]string{"operationId": "notes.add"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	a.api, err = httpwire.New(table, []httpwire.Binding{httpwire.Bind("notes.add", a.add)},
		httpwire.WithSchema(doc), httpwire.WithGuard(guard{}), httpwire.WithCursorOwner(func(httpwire.Principal) string { return "u:1" }),
		httpwire.WithIdempotency(httpwire.IdempotencyOptions{Store: storewire.Answers(func(string) (*sqlitestore.DB, error) { return a.set.DB("app") })}))
	if err != nil {
		t.Fatal(err)
	}
}

func covered(ctx context.Context) context.Context {
	return httpserver.WithTestAuthorityCovering(ctx, "example.com", httpserver.CredentialNames{EveryWrite: true})
}

// post adds a note under key and answers what comes back.
func (a *app) post(t testing.TB, key, body string) (status int, answer string) {
	t.Helper()
	r := httptest.NewRequestWithContext(covered(t.Context()), http.MethodPost, "/api/notes/add", strings.NewReader(`{"text":"`+body+`"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Wire-Version", "1.0")
	r.Header.Set("Idempotency-Key", `"`+strings.Repeat(key, 22)+`"`)
	r.Header.Set("Account-Expect", `"`+strings.Repeat("A", 22)+`"`)
	rec := httptest.NewRecorder()
	a.api.ServeHTTP(rec, r)
	return rec.Code, rec.Body.String()
}

func count(t testing.TB, db *sqlitestore.DB, query string) (n int) {
	t.Helper()
	err := db.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		return tx.QueryRowContext(ctx, query).Scan(&n)
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}
