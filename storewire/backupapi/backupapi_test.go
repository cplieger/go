package backupapi_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/storewire/backupapi"
	"github.com/cplieger/go/storewire/settingsapi"
)

const hint = "AAAAAAAAAAAAAAAAAAAAAA"

// app is an app with two files, notes and people, that starts anew when a backup
// is to come back.
type app struct {
	changed atomic.Pointer[func()] // is called when something of the backups has changed
	began   bool                   // once, so there can be data
	root    string                 // live, own and place lie below it
	set     *sqlitestore.Set
	api     *httpwire.API
	b       *backup.Backups
	calls   *backupapi.Calls
	carried error // what CarryOut said at the last start
	applied error // what Apply said then
	goesOn  bool  // after an Apply that has failed
	before  func() error
	acts    []backupapi.Act
	stops   error // what Before answers
	rule    func(*settingsapi.Findings, mail) error
	landed  func() error
	during  func() // what happens while Before runs
	who     func()
	saving  error
	links   []string // the rows of the table links that came in with a file
	old     bool     // the person has signed in long ago
	asked   []string // for what the guard was asked for a person
	later   bool     // the version after this one, with one more step
	log     bytes.Buffer
	version string
	note    string
	lacks   string // a right that the caller does not have
	heard   atomic.Int32
	restart atomic.Int32
	keyGone atomic.Bool
}

func (a *app) Admit(r *http.Request, _ string, access httpwire.Access, _ bool) httpwire.Admission {
	if slices.Contains(access.Schemes, "setup") {
		p := httpwire.KeyPrincipal("setup", nil)
		if r.Header.Get("X-Setup") != "made-up" {
			return httpwire.Refuse(p, &httpwire.Error{Code: "auth_forbidden", Message: "no"}, "")
		}
		return httpwire.Admitted(r.Context(), p, "setup")
	}
	p := httpwire.SessionPrincipal("s:1", hint, nil)
	if r.Header.Get("Authorization") != "" {
		p = httpwire.KeyPrincipal("k:1", nil)
	}
	if access.Scope == a.lacks {
		return httpwire.Refuse(p, &httpwire.Error{Code: "auth_forbidden", Message: "no"}, "")
	}
	if p.Kind() == httpwire.ShapeKey && access.PersonOnly {
		return httpwire.Refuse(p, &httpwire.Error{Code: httpwire.CodePersonRequired, Message: "no"}, "")
	}
	if p.Kind() == httpwire.ShapeKey {
		return httpwire.Admitted(r.Context(), p, "key")
	}
	return httpwire.Admitted(r.Context(), p, "session")
}

func (*app) MayRead(_ context.Context, _ httpwire.Principal, reads []httpwire.Access) ([]bool, error) {
	return slices.Repeat([]bool{true}, len(reads)), nil
}

func (*app) PersonOf(httpwire.Principal) string { return "ada" }

// Person is asked for a person who has just signed in.
func (a *app) Person(_ context.Context, action string) error {
	a.asked = append(a.asked, action)
	if a.old {
		return &httpwire.Error{Code: "auth_forbidden", Message: "sign in again"}
	}
	return nil
}

func (*app) Codes(httpwire.Access) []errcode.Code {
	return []errcode.Code{"auth_forbidden", httpwire.CodePersonRequired}
}

var (
	mayRead = httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "read"}
	mayMake = httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "backups"}
	maySet  = httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "settings"}
	setup   = httpwire.Access{Class: httpwire.Key, Schemes: []string{"setup"}}
	// keys is admin in an app whose keys can have that right.
	keys  = httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "admin", RecentAuth: httpwire.RecentFullSignIn}
	admin = httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, Scope: "admin", PersonOnly: true, RecentAuth: httpwire.RecentFullSignIn}
)

func newApp(t *testing.T, edit ...func(*backupapi.Config)) *app {
	t.Helper()
	a := &app{root: t.TempDir(), version: "2.4.0", lacks: "nothing"}
	for _, d := range []string{"backups", "place/nas", "place/.hidden", "place/lost+found"} {
		if err := os.MkdirAll(filepath.Join(a.root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	a.start(t, sqlitestore.Create, edit...)
	t.Cleanup(func() { _ = a.set.Close(context.Background()) })
	return a
}

// start is the start of the app's program: it carries out what a person wants
// back, opens the store and serves.
func (a *app) start(t *testing.T, open func(context.Context, sqlitestore.Config) (*sqlitestore.Set, error), edit ...func(*backupapi.Config)) {
	t.Helper()
	ctx, section, hasData := t.Context(), backupapi.Section(), a.began
	a.began = true
	seal := sealed.New([32]byte{1})
	post := &settings.Section[mail]{Name: "mail", Secrets: []settings.Secret{{Name: "password", For: []string{"host"}}}}
	sections, err := settings.New("test", seal, httpwire.FieldsRefused, section, post)
	if err != nil {
		t.Fatal(err)
	}
	table := func(name string) sqlitestore.Part {
		return sqlitestore.Part{Name: name, Steps: []sqlitestore.Step{{SQL: "create table " + name + "(text text primary key) strict"}}}
	}
	notes := table("notes")
	if a.later {
		notes.Steps = append(notes.Steps, sqlitestore.Step{SQL: "create table tags(text text primary key) strict"})
	}
	store := sqlitestore.Config{Dir: filepath.Join(a.root, "live"), Version: a.version, Files: []sqlitestore.File{
		{Name: "app", Parts: []sqlitestore.Part{sections.Part(), settingsapi.Part(), notes, table("links")}},
		{Name: "people", Parts: []sqlitestore.Part{table("people")}},
	}}
	a.b, err = backup.New(backup.Config{
		Store: store, App: "test", Dir: filepath.Join(a.root, "backups"), Logger: slog.New(slog.NewTextHandler(&a.log, nil)),
		Open: func() *sqlitestore.Set { return a.set }, KeyGone: a.keyGone.Load,
		Before: func(context.Context) error {
			if a.before == nil {
				return nil
			}
			return a.before()
		},
		Changed: func() {
			a.calls.Changed()
			if f := a.changed.Load(); f != nil {
				(*f)()
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	a.carried = a.b.CarryOut(ctx)
	if a.set, err = open(ctx, store); err != nil {
		t.Fatal(err)
	}
	config := backupapi.Config{
		Backups: a.b, Store: store, Open: func() *sqlitestore.Set { return a.set }, Section: section, SettingsFile: "app",
		Place: filepath.Join(a.root, "place"), Changes: "backups", Read: mayRead, Make: mayMake, Settings: maySet, Restore: admin, Setup: setup,
		Who: func(ctx context.Context) string {
			if a.who != nil {
				a.who()
			}
			if httpwire.PrincipalOf(ctx).Credential() == "setup" {
				return ""
			}
			return "ada"
		},
		Restart: func() { a.restart.Add(1) },
		Before: func(_ context.Context, act backupapi.Act) error {
			a.acts = append(a.acts, act)
			if a.during != nil {
				a.during()
			}
			return a.stops
		},
		RestartNote: func(ctx context.Context) (string, error) {
			if httpwire.PrincipalOf(ctx).Credential() == "setup" {
				return "", errors.New("nobody is signed in")
			}
			return a.note, nil
		},
		Logger: slog.New(slog.NewTextHandler(&a.log, nil)),
		Counts: map[string]backupapi.Table{"notes": {File: "app", Table: "notes"}, "people": {File: "people", Table: "people"}},
	}
	for _, e := range edit {
		e(&config)
	}
	if a.calls, err = backupapi.New(config); err != nil {
		t.Fatal(err)
	}
	of := settingsapi.Set{
		Name: "settings", Settings: sections, File: func() (*sqlitestore.DB, error) { return a.set.DB("app") },
		Read: mayRead, Save: maySet,
		Who: config.Who, May: func(_ context.Context, right string) bool { return right != a.lacks },
		Rows: []settingsapi.Row{a.calls.Row(), &settingsapi.Section[mail, mailSecrets]{
			Section: post, Codes: []errcode.Code{"mail_unknown_host"},
			Effects: []settingsapi.SectionEffect{{Effect: settingsapi.Deletes, Fields: []string{"port"}}},
			Removes: func(was, now mail) (fields []string) {
				if now.Port < was.Port {
					fields = []string{"port"}
				}
				return fields
			}, RemoveRight: "mail.delete",
			Rule: func(_ context.Context, _ sqlitestore.Queryer, f *settingsapi.Findings, _ *mail, now mail) error {
				if a.rule == nil {
					return nil
				}
				return a.rule(f, now)
			},
		}},
		Tables: []settingsapi.Table{{
			Name: "links",
			Give: func(ctx context.Context, tx *sqlitestore.Tx) (rows []map[string]any, err error) {
				var text sql.NullString
				err = tx.QueryRowContext(ctx, "select max(text) from links").Scan(&text)
				if text.Valid {
					rows = append(rows, map[string]any{"address": text.String})
				}
				return rows, err
			},
			Take: func(_ context.Context, _ *sqlitestore.Tx, rows []map[string]any) error {
				a.links = nil
				for _, r := range rows {
					a.links = append(a.links, fmt.Sprint(r["address"]))
				}
				return nil
			},
		}},
		Saving: func(context.Context, *sqlitestore.Tx) error { return a.saving },
		Landed: func(ctx context.Context) error {
			if a.landed != nil {
				return a.landed()
			}
			return a.calls.Apply(ctx)
		},
	}
	db, err := a.set.DB("app")
	if err == nil {
		err = db.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error { return of.Begin(ctx, tx, hasData) })
	}
	if a.applied = errors.Join(err, a.calls.Apply(ctx)); a.applied != nil && !a.goesOn {
		t.Fatal(a.applied)
	}
	set, err := settingsapi.Adapter(of)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := httpwire.NewCatalog(map[errcode.Code]httpwire.Spec{"mail_unknown_host": {Status: http.StatusUnprocessableEntity, Remediation: "Change it.", NoEffect: true}, "auth_forbidden": {Status: http.StatusForbidden, Remediation: "Ask.", NoEffect: true, PreLookup: true}})
	if err != nil {
		t.Fatal(err)
	}
	keys, err := httpserver.NewKeyedRateLimiter(httpserver.KeyedRate{})
	if err != nil {
		t.Fatal(err)
	}
	adapter := a.calls.Adapter()
	watch := adapter.Watch
	adapter.Watch = func(moved func(string, ...string)) func() {
		return watch(func(kind string, persons ...string) { a.heard.Add(1); moved(kind, persons...) })
	}
	a.api, err = httpwire.New(&httpwire.Table{
		Prefix: "/api", Catalog: catalog, Lists: httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}},
		Schemes:  []httpwire.Scheme{{Name: "session", Kind: httpwire.SchemeAPIKeyCookie, Param: "sid"}, {Name: "key", Kind: httpwire.SchemeBearer}, {Name: "setup", Kind: httpwire.SchemeAPIKeyHeader, Param: "X-Setup"}},
		Adapters: []httpwire.AdapterUse{{Adapter: adapter, Mount: names(adapter)}, {Adapter: set, Mount: names(set)}},
	}, nil, httpwire.WithKeyRate(keys), httpwire.WithLogger(slog.New(slog.NewTextHandler(&a.log, nil))), httpwire.WithSchema([]byte(`{"openapi":"3.1.0"}`)), httpwire.WithGuard(a),
		httpwire.WithSealer(seal), httpwire.WithHold(func(*http.Request) (func(), *httpwire.Error) { return func() {}, nil }), httpwire.WithCursorOwner(func(httpwire.Principal) string { return "u:1" }))
	if err != nil {
		t.Fatal(err)
	}
}

// again ends the app and starts it, as it does after Restart.
func (a *app) again(t *testing.T) {
	t.Helper()
	if err := a.set.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	a.set = nil
	a.start(t, sqlitestore.Open)
}

func (a *app) hour() int {
	hour, _ := a.calls.Night()
	return hour
}

func names(a *httpwire.Adapter) (all []string) {
	for i := range a.Endpoints {
		all = append(all, a.Endpoints[i].Name)
	}
	return all
}

func (a *app) note1(t *testing.T, file, table, text string) {
	t.Helper()
	db, err := a.set.DB(file)
	if err == nil {
		err = db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := tx.ExecContext(ctx, "insert into "+table+" values(?)", text)
			return err
		})
	}
	if err != nil {
		t.Fatal(err)
	}
}

type answer struct {
	body   string
	code   errcode.Code
	reason string
	retry  int64
	fields []string
	status int
}

func (a *app) call(t *testing.T, method, path, body string, header ...string) answer {
	t.Helper()
	ctx := httpserver.WithTestAuthorityCovering(t.Context(), "example.com", httpserver.CredentialNames{EveryWrite: true})
	r := httptest.NewRequestWithContext(ctx, method, "/api/"+path, strings.NewReader(body))
	if method != http.MethodGet {
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		r.Header.Set("Wire-Version", "1.0")
		r.Header.Set("Account-Expect", `"`+hint+`"`)
	}
	for i := 0; i < len(header); i += 2 {
		if r.Header.Del(header[i]); header[i+1] != "" {
			r.Header.Set(header[i], header[i+1])
		}
	}
	rec := httptest.NewRecorder()
	a.api.ServeHTTP(rec, r)
	out := answer{status: rec.Code, body: strings.TrimSpace(rec.Body.String())}
	if strings.Contains(out.body, a.root) {
		t.Errorf("%s %s answers a path of the server: %s", method, path, out.body)
	}
	var env struct {
		Code    errcode.Code `json:"code"`
		Reason  string       `json:"reason"`
		RetryMS int64        `json:"retry_after_ms"`
		Fields  []struct {
			Path string       `json:"path"`
			Code errcode.Code `json:"code"`
		} `json:"fields"`
	}
	if rec.Code >= http.StatusBadRequest && json.Unmarshal(rec.Body.Bytes(), &env) == nil {
		out.code, out.reason, out.retry = env.Code, env.Reason, env.RetryMS
		for _, f := range env.Fields {
			out.fields = append(out.fields, f.Path+" "+string(f.Code))
		}
	}
	return out
}

func as[T any](t *testing.T, want int, a answer) (v T) {
	t.Helper()
	if a.status != want || json.Unmarshal([]byte(a.body), &v) != nil {
		t.Fatalf("%d %s, want %d", a.status, a.body, want)
	}
	return v
}

func (a *app) runs(t *testing.T) []backupapi.Run {
	t.Helper()
	return as[backupapi.Runs](t, http.StatusOK, a.call(t, http.MethodGet, "backups/runs", "")).Runs
}

func (a *app) state(t *testing.T) backupapi.State {
	t.Helper()
	return as[backupapi.State](t, http.StatusOK, a.call(t, http.MethodGet, "backups/state", ""))
}

// ended waits until an attempt is over.
func (a *app) ended(t *testing.T, name backupapi.Name) backupapi.Attempt {
	t.Helper()
	for until := time.Now().Add(2 * time.Minute); time.Now().Before(until); { // a busy machine is slow
		if v := as[backupapi.Attempt](t, http.StatusOK, a.call(t, http.MethodGet, "backups/attempts/"+string(name), "")); v.Ended != nil {
			return v
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the attempt does not end")
	return backupapi.Attempt{}
}

func (a *app) made(t *testing.T) backupapi.Attempt {
	t.Helper()
	v := a.ended(t, as[backupapi.Attempt](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/make", "")).Attempt)
	if v.Failed != "" {
		t.Fatalf("the attempt: %+v", v)
	}
	return v
}

func TestABackupIsMadeAndListed(t *testing.T) {
	a := newApp(t)
	if s := a.state(t); s.LastGood != nil || s.Running != nil || s.Change != nil || s.Counts["notes"] != 0 {
		t.Errorf("before the first one: %+v", s)
	}
	a.note1(t, "app", "notes", "one")
	a.note1(t, "people", "people", "ada")
	heard := a.heard.Load()
	v := a.made(t)
	a.note1(t, "app", "notes", "two")

	runs := a.runs(t)
	if len(runs) != 1 {
		t.Fatalf("%d runs, want one for both files: %+v", len(runs), runs)
	}
	r := runs[0]
	if r.Run != v.Run || r.Why != "by_hand" || r.By != "ada" || r.Version != "2.4.0" || r.Refused != "" || len(r.Files) != 2 || len(r.Missing) != 0 || len(r.Asks) != 0 {
		t.Errorf("the run: %+v, want %s", r, v.Run)
	}
	if r.Counts["notes"] != 1 || r.Counts["people"] != 1 {
		t.Errorf("it holds %v, want what was there then", r.Counts)
	}
	if s := a.state(t); s.LastGood == nil || s.Counts["notes"] != 2 || len(s.Conditions) != 0 {
		t.Errorf("after it: %+v", s)
	}
	if a.heard.Load() == heard {
		t.Error("no open page hears of it")
	}
	if got := a.call(t, http.MethodGet, "backups/attempts/other", ""); got.code != backupapi.CodeUnknown {
		t.Errorf("an attempt nobody made: %d %s", got.status, got.body)
	}
}

func TestOneBackupAtATime(t *testing.T) {
	a := newApp(t)
	begun, goOn := make(chan struct{}, 1), make(chan struct{})
	a.before = func() error { begun <- struct{}{}; <-goOn; return nil }
	first := as[backupapi.Attempt](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/make", ""))
	if got := a.call(t, http.MethodPost, "backups/make", ""); got.code != backupapi.CodeRunning {
		t.Errorf("a second one at once: %d %s, want backup_running", got.status, got.body)
	}
	<-begun
	if v := as[backupapi.Attempt](t, http.StatusOK, a.call(t, http.MethodGet, "backups/attempts/"+string(first.Attempt), "")); v.Ended != nil {
		t.Errorf("while it is made: %+v", v)
	}
	close(goOn)
	made := a.ended(t, first.Attempt)
	a.before = nil

	begun, goOn = make(chan struct{}, 1), make(chan struct{})
	a.before = func() error { begun <- struct{}{}; <-goOn; return nil }
	var all sync.WaitGroup
	all.Go(func() { _, _ = a.b.Run(context.Background(), backup.Nightly, "") })
	<-begun
	for name, got := range map[string]answer{
		"another backup": a.call(t, http.MethodPost, "backups/make", ""),
		"a restore":      a.call(t, http.MethodPost, "backups/restore", `{"run":"`+string(made.Run)+`"}`),
		"a deletion":     a.call(t, http.MethodDelete, "backups/runs/"+string(made.Run), ""),
	} {
		if got.code != backupapi.CodeRunning {
			t.Errorf("%s beside the nightly one: %d %s", name, got.status, got.body)
		}
	}
	close(goOn)
	all.Wait()
	if a.restart.Load() != 0 {
		t.Error("the app was told to start again")
	}
}

// The nightly run has made its backups and still holds the turn, for it gives room back to the
// disk. Who asks for one then has heard yes, and gets it.
func TestABackupWaitsForItsTurn(t *testing.T) {
	a := newApp(t)
	var once sync.Once
	var asked backupapi.Attempt
	ask := func() {
		if a.b.State(time.Now()).Running != nil || len(a.runs(t)) == 0 {
			return
		}
		once.Do(func() {
			asked = as[backupapi.Attempt](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/make", ""))
			time.Sleep(200 * time.Millisecond) // it has found the turn taken
			if v := as[backupapi.Attempt](t, http.StatusOK, a.call(t, http.MethodGet, "backups/attempts/"+string(asked.Attempt), "")); v.Ended != nil {
				t.Errorf("beside the nightly run: %+v", v)
			}
		})
	}
	a.changed.Store(&ask)
	if _, err := a.b.Run(t.Context(), backup.Nightly, ""); err != nil {
		t.Fatal(err)
	}
	if asked.Attempt == "" {
		t.Fatal("nobody could ask while the nightly run held the turn")
	}
	if v := a.ended(t, asked.Attempt); v.Failed != "" || v.Run == "" {
		t.Errorf("after it: %+v, want a backup", v)
	}
}

func TestAKeyMakesOneInFiveMinutes(t *testing.T) {
	a := newApp(t)
	key := []string{"Authorization", "Bearer made-up", "Account-Expect", ""}
	v := a.ended(t, as[backupapi.Attempt](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/make", "", key...)).Attempt)
	if r := a.runs(t); v.Failed != "" || len(r) != 1 || r[0].Why != "by_key" {
		t.Errorf("a key's backup: %+v, %+v", v, r)
	}
	got := a.call(t, http.MethodPost, "backups/make", "", key...)
	if got.code != backupapi.CodeRecent || got.retry <= 0 || got.retry > (5*time.Minute).Milliseconds() {
		t.Errorf("its second one: %d %s, want the time that is left", got.status, got.body)
	}
	a.made(t) // a person is not held back
}

func TestAnAttemptThatFails(t *testing.T) {
	a := newApp(t)
	a.who = func() { panic("a mistake") }
	if got := a.call(t, http.MethodPost, "backups/make", ""); got.status != http.StatusInternalServerError {
		t.Errorf("a panic of the app: %d %s", got.status, got.body)
	}
	a.who = nil
	a.made(t)                           // nothing waits for the one that never began
	time.Sleep(1100 * time.Millisecond) // the name of a file has its second
	a.before = func() error { return os.ErrPermission }
	v := a.ended(t, as[backupapi.Attempt](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/make", "")).Attempt)
	if v.Failed != backupapi.TroubleFailed || v.Run != "" {
		t.Errorf("the attempt: %+v", v)
	}
	if s := a.state(t); s.LastFailed == nil || !slices.Contains(s.Conditions, backup.CondFailed) {
		t.Errorf("the state: %+v", s)
	}
}

func TestABackupComesBack(t *testing.T) {
	a := newApp(t)
	a.note1(t, "app", "notes", "one")
	a.note1(t, "people", "people", "ada")
	run := a.made(t).Run
	a.note1(t, "app", "notes", "two")
	a.note1(t, "people", "people", "bob")
	a.note = "2 jobs end"
	if s := a.state(t); s.RestartNote != "2 jobs end" {
		t.Errorf("before the button: %+v", s)
	}

	asked := as[backupapi.Asked](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/restore", `{"run":"`+string(run)+`","files":["app"]}`))
	if a.restart.Load() != 1 {
		t.Errorf("the app was told %d times to start again, want once", a.restart.Load())
	}
	if s := a.state(t); s.Change == nil || !s.Change.Asked.Equal(asked.Asked) || s.Change.Ended != nil || s.Change.Run != run || s.Change.By != "ada" {
		t.Errorf("while it waits: %+v", s.Change)
	}
	for name, got := range map[string]answer{
		"a second wish": a.call(t, http.MethodPost, "backups/restore", `{"run":"`+string(run)+`"}`),
		"a backup":      a.call(t, http.MethodPost, "backups/make", ""),
		"a deletion":    a.call(t, http.MethodDelete, "backups/runs/"+string(run), ""),
		"the settings":  a.settingsOf(t, run, ""),
	} {
		if got.code != backupapi.CodeRunning {
			t.Errorf("%s while a wish waits: %d %s", name, got.status, got.body)
		}
	}
	back := func(at time.Time) answer {
		return a.call(t, http.MethodPost, "backups/withdraw", `{"asked":"`+at.Format(time.RFC3339Nano)+`"}`)
	}
	if got := back(asked.Asked.Add(-time.Nanosecond)); got.code != backupapi.CodeUnknown || a.state(t).Change.Ended != nil {
		t.Errorf("another wish back: %d %s", got.status, got.body)
	}
	for range 2 {
		if got := back(asked.Asked); got.status != http.StatusNoContent {
			t.Fatalf("the wish back: %d %s", got.status, got.body)
		}
	}
	if s := a.state(t); s.Change == nil || s.Change.Refused != "withdrawn" {
		t.Errorf("after that: %+v", s.Change)
	}
	const wish = `{"run":"%s","files":["app"],"wish":"made-up-by-a-page"}`
	again := func() backupapi.Asked {
		return as[backupapi.Asked](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/restore", fmt.Sprintf(wish, run)))
	}
	asked = again()
	if second := again(); !second.Asked.Equal(asked.Asked) || a.restart.Load() != 2 {
		t.Errorf("the same wish while it waits is of %v, the first of %v; the app was told %d times to start again, want twice", second.Asked, asked.Asked, a.restart.Load())
	}
	a.again(t)
	if second := again(); !second.Asked.Equal(asked.Asked) || a.restart.Load() != 2 || a.state(t).Change.Wish != "made-up-by-a-page" {
		t.Errorf("the same wish after it is done is of %v, the first of %v: %+v", second.Asked, asked.Asked, a.state(t).Change)
	}
	if got := back(asked.Asked); got.code != backupapi.CodeUnknown {
		t.Errorf("what is done already, taken back: %d %s", got.status, got.body)
	}
	s := a.state(t)
	if s.Change == nil || !s.Change.Asked.Equal(asked.Asked) || s.Change.Ended == nil || s.Change.Refused != "" {
		t.Errorf("after it: %+v, and the start said %v", s.Change, a.carried)
	}
	if s.Counts["notes"] != 1 || s.Counts["people"] != 2 {
		t.Errorf("the app has %v, want the notes of then and the people of today", s.Counts)
	}
	if a.confirmed(t) {
		t.Error("the settings of then count as confirmed, since those of today were")
	}

	past := as[backupapi.Replaced](t, http.StatusOK, a.call(t, http.MethodGet, "backups/replaced", ""))
	if len(past.States) != 1 || past.Unread || past.States[0].By != "restore" || past.States[0].Refused != "" || !slices.Equal(past.States[0].Files, []string{"app"}) {
		t.Fatalf("what it has replaced: %+v", past)
	}
	goBack := func() backupapi.Asked {
		return as[backupapi.Asked](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/back", `{"state":"`+string(past.States[0].State)+`","wish":"another-by-a-page"}`))
	}
	first, restarts := goBack(), a.restart.Load()
	second := goBack()
	a.again(t)
	if third := goBack(); !second.Asked.Equal(first.Asked) || !third.Asked.Equal(first.Asked) || a.restart.Load() != restarts || a.state(t).Change.Wish != "another-by-a-page" {
		t.Errorf("the same way back sent three times: %v, %v, %v; %+v", first, second, third, a.state(t).Change)
	}
	if s := a.state(t); s.Change == nil || s.Change.State != past.States[0].State || s.Change.Refused != "" || s.Counts["notes"] != 2 {
		t.Errorf("after the way back: %+v, %+v", s.Change, s.Counts)
	}
	if a.confirmed(t) {
		t.Error("the yes of then counts after the way back, and what was new then is old now")
	}
}

// The app writes down who does what before it is done, and can stop it.
func TestBeforeEachAct(t *testing.T) {
	a := newApp(t)
	first := a.made(t).Run
	restore := `{"run":"` + string(first) + `"}`
	asked := as[backupapi.Asked](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/restore", restore))
	done := func(method, path, body string) {
		t.Helper()
		if got := a.call(t, method, path, body); got.status != http.StatusNoContent {
			t.Fatalf("%s: %d %s", path, got.status, got.body)
		}
	}
	done(http.MethodPost, "backups/withdraw", `{"asked":"`+asked.Asked.Format(time.RFC3339Nano)+`"}`)
	as[backupapi.Asked](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/restore", restore))
	a.again(t)
	past := as[backupapi.Replaced](t, http.StatusOK, a.call(t, http.MethodGet, "backups/replaced", "")).States[0].State
	as[backupapi.Asked](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/back", `{"state":"`+string(past)+`"}`))
	a.again(t)
	done(http.MethodPost, "backups/move", `{"folder":"nas"}`)
	done(http.MethodPost, "backups/move", `{"folder":""}`)
	done(http.MethodDelete, "backups/runs/"+string(first), "")
	want := []backupapi.Act{
		{Does: backupapi.DeedRestore, Run: first},
		{Does: backupapi.DeedWithdraw, Asked: a.acts[1].Asked},
		{Does: backupapi.DeedRestore, Run: first},
		{Does: backupapi.DeedBack, State: past},
		{Does: backupapi.DeedMove, Folder: "nas"},
		{Does: backupapi.DeedMove},
		{Does: backupapi.DeedDelete, Run: first},
	}
	// Nothing waits for these two, so nothing is about to happen.
	for _, at := range []time.Time{asked.Asked, {}} {
		if got := a.call(t, http.MethodPost, "backups/withdraw", `{"asked":"`+at.Format(time.RFC3339Nano)+`"}`); got.code != backupapi.CodeUnknown {
			t.Errorf("a wish of %v taken back: %d %s", at, got.status, got.body)
		}
	}
	if !slices.Equal(a.acts, want) || !a.acts[1].Asked.Equal(asked.Asked) {
		t.Errorf("the app heard of %+v, want %+v", a.acts, want)
	}

	second := string(a.made(t).Run)
	waits := as[backupapi.Asked](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/restore", `{"run":"`+second+`"}`)).Asked
	a.stops = errors.New("the log is full")
	if got := a.call(t, http.MethodPost, "backups/withdraw", `{"asked":"`+waits.Format(time.RFC3339Nano)+`"}`); got.status != http.StatusInternalServerError || a.state(t).Change.Ended != nil {
		t.Errorf("a wish taken back that the app stops: %d %s, %+v", got.status, got.body, a.state(t).Change)
	}
	a.stops = nil
	if got := newApp(t).call(t, http.MethodPost, "backups/withdraw", `{"asked":"0001-01-01T00:00:00Z"}`); got.code != backupapi.CodeUnknown {
		t.Errorf("a wish that nobody ever had taken back: %d %s", got.status, got.body)
	}
	done(http.MethodPost, "backups/withdraw", `{"asked":"`+waits.Format(time.RFC3339Nano)+`"}`)
	a.stops = fmt.Errorf("the log: %w", sqlitestore.ErrDamaged) // which is not the backup
	restarts, last := a.restart.Load(), a.state(t).Change.Asked
	for name, got := range map[string]answer{
		"a restore":      a.call(t, http.MethodPost, "backups/restore", `{"run":"`+second+`"}`),
		"a way back":     a.call(t, http.MethodPost, "backups/back", `{"state":"`+string(past)+`"}`),
		"a deletion":     a.call(t, http.MethodDelete, "backups/runs/"+second, ""),
		"another folder": a.call(t, http.MethodPost, "backups/move", `{"folder":"nas"}`),
	} {
		if got.status != http.StatusInternalServerError {
			t.Errorf("%s that the app stops: %d %s", name, got.status, got.body)
		}
	}
	if len(a.runs(t)) != 1 || a.chosen(t) != "" || a.restart.Load() != restarts || !a.state(t).Change.Asked.Equal(last) {
		t.Errorf("after it: %+v, %q is chosen, %+v", a.runs(t), a.chosen(t), a.state(t).Change)
	}
}

func TestWhatCannotComeBack(t *testing.T) {
	a := newApp(t)
	run := string(a.made(t).Run)
	files := a.runs(t)[0].Files
	for name, tc := range map[string]struct {
		path, body string
		code       errcode.Code
		fields     []string
	}{
		"a run nobody made":   {"restore", `{"run":"20200101T000000Z-00000000"}`, backupapi.CodeUnknown, nil},
		"a file it lacks":     {"restore", `{"run":"` + run + `","files":["app","music"]}`, httpwire.CodeInvalidBody, []string{"files[1] unknown"}},
		"no file at all":      {"restore", `{"run":"` + run + `","files":[]}`, httpwire.CodeInvalidBody, []string{"files range"}},
		"a state nobody left": {"back", `{"state":"nothing"}`, backupapi.CodeUnknown, nil},
	} {
		if got := a.call(t, http.MethodPost, "backups/"+tc.path, tc.body); got.code != tc.code || !slices.Equal(got.fields, tc.fields) {
			t.Errorf("%s: %d %s, want %s", name, got.status, got.body, tc.code)
		}
	}

	if r := as[backupapi.Runs](t, http.StatusOK, a.call(t, http.MethodGet, "backups/runs", "")); r.OthersCanChange || r.OthersCanRead {
		t.Error("nobody else can change a backup here, and the list says so")
	}
	// Somebody else could have changed it: the list says it, and nobody has to agree.
	own := filepath.Join(a.root, "backups")
	if err := errors.Join(os.Chmod(own, 0o755), os.Chmod(filepath.Join(own, files[0].Name), 0o666)); err != nil { //nolint:gosec // that is the case
		t.Fatal(err)
	}
	if r := as[backupapi.Runs](t, http.StatusOK, a.call(t, http.MethodGet, "backups/runs", "")); !r.OthersCanChange || !r.OthersCanRead || len(r.Runs[0].Asks) != 0 {
		t.Errorf("the list: %+v", r)
	}
	if a.restart.Load() != 0 {
		t.Error("a refused wish starts the app again")
	}
	as[backupapi.Asked](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/restore", `{"run":"`+run+`"}`))
	a.again(t)

	if err := os.WriteFile(filepath.Join(a.root, "backups", files[0].Name), []byte("SQLite format 3\x00 and nothing more"), 0o600); err != nil {
		t.Fatal(err)
	}
	var refused backupapi.Run
	for _, r := range a.runs(t) {
		if r.Refused != "" {
			refused = r
		} else if !slices.Equal(r.Missing, []string{files[0].File}) {
			t.Errorf("the other file of the run: %+v, want the damaged one as missing", r)
		}
	}
	if refused.Refused != "backup_damaged" || refused.Why != "unknown" {
		t.Errorf("a file that is none: %+v", refused)
	}
	if got := a.call(t, http.MethodPost, "backups/restore", `{"run":"`+string(refused.Run)+`"}`); got.code != backupapi.CodeDamaged {
		t.Errorf("it back: %d %s", got.status, got.body)
	}
}

// Somebody has copied a backup into the folder with sudo: it is there, it is not
// damaged, and the app may not read it.
func TestABackupTheAppMayNotRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may read every file")
	}
	a := newApp(t)
	a.made(t)
	for _, f := range a.runs(t)[0].Files {
		if err := os.Chmod(filepath.Join(a.root, "backups", f.Name), 0); err != nil {
			t.Fatal(err)
		}
	}
	all := a.runs(t)
	if len(all) == 0 {
		t.Fatal("the list leaves it out")
	}
	for _, r := range all {
		if r.Refused != "backup_no_access" {
			t.Errorf("the list: %+v", r)
		}
		for _, path := range []string{"restore", "settings"} {
			if got := a.call(t, http.MethodPost, "backups/"+path, `{"run":"`+string(r.Run)+`"}`); got.code != backupapi.CodeNoAccess {
				t.Errorf("%s: %d %s", path, got.status, got.body)
			}
		}
	}
	if a.restart.Load() != 0 {
		t.Error("it starts the app again for a backup it may not read")
	}
}

// An app can have a newer store than this package knows: a reason it has no word
// for is no yes.
func TestAReasonOfALaterStoreIsNoYes(t *testing.T) {
	if got := backupapi.RefusedOf("store_something_new"); got != "backup_damaged" {
		t.Errorf("a reason nobody knows: %q", got)
	}
	if got := backupapi.RefusedOf(""); got != "" {
		t.Errorf("a backup that can be taken: %q", got)
	}
}

// Somebody deletes the folder with the key file while the app runs, and brings a
// backup back to repair it: the restart for that would lose the key for good.
func TestNoRestartWhileTheKeyIsInMemoryAlone(t *testing.T) {
	a := newApp(t)
	first := a.made(t).Run
	run := `{"run":"` + string(first) + `"}`
	as[backupapi.Asked](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/restore", run))
	a.again(t) // leaves an earlier state
	past := string(as[backupapi.Replaced](t, http.StatusOK, a.call(t, http.MethodGet, "backups/replaced", "")).States[0].State)
	before, restarts := *a.state(t).Change, a.restart.Load()

	a.keyGone.Store(true)
	for what, got := range map[string]answer{
		"a restore":              a.call(t, http.MethodPost, "backups/restore", run),
		"a way back":             a.call(t, http.MethodPost, "backups/back", `{"state":"`+past+`"}`),
		"a restore in the setup": a.call(t, http.MethodPost, "backups/setup/restore", run, "X-Setup", "made-up", "Account-Expect", ""),
	} {
		if got.status != http.StatusConflict || got.code != backupapi.CodeKeyFileGone {
			t.Errorf("%s: %d %s", what, got.status, got.body)
		}
	}
	if now := *a.state(t).Change; !now.Asked.Equal(before.Asked) || a.restart.Load() != restarts {
		t.Errorf("something waits for the next start: %+v, %d restarts", now, a.restart.Load()-restarts)
	}
	// The settings alone need no restart.
	if got := a.ended(t, as[backupapi.Attempt](t, http.StatusAccepted, a.settingsOf(t, first, "")).Attempt); got.Failed != "" {
		t.Errorf("the settings alone: %+v", got)
	}

	a.keyGone.Store(false)
	as[backupapi.Asked](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/restore", run))
}

// Two servers with one share make theirs in the same second, and a person has
// copied a file: nothing of one stands in the line of the other.
func TestARunHoldsItsOwnFiles(t *testing.T) {
	one, two := newApp(t), newApp(t)
	one.note1(t, "app", "notes", "one")
	var both sync.WaitGroup
	both.Go(func() { _, _ = one.b.Run(context.Background(), backup.Nightly, "") })
	both.Go(func() { _, _ = two.b.Run(context.Background(), backup.Nightly, "") })
	both.Wait()
	put := func(from *app, f backupapi.File) {
		b, err := os.ReadFile(filepath.Join(from.root, "backups", f.Name))
		if err == nil {
			err = os.WriteFile(filepath.Join(one.root, "backups", "copy-"+filepath.Base(from.root)+f.Name), b, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range two.runs(t)[0].Files {
		put(two, f)
	}
	put(one, one.runs(t)[0].Files[0])
	runs := one.runs(t)
	if len(runs) != 3 {
		t.Fatalf("%d lines, want one's, two's and the copy: %+v", len(runs), runs)
	}
	seen := map[backupapi.Name]bool{}
	for _, r := range runs {
		if seen[r.Run] {
			t.Errorf("two lines have the name %s", r.Run)
		}
		seen[r.Run] = true
		if whole := len(r.Files) == 2; whole != (len(r.Missing) == 0) || !whole && len(r.Files) != 1 {
			t.Errorf("a line: %+v", r)
		}
	}
}

func TestABackupIsDeleted(t *testing.T) {
	a := newApp(t)
	run := string(a.made(t).Run)
	if got := a.call(t, http.MethodDelete, "backups/runs/"+run, ""); got.status != http.StatusNoContent {
		t.Fatalf("%d %s", got.status, got.body)
	}
	if r := a.runs(t); len(r) != 0 {
		t.Errorf("there is still %+v", r)
	}
	if got := a.call(t, http.MethodDelete, "backups/runs/"+run, ""); got.code != backupapi.CodeUnknown {
		t.Errorf("once more: %d %s", got.status, got.body)
	}
}

// A key takes the settings of another app in. What a person has to save in part stays as it
// is, and nobody is offered the key's values.
func TestAKeyTakesAFileOfSettings(t *testing.T) {
	type view = settingsapi.View[backupapi.Settings]
	old, a := newApp(t), newApp(t)
	tag := as[view](t, http.StatusOK, old.call(t, http.MethodGet, "settings/backups", "")).Tag
	if got := old.call(t, http.MethodPut, "settings/backups", `{"value":{"hour":4,"nightly":0,"by_hand":1,"by_key":0}}`, "If-Match", `"`+tag+`"`); got.status != http.StatusOK {
		t.Fatalf("%d %s", got.status, got.body)
	}
	file := old.call(t, http.MethodGet, "settings/export", "").body
	for _, by := range []struct {
		name    string
		header  []string
		offered bool
	}{
		{"a key", []string{"Authorization", "Bearer made-up", "Account-Expect", ""}, false},
		{"a person", nil, true},
	} {
		said := as[settingsapi.Imported](t, http.StatusOK, a.call(t, http.MethodPost, "settings/import", file, by.header...))
		v := as[view](t, http.StatusOK, a.call(t, http.MethodGet, "settings/backups", ""))
		if !slices.Equal(said.Kept, []string{"backups"}) || v.Value.Hour != 2 || (v.Offered != nil) != by.offered {
			t.Errorf("a file from %s: %+v, and the section is %+v", by.name, said, v)
		}
	}
}

func TestTheSettings(t *testing.T) {
	a := newApp(t)
	tag := as[settingsapi.View[backupapi.Settings]](t, http.StatusOK, a.call(t, http.MethodGet, "settings/backups", "")).Tag
	if got := a.call(t, http.MethodPut, "settings/backups", `{"value":{"hour":4,"nightly":0,"by_hand":1,"by_key":0}}`, "If-Match", `"`+tag+`"`); got.status != http.StatusOK || a.hour() != 4 {
		t.Fatalf("%d %s, and the hour is %d", got.status, got.body, a.hour())
	}
	a.saved(t, 24*time.Hour)
	if err := a.calls.Apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	a.made(t)
	time.Sleep(1100 * time.Millisecond) // the name of a file has its second
	a.made(t)
	if left := a.files(t, "backups"); left != 2 {
		t.Errorf("%d files are there, want the two of the newest run", left)
	}
	key := []string{"Authorization", "Bearer made-up", "Account-Expect", ""}
	for range 2 { // a try that made nothing holds the next one back no longer
		if v := a.ended(t, as[backupapi.Attempt](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/make", "", key...)).Attempt); v.Failed != backupapi.TroubleNotKept {
			t.Errorf("a kind that is switched off: %+v", v)
		}
	}
	a.again(t)
	if a.hour() != 4 {
		t.Errorf("after a restart the hour is %d", a.hour())
	}
}

func (a *app) files(t *testing.T, dir string) int {
	t.Helper()
	all, err := filepath.Glob(filepath.Join(a.root, dir, "test-*.db"))
	if err != nil {
		t.Fatal(err)
	}
	return len(all)
}

func (a *app) folders(t *testing.T) backupapi.Folders {
	t.Helper()
	return as[backupapi.Folders](t, http.StatusOK, a.call(t, http.MethodGet, "backups/folders", ""))
}

func (a *app) chosen(t *testing.T) string {
	t.Helper()
	if c := a.folders(t).Chosen; c != nil {
		return string(*c)
	}
	return "none"
}

func TestTheFolder(t *testing.T) {
	a := newApp(t)
	f := a.folders(t)
	if want := []backupapi.Folder{{Folder: ".", SameDisk: true}, {Folder: "lost+found", SameDisk: true}, {Folder: "nas", SameDisk: true}}; !slices.Equal(f.Folders, want) || f.Gone || a.chosen(t) != "" {
		t.Errorf("the folders: %+v, want %+v and the app's own", f, want)
	}
	for _, folder := range []string{"gone", "..", "../backups", "/", "nas/../nas", ".hidden/../../backups", ".hidden"} {
		if got := a.call(t, http.MethodPost, "backups/move", `{"folder":"`+folder+`"}`); got.code != backupapi.CodeFolderGone {
			t.Errorf("the folder %q: %d %s", folder, got.status, got.body)
		}
	}
	move := func(folder string) {
		t.Helper()
		if got := a.call(t, http.MethodPost, "backups/move", `{"folder":"`+folder+`"}`); got.status != http.StatusNoContent || a.chosen(t) != folder {
			t.Fatalf("to %q: %d %s, and %q is chosen", folder, got.status, got.body, a.chosen(t))
		}
	}
	move("nas")
	a.made(t)
	if own, nas := a.files(t, "backups"), a.files(t, "place/nas"); own != 0 || nas != 2 {
		t.Errorf("%d files in the app's own folder and %d in the chosen one", own, nas)
	}

	// The share is gone: the app starts all the same, and no backup goes into the empty
	// folder below it.
	share, away := filepath.Join(a.root, "place/nas"), filepath.Join(a.root, "away")
	if err := os.Rename(share, away); err != nil {
		t.Fatal(err)
	}
	for _, empty := range []bool{false, true} {
		if empty {
			if err := os.Mkdir(share, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		a.again(t)
		if f := a.folders(t); !f.Gone || a.chosen(t) != "nas" {
			t.Errorf("without the share (an empty folder: %v): %+v", empty, f)
		}
		if got := a.call(t, http.MethodGet, "backups/runs", ""); got.code != backupapi.CodeFolderGone {
			t.Errorf("the list without the share: %d %s", got.status, got.body)
		}
		if v := a.ended(t, as[backupapi.Attempt](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/make", "")).Attempt); v.Failed != backupapi.TroubleFolderGone {
			t.Errorf("a backup into it: %+v", v)
		}
		if s := a.state(t); !slices.Contains(s.Conditions, backup.CondFolderGone) {
			t.Errorf("the state: %v", s.Conditions)
		}
	}
	if err := os.Remove(share); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(away, share); err != nil {
		t.Fatal(err)
	}
	a.made(t)
	if s := a.state(t); len(s.Conditions) != 0 || a.folders(t).Gone {
		t.Errorf("with the share again: %v", s.Conditions)
	}
	move(".")
	move("")
}

// The app starts and answers with a folder it cannot write to, and a new one goes on.
func TestAFolderThatIsClosed(t *testing.T) {
	a := newApp(t, func(c *backupapi.Config) { c.Place = "/proc" }) // where root makes no file either
	if got := a.call(t, http.MethodPost, "backups/move", `{"folder":"sys"}`); got.code != backupapi.CodeFolderClosed || a.chosen(t) != "" {
		t.Errorf("%d %s, and %q is chosen", got.status, got.body, a.chosen(t))
	}
	a.made(t)
}

// A share that never answers holds nobody after the first one.
// A new app finds a backup of another store wherever a person could bring one back
// from, and none of its own.
func TestABackupToBeginWith(t *testing.T) {
	old := newApp(t)
	old.made(t)
	from := filepath.Join(old.root, "backups", old.runs(t)[0].Files[0].Name)
	for name, tc := range map[string]struct {
		in    string // where the backup of the other store lies
		moved bool   // whether the app sends its own to a share
		want  bool
	}{
		"none but its own":                     {want: false},
		"none but its own, on a share":         {moved: true, want: false},
		"in its own folder":                    {in: "backups", want: true},
		"in its own folder beside a share":     {in: "backups", moved: true, want: true},
		"on a share that nobody has chosen":    {in: "place/nas", want: true},
		"in the place itself":                  {in: "place", want: true},
		"in a hidden one that nobody can use":  {in: "place/.hidden", want: false},
		"in the folder that each new disk has": {in: "place/lost+found", want: false},
	} {
		t.Run(name, func(t *testing.T) {
			a := newApp(t)
			if tc.moved {
				if got := a.call(t, http.MethodPost, "backups/move", `{"folder":"nas"}`); got.status != http.StatusNoContent {
					t.Fatalf("the share: %d %s", got.status, got.body)
				}
			}
			a.made(t)
			if tc.in != "" {
				b, err := os.ReadFile(from)
				if err == nil {
					err = os.WriteFile(filepath.Join(a.root, tc.in, filepath.Base(from)), b, 0o600)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if got := a.calls.Found(t.Context()); got != tc.want {
				t.Errorf("found: %v, want %v", got, tc.want)
			}
		})
	}

	for name, tc := range map[string]struct {
		do   func(t *testing.T, a *app)
		want bool
	}{
		"other files on the share, and its own backups in the place itself": {func(t *testing.T, a *app) {
			if got := a.call(t, http.MethodPost, "backups/move", `{"folder":"."}`); got.status != http.StatusNoContent {
				t.Fatalf("the place: %d %s", got.status, got.body)
			}
			a.made(t)
			if err := os.WriteFile(filepath.Join(a.root, "place", "read me.txt"), []byte("hello"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, false},
		"a file with the name of a backup that cannot be read": {func(t *testing.T, a *app) {
			if err := os.WriteFile(filepath.Join(a.root, "backups", filepath.Base(from)), []byte("SQLite format 3\x00 and nothing more"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, true},
		"a folder that leads nowhere": {func(t *testing.T, a *app) {
			if err := os.Symlink("round", filepath.Join(a.root, "place/round")); err != nil {
				t.Fatal(err)
			}
		}, true},
		"a folder that is closed to the app": {func(t *testing.T, a *app) {
			if os.Geteuid() == 0 {
				t.Skip("nothing is closed to root")
			}
			if err := os.Chmod(filepath.Join(a.root, "place/nas"), 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(filepath.Join(a.root, "place/nas"), 0o700) }) //nolint:gosec // a folder
		}, true},
		"a chosen share that is not mounted": {func(t *testing.T, a *app) {
			if got := a.call(t, http.MethodPost, "backups/move", `{"folder":"nas"}`); got.status != http.StatusNoContent {
				t.Fatalf("the share: %d %s", got.status, got.body)
			}
			if err := os.RemoveAll(filepath.Join(a.root, "place/nas")); err != nil {
				t.Fatal(err)
			}
		}, true},
		"no store yet, and a backup": {func(t *testing.T, a *app) {
			a.made(t)
			open := a.set
			a.set = nil
			t.Cleanup(func() { a.set = open })
		}, true},
		"a state that a restore has left": {func(t *testing.T, a *app) {
			as[backupapi.Asked](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/restore", `{"run":"`+string(a.made(t).Run)+`"}`))
			a.again(t)
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			a := newApp(t)
			tc.do(t, a)
			if got := a.calls.Found(t.Context()); got != tc.want {
				t.Errorf("found: %v, want %v", got, tc.want)
			}
		})
	}
}

// A share that answers after the call has given up is not chosen any more: the store
// remembers a folder only while the context lives.
func TestAFolderIsNotChosenTooLate(t *testing.T) {
	a := newApp(t)
	late, end := context.WithCancel(t.Context())
	end()
	if err := a.b.MoveTo(late, filepath.Join(a.root, "place/nas")); err == nil || a.chosen(t) != "" {
		t.Errorf("a move whose call is over: %v, and %q is chosen", err, a.chosen(t))
	}
}

func TestADeadShare(t *testing.T) {
	a := newApp(t)
	a.made(t)
	answer := backupapi.Hang(a.calls)
	backupapi.MakeHangs(a.calls)
	began := time.Now()
	if !a.calls.Found(t.Context()) {
		t.Error("a folder that does not answer counts as one without backups")
	}
	if got := a.call(t, http.MethodGet, "backups/runs", ""); got.code != backupapi.CodeFolderGone {
		t.Errorf("the list: %d %s", got.status, got.body)
	}
	if !a.folders(t).Gone {
		t.Error("the folders do not say that the chosen one is gone")
	}
	a.state(t)
	a.note1(t, "app", "notes", "one")
	if got := a.call(t, http.MethodPost, "backups/move", `{"folder":""}`); got.status != http.StatusNoContent {
		t.Errorf("the way home: %d %s", got.status, got.body)
	}
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("the calls took %v", took)
	}
	answer()
	for range 1000 {
		if a.call(t, http.MethodGet, "backups/runs", "").status == http.StatusOK {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Error("the share answers again, and nobody asks it")
}

// The store is lost, and the app begins with a new one: it still knows its share,
// and the old backups say that they are of another store.
func TestAStoreIsLost(t *testing.T) {
	a := newApp(t)
	a.note1(t, "app", "notes", "one")
	if got := a.call(t, http.MethodPost, "backups/move", `{"folder":"nas"}`); got.status != http.StatusNoContent {
		t.Fatalf("%d %s", got.status, got.body)
	}
	a.made(t)
	if err := a.set.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(a.root, "live")); err != nil {
		t.Fatal(err)
	}
	a.set = nil
	a.start(t, sqlitestore.CreateAnew)
	r := a.runs(t)
	if a.chosen(t) != "nas" || len(r) != 1 || !slices.Equal(r[0].Asks, []backupapi.Agreement{"other_store"}) {
		t.Fatalf("%q is chosen, with %+v", a.chosen(t), r)
	}
	body := `{"run":"` + string(r[0].Run) + `"`
	if got := a.call(t, http.MethodPost, "backups/restore", body+"}"); got.code != backupapi.CodeNotAgreed || got.reason != "other_store" {
		t.Errorf("without a yes: %d %s", got.status, got.body)
	}
	if s := a.state(t); s.LastGood != nil {
		t.Errorf("the new store has no backup, and the state says %v", s.LastGood)
	}
	as[backupapi.Asked](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/restore", body+`,"agreed":["other_store","today_unreadable:app","today_unreadable:people"]}`))
	a.again(t)
	if s := a.state(t); s.Change == nil || s.Change.Refused != "" || s.Counts["notes"] != 1 {
		t.Errorf("after it: %+v, %v", s.Change, s.Counts)
	}
}

// The data is lost, and its backups are there. Until somebody has said how to go on, none of the
// empty store is put on top of them, and whoever asks for one reads why.
func TestNoBackupBeforeSomebodyHasChosenAfterALoss(t *testing.T) {
	a := newApp(t)
	a.made(t)
	if err := a.set.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(a.root, "live")); err != nil {
		t.Fatal(err)
	}
	a.set = nil
	a.start(t, sqlitestore.CreateAnew)
	if !a.set.Lost() {
		t.Fatal("the store does not know that there was one before it")
	}
	if v := a.ended(t, as[backupapi.Attempt](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/make", "")).Attempt); v.Failed != backupapi.TroubleLost || len(a.runs(t)) != 1 {
		t.Errorf("the attempt: %+v, and there are %d backups, want it refused and the one of before", v, len(a.runs(t)))
	}
	if err := a.set.StartFresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a.made(t); len(a.runs(t)) != 2 {
		t.Errorf("after a fresh start there are %d backups, want 2", len(a.runs(t)))
	}
}

// One file is damaged. Its backups are of this server all the same, and nobody is told that
// they belong to another.
func TestADamagedFileKeepsItsBackups(t *testing.T) {
	a := newApp(t)
	a.note1(t, "people", "people", "ada")
	run := a.made(t).Run
	if err := a.set.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.root, "live", "people.db"), bytes.Repeat([]byte("no file "), 1024), 0o600); err != nil {
		t.Fatal(err)
	}
	a.set = nil
	// The app counts its jobs in the file that is damaged.
	a.start(t, sqlitestore.Open, func(c *backupapi.Config) {
		c.RestartNote = func(context.Context) (string, error) { _, err := a.set.DB("people"); return "", err }
	})
	if _, err := a.set.DB("people"); !errors.Is(err, sqlitestore.ErrDamaged) {
		t.Fatalf("the file is %v, want it damaged", err)
	}
	a.state(t)
	if r := a.runs(t); len(r) != 1 || !slices.Equal(r[0].Asks, []backupapi.Agreement{"today_unreadable:people"}) {
		t.Fatalf("the backups are %+v, want one that asks about the file of today alone", r)
	}
	// The other server has the same folder. One file that is open tells its backups apart.
	other := newApp(t)
	other.note1(t, "people", "people", "bob")
	time.Sleep(time.Second) // the names of the files have whole ones
	other.made(t)
	hers := other.runs(t)[0]
	for _, f := range hers.Files {
		b, err := os.ReadFile(filepath.Join(other.root, "backups", f.Name))
		if err == nil {
			err = os.WriteFile(filepath.Join(a.root, "backups", f.Name), b, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	runs := a.runs(t)
	i := slices.IndexFunc(runs, func(r backupapi.Run) bool { return r.Run == hers.Run })
	if i < 0 || !slices.Contains(runs[i].Asks, "other_store") {
		t.Fatalf("the list is %+v, want the other server's to ask", runs)
	}
	if got := a.call(t, http.MethodPost, "backups/restore", `{"run":"`+string(hers.Run)+`","agreed":["today_unreadable:people"]}`); got.code != backupapi.CodeNotAgreed || got.reason != "other_store" {
		t.Errorf("the other server's: %d %s", got.status, got.body)
	}
	for _, files := range []string{"", `,"files":["app","people"]`} {
		if got := a.call(t, http.MethodPost, "backups/restore", `{"run":"`+string(run)+`"`+files+`}`); got.code != backupapi.CodeNotAgreed || got.reason != "today_unreadable" || a.restart.Load() != 0 {
			t.Errorf("without a yes: %d %s, want it asked before the app ends", got.status, got.body)
		}
	}
	as[backupapi.Asked](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/restore", `{"run":"`+string(run)+`","files":["app"]}`))
	a.again(t)
	s := a.state(t)
	_, unread := s.Counts["people"]
	if _, is := s.Counts["notes"]; unread || !is || s.Change == nil || s.Change.Refused != "" {
		t.Errorf("the other file alone: %+v, with %v now, want the number of the notes alone", s.Change, s.Counts)
	}
	as[backupapi.Asked](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/restore", `{"run":"`+string(run)+`","agreed":["today_unreadable:people"]}`))
	a.again(t)
	if s = a.state(t); s.Change == nil || s.Change.Refused != "" || s.Counts["people"] != 1 {
		t.Errorf("after it: %+v, %v", s.Change, s.Counts)
	}
}

// One file is gone. Whoever opens the page can bring it back, also when the app counts its jobs in it.
func TestTheStateAnswersBesideAMissingFile(t *testing.T) {
	for _, file := range []string{"people", "app"} {
		t.Run(file, func(t *testing.T) {
			a := newApp(t)
			a.note1(t, "people", "people", "ada")
			a.note1(t, "app", "notes", "a note")
			run := a.made(t).Run
			if err := a.set.Close(context.Background()); err != nil {
				t.Fatal(err)
			}
			for _, end := range []string{"", "-wal", "-shm"} {
				if err := os.Remove(filepath.Join(a.root, "live", file+".db"+end)); err != nil && !errors.Is(err, fs.ErrNotExist) {
					t.Fatal(err)
				}
			}
			a.set, a.goesOn = nil, true
			note := func(context.Context) (string, error) { _, err := a.set.DB(file); return "", err }
			a.start(t, sqlitestore.Open, func(c *backupapi.Config) {
				c.RestartNote = func(ctx context.Context) (string, error) { return note(ctx) }
			})
			if _, err := a.set.DB(file); !errors.Is(err, sqlitestore.ErrMissing) {
				t.Fatalf("the file is %v, want it missing", err)
			}
			left := map[string]backupapi.Number{"people": 1, "notes": 1}
			delete(left, map[string]string{"people": "people", "app": "notes"}[file])
			if s := a.state(t); !maps.Equal(s.Counts, left) {
				t.Errorf("the state counts %v, want %v", s.Counts, left)
			}
			note = func(context.Context) (string, error) { return "", errors.New("the jobs cannot be counted") }
			if got := a.call(t, http.MethodGet, "backups/state", ""); got.status == http.StatusOK {
				t.Errorf("another error of the app: %d %s, want it told", got.status, got.body)
			}
			as[backupapi.Asked](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/restore", `{"run":"`+string(run)+`"}`))
			a.again(t)
			if s := a.state(t); s.Change == nil || s.Change.Refused != "" || s.Counts["people"] != 1 || s.Counts["notes"] != 1 {
				t.Errorf("after it: %+v, %v", s.Change, s.Counts)
			}
		})
	}
}

// Somebody deletes a file under the running app, which has not read it since its start.
func TestTheStateAnswersWhenAFileHasGone(t *testing.T) {
	a := newApp(t)
	a.note1(t, "people", "people", "ada")
	if err := a.set.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	a.start(t, sqlitestore.Open, func(c *backupapi.Config) {
		c.RestartNote = func(ctx context.Context) (string, error) {
			db, err := a.set.DB("people")
			if err == nil {
				err = db.Read(ctx, func(context.Context, *sqlitestore.Tx) error { return nil })
			}
			return "", err
		}
	})
	if err := os.Remove(filepath.Join(a.root, "live", "people.db")); err != nil {
		t.Fatal(err)
	}
	if s := a.state(t); !maps.Equal(s.Counts, map[string]backupapi.Number{"notes": 0}) {
		t.Errorf("the state counts %v, want the notes alone", s.Counts)
	}
}

func (a *app) confirmed(t *testing.T) bool {
	t.Helper()
	s := as[settingsapi.Sections](t, http.StatusOK, a.call(t, http.MethodGet, "settings/sections", ""))
	return s.Confirmed != nil && *s.Confirmed
}

// Somebody keeps 30 backups, the store is damaged, and they bring it back. The number belongs to the
// installation, so it is only offered then, and the 7 of a new one count. No backup goes before
// somebody has confirmed the settings.
func TestTheNumbersCountOnceTheyAreConfirmed(t *testing.T) {
	a := newApp(t)
	was := as[settingsapi.View[backupapi.Settings]](t, http.StatusOK, a.call(t, http.MethodGet, "settings/backups", ""))
	if got := a.call(t, http.MethodPut, "settings/backups", `{"value":{"hour":2,"nightly":7,"by_hand":30,"by_key":3}}`, "If-Match", `"`+was.Tag+`"`); got.status != http.StatusOK {
		t.Fatalf("%d %s", got.status, got.body)
	}
	if !a.confirmed(t) {
		t.Error("a new app without data asks whether its settings are right")
	}
	var run backupapi.Name
	for range 8 {
		run = a.made(t).Run
	}
	as[backupapi.Asked](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/restore", `{"run":"`+string(run)+`","files":["app"],"agreed":["today_unreadable:app"]}`))
	live, err := filepath.Glob(filepath.Join(a.root, "live", "app*"))
	if err = errors.Join(err, a.set.Close(context.Background())); err != nil || len(live) == 0 {
		t.Fatal(live, err)
	}
	for _, f := range live {
		if err := os.WriteFile(f, []byte("the disk was full"), 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	a.start(t, sqlitestore.Open)
	a.made(t)
	if n := len(a.runs(t)); n != 9 || a.confirmed(t) {
		t.Errorf("after the restore there are %d backups, confirmed %t, want all 9 and nobody who has confirmed", n, a.confirmed(t))
	}
	if got := a.call(t, http.MethodPost, "settings/confirm", "", "If-Match", `"`+as[settingsapi.Sections](t, http.StatusOK, a.call(t, http.MethodGet, "settings/sections", "")).Tag+`"`); got.status != http.StatusNoContent || !a.confirmed(t) {
		t.Fatalf("%d %s, confirmed %t", got.status, got.body, a.confirmed(t))
	}
	a.made(t)
	if n := len(a.runs(t)); n != 10 {
		t.Errorf("within a day of the yes there are %d, want all 10", n)
	}
	a.saved(t, 24*time.Hour)
	if err := a.calls.Apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	a.made(t)
	if n := len(a.runs(t)); n != 7 {
		t.Errorf("a day after they are confirmed there are %d, want 7", n)
	}
}

// Somebody makes their backups in another way and has switched a kind off. It stays off after
// a restore, also before anybody has confirmed the settings.
func TestAKindThatIsOffStaysOff(t *testing.T) {
	a := newApp(t)
	was := as[settingsapi.View[backupapi.Settings]](t, http.StatusOK, a.call(t, http.MethodGet, "settings/backups", ""))
	run := a.made(t).Run
	if got := a.call(t, http.MethodPut, "settings/backups", `{"value":{"hour":2,"nightly":7,"by_hand":7,"by_key":0}}`, "If-Match", `"`+was.Tag+`"`); got.status != http.StatusOK {
		t.Fatalf("%d %s", got.status, got.body)
	}
	as[backupapi.Asked](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/restore", `{"run":"`+string(run)+`"}`))
	a.again(t)
	if a.confirmed(t) {
		t.Fatal("the restore was confirmed already")
	}
	v := as[backupapi.Attempt](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/make", "", "Authorization", "Bearer made-up", "Account-Expect", ""))
	if v = a.ended(t, v.Attempt); v.Failed != backupapi.TroubleNotKept {
		t.Errorf("a key makes one: %+v", v)
	}
}

// Of two people who act at once the second one hears it, and nothing of theirs
// falls between the look and the act of the first.
func TestOneActsAtATime(t *testing.T) {
	a := newApp(t)
	run := string(a.made(t).Run)
	end := backupapi.ActAlone(a.calls)
	for name, got := range map[string]answer{
		"a restore":   a.call(t, http.MethodPost, "backups/restore", `{"run":"`+run+`"}`),
		"a way back":  a.call(t, http.MethodPost, "backups/back", `{"state":"x"}`),
		"a deletion":  a.call(t, http.MethodDelete, "backups/runs/"+run, ""),
		"a folder":    a.call(t, http.MethodPost, "backups/move", `{"folder":"nas"}`),
		"a wish back": a.call(t, http.MethodPost, "backups/withdraw", `{"asked":"2026-12-30T10:00:00Z"}`),
		"settings":    a.settingsOf(t, backupapi.Name(run), ""),
	} {
		if got.code != backupapi.CodeRunning {
			t.Errorf("%s: %d %s", name, got.status, got.body)
		}
	}
	end()
	if got := a.call(t, http.MethodDelete, "backups/runs/"+run, ""); got.status != http.StatusNoContent {
		t.Errorf("after it: %d %s", got.status, got.body)
	}
}

// Before there is anybody with a right, the code of the setup brings a backup
// back, from the folder it is told, and nothing without it.
func TestTheSetupTakesABackup(t *testing.T) {
	old, a := newApp(t), newApp(t)
	old.note1(t, "app", "notes", "one")
	old.made(t)
	files := old.runs(t)[0].Files
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(old.root, "backups", f.Name))
		if err == nil {
			err = os.WriteFile(filepath.Join(a.root, "place/nas", f.Name), b, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	code := []string{"X-Setup", "made-up", "Account-Expect", ""}
	if !a.calls.Found(t.Context()) {
		t.Error("a backup in a folder that nobody has chosen yet is not found")
	}
	fresh := newApp(t)
	if fresh.made(t); fresh.calls.Found(t.Context()) {
		t.Error("the first backup of a new app counts as one to begin with")
	}
	for name, got := range map[string]answer{
		"the list":       a.call(t, http.MethodGet, "backups/setup/runs", ""),
		"the state":      a.call(t, http.MethodGet, "backups/setup/state", ""),
		"the folders":    a.call(t, http.MethodGet, "backups/setup/folders", ""),
		"another folder": a.call(t, http.MethodPost, "backups/setup/move", `{"folder":"nas"}`, "Account-Expect", ""),
		"a restore":      a.call(t, http.MethodPost, "backups/setup/restore", `{"run":"x"}`, "Account-Expect", ""),
	} {
		if got.code != "auth_forbidden" {
			t.Errorf("%s without the code: %d %s", name, got.status, got.body)
		}
	}
	if got := a.call(t, http.MethodPost, "backups/setup/move", `{"folder":"nas"}`, code...); got.status != http.StatusNoContent {
		t.Fatalf("the folder: %d %s", got.status, got.body)
	}
	if f := as[backupapi.Folders](t, http.StatusOK, a.call(t, http.MethodGet, "backups/setup/folders", "", code...)); f.Chosen == nil || *f.Chosen != "nas" || f.Gone {
		t.Errorf("the folders: %+v", f)
	}
	if !a.calls.Found(t.Context()) {
		t.Error("the app does not find the backup")
	}
	runs := as[backupapi.Runs](t, http.StatusOK, a.call(t, http.MethodGet, "backups/setup/runs", "", code...)).Runs
	if len(runs) != 1 || runs[0].Counts["notes"] != 1 {
		t.Fatalf("the backups there: %+v", runs)
	}
	as[backupapi.Asked](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/setup/restore", `{"run":"`+string(runs[0].Run)+`","agreed":["other_store"]}`, code...))
	a.again(t)
	s := as[backupapi.State](t, http.StatusOK, a.call(t, http.MethodGet, "backups/setup/state", "", code...))
	if s.Change == nil || s.Change.Ended == nil || s.Change.Refused != "" || s.Change.By != "setup" || s.Counts["notes"] != 1 || a.chosen(t) != "nas" {
		t.Errorf("after it: %+v, %v, and %q is chosen", s.Change, s.Counts, a.chosen(t))
	}
}

// What a restore will take is chosen from the folder of now.
func TestNoMoveWhileARestoreWaits(t *testing.T) {
	a := newApp(t)
	run := string(a.made(t).Run)
	as[backupapi.Asked](t, http.StatusAccepted, a.call(t, http.MethodPost, "backups/restore", `{"run":"`+run+`"}`))
	if got := a.call(t, http.MethodPost, "backups/move", `{"folder":"nas"}`); got.code != backupapi.CodeRunning {
		t.Errorf("%d %s", got.status, got.body)
	}
}

// Only a person who has just signed in brings a backup back, deletes one or says
// where they go.
func TestWhoMayDoWhat(t *testing.T) {
	a := newApp(t)
	run := string(a.made(t).Run)
	var early []string
	for _, ep := range a.api.Table().Endpoints {
		if strings.HasPrefix(ep.Name, "backups.setup.") {
			if !reflect.DeepEqual(ep.Access, setup) {
				t.Errorf("%s admits %+v", ep.Name, ep.Access)
			}
			early = append(early, strings.TrimPrefix(ep.Name, "backups.setup."))
			continue
		}
		danger := slices.Contains([]string{"backups.restore", "backups.settings", "backups.back", "backups.withdraw", "backups.runs.delete"}, ep.Name)
		if is := ep.Access.PersonOnly && ep.Access.RecentAuth == httpwire.RecentFullSignIn && ep.Access.Scope == "admin"; is != danger {
			t.Errorf("%s admits %+v", ep.Name, ep.Access)
		}
	}
	of := func(name string) httpwire.Access {
		all := a.api.Table().Endpoints
		return all[slices.IndexFunc(all, func(ep httpwire.Endpoint) bool { return ep.Name == name })].Access
	}
	for _, name := range []string{"backups.make", "backups.attempts.get"} {
		if of(name).Scope != mayMake.Scope {
			t.Errorf("%s admits %+v, want the right to make one", name, of(name))
		}
	}
	if want := []string{"folders", "move", "restore", "runs", "state"}; !slices.Equal(slices.Sorted(slices.Values(early)), want) {
		t.Errorf("the calls of the setup are %v, want %v", early, want)
	}
	for name, s := range map[string]httpwire.Access{"nobody": {}, "everybody": {Class: httpwire.Public}} {
		c := backupapi.Config{Backups: a.b, Open: func() *sqlitestore.Set { return a.set }, Section: backupapi.Section(), SettingsFile: "app", Who: func(context.Context) string { return "" }, Restart: func() {}, Settings: s, Restore: admin}
		if _, err := backupapi.New(c); err == nil {
			t.Errorf("New lets %s choose the folder", name)
		}
	}
	a.lacks = "admin"
	if got := a.call(t, http.MethodPost, "backups/restore", `{"run":"`+run+`"}`); got.code != "auth_forbidden" {
		t.Errorf("a restore without the right: %d %s", got.status, got.body)
	}
	for name, edit := range map[string]func(*httpwire.Access){
		"a session of whom":   func(r *httpwire.Access) { r.PersonOnly = false },
		"an old sign-in":      func(r *httpwire.Access) { r.RecentAuth = 0 },
		"a code alone":        func(r *httpwire.Access) { r.RecentAuth = httpwire.RecentStepUp },
		"everybody signed in": func(r *httpwire.Access) { r.Scope = "" },
		"a key alone": func(r *httpwire.Access) {
			*r = httpwire.Access{Class: httpwire.Key, Schemes: []string{"key"}, Scope: "admin"}
		},
		"a key and an old sign-in": func(r *httpwire.Access) { *r = keys; r.RecentAuth = 0 },
		"any key":                  func(r *httpwire.Access) { *r = keys; r.Scope = "" },
		"a key for the settings":   func(r *httpwire.Access) { *r = keys; r.Scope = maySet.Scope },
		"a key that makes one":     func(r *httpwire.Access) { *r = keys; r.Scope = mayMake.Scope },
		"a key that reads":         func(r *httpwire.Access) { *r = keys; r.Scope = mayRead.Scope },
	} {
		c := backupapi.Config{Backups: a.b, Open: func() *sqlitestore.Set { return a.set }, Section: backupapi.Section(), SettingsFile: "app", Dir: "/x", Who: func(context.Context) string { return "" }, Restart: func() {}, Read: mayRead, Make: mayMake, Settings: maySet, Restore: admin}
		if _, err := backupapi.New(c); err != nil {
			t.Fatal(err)
		}
		edit(&c.Restore)
		if _, err := backupapi.New(c); err == nil {
			t.Errorf("New lets %s bring a backup back", name)
		}
	}
	for name, of := range map[string]httpwire.Access{
		"anybody":          {Class: httpwire.Public},
		"a scoped one":     {Class: httpwire.Scoped, Schemes: []string{"setup"}, Scope: "read"},
		"a session":        {Class: httpwire.Session, Schemes: []string{"setup"}},
		"who may read":     {Class: httpwire.Key, Schemes: []string{"setup", "reads"}},
		"who may make one": {Class: httpwire.Key, Schemes: []string{"makes"}},
		"who may set them": {Class: httpwire.Key, Schemes: []string{"sets"}},
		"an administrator": {Class: httpwire.Key, Schemes: []string{"restores"}},
	} {
		c := backupapi.Config{Backups: a.b, Open: func() *sqlitestore.Set { return a.set }, Section: backupapi.Section(), SettingsFile: "app", Dir: "/x", Who: func(context.Context) string { return "" }, Restart: func() {}, Read: mayRead, Make: mayMake, Settings: maySet, Restore: admin, Setup: setup}
		c.Read.Schemes, c.Make.Schemes, c.Settings.Schemes, c.Restore.Schemes = []string{"reads"}, []string{"makes"}, []string{"sets"}, []string{"restores"}
		if _, err := backupapi.New(c); err != nil {
			t.Fatal(err)
		}
		c.Setup = of
		if _, err := backupapi.New(c); err == nil {
			t.Errorf("New lets %s bring a backup back as if there was nobody yet", name)
		}
	}
	calls, err := backupapi.New(backupapi.Config{Backups: a.b, Open: func() *sqlitestore.Set { return a.set }, Section: backupapi.Section(), SettingsFile: "app", Dir: "/x", Who: func(context.Context) string { return "" }, Restart: func() {}, Read: mayRead, Make: mayMake, Settings: maySet, Restore: admin})
	if err != nil {
		t.Fatal(err)
	}
	for _, ep := range calls.Adapter().Endpoints {
		if strings.Contains(ep.Name, "setup") {
			t.Errorf("an app without a Setup has the call %s", ep.Name)
		}
	}
}
