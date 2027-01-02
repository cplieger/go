package settings_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/sqlitestore/storetest"
)

type mail struct {
	Host    string            `json:"host"`
	Port    int               `json:"port"`
	From    string            `json:"from"`
	Retry   retry             `json:"retry"`
	Headers map[string]string `json:"headers"`
	TLS     *bool             `json:"tls"`
}

type retry struct {
	Times int `json:"times"`
	Wait  int `json:"wait"`
}

func defaultMail() mail {
	return mail{Port: 587, Retry: retry{Times: 3, Wait: 60}, Headers: map[string]string{"X-App": "notes"}}
}

func checkMail(f settings.Findings, m mail) {
	if m.Port < 1 || m.Port > 65535 {
		f.RefuseRange("port", errcode.Range{Min: new(int64(1)), Max: new(int64(65535)), Of: errcode.RangeValue}, "port")
	}
}

type address struct {
	URL string `json:"url"`
}

// app is an app with two sections and a table of connections of its own.
type app struct {
	all   *settings.Settings
	mail  *settings.Section[mail]
	place *settings.Section[address]
	c     sqlitestore.Config
	set   *sqlitestore.Set
	db    *sqlitestore.DB
}

const connections = "create table connections(id text primary key, url text not null, binding int not null, token text) strict, without rowid; create view seen as select * from connections"

func newApp(t testing.TB, seal *sealed.Sealer) *app {
	t.Helper()
	a := &app{
		mail:  &settings.Section[mail]{Name: "mail", Default: defaultMail, Check: checkMail, Secrets: []settings.Secret{{Name: "password", For: []string{"host", "port"}}}},
		place: &settings.Section[address]{Name: "address", Local: true, Secrets: []settings.Secret{{Name: "token", For: []string{"url"}}}},
	}
	var err error
	if a.all, err = settings.New("notes", seal, nil, a.mail, a.place); err != nil {
		t.Fatalf("New() error = %v", err)
	}
	a.c = sqlitestore.Config{Dir: filepath.Join(t.TempDir(), "live"), Version: "1", Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Files: []sqlitestore.File{{
		Name: "app", Parts: []sqlitestore.Part{a.all.Part(), {Name: "app", Steps: []sqlitestore.Step{{SQL: connections}}, Secret: []string{"connections.token"}}},
	}}}
	set, err := sqlitestore.Create(t.Context(), a.c)
	a.use(t, set, err)
	return a
}

func (a *app) use(t testing.TB, set *sqlitestore.Set, err error) {
	t.Helper()
	if err == nil {
		a.set = set
		a.db, err = set.DB("app")
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { set.Close(context.Background()) })
}

// between closes the store, runs do and opens the store again.
func (a *app) between(t *testing.T, do func() error) {
	t.Helper()
	if err := a.set.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := do(); err != nil {
		t.Fatal(err)
	}
	set, err := sqlitestore.Open(t.Context(), a.c)
	a.use(t, set, err)
}

const alice = "Alice"

func set[T any](t *testing.T, a *app, s *settings.Section[T], who string, in settings.Input[T]) (st settings.Stored[T], err error) {
	t.Helper()
	err = a.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		if in.Tag == "" { // as from the page of a section that nobody has saved
			if now, err := s.Stored(ctx, tx); err == nil && now.At.IsZero() {
				in.Tag = now.Tag
			}
		}
		st, err = s.Set(ctx, tx, who, in)
		return err
	})
	return st, err
}

func get[T any](t *testing.T, a *app, s *settings.Section[T]) (st settings.Stored[T]) {
	t.Helper()
	if err := a.db.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) (err error) { st, err = s.Stored(ctx, tx); return err }); err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	return st
}

func password(t *testing.T, a *app) (string, settings.SecretState) {
	t.Helper()
	var text masked.Secret
	var state settings.SecretState
	if err := a.db.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		text, state, err = a.mail.Secret(ctx, tx, "password")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return text.Reveal(), state
}

func replaced(s, old, now string) string {
	if old == "" {
		return s
	}
	return strings.Replace(s, old, now, 1)
}

func withPassword(tag, host, pass string) settings.Input[mail] {
	v := defaultMail()
	v.Host = host
	in := settings.Input[mail]{Tag: tag, Value: v}
	if pass != "" {
		in.Secrets = map[string]settings.SecretChange{"password": settings.Replace(masked.NewSecret(pass))}
	}
	return in
}

func TestSection_savedAndRead(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	first := get(t, a, a.mail)
	if first.Value.Port != 587 || len(first.Tag) != 26 || !first.At.IsZero() || first.Secrets["password"] != settings.NotSet {
		t.Errorf("before the first save = %+v", first)
	}
	st, err := set(t, a, a.mail, alice, withPassword("", "mail.example.org", "hunter2"))
	if err != nil {
		t.Fatalf("Set() error = %v", err)
	}
	if got := fmt.Sprint(st.Changed); got != "[host secrets.password]" {
		t.Errorf("changed = %s", got)
	}
	got := get(t, a, a.mail)
	if got.Value.Host != "mail.example.org" || got.Tag != st.Tag || got.Tag == first.Tag || got.Who != "Alice" || got.Secrets["password"] != settings.Usable {
		t.Errorf("after it = %+v", got)
	}
	if p, state := password(t, a); p != "hunter2" || state != settings.Usable {
		t.Errorf("the password is %q, %s", p, state)
	}
}

func TestSet_oldTag(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	one, err := set(t, a, a.mail, alice, withPassword("", "a", ""))
	if err != nil {
		t.Fatal(err)
	}
	two, err := set(t, a, a.mail, "Bob", withPassword(one.Tag, "b", ""))
	if err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string]settings.Input[mail]{"the one before": withPassword(one.Tag, "c", ""), "none": withPassword("", "c", "")} {
		st, err := set(t, a, a.mail, alice, in)
		if !errors.Is(err, settings.ErrStale) || st.Value.Host != "b" || st.Tag != two.Tag {
			t.Errorf("tag %s: Set() = %q, %v, want the stored one and %v", name, st.Value.Host, err, settings.ErrStale)
		}
	}
	if got := get(t, a, a.mail); got.Value.Host != "b" {
		t.Errorf("host = %q, want b", got.Value.Host)
	}
}

func TestSet_repeated(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	in := withPassword(get(t, a, a.mail).Tag, "a", "hunter2")
	in.Mark = "one"
	first, err := set(t, a, a.mail, alice, in)
	if err != nil || first.Repeated {
		t.Fatalf("Set() = %+v, %v", first, err)
	}
	again, err := set(t, a, a.mail, alice, in)
	if err != nil || !again.Repeated || len(again.Changed) != 0 || again.Tag != first.Tag {
		t.Errorf("the same save again = %+v, %v, want it known and nothing changed", again, err)
	}
	other := in
	other.Mark = "two"
	none := in
	none.Mark = ""
	for name, in := range map[string]settings.Input[mail]{"another one": other, "without a mark": none} {
		if st, err := set(t, a, a.mail, alice, in); !errors.Is(err, settings.ErrStale) || st.Repeated {
			t.Errorf("%s: Set() = %v, %v, want %v", name, st.Repeated, err, settings.ErrStale)
		}
	}
	if _, err := set(t, a, a.mail, "Bob", withPassword(first.Tag, "b", "")); err != nil {
		t.Fatal(err)
	}
	if _, err := set(t, a, a.mail, alice, in); !errors.Is(err, settings.ErrStale) {
		t.Errorf("after somebody else's: error = %v, want %v", err, settings.ErrStale)
	}
}

// One button saves the section and rows beside it, and only the rows are new.
func TestSet_onlyTheRowsBeside(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	loaded, err := set(t, a, a.mail, alice, withPassword("", "a", ""))
	if err != nil {
		t.Fatal(err)
	}
	save := func(who, mark string, urls ...string) error {
		return a.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			st, err := a.mail.Set(ctx, tx, who, settings.Input[mail]{Tag: loaded.Tag, Mark: mark, Value: loaded.Value})
			if err != nil || st.Repeated {
				return err
			}
			if _, err := tx.ExecContext(ctx, "delete from connections"); err != nil {
				return err
			}
			for _, u := range urls {
				if _, err := tx.ExecContext(ctx, "insert into connections values(?1, ?1, 1, null)", u); err != nil {
					return err
				}
			}
			return nil
		})
	}
	if err := save("Bob", "bob", "a", "b"); err != nil { // and no answer comes
		t.Fatal(err)
	}
	if got := get(t, a, a.mail); got.Tag == loaded.Tag || got.Who != alice || !got.At.Equal(loaded.At) {
		t.Errorf("after it = %+v, want a new tag, and the section saved last by %s", got, alice)
	}
	if err := save(alice, "alice", "a"); !errors.Is(err, settings.ErrStale) {
		t.Errorf("a page from before: error = %v, want %v", err, settings.ErrStale)
	}
	if err := save("Bob", "bob", "a", "b"); err != nil {
		t.Errorf("the same once more: error = %v", err)
	}
	later := get(t, a, a.mail)
	was := loaded
	loaded = later
	if err := save(alice, "alice 2", "a", "b", "c"); err != nil {
		t.Fatal(err)
	}
	loaded = was
	if err := save("Bob", "bob", "a", "b"); !errors.Is(err, settings.ErrStale) {
		t.Errorf("the same once more, after somebody else's: error = %v, want %v", err, settings.ErrStale)
	}
	var n int
	if err := a.db.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		return tx.QueryRowContext(ctx, "select count(*) from connections").Scan(&n)
	}); err != nil || n != 3 {
		t.Errorf("there are %d rows, %v, want the last three", n, err)
	}
	if lines := changes(t, a); lines != 1 {
		t.Errorf("the history has %d lines, want the one of the section", lines)
	}
}

func changes(t *testing.T, a *app) int {
	t.Helper()
	var all []settings.ChangeRow
	if err := a.db.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		all, err = a.all.Changes(ctx, tx, 0, 100)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return len(all)
}

func TestSet_refusesFields(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	in := withPassword("", "a", "")
	in.Value.Port = 0
	_, err := set(t, a, a.mail, alice, in)
	bad, ok := errors.AsType[errcode.FieldErrors](err)
	if !ok || len(bad) != 1 || bad[0].Path != "port" {
		t.Errorf("Set() error = %v, want one of the port", err)
	}
	in.Tag = "OLD"
	if _, err := set(t, a, a.mail, alice, in); !errors.Is(err, settings.ErrStale) {
		t.Errorf("a wrong value on an old tag: error = %v, want %v", err, settings.ErrStale)
	}
	in = withPassword("", "a", "")
	in.Secrets = map[string]settings.SecretChange{"nobody": settings.Clear()}
	if _, err := set(t, a, a.mail, alice, in); err == nil {
		t.Error("Set() took a secret that is none")
	}
	if got := get(t, a, a.mail); !got.At.IsZero() {
		t.Error("something was saved")
	}
}

func TestSet_secrets(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	st, err := set(t, a, a.mail, alice, withPassword("", "a", "hunter2"))
	if err != nil {
		t.Fatal(err)
	}
	// An empty field changes nothing, and the password goes on with another host.
	in := withPassword(st.Tag, "b", "")
	in.Secrets = map[string]settings.SecretChange{"password": settings.Replace(masked.NewSecret(""))}
	if st, err = set(t, a, a.mail, alice, in); err != nil {
		t.Fatal(err)
	}
	if p, _ := password(t, a); p != "hunter2" {
		t.Errorf("the password is %q, want the old one", p)
	}
	var lines []settings.ChangeRow
	if err := a.db.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		lines, err = a.all.Changes(ctx, tx, 0, 10)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(lines) != 2 || fmt.Sprint(lines[0].Fields) != "[host secrets.password (kept)]" || lines[0].Who != "Alice" || lines[0].Section != "mail" {
		t.Errorf("history = %+v", lines)
	}
	in = withPassword(st.Tag, "b", "")
	in.Secrets = map[string]settings.SecretChange{"password": settings.Clear()}
	if _, err = set(t, a, a.mail, alice, in); err != nil {
		t.Fatal(err)
	}
	if _, state := password(t, a); state != settings.NotSet {
		t.Errorf("after Clear() it is %s", state)
	}
}

func TestSecret_nowhereInTheOpen(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	if _, err := set(t, a, a.mail, alice, withPassword("", "a", "privateword")); err != nil {
		t.Fatal(err)
	}
	out, err := a.all.Export(t.Context(), a.db, nil)
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(t.TempDir(), "b.db")
	if err := a.db.Backup(t.Context(), backup); err != nil {
		t.Fatal(err)
	}
	a.between(t, func() error { return nil })
	live, e1 := os.ReadFile(filepath.Join(a.c.Dir, "app.db"))
	copied, e2 := os.ReadFile(backup)
	if err := errors.Join(e1, e2); err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{"the exported file": out, "the live file": live, "the backup": copied} {
		if bytes.Contains(b, []byte("privateword")) {
			t.Errorf("the password stands in %s", name)
		}
	}
}

func TestChange_twoSwitches(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	yes := true
	change := func(do func(*mail) error) error {
		return a.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := a.mail.Change(ctx, tx, alice, do)
			return err
		})
	}
	if err := errors.Join(change(func(m *mail) error { m.TLS = &yes; return nil }), change(func(m *mail) error { m.From = "x"; delete(m.Headers, "X-App"); return nil })); err != nil {
		t.Fatal(err)
	}
	got := get(t, a, a.mail).Value
	if got.TLS == nil || !*got.TLS || got.From != "x" || len(got.Headers) != 0 {
		t.Errorf("stored = %+v", got)
	}
	if err := change(func(m *mail) error { m.TLS = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	if got := get(t, a, a.mail).Value; got.TLS != nil {
		t.Error("the switch does not go back to never chosen")
	}
	if err := change(func(m *mail) error { m.Port = 0; return nil }); err == nil {
		t.Error("Change() took a wrong value")
	}
}

func TestGet_afterAnUpdate(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	if err := a.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, `insert into settings_sections values('mail', '{"host":"a","port":0,"gone":1,"retry":{"times":9},"headers":{}}', 't', '', '', '', 1, null)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	got := get(t, a, a.mail)
	if got.Value.Host != "a" || got.Value.Retry != (retry{Times: 9, Wait: 60}) || len(got.Value.Headers) != 0 {
		t.Errorf("value = %+v, want new fields with their default and the map as it was stored", got.Value)
	}
	if got.Value.Port != 0 || len(got.Invalid) != 1 || got.Invalid[0].Path != "port" {
		t.Errorf("port = %d, invalid = %v, want what is stored and its error", got.Value.Port, got.Invalid)
	}
	if err := a.db.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		bad, err := a.all.Invalid(ctx, tx)
		if len(bad) != 1 || len(bad["mail"]) != 1 {
			t.Errorf("Invalid() = %v", bad)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSection_mapForAForm(t *testing.T) {
	s := &settings.Section[map[string]any]{Name: "site", Default: func() map[string]any { return map[string]any{"every": 5} }}
	all, err := settings.New("notes", sealed.NewEphemeral(), nil, s)
	if err != nil {
		t.Fatal(err)
	}
	set1, err := sqlitestore.Create(t.Context(), sqlitestore.Config{Dir: filepath.Join(t.TempDir(), "live"), Files: []sqlitestore.File{{Name: "app", Parts: []sqlitestore.Part{all.Part()}}}, Logger: slog.New(slog.DiscardHandler)})
	a := &app{}
	a.use(t, set1, err)
	st, err := set(t, a, s, alice, settings.Input[map[string]any]{Value: map[string]any{"user": "x", "limits": map[string]any{"a": 1}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(st.Changed); got != "[every limits user]" {
		t.Errorf("changed = %s", got)
	}
	for name, v := range map[string]map[string]any{
		"beside the others": {"api_key": "x"},
		"in a group":        {"limits": map[string]any{"token": "x"}},
		"in a list":         {"list": []any{map[string]any{"password": "x"}}},
		"as a list":         {"tokens": []any{"x"}},
	} {
		if _, err := set(t, a, s, alice, settings.Input[map[string]any]{Tag: st.Tag, Value: v}); err == nil {
			t.Errorf("Set() took a secret in the open, %s", name)
		}
	}
}

type server struct {
	Host string `json:"host"`
	Days int    `json:"days"`
}

func TestSection_embeddedAndLists(t *testing.T) {
	type item struct {
		Name string `json:"name"`
		On   bool   `json:"on"`
	}
	type form struct {
		server   `json:"server"`
		Limits   map[string]item `json:"limits"`
		List     []item          `json:"list"`
		Every    time.Duration   `json:"every"`
		From     time.Time       `json:"from"`
		Lifetime int             `json:"token_lifetime"`
		Cache    string          `json:"-"`
	}
	s := &settings.Section[form]{Name: "form", Default: func() form { return form{Days: 30, Every: time.Hour} }}
	all, err := settings.New("notes", sealed.NewEphemeral(), nil, s)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{}
	made, err := sqlitestore.Create(t.Context(), sqlitestore.Config{Dir: filepath.Join(t.TempDir(), "live"), Files: []sqlitestore.File{{Name: "app", Parts: []sqlitestore.Part{all.Part()}}}, Logger: slog.New(slog.DiscardHandler)})
	a.use(t, made, err)

	v := form{Host: "a", Limits: map[string]item{"x.y": {"n", true}}, List: []item{{"l", false}}, From: time.Unix(1e9, 0).UTC(), Lifetime: 5}
	st, err := set(t, a, s, alice, settings.Input[form]{Value: v})
	if err != nil {
		t.Fatalf("Set() error = %v", err)
	}
	if got := fmt.Sprint(st.Changed); got != "[every from limits[x.y] list server.days server.host token_lifetime]" {
		t.Errorf("changed = %s", got)
	}
	if got := get(t, a, s).Value; !reflect.DeepEqual(got, v) {
		t.Errorf("stored = %+v, want %+v", got, v)
	}
	same, err := set(t, a, s, alice, settings.Input[form]{Tag: st.Tag, Value: v})
	if err != nil || same.Tag == st.Tag || len(same.Changed) != 0 {
		t.Errorf("the same values again: %v, %v, want a new tag and nothing else", same.Changed, err)
	}
	v.Limits = map[string]item{"x.y": {"n", false}}
	if st, err = set(t, a, s, alice, settings.Input[form]{Tag: same.Tag, Value: v}); err != nil || fmt.Sprint(st.Changed) != "[limits[x.y].on]" {
		t.Errorf("changed = %v, %v", st.Changed, err)
	}
}

// stored puts a body into the section as an older version could have left it.
func stored(t *testing.T, a *app, body string) {
	t.Helper()
	if err := a.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "insert or replace into settings_sections values('mail', ?, 'T', '', '', '', 1, null)", body)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestChange_besideWhatIsWrong(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	stored(t, a, `{"port":0,"retry":{"times":-1}}`)
	change := func(do func(*mail) error) error {
		return a.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := a.mail.Change(ctx, tx, alice, do)
			return err
		})
	}
	if err := change(func(m *mail) error { m.From = "x"; return nil }); err != nil {
		t.Errorf("a switch beside a wrong value: error = %v", err)
	}
	if err := change(func(m *mail) error { m.Port = 25; return nil }); err != nil {
		t.Errorf("one of two wrong values repaired: error = %v", err)
	}
	if err := change(func(m *mail) error { m.Port = -1; return nil }); err == nil {
		t.Error("Change() took a new wrong value")
	}
}

// Each machine is changed by itself. What this version cannot read of one must not get its
// default because somebody has saved another: a list of closed addresses would be empty.
func TestChange_leavesWhatItCannotRead(t *testing.T) {
	type machine struct {
		Slots  int      `json:"slots"`
		Closed []string `json:"closed"`
	}
	all := &settings.Section[map[string]machine]{Name: "machines", Check: func(f settings.Findings, v map[string]machine) {
		for name, m := range v {
			if len(m.Closed) == 0 {
				f.Refuse("["+name+"].closed", errcode.FieldRequired, "["+name+"].closed")
			}
		}
	}}
	set, err := settings.New("notes", nil, nil, all)
	if err != nil {
		t.Fatal(err)
	}
	d := storetest.DB(t, set.Part())
	in := func(do func(context.Context, *sqlitestore.Tx) error) {
		t.Helper()
		if err := d.Save(t.Context(), do); err != nil {
			t.Fatal(err)
		}
	}
	in(func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := all.Change(ctx, tx, alice, func(m *map[string]machine) error {
			*m = map[string]machine{"a": {1, []string{"x"}}, "b": {1, []string{"x"}}, "c": {1, []string{"x"}}}
			return nil
		})
		return err
	})
	in(func(ctx context.Context, tx *sqlitestore.Tx) error { // as a version before has written it
		_, err := tx.ExecContext(ctx, `update settings_sections set body = '{"a":{"slots":1,"closed":"10.0.0.0/8"},"b":{"slots":1,"closed":["x"]},"c":7}' where name = 'machines'`)
		return err
	})
	change := func(do func(map[string]machine)) (st settings.Stored[map[string]machine]) {
		t.Helper()
		in(func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
			st, err = all.Change(ctx, tx, alice, func(m *map[string]machine) error { do(*m); return nil })
			return err
		})
		return st
	}
	wrong := func(st settings.Stored[map[string]machine]) string {
		var at []string
		for _, f := range st.Invalid {
			if f.Code == errcode.FieldMalformed {
				at = append(at, f.Path)
			}
		}
		return strings.Join(at, " ")
	}
	st := change(func(m map[string]machine) { m["b"] = machine{2, []string{"y"}} })
	before := wrong(st)
	if len(st.Changed) == 0 || slices.ContainsFunc(st.Changed, func(p string) bool { return !strings.HasPrefix(p, "[b]") }) || !strings.Contains(before, "a") || !strings.Contains(before, "c") {
		t.Errorf("after a change of b: changed = %v, unreadable = %q", st.Changed, before)
	}
	st = change(func(m map[string]machine) { m["a"] = machine{3, []string{"z"}} })
	if at := wrong(st); strings.Contains(at, "a") || !strings.Contains(at, "c") || fmt.Sprint(st.Value["a"], st.Value["b"]) != "{3 [z]} {2 [y]}" {
		t.Errorf("after a change of a: unreadable = %q, value = %v", at, st.Value)
	}
	st = change(func(m map[string]machine) { delete(m, "a"); delete(m, "b"); m["c"] = machine{4, []string{"w"}} })
	if at := wrong(st); at != "" || fmt.Sprint(st.Value) != "map[c:{4 [w]}]" {
		t.Errorf("after two are gone and the last is right: unreadable = %q, value = %v", at, st.Value)
	}
}

func TestSet_besideWhatIsWrong(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	stored(t, a, `{"port":0}`)
	in := settings.Input[mail]{Tag: "T", Value: get(t, a, a.mail).Value}
	in.Value.From = "x"
	st, err := set(t, a, a.mail, alice, in)
	if err != nil || fmt.Sprint(st.Changed) != "[from]" || len(st.Invalid) != 1 {
		t.Errorf("another field beside a wrong value: %v, %v, %v", st.Changed, st.Invalid, err)
	}
	in = settings.Input[mail]{Tag: st.Tag, Value: st.Value}
	in.Value.Port = -1
	if _, err := set(t, a, a.mail, alice, in); err == nil {
		t.Error("Set() took a new wrong value")
	}
}

// The rule is new, and what is stored breaks it: a password goes unencrypted to a mail
// server in the house.
func TestSet_findingThatRestsOnTwoFields(t *testing.T) {
	for name, tt := range map[string]struct {
		restsOn []string
		change  func(*mail)
		refused bool
	}{
		"another field":         {[]string{"tls", "host"}, func(m *mail) { m.From = "x" }, false},
		"one it rests on":       {[]string{"tls", "host"}, func(m *mail) { m.Host = "far.example" }, true},
		"inside one it names":   {[]string{"tls", "retry"}, func(m *mail) { m.Retry.Times = 9 }, true},
		"beside one it names":   {[]string{"tls", "retry.wait"}, func(m *mail) { m.Retry.Times = 9 }, false},
		"a key of a map":        {[]string{"headers[A]"}, func(m *mail) { m.Headers["A"] = "1" }, true},
		"another key":           {[]string{"headers[A]"}, func(m *mail) { m.Headers["B"] = "1" }, false},
		"it names nothing":      {nil, func(m *mail) { m.From = "x" }, true},
		"it names no field":     {[]string{"tls", "hots"}, func(m *mail) { m.From = "x" }, true},
		"it names none in that": {[]string{"host.name"}, func(m *mail) { m.From = "x" }, true},
	} {
		t.Run(name, func(t *testing.T) {
			a := newApp(t, sealed.NewEphemeral())
			stored(t, a, `{"host":"near.example","port":25,"tls":false}`)
			a.mail.Check = func(f settings.Findings, m mail) {
				if m.TLS != nil && !*m.TLS {
					f.Refuse("tls", "needs_tls", tt.restsOn...)
				}
			}
			in := settings.Input[mail]{Tag: "T", Value: get(t, a, a.mail).Value}
			tt.change(&in.Value)
			_, err := set(t, a, a.mail, alice, in)
			if bad, _ := errors.AsType[errcode.FieldErrors](err); (len(bad) == 1 && bad[0].Path == "tls") != tt.refused || err != nil != tt.refused {
				t.Errorf("Set() error = %v, %v, want a refusal: %v", err, bad, tt.refused)
			}
		})
	}
}

// What a person has typed is a key, and not every key can stand in a path.
func TestSet_findingAtAKeyOfAPerson(t *testing.T) {
	for key, want := range map[string]string{"A": "headers[A]", "/config": "headers", "a[b": "headers", "a]b": "headers", "a].b[c": "headers", "": "headers"} {
		a := newApp(t, sealed.NewEphemeral())
		a.mail.Check = func(f settings.Findings, m mail) {
			for k, v := range m.Headers {
				if v == "bad" {
					f.Refuse("headers["+k+"]", errcode.FieldPattern, "headers")
				}
			}
		}
		in := withPassword("", "a", "")
		in.Value.Headers = map[string]string{key: "bad"}
		_, err := set(t, a, a.mail, alice, in)
		bad, _ := errors.AsType[errcode.FieldErrors](err)
		if len(bad) != 1 || bad[0].Path != want || !bad[0].Valid() {
			t.Errorf("a finding at %q is told at %+v, want %q", key, []errcode.Field(bad), want)
		}
	}
}

// A person presses "test the connection" before they save.
func TestTry(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	saved, err := set(t, a, a.mail, alice, withPassword("", "here", "stored"))
	if err != nil {
		t.Fatal(err)
	}
	typed := func(s string) map[string]settings.SecretChange {
		return map[string]settings.SecretChange{"password": settings.Replace(masked.NewSecret(s))}
	}
	for name, tt := range map[string]struct {
		change  func(*mail)
		secrets map[string]settings.SecretChange
		want    string // the password, or the path that is refused
	}{
		"nothing typed":                 {func(*mail) {}, nil, "stored"},
		"an empty field":                {func(*mail) {}, typed(""), "stored"},
		"another field":                 {func(m *mail) { m.From = "x" }, nil, "stored"},
		"another host":                  {func(m *mail) { m.Host = "there" }, nil, "stored"},
		"another host and password":     {func(m *mail) { m.Host = "there" }, typed("new"), "new"},
		"the password is taken away":    {func(m *mail) { m.Host = "there" }, map[string]settings.SecretChange{"password": settings.Clear()}, ""},
		"a wrong port":                  {func(m *mail) { m.Port = 0 }, typed("new"), "! port"},
		"a secret that the app has not": {func(*mail) {}, map[string]settings.SecretChange{"nobody": settings.Clear()}, "! secrets"},
	} {
		t.Run(name, func(t *testing.T) {
			in := settings.Input[mail]{Value: get(t, a, a.mail).Value, Secrets: tt.secrets}
			tt.change(&in.Value)
			var v mail
			var secrets map[string]masked.Secret
			err := a.db.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
				v, secrets, err = a.mail.Try(ctx, tx, in)
				return err
			})
			got := secrets["password"].Reveal()
			if bad, _ := errors.AsType[errcode.FieldErrors](err); len(bad) > 0 {
				got = "! " + bad[0].Path
			} else if err != nil {
				t.Fatal(err)
			}
			if got != tt.want || err == nil && v.Host != in.Value.Host {
				t.Errorf("Try() = %+v, %q, want %q", v, got, tt.want)
			}
		})
	}
	if got := get(t, a, a.mail); got.Tag != saved.Tag || got.Value.Host != "here" {
		t.Errorf("after all of them = %+v, want nothing saved", got)
	}
	if err := a.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "update settings_secrets set text = null")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.db.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, secrets, err := a.mail.Try(ctx, tx, settings.Input[mail]{Value: saved.Value})
		if len(secrets) != 0 {
			t.Errorf("one that has to be typed again: %v, want none", secrets)
		}
		return err
	}); err != nil {
		t.Errorf("Try() refuses what Set takes: %v", err)
	}
}

// A Go program stores null for a list that nobody has filled, and a page sends [].
func TestSet_noListIsAnEmptyOne(t *testing.T) {
	type job struct {
		Name  string            `json:"name"`
		Words []string          `json:"words"`
		Env   map[string]string `json:"env"`
	}
	type form struct {
		Jobs   []job          `json:"jobs"`
		Chosen *[]string      `json:"chosen"`
		Free   map[string]any `json:"free"`
	}
	s := &settings.Section[form]{Name: "jobs"}
	all, err := settings.New("notes", nil, nil, s)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{}
	made, err := sqlitestore.Create(t.Context(), sqlitestore.Config{Dir: filepath.Join(t.TempDir(), "live"), Files: []sqlitestore.File{{Name: "app", Parts: []sqlitestore.Part{all.Part()}}}, Logger: slog.New(slog.DiscardHandler)})
	a.use(t, made, err)
	st, err := set(t, a, s, alice, settings.Input[form]{Value: form{Jobs: []job{{Name: "a"}}, Free: map[string]any{"list": nil}}})
	if err != nil {
		t.Fatal(err)
	}
	for name, tt := range map[string]struct {
		v    form
		want string
	}{
		"empty ones":       {form{Jobs: []job{{Name: "a", Words: []string{}, Env: map[string]string{}}}, Free: map[string]any{"list": []any{}}}, "[]"},
		"an entry more":    {form{Jobs: []job{{Name: "a", Words: []string{""}}}, Free: map[string]any{"list": nil}}, "[jobs]"},
		"chosen: none":     {form{Jobs: []job{{Name: "a"}}, Chosen: &[]string{}, Free: map[string]any{"list": nil}}, "[chosen]"},
		"a name more":      {form{Jobs: []job{{Name: "a"}}, Free: map[string]any{"list": nil, "more": nil}}, "[free[more]]"},
		"a name less":      {form{Jobs: []job{{Name: "a"}}, Free: map[string]any{}}, "[free[list]]"},
		"another name":     {form{Jobs: []job{{Name: "b"}}, Free: map[string]any{"list": nil}}, "[jobs]"},
		"no job at all":    {form{Free: map[string]any{"list": nil}}, "[jobs]"},
		"the order counts": {form{Jobs: []job{{Name: "b"}, {Name: "a"}}, Free: map[string]any{"list": nil}}, "[jobs]"},
	} {
		back := errors.New("back")
		if err := a.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			got, err := s.Set(ctx, tx, alice, settings.Input[form]{Tag: st.Tag, Value: tt.v})
			if err != nil || fmt.Sprint(got.Changed) != tt.want {
				t.Errorf("%s: changed = %v, %v, want %s", name, got.Changed, err, tt.want)
			}
			return back
		}); !errors.Is(err, back) {
			t.Fatal(err)
		}
	}
}

// Whoever may save must not learn whether a guess is right.
func TestSet_guessedPassword(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	st, err := set(t, a, a.mail, alice, withPassword("", "a", "hunter2"))
	if err != nil {
		t.Fatal(err)
	}
	for _, guess := range []string{"wrong", "wrong"} { // the second one is right
		lines := changes(t, a)
		if st, err = set(t, a, a.mail, "Bob", withPassword(st.Tag, "a", guess)); err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(st.Changed) != "[secrets.password]" || st.Who != "Bob" || changes(t, a) != lines+1 {
			t.Errorf("changed = %v by %s, %d lines more, want the same for each guess", st.Changed, st.Who, changes(t, a)-lines)
		}
	}
}

// The first save of all lands, its answer is lost, and the app starts anew.
func TestSet_firstOfAll(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	backup := filepath.Join(t.TempDir(), "b.db")
	if err := a.db.Backup(t.Context(), backup); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(a.all.Names()); got != "[mail address]" {
		t.Errorf("Names() = %s", got)
	}
	in := withPassword(get(t, a, a.mail).Tag, "a", "")
	in.Mark = "one"
	if _, err := set(t, a, a.mail, alice, in); err != nil {
		t.Fatal(err)
	}
	a.between(t, func() error { return nil })
	if st, err := set(t, a, a.mail, alice, in); err != nil || !st.Repeated {
		t.Errorf("after a start Set() = %v, %v, want it known", st.Repeated, err)
	}
	other := in
	other.Mark = "two"
	if _, err := set(t, a, a.mail, "Bob", other); !errors.Is(err, settings.ErrStale) {
		t.Errorf("a second first save: error = %v, want %v", err, settings.ErrStale)
	}
	a.between(t, func() error {
		return sqlitestore.Restore(t.Context(), a.c, sqlitestore.Restoring{File: "app", Backup: backup})
	})
	if _, err := set(t, a, a.mail, alice, in); !errors.Is(err, settings.ErrStale) {
		t.Errorf("after a restore of what was before: error = %v, want %v", err, settings.ErrStale)
	}
}

// A person types a header that holds a secret into the wrong place.
func TestSet_secretInTheOpen(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	in := withPassword("", "a", "")
	in.Value.Headers = map[string]string{"Authorization": "Bearer x"}
	want := func(what string, err error, path string) {
		t.Helper()
		if bad, _ := errors.AsType[errcode.FieldErrors](err); len(bad) != 1 || bad[0] != (errcode.Field{Path: path, Code: settings.FieldOpenSecret}) {
			t.Errorf("%s error = %v, %v, want it at %s", what, err, bad, path)
		}
	}
	_, err := set(t, a, a.mail, alice, in)
	want("Set()", err, "headers[Authorization]")
	want("Try()", a.db.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, _, err := a.mail.Try(ctx, tx, in)
		return err
	}), "headers[Authorization]")
	if _, err := set(t, a, a.mail, alice, withPassword("", "a", "")); err != nil {
		t.Fatal(err)
	}
	out, err := a.all.Export(t.Context(), a.db, nil)
	if err != nil {
		t.Fatal(err)
	}
	want("Import()", a.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := a.all.Import(ctx, tx, alice, bytes.Replace(out, []byte(`"X-App"`), []byte(`"Authorization"`), 1), nil)
		return err
	}), "mail.headers[Authorization]")
	// An older version took it. It keeps nobody from saving something else.
	stored(t, a, `{"host":"a","headers":{"Authorization":"Bearer x"}}`)
	old := get(t, a, a.mail)
	old.Value.Headers["Cookie"] = "y"
	_, err = set(t, a, a.mail, alice, settings.Input[mail]{Tag: old.Tag, Value: old.Value})
	want("a second one beside an old one: Set()", err, "headers[Cookie]")
	delete(old.Value.Headers, "Cookie")
	old.Value.From = "x"
	if _, err := set(t, a, a.mail, alice, settings.Input[mail]{Tag: old.Tag, Value: old.Value}); err != nil || len(old.Invalid) != 1 {
		t.Errorf("beside an old one: error = %v, invalid = %v", err, old.Invalid)
	}
}

// An update has made a rule stricter, and a field has another type now. The file of this
// very machine comes back all the same, and one with a new fault does not.
func TestImport_whatWasWrongBefore(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	stored(t, a, `{"host":"a","port":0,"from":7}`)
	out, err := a.all.Export(t.Context(), a.db, nil)
	if err != nil {
		t.Fatal(err)
	}
	in := func(b []byte) error {
		return a.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := a.all.Import(ctx, tx, alice, b, nil)
			return err
		})
	}
	for name, change := range map[string][2]string{"another wrong port": {`"port": 0`, `"port": 70000`}, "another type elsewhere": {`"host": "a"`, `"host": 5`}} {
		b := bytes.Replace(out, []byte(change[0]), []byte(change[1]), 1)
		if bytes.Equal(b, out) {
			t.Fatalf("%s: nothing was changed in %s", name, out)
		}
		if _, is := errors.AsType[errcode.FieldErrors](in(b)); !is {
			t.Errorf("%s: Import() has taken it", name)
		}
	}
	if bytes.Contains(out, []byte(`"from"`)) {
		t.Fatalf("the file has a sender, and nobody can read which: %s", out)
	}
	before := bytes.Replace(out, []byte(`"host": "a"`), []byte(`"from": 7, "host": "a"`), 1) // as the version before has written it
	for name, b := range map[string][]byte{"what was just exported": out, "a file of the version before": before} {
		if err := in(b); err != nil {
			t.Errorf("Import() of %s: %v, %+v", name, err, err)
		}
	}
}

// An update has dropped a section, a field and a secret. They are still in the app's
// file, and nobody knows any more who may see them.
func TestExport_whatTheVersionNoLongerHas(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	stored(t, a, `{"host":"a","relay":"gone field"}`)
	if err := a.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, `
			insert into settings_sections select 'machines', '{"door":"gone section"}', 'x', '', '', who, at, null from settings_sections where name = 'mail';
			insert into settings_secrets values('machines', 'door_key', 1, null, 1), ('mail', 'relay_key', 1, null, 1), ('mail', 'password', 1, null, 1)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	out, err := a.all.Export(t.Context(), a.db, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"gone field", "relay", "machines", "gone section", "door_key"} {
		if strings.Contains(string(out), gone) {
			t.Errorf("Export() gave out %q:\n%s", gone, out)
		}
	}
	for _, there := range []string{`"host": "a"`, `"password"`} {
		if !strings.Contains(string(out), there) {
			t.Errorf("Export() has no %s:\n%s", there, out)
		}
	}
}

// On a new machine nobody knows of a password unless the file says that there was one.
func TestImport_onANewMachine(t *testing.T) {
	from := newApp(t, sealed.NewEphemeral())
	if _, err := set(t, from, from.mail, alice, withPassword("", "a", "hunter2")); err != nil {
		t.Fatal(err)
	}
	if _, err := set(t, from, from.place, alice, settings.Input[address]{Value: address{URL: "https://there"}, Secrets: map[string]settings.SecretChange{"token": settings.Replace(masked.NewSecret("hunter2"))}}); err != nil {
		t.Fatal(err)
	}
	out, err := from.all.Export(t.Context(), from.db, nil)
	if err != nil || strings.Contains(string(out), "hunter2") {
		t.Fatalf("Export() = %s, %v", out, err)
	}
	to := newApp(t, sealed.NewEphemeral())
	for range 2 { // and a second time it is still missing
		var rep settings.Report
		if err := to.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
			rep, err = to.all.Import(ctx, tx, alice, out, nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if _, state := password(t, to); state != settings.Again || fmt.Sprint(rep.Again) != "[mail.password address.token]" {
			t.Errorf("the password is %s, again = %v, want both asked for", state, rep.Again)
		}
		got := get(t, to, to.place)
		if got.Value.URL != "" || got.Offered == nil || got.Offered.URL != "https://there" || !got.At.IsZero() || got.Secrets["token"] != settings.Again {
			t.Errorf("the address = %+v, want nothing saved, an offer, and the token asked for", got)
		}
		if out, err := to.all.Export(t.Context(), to.db, nil); err != nil || strings.Contains(string(out), "https://there") {
			t.Errorf("Export() beside an offer = %s, %v", out, err)
		}
	}
	// Whoever had the page open before the offer has to look again.
	got := get(t, to, to.place)
	if _, err := set(t, to, to.place, alice, settings.Input[address]{Tag: "before", Value: address{URL: "x"}}); !errors.Is(err, settings.ErrStale) {
		t.Errorf("a page from before: error = %v, want %v", err, settings.ErrStale)
	}
	if st, err := set(t, to, to.place, alice, settings.Input[address]{Tag: got.Tag, Value: *got.Offered}); err != nil || st.Offered != nil || st.At.IsZero() {
		t.Errorf("the offer taken = %+v, %v", st, err)
	}
}

// Today nobody has saved what belongs to this installation, and an older state has it.
func TestBack_localThatNobodyHasSavedToday(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	backup := filepath.Join(t.TempDir(), "b.db")
	if err := a.db.Backup(t.Context(), backup); err != nil {
		t.Fatal(err)
	}
	if _, err := set(t, a, a.place, alice, settings.Input[address]{Value: address{URL: "https://then"}, Secrets: map[string]settings.SecretChange{"token": settings.Replace(masked.NewSecret("of then"))}}); err != nil {
		t.Fatal(err)
	}
	a.between(t, func() error {
		return sqlitestore.Restore(t.Context(), a.c, sqlitestore.Restoring{File: "app", Backup: backup})
	})
	if err := a.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error { // as a step of a newer version
		_, err := tx.ExecContext(ctx, "delete from settings_sections; delete from settings_secrets")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	a.between(t, func() error { return sqlitestore.Back(t.Context(), a.c, "") })
	if got := get(t, a, a.place); got.Value.URL != "" || !got.At.IsZero() || got.Secrets["token"] != settings.NotSet {
		t.Errorf("after going back = %+v, want nothing, as today", got)
	}
}

func TestSection_mapOfEntries(t *testing.T) {
	type profile struct {
		Memory int               `json:"memory"`
		Env    map[string]string `json:"env"`
	}
	s := &settings.Section[map[string]profile]{Name: "profiles", Check: func(f settings.Findings, all map[string]profile) {
		for name, p := range all {
			if at := "[" + name + "].memory"; p.Memory == 0 {
				f.Refuse(at, errcode.FieldRequired, at)
			}
		}
	}}
	all, err := settings.New("notes", sealed.NewEphemeral(), nil, s)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{}
	made, err := sqlitestore.Create(t.Context(), sqlitestore.Config{Dir: filepath.Join(t.TempDir(), "live"), Files: []sqlitestore.File{{Name: "app", Parts: []sqlitestore.Part{all.Part()}}}, Logger: slog.New(slog.DiscardHandler)})
	a.use(t, made, err)
	v := map[string]profile{"small": {Memory: 1}, "medium": {Memory: 2}}
	st, err := set(t, a, s, alice, settings.Input[map[string]profile]{Value: v})
	if err != nil || fmt.Sprint(st.Changed) != "[[medium] [small]]" {
		t.Errorf("the first save: changed = %v, %v, want the names", st.Changed, err)
	}
	v["medium"] = profile{Memory: 3, Env: map[string]string{"A.B": "x"}}
	st, err = set(t, a, s, alice, settings.Input[map[string]profile]{Tag: st.Tag, Value: v})
	if err != nil || fmt.Sprint(st.Changed) != "[[medium].env[A.B] [medium].memory]" {
		t.Errorf("changed = %v, %v", st.Changed, err)
	}
	if got := settings.Join("profiles", st.Changed[1]); got != "profiles[medium].memory" || !(errcode.Field{Path: got, Code: errcode.FieldRange}).Valid() {
		t.Errorf("Join() = %q", got)
	}
	v["small"] = profile{}
	_, err = set(t, a, s, alice, settings.Input[map[string]profile]{Tag: st.Tag, Value: v})
	if bad, _ := errors.AsType[errcode.FieldErrors](err); len(bad) != 1 || bad[0].Path != "[small].memory" {
		t.Errorf("a wrong entry: %v, %v", bad, err)
	}
}

func TestSection_fieldOfAnotherType(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	stored(t, a, `{"host":"a","port":"smtp","from":null}`)
	got := get(t, a, a.mail)
	if got.Value.Host != "a" || len(got.Invalid) == 0 || got.Invalid[0] != (errcode.Field{Path: "port", Code: errcode.FieldMalformed}) {
		t.Errorf("value = %+v, invalid = %v", got.Value, got.Invalid)
	}
	backup := filepath.Join(t.TempDir(), "b.db")
	if err := a.db.Backup(t.Context(), backup); err != nil {
		t.Fatal(err)
	}
	a.between(t, func() error {
		return sqlitestore.Restore(t.Context(), a.c, sqlitestore.Restoring{File: "app", Backup: backup})
	})
	if _, err := set(t, a, a.mail, alice, withPassword(get(t, a, a.mail).Tag, "b", "")); err != nil {
		t.Errorf("Set() over it error = %v", err)
	}
}

// level is a word of which a later version knows fewer.
type level string

func (l *level) UnmarshalText(b []byte) error {
	if string(b) != "low" && string(b) != "high" {
		return errors.New("no such level")
	}
	*l = level(b)
	return nil
}

func TestSection_moreFieldsOfAnotherType(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	stored(t, a, `{"host":"a","port":"smtp","retry":{"times":"often","wait":5},"headers":{"A":1,"B":"b"}}`)
	got := get(t, a, a.mail)
	if fmt.Sprint(got.Invalid) != fmt.Sprint(errcode.FieldErrors{{Path: "headers[A]", Code: errcode.FieldMalformed}, {Path: "port", Code: errcode.FieldMalformed}, {Path: "retry.times", Code: errcode.FieldMalformed}}) {
		t.Errorf("invalid = %v, want all three", got.Invalid)
	}
	if v := got.Value; v.Host != "a" || v.Port != 587 || v.Retry != (retry{Times: 3, Wait: 5}) || v.Headers["B"] != "b" {
		t.Errorf("value = %+v, want the defaults in their places and the rest as stored", v)
	}
	change := func(do func(*mail) error, seen ...string) {
		t.Helper()
		if err := a.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
			got, err = a.mail.Change(ctx, tx, alice, do, seen...)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	nothing := func(*mail) error { return nil }
	change(func(m *mail) error { m.Host = "b"; return nil })
	if fmt.Sprint(got.Changed) != "[host]" || len(got.Invalid) != 3 {
		t.Errorf("a switch beside them: changed = %v, invalid = %v, want all three as they were", got.Changed, got.Invalid)
	}
	change(nothing, "port", "retry")
	if fmt.Sprint(got.Changed) != "[port retry.times]" || fmt.Sprint(got.Invalid) != fmt.Sprint(errcode.FieldErrors{{Path: "headers[A]", Code: errcode.FieldMalformed}}) {
		t.Errorf("two that a person has seen: changed = %v, invalid = %v", got.Changed, got.Invalid)
	}
	tag := got.Tag
	if change(nothing, "port", "from"); got.Tag != tag || len(got.Changed) != 0 {
		t.Errorf("nothing is left to settle there: changed = %v", got.Changed)
	}
	// A page shows the section whole, so its save settles the rest.
	st, err := set(t, a, a.mail, alice, settings.Input[mail]{Tag: got.Tag, Value: got.Value})
	if err != nil || fmt.Sprint(st.Changed) != "[headers[A]]" || len(st.Invalid) != 0 {
		t.Errorf("Set() = %v, %v, %v", st.Changed, st.Invalid, err)
	}
}

func TestSection_wordNobodyKnows(t *testing.T) {
	type alerts struct {
		From  level   `json:"from"`
		Who   string  `json:"who"`
		Rooms []level `json:"rooms"`
	}
	s := &settings.Section[alerts]{Name: "mail", Default: func() alerts { return alerts{From: "low"} }}
	if _, err := settings.New("notes", nil, nil, s); err != nil {
		t.Fatal(err)
	}
	a := newApp(t, sealed.NewEphemeral())
	stored(t, a, `{"from":"medium","who":"me","rooms":["high","medium"]}`)
	got := get(t, a, s)
	if got.Value.From != "low" || got.Value.Who != "me" || fmt.Sprint(got.Value.Rooms) != "[high]" || len(got.Invalid) != 2 {
		t.Errorf("value = %+v, invalid = %v, want the rest readable and two named", got.Value, got.Invalid)
	}
}

// openAt is where an error names a secret in the open, or nothing.
func openAt(err error) string {
	bad, _ := errors.AsType[errcode.FieldErrors](err)
	if len(bad) != 1 || bad[0].Code != settings.FieldOpenSecret {
		return ""
	}
	return bad[0].Path
}

// The keys of a map are known only when somebody saves them.
func TestSet_secretAsAKeyOfAMap(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	for _, name := range []string{"password", "old_passwords", "passwd", "passphrase", "pass", "client_secret", "token", "api_key", "X-Api-Key", "privateKey", "credentials", "Authorization", "Cookie"} {
		in := withPassword("", "a", "")
		in.Value.Headers = map[string]string{"X-App": "notes", name: "abc"}
		if _, err := set(t, a, a.mail, alice, in); openAt(err) != "headers["+name+"]" {
			t.Errorf("Set() with %s error = %v, want one that names it", name, err)
		}
	}
}

// What a person calls a profile is no name of a value.
func TestSet_rowNamedLikeASecret(t *testing.T) {
	type job struct {
		Env   map[string]string `json:"env"`
		Hosts []string          `json:"hosts"`
	}
	type jobs struct {
		Profiles map[string]job               `json:"profiles"`
		More     map[string]*job              `json:"more"`
		Envs     map[string]map[string]string `json:"envs"`
		List     []job                        `json:"list"`
	}
	s := &settings.Section[jobs]{Name: "jobs"}
	a := newApp(t, sealed.NewEphemeral())
	if _, err := settings.New("notes", nil, nil, s); err != nil {
		t.Fatal(err)
	}
	ok, open := map[string]string{"GOPROXY": "direct"}, map[string]string{"NPM_TOKEN": "abc"}
	for name, tt := range map[string]struct {
		v    jobs
		path string // of the text in the open, or none
	}{
		"a profile":            {jobs{Profiles: map[string]job{"with-secrets": {Env: ok, Hosts: []string{"a"}}}}, ""},
		"one behind a pointer": {jobs{More: map[string]*job{"rotate-tokens": {Env: ok}}}, ""},
		"a map of maps":        {jobs{Envs: map[string]map[string]string{"with-secrets": ok}}, ""},
		"a token in it":        {jobs{Profiles: map[string]job{"with-secrets": {Env: open}}}, "profiles[with-secrets].env[NPM_TOKEN]"},
		"a token in a list":    {jobs{List: []job{{Env: open}}}, "list[0].env[NPM_TOKEN]"},
		"a token in a map":     {jobs{Envs: map[string]map[string]string{"small": open}}, "envs[small][NPM_TOKEN]"},
	} {
		_, err := set(t, a, s, alice, settings.Input[jobs]{Tag: get(t, a, s).Tag, Value: tt.v})
		if (err == nil) != (tt.path == "") || openAt(err) != tt.path {
			t.Errorf("%s: Set() error = %v at %q, want %q", name, err, openAt(err), tt.path)
		}
	}
	// In a free form a name is always that of a value.
	form := &settings.Section[map[string]any]{Name: "form"}
	if _, err := settings.New("notes", nil, nil, form); err != nil {
		t.Fatal(err)
	}
	if _, err := set(t, a, form, alice, settings.Input[map[string]any]{Value: map[string]any{"credentials": map[string]any{"value": "abc"}}}); err == nil {
		t.Error("Set() took a secret in an object of a free form")
	}
}

func TestRestore_onANewServer(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	if _, err := set(t, a, a.mail, alice, withPassword("", "", "then")); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(t.TempDir(), "b.db")
	if err := a.db.Backup(t.Context(), backup); err != nil {
		t.Fatal(err)
	}
	b := newApp(t, sealed.NewEphemeral())
	b.between(t, func() error {
		return sqlitestore.Restore(t.Context(), b.c, sqlitestore.Restoring{File: "app", Backup: backup})
	})
	if p, state := password(t, b); p != "" || state != settings.Again {
		t.Errorf("the password is %q, %s, want a word that there was one", p, state)
	}
}

func TestGet_nullIsTheDefault(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	stored(t, a, `{"port":null,"retry":null}`)
	if got := get(t, a, a.mail).Value; got.Port != 587 || got.Retry.Times != 3 {
		t.Errorf("value = %+v, want the defaults", got)
	}
}

func TestSecret_ofARenamedSection(t *testing.T) {
	seal := sealed.NewEphemeral()
	a := newApp(t, seal)
	if _, err := set(t, a, a.mail, alice, withPassword("", "a", "hunter2")); err != nil {
		t.Fatal(err)
	}
	a.mail.Name = "post"
	all, err := settings.New("notes", seal, nil, a.mail, a.place)
	if err != nil {
		t.Fatal(err)
	}
	f := &a.c.Files[0]
	f.Parts = []sqlitestore.Part{all.Part(), f.Parts[1]}
	f.Parts[1].Steps = append(slices.Clone(f.Parts[1].Steps), sqlitestore.Step{SQL: "update settings_sections set name = 'post' where name = 'mail'; update settings_secrets set section = 'post' where section = 'mail'"})
	a.between(t, func() error { return nil })
	if p, state := password(t, a); p != "hunter2" || state != settings.Usable {
		t.Errorf("the password is %q, %s", p, state)
	}
	if err := a.db.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, _, err := a.mail.Secret(ctx, tx, "pasword")
		return err
	}); err == nil {
		t.Error("Secret() knows a secret nobody has named")
	}
}

func TestSet_tellsTheKind(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	told := make(chan string, 9)
	defer a.db.OnSaved(func(all []sqlitestore.Change) {
		for _, c := range all {
			told <- c.Kind
		}
	})()
	if _, err := set(t, a, a.mail, alice, withPassword("", "a", "")); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-told:
		if got != "settings.mail" {
			t.Errorf("told %q", got)
		}
	case <-time.After(10 * time.Second):
		t.Error("nobody was told")
	}
}

func TestExport_largeRowsAndBytes(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	const row = `[map[at:9007199254740993 f:1.5 id:[0 255]]]`
	f := &a.c.Files[0]
	f.Parts[1].Steps = append(slices.Clone(f.Parts[1].Steps), sqlitestore.Step{SQL: "create table odd(id blob primary key, at int, f real) strict, without rowid; insert into odd values(x'00ff', 9007199254740993, 1.5); create table scan(x int) strict"})
	f.Parts[1].NoBackup = []string{"scan"}
	a.between(t, func() error { return nil })
	if _, err := a.all.Export(t.Context(), a.db, map[string]settings.GiveRows{"scan": nil}); err == nil {
		t.Error("Export() gave out a table that stays out of a backup")
	}
	out, err := a.all.Export(t.Context(), a.db, map[string]settings.GiveRows{"odd": nil})
	if err != nil {
		t.Fatal(err)
	}
	var got string
	take := map[string]settings.TakeRows{"odd": func(_ context.Context, _ *sqlitestore.Tx, r []map[string]any) error { got = fmt.Sprint(r); return nil }}
	in := func(b []byte) error {
		return a.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := a.all.Import(ctx, tx, alice, b, take)
			return err
		})
	}
	if err := in(out); err != nil || got != row {
		t.Errorf("rows = %s, %v, want %s", got, err, row)
	}
	for name, b := range map[string][]byte{
		"a number that does not fit": bytes.Replace(out, []byte("9007199254740993"), []byte("9223372036854775808"), 1),
		"something behind its end":   append(slices.Clone(out), "{}"...),
	} {
		if err := in(b); !errors.Is(err, settings.ErrOtherForm) {
			t.Errorf("%s: error = %v, want %v", name, err, settings.ErrOtherForm)
		}
	}
}

func TestNew_refuses(t *testing.T) {
	type open struct {
		Token string `json:"api_token"`
	}
	type deep struct {
		List []struct {
			Key masked.Secret `json:"key"`
		} `json:"list"`
	}
	seal := sealed.NewEphemeral()
	for name, s := range map[string]settings.Definition{
		"a secret in the open": &settings.Section[open]{Name: "a"},
		"a secret in a list":   &settings.Section[deep]{Name: "a"},
		"a secret that may be missing": &settings.Section[struct {
			P *string `json:"password"`
		}]{Name: "a"},
		"a field left out when empty": &settings.Section[struct {
			On bool `json:"on,omitempty"`
		}]{Name: "a"},
		"a number kept as a text": &settings.Section[struct {
			Port int `json:"port,string"`
		}]{Name: "a"},
		"a name with a space":           &settings.Section[mail]{Name: "a b", Default: defaultMail},
		"a text":                        &settings.Section[string]{Name: "a"},
		"a secret nobody says what for": &settings.Section[mail]{Name: "a", Default: defaultMail, Secrets: []settings.Secret{{Name: "p"}}},
		"a list of passwords": &settings.Section[struct {
			L []string `json:"old_passwords"`
		}]{Name: "a"},
		"a secret for a field further in": &settings.Section[struct {
			server `json:"server"`
		}]{Name: "a", Secrets: []settings.Secret{{Name: "p", For: []string{"host"}}}},
		"a secret for nothing":        &settings.Section[mail]{Name: "a", Default: defaultMail, Secrets: []settings.Secret{{Name: "p", For: []string{"nobody"}}}},
		"a default that is not right": &settings.Section[mail]{Name: "a", Check: checkMail},
	} {
		if _, err := settings.New("notes", seal, nil, s); !errors.Is(err, settings.ErrConfig) {
			t.Errorf("New() with %s: error = %v, want %v", name, err, settings.ErrConfig)
		}
	}
	one := &settings.Section[mail]{Name: "a", Default: defaultMail}
	if _, err := settings.New("notes", seal, nil, one, &settings.Section[mail]{Name: "a", Default: defaultMail}); err == nil {
		t.Error("New() took two sections of one name")
	}
}

func TestRestore_whatStays(t *testing.T) {
	for _, tt := range []struct {
		name, hostToday, wantPass string
		want                      settings.SecretState
	}{
		{"the same host", "old", "today", settings.Usable},
		{"another host", "new", "", settings.Again},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := newApp(t, sealed.NewEphemeral())
			st, err := set(t, a, a.mail, alice, withPassword("", "old", "then"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := set(t, a, a.place, alice, settings.Input[address]{Value: address{URL: "https://old"}}); err != nil {
				t.Fatal(err)
			}
			backup := filepath.Join(t.TempDir(), "b.db")
			if err := a.db.Backup(t.Context(), backup); err != nil {
				t.Fatal(err)
			}
			if _, err := set(t, a, a.mail, alice, withPassword(st.Tag, tt.hostToday, "today")); err != nil {
				t.Fatal(err)
			}
			place, err := set(t, a, a.place, alice, settings.Input[address]{Tag: get(t, a, a.place).Tag, Value: address{URL: "https://today"}})
			if err != nil {
				t.Fatal(err)
			}
			a.between(t, func() error {
				return sqlitestore.Restore(t.Context(), a.c, sqlitestore.Restoring{File: "app", Backup: backup})
			})
			got := get(t, a, a.mail)
			if got.Value.Host != "old" || got.Tag == st.Tag {
				t.Errorf("host = %q with the tag of before %v, want old and a new one", got.Value.Host, got.Tag == st.Tag)
			}
			if p, state := password(t, a); p != tt.wantPass || state != tt.want {
				t.Errorf("the password is %q, %s, want %q, %s", p, state, tt.wantPass, tt.want)
			}
			got2 := get(t, a, a.place)
			if got2.Value.URL != "https://today" || got2.Tag == place.Tag || got2.Offered == nil || got2.Offered.URL != "https://old" {
				t.Errorf("the address is %+v, want today's with a new tag, and that of the backup offered", got2)
			}
			// A page from before the restore cannot save over it.
			if _, err := set(t, a, a.place, alice, settings.Input[address]{Tag: place.Tag, Value: address{URL: "x"}}); !errors.Is(err, settings.ErrStale) {
				t.Errorf("an old page: error = %v, want %v", err, settings.ErrStale)
			}
			// An owner looks at both and stays with today's.
			if st, err := set(t, a, a.place, alice, settings.Input[address]{Tag: got2.Tag, Value: got2.Value}); err != nil || st.Offered != nil || len(st.Changed) != 0 {
				t.Errorf("after the offer was turned down: %+v, %v", st, err)
			}
		})
	}
}

func TestRestore_withoutToday(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	if _, err := set(t, a, a.mail, alice, withPassword("", "old", "then")); err != nil {
		t.Fatal(err)
	}
	if _, err := set(t, a, a.place, alice, settings.Input[address]{Value: address{URL: "https://old"}}); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(t.TempDir(), "b.db")
	if err := a.db.Backup(t.Context(), backup); err != nil {
		t.Fatal(err)
	}
	a.between(t, func() error {
		return errors.Join(os.Remove(filepath.Join(a.c.Dir, "app.db")), sqlitestore.Restore(t.Context(), a.c, sqlitestore.Restoring{File: "app", Backup: backup}))
	})
	if got := get(t, a, a.mail); got.Value.Host != "old" || got.Secrets["password"] != settings.Again {
		t.Errorf("mail = %+v", got)
	}
	got := get(t, a, a.place)
	if got.Value.URL != "" || got.Offered == nil || got.Offered.URL != "https://old" {
		t.Errorf("the address is %+v, want none, and that of the backup offered", got)
	}
	if st, err := set(t, a, a.place, alice, settings.Input[address]{Tag: got.Tag, Value: *got.Offered}); err != nil || st.Value.URL != "https://old" || st.Offered != nil {
		t.Errorf("after an owner has taken it: %+v, %v", st, err)
	}
}

func TestSecret_lostKey(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	st, err := set(t, a, a.mail, alice, withPassword("", "a", "hunter2"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := settings.New("notes", sealed.NewEphemeral(), nil, a.mail, a.place); err != nil { // as after a start with a new key
		t.Fatal(err)
	}
	if got := get(t, a, a.mail).Secrets["password"]; got != settings.Again {
		t.Errorf("the password is %s, want %s", got, settings.Again)
	}
	if _, err := set(t, a, a.mail, alice, withPassword(st.Tag, "a", "hunter2")); err != nil {
		t.Fatal(err)
	}
	if p, _ := password(t, a); p != "hunter2" {
		t.Errorf("given again it is %q", p)
	}
}

// The file with the settings has nothing sealed yet, and another file of the store shows that the
// key is that of another installation. What a person types now would not open with the right one.
func TestSet_aSecretUnderTheWrongKey(t *testing.T) {
	theirs := sealed.New([32]byte{2})
	a := newApp(t, theirs)
	part := sqlitestore.Part{Name: "doors", Steps: []sqlitestore.Step{{SQL: "create table doors(code text) strict"}}, Secret: []string{"doors.code"}, Sealed: []string{"doors.code"}}
	a.c.Dir = filepath.Join(t.TempDir(), "live")
	a.c.Files = append(a.c.Files, sqlitestore.File{Name: "doors", Parts: []sqlitestore.Part{part}})
	both, err := sqlitestore.Create(t.Context(), a.c)
	a.use(t, both, err)
	doors, err := both.DB("doors")
	if err != nil {
		t.Fatal(err)
	}
	if err := doors.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "insert into doors values('sealed')")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := both.CheckKey(t.Context(), sealed.New([32]byte{1})); err != nil {
		t.Fatal(err)
	}
	if k, err := both.CheckKey(t.Context(), theirs); err != nil || !k.Foreign {
		t.Fatalf("CheckKey() = %+v, %v, want a foreign one", k, err)
	}

	_, err = set(t, a, a.mail, alice, withPassword("", "a", "hunter2"))
	if !errors.Is(err, sqlitestore.ErrWrongKey) || !errors.Is(err, sealed.ErrNoKey) {
		t.Errorf("Set() error = %v, want %v", err, sqlitestore.ErrWrongKey)
	}
	if st := get(t, a, a.mail); !st.At.IsZero() || st.Secrets["password"] != settings.NotSet {
		t.Errorf("after the refusal the section is %+v, want that nothing was saved", st)
	}
	st, err := set(t, a, a.mail, alice, withPassword("", "a", ""))
	if err != nil {
		t.Errorf("Set() without a secret error = %v", err)
	}
	if err := both.NewKey(t.Context(), theirs); err != nil {
		t.Fatal(err)
	}
	if _, err := set(t, a, a.mail, alice, withPassword(st.Tag, "a", "hunter2")); err != nil {
		t.Errorf("Set() after a person goes on with this key error = %v", err)
	}
	if p, _ := password(t, a); p != "hunter2" {
		t.Errorf("the password is %q", p)
	}
}

func TestExport_andImport(t *testing.T) {
	seal := sealed.NewEphemeral()
	a := newApp(t, seal)
	st, err := set(t, a, a.mail, alice, withPassword("", "old", "then"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := set(t, a, a.place, alice, settings.Input[address]{Value: address{URL: "https://old"}}); err != nil {
		t.Fatal(err)
	}
	if err := a.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		text, err := settings.Seal(seal, "connections", "git", 7, masked.NewSecret("privatetoken"))
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "insert into connections values('git', 'https://git', 7, ?)", text)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	out, err := a.all.Export(t.Context(), a.db, map[string]settings.GiveRows{"connections": nil})
	if err != nil {
		t.Fatalf("Export() error = %v", err)
	}
	if strings.Contains(string(out), "token") || !strings.Contains(string(out), "https://git") {
		t.Errorf("the file is\n%s", out)
	}
	for _, name := range []string{"settings_secrets", "Connections", "seen", "nobody"} {
		if _, err := a.all.Export(t.Context(), a.db, map[string]settings.GiveRows{name: nil}); err == nil {
			t.Errorf("Export() gave out %q", name)
		}
	}

	if _, err := set(t, a, a.mail, alice, withPassword(st.Tag, "new", "today")); err != nil {
		t.Fatal(err)
	}
	if _, err := set(t, a, a.place, alice, settings.Input[address]{Tag: get(t, a, a.place).Tag, Value: address{URL: "https://today"}}); err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	take := map[string]settings.TakeRows{"connections": func(_ context.Context, _ *sqlitestore.Tx, r []map[string]any) error { rows = r; return nil }}
	in := func(b []byte) (rep settings.Report, err error) {
		err = a.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
			rep, err = a.all.Import(ctx, tx, alice, b, take)
			return err
		})
		return rep, err
	}
	rep, err := in(bytes.Replace(out, []byte(`"host"`), []byte(`"strange": 1, "host"`), 1))
	if err != nil {
		t.Fatalf("Import() error = %v", err)
	}
	if fmt.Sprint(rep) != "{[mail] [address] map[mail:[host secrets.password]] map[mail:1] [mail.password]}" {
		t.Errorf("report = %v", rep)
	}
	if _, state := password(t, a); state != settings.Again {
		t.Errorf("the password for another address is %s, want %s", state, settings.Again)
	}
	// Given again for the same address, it stays with the next import.
	if _, err := set(t, a, a.mail, alice, withPassword(get(t, a, a.mail).Tag, "old", "once more")); err != nil {
		t.Fatal(err)
	}
	rep, err = in(bytes.Replace(out, []byte(`"sections": {`), []byte(`"sections": {"nobody": {},`), 1))
	if p, state := password(t, a); err != nil || p != "once more" || state != settings.Usable || rep.Unknown[""] != 1 || len(rep.Again) != 0 {
		t.Errorf("the password is %q, %s; report %v, %v", p, state, rep, err)
	}
	if got := get(t, a, a.mail); got.Value.Host != "old" {
		t.Errorf("mail = %+v", got)
	}
	if got := get(t, a, a.place); got.Value.URL != "https://today" || got.Offered == nil || got.Offered.URL != "https://old" {
		t.Errorf("the address is %+v, want today's, and that of the file offered", got)
	}
	if fmt.Sprint(rows) != "[map[binding:7 id:git url:https://git]]" {
		t.Errorf("rows = %v", rows)
	}

	before := get(t, a, a.mail).Tag
	for name, tt := range map[string]struct {
		b    []byte
		want error
	}{
		"another app":     {bytes.Replace(out, []byte(`"app": "notes"`), []byte(`"app": "films"`), 1), settings.ErrOtherForm},
		"another version": {bytes.Replace(out, []byte(`"app": "1 `), []byte(`"app": "1 0`), 1), settings.ErrOtherForm},
		"no such file":    {[]byte(`{"a":1}`), settings.ErrOtherForm},
		"no JSON":         {[]byte("x"), settings.ErrOtherForm},
	} {
		if _, err := in(tt.b); !errors.Is(err, tt.want) {
			t.Errorf("%s: error = %v, want %v", name, err, tt.want)
		}
	}
	_, err = in(bytes.Replace(out, []byte(`"port": 587`), []byte(`"port": 0`), 1))
	bad, ok := errors.AsType[errcode.FieldErrors](err)
	if !ok || len(bad) != 1 || bad[0].Path != "mail.port" || !bad[0].Valid() || bad[0].Range == nil || *bad[0].Range.Max != 65535 {
		t.Errorf("a wrong port: error = %v, %v", err, bad)
	}
	take["connections"] = func(context.Context, *sqlitestore.Tx, []map[string]any) error { return os.ErrInvalid }
	if _, err := in(bytes.Replace(out, []byte(`"port": 587`), []byte(`"port": 588`), 1)); !errors.Is(err, os.ErrInvalid) {
		t.Errorf("the app refuses the rows: error = %v, want %v", err, os.ErrInvalid)
	}
	if get(t, a, a.mail).Tag != before {
		t.Error("a refused file has changed something")
	}
	if p, state := password(t, a); p != "once more" || state != settings.Usable {
		t.Errorf("after a refused file the password is %q, %s", p, state)
	}
}

// The mail server of today has no password. That of then was given to another one.
func TestBack_localKeepsTheSecretsOfToday(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	token := func() (text masked.Secret, state settings.SecretState) {
		t.Helper()
		if err := a.db.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
			text, state, err = a.place.Secret(ctx, tx, "token")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return text, state
	}
	backup := filepath.Join(t.TempDir(), "b.db")
	if err := a.db.Backup(t.Context(), backup); err != nil {
		t.Fatal(err)
	}
	if _, err := set(t, a, a.place, alice, settings.Input[address]{Value: address{URL: "https://then"}, Secrets: map[string]settings.SecretChange{"token": settings.Replace(masked.NewSecret("of then"))}}); err != nil {
		t.Fatal(err)
	}
	a.between(t, func() error {
		return sqlitestore.Restore(t.Context(), a.c, sqlitestore.Restoring{File: "app", Backup: backup})
	})
	if _, err := set(t, a, a.place, alice, settings.Input[address]{Tag: get(t, a, a.place).Tag, Value: address{URL: "https://today"}, Secrets: map[string]settings.SecretChange{"token": settings.Clear()}}); err != nil {
		t.Fatal(err)
	}
	a.between(t, func() error { return sqlitestore.Back(t.Context(), a.c, "") })
	if got := get(t, a, a.place).Value.URL; got != "https://today" {
		t.Errorf("the address is %q, want today's", got)
	}
	if text, state := token(); state != settings.NotSet {
		t.Errorf("the token is %q, %s, want none, as today", text.Reveal(), state)
	}
}

// The answer to a save is lost, and then an earlier copy comes back. The rows beside the
// section are gone with it, so the page must not hear that it was saved.
func TestSet_repeatedAfterARestore(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	loaded, err := set(t, a, a.place, alice, settings.Input[address]{Value: address{URL: "https://here"}})
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(t.TempDir(), "b.db")
	if err := a.db.Backup(t.Context(), backup); err != nil {
		t.Fatal(err)
	}
	in := settings.Input[address]{Tag: loaded.Tag, Mark: "one", Value: loaded.Value}
	if _, err := set(t, a, a.place, alice, in); err != nil {
		t.Fatal(err)
	}
	a.between(t, func() error {
		return sqlitestore.Restore(t.Context(), a.c, sqlitestore.Restoring{File: "app", Backup: backup})
	})
	if st, err := set(t, a, a.place, alice, in); !errors.Is(err, settings.ErrStale) || st.Repeated {
		t.Errorf("after the restore Set() = %v, %v, want %v", st.Repeated, err, settings.ErrStale)
	}
	in.Tag, in.Mark = get(t, a, a.place).Tag, "two"
	if _, err := set(t, a, a.place, alice, in); err != nil {
		t.Fatal(err)
	}
	a.between(t, func() error { return sqlitestore.Back(t.Context(), a.c, "") })
	if st, err := set(t, a, a.place, alice, in); !errors.Is(err, settings.ErrStale) || st.Repeated {
		t.Errorf("after going back Set() = %v, %v, want %v", st.Repeated, err, settings.ErrStale)
	}
}

// The field the secret was given for is gone today, and the secret with it.
func TestBack_localOfAMap(t *testing.T) {
	relay := &settings.Section[map[string]any]{Name: "relay", Local: true, Secrets: []settings.Secret{{Name: "key", For: []string{"host"}}}}
	all, err := settings.New("notes", sealed.NewEphemeral(), nil, relay)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{all: all, c: sqlitestore.Config{Dir: filepath.Join(t.TempDir(), "live"), Version: "1", Logger: slog.New(slog.DiscardHandler), Files: []sqlitestore.File{{Name: "app", Parts: []sqlitestore.Part{all.Part()}}}}}
	store, err := sqlitestore.Create(t.Context(), a.c)
	a.use(t, store, err)
	backup := filepath.Join(t.TempDir(), "b.db")
	if err := a.db.Backup(t.Context(), backup); err != nil {
		t.Fatal(err)
	}
	if _, err := set(t, a, relay, alice, settings.Input[map[string]any]{Value: map[string]any{"host": "then"}, Secrets: map[string]settings.SecretChange{"key": settings.Replace(masked.NewSecret("of then"))}}); err != nil {
		t.Fatal(err)
	}
	a.between(t, func() error {
		return sqlitestore.Restore(t.Context(), a.c, sqlitestore.Restoring{File: "app", Backup: backup})
	})
	if _, err := set(t, a, relay, alice, settings.Input[map[string]any]{Tag: get(t, a, relay).Tag, Value: map[string]any{}, Secrets: map[string]settings.SecretChange{"key": settings.Clear()}}); err != nil {
		t.Fatal(err)
	}
	a.between(t, func() error { return sqlitestore.Back(t.Context(), a.c, "") })
	if got := get(t, a, relay); len(got.Value) != 0 || got.Secrets["key"] != settings.NotSet {
		t.Errorf("after going back = %v, %s, want today's: nothing", got.Value, got.Secrets["key"])
	}
}

// A field this version does not know can hold a secret, and what is offered goes
// into every backup.
func TestImport_offersOnlyWhatIsKnown(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	if _, err := set(t, a, a.place, alice, settings.Input[address]{Value: address{URL: "https://then"}}); err != nil {
		t.Fatal(err)
	}
	out, err := a.all.Export(t.Context(), a.db, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := set(t, a, a.place, alice, settings.Input[address]{Tag: get(t, a, a.place).Tag, Value: address{URL: "https://today"}}); err != nil {
		t.Fatal(err)
	}
	told := make(chan string, 9)
	defer a.db.OnSaved(func(all []sqlitestore.Change) {
		for _, c := range all {
			told <- c.Kind
		}
	})()
	var offered string
	if err := a.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		if _, err := a.all.Import(ctx, tx, alice, bytes.Replace(out, []byte(`"url"`), []byte(`"api_key": "in the open", "url"`), 1), nil); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, "select offered from settings_sections where name = 'address'").Scan(&offered)
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case kind := <-told:
		if kind != "settings.address" {
			t.Errorf("told %q, want the section", kind)
		}
	case <-time.After(10 * time.Second):
		t.Error("no open page hears of the offer")
	}
	if offered != `{"url":"https://then"}` {
		t.Errorf("offered is %s", offered)
	}
}

func TestImport_namesAreExact(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	if _, err := set(t, a, a.mail, alice, withPassword("", "then", "of then")); err != nil {
		t.Fatal(err)
	}
	out, err := a.all.Export(t.Context(), a.db, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ is, written string }{{`"sections"`, `"Sections"`}, {`"app"`, `"APP"`}, {`"steps"`, `"note": 1, "steps"`}, {`"app"`, `"app": "other", "app"`}} {
		b := bytes.Replace(out, []byte(tt.is), []byte(tt.written), 1)
		err := a.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := a.all.Import(ctx, tx, alice, b, nil)
			return err
		})
		if !errors.Is(err, settings.ErrOtherForm) || !strings.Contains(err.Error(), "none of these: app, secrets, sections, settings_file, steps, tables, version") && !strings.Contains(err.Error(), "twice") {
			t.Errorf("Import() of a file with %s error = %v, want %v with the right names", tt.written, err, settings.ErrOtherForm)
		}
	}
}

// Also inside a list, where a field that is misspelt was read all the same.
func TestImport_namesInAListAreExact(t *testing.T) {
	type server struct {
		Host string `json:"host"`
	}
	list := &settings.Section[struct {
		Servers []server `json:"servers"`
	}]{Name: "servers"}
	all, err := settings.New("notes", sealed.NewEphemeral(), nil, list)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{all: all, c: sqlitestore.Config{Dir: filepath.Join(t.TempDir(), "live"), Version: "1", Logger: slog.New(slog.DiscardHandler), Files: []sqlitestore.File{{Name: "app", Parts: []sqlitestore.Part{all.Part()}}}}}
	store, err := sqlitestore.Create(t.Context(), a.c)
	a.use(t, store, err)
	out, err := all.Export(t.Context(), a.db, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ field, want string }{{"host", "[{mail}]"}, {"HOST", "[{}]"}} {
		b := bytes.Replace(out, []byte(`"sections": {}`), []byte(`"sections": {"servers": {"servers": [{"`+tt.field+`": "mail"}]}}`), 1)
		if err := a.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := all.Import(ctx, tx, alice, b, nil)
			return err
		}); err != nil {
			t.Fatalf("%s: Import() error = %v", tt.field, err)
		}
		if got := fmt.Sprint(get(t, a, list).Value.Servers); got != tt.want {
			t.Errorf("%s: the servers are %s, want %s", tt.field, got, tt.want)
		}
	}
}

// The table has the number of a site, which says nothing on another machine.
func TestExport_rowsAsTheAppGivesThem(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	export := func(row map[string]any) ([]byte, error) {
		return a.all.Export(t.Context(), a.db, map[string]settings.GiveRows{"connections": func(context.Context, *sqlitestore.Tx) ([]map[string]any, error) {
			return []map[string]any{row}, nil
		}})
	}
	row := map[string]any{"id": "home", "site": "https://git", "owners": []string{"me", "us"}, "ports": []any{int64(1), 2.5, 1.0, 1e19}, "icon": []byte{0xff}, "secret": true, "note": nil}
	out, err := export(row)
	if err != nil {
		t.Fatal(err)
	}
	var got []map[string]any
	take := map[string]settings.TakeRows{"connections": func(_ context.Context, _ *sqlitestore.Tx, rows []map[string]any) error { got = rows; return nil }}
	if err := a.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := a.all.Import(ctx, tx, alice, out, take)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"id": "home", "site": "https://git", "owners": []any{"me", "us"}, "ports": []any{int64(1), 2.5, 1.0, 1e19}, "icon": []byte{0xff}, "secret": true, "note": nil}
	if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Errorf("Import() hands over %v, want %v", got, want)
	}
	for name, bad := range map[string]map[string]any{
		"a secret column":     {"id": "home", "token": "sentinel"},
		"a row inside a row":  {"id": map[string]any{"a": 1}},
		"one inside a list":   {"id": []any{map[string]any{"a": 1}}},
		"a time of the clock": {"id": time.Now()},
		"no number":           {"id": math.NaN()},
		"more than comes in":  {"id": strings.Repeat("x", 16<<20)},
	} {
		if out, err := export(bad); !errors.Is(err, settings.ErrConfig) {
			t.Errorf("%s: Export() = %s, %v, want %v", name, out, err, settings.ErrConfig)
		}
	}
	broken := errors.New("the app's own")
	if _, err := a.all.Export(t.Context(), a.db, map[string]settings.GiveRows{"connections": func(context.Context, *sqlitestore.Tx) ([]map[string]any, error) { return nil, broken }}); !errors.Is(err, broken) {
		t.Errorf("Export() error = %v, want %v", err, broken)
	}
}

func TestImport_bytesHaveTheirName(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	if err := a.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "insert into connections values('git', 'https://git', 7, null)")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	out, err := a.all.Export(t.Context(), a.db, map[string]settings.GiveRows{"connections": nil})
	if err != nil || !bytes.Contains(out, []byte(`"https://git"`)) {
		t.Fatalf("Export() = %s, %v", out, err)
	}
	for _, value := range []string{`{"base65:": "eA=="}`, `{"base64:": 5}`} {
		b := bytes.Replace(out, []byte(`"https://git"`), []byte(value), 1)
		take := map[string]settings.TakeRows{"connections": func(context.Context, *sqlitestore.Tx, []map[string]any) error { t.Error("the app got it"); return nil }}
		if err := a.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := a.all.Import(ctx, tx, alice, b, take)
			return err
		}); !errors.Is(err, settings.ErrOtherForm) {
			t.Errorf("Import() of %s error = %v, want %v", value, err, settings.ErrOtherForm)
		}
	}
}

// Somebody may move the settings, and not see or save the ones of this installation.
func TestSettings_without(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	if _, err := set(t, a, a.mail, alice, withPassword("", "then", "of then")); err != nil {
		t.Fatal(err)
	}
	if _, err := set(t, a, a.place, alice, settings.Input[address]{Value: address{URL: "https://then"}}); err != nil {
		t.Fatal(err)
	}
	whole, err := a.all.Export(t.Context(), a.db, nil)
	if err != nil {
		t.Fatal(err)
	}
	less := a.all.Without("address")
	part, err := less.Export(t.Context(), a.db, nil)
	if err != nil || strings.Contains(string(part), "address") || strings.Contains(string(part), "https://then") || !strings.Contains(string(part), `"host": "then"`) {
		t.Errorf("Export() = %s, %v, want the mail alone", part, err)
	}
	if _, err := set(t, a, a.mail, alice, withPassword(get(t, a, a.mail).Tag, "today", "of today")); err != nil {
		t.Fatal(err)
	}
	if _, err := set(t, a, a.place, alice, settings.Input[address]{Tag: get(t, a, a.place).Tag, Value: address{URL: "https://today"}}); err != nil {
		t.Fatal(err)
	}
	var rep settings.Report
	in := func(s *settings.Settings, b []byte) error {
		return a.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
			rep, err = s.Import(ctx, tx, alice, b, nil)
			return err
		})
	}
	if err := in(less, whole); err != nil || fmt.Sprint(rep.Sections, rep.Kept) != "[mail] [address]" || len(rep.Unknown) != 0 {
		t.Errorf("Import() = %+v, %v, want the mail taken and the address kept", rep, err)
	}
	if got := get(t, a, a.place); got.Value.URL != "https://today" || got.Offered != nil {
		t.Errorf("address = %+v, offered %+v, want today's and no offer", got.Value, got.Offered)
	}
	if got := get(t, a, a.mail); got.Value.Host != "then" {
		t.Errorf("mail = %+v, want that of the file", got.Value)
	}
	if err := in(less, part); err != nil || len(rep.Kept) != 0 {
		t.Errorf("Import() of a file without it = %+v, %v, want nothing kept", rep, err)
	}

	wrong := a.all.Without("addresses")
	if _, err := wrong.Export(t.Context(), a.db, nil); !errors.Is(err, settings.ErrConfig) {
		t.Errorf("Export() without a section that is none: error = %v, want %v", err, settings.ErrConfig)
	}
	if err := in(wrong, whole); !errors.Is(err, settings.ErrConfig) {
		t.Errorf("Import() without a section that is none: error = %v, want %v", err, settings.ErrConfig)
	}
	if got := fmt.Sprint(less.Names(), less.Without("mail").Names()); got != "[mail address] [mail address]" {
		t.Errorf("Names() = %s, want all of them", got)
	}
}

func TestBack_secretsOfBothSides(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	st, err := set(t, a, a.mail, alice, withPassword("", "old", "then"))
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(t.TempDir(), "b.db")
	if err := a.db.Backup(t.Context(), backup); err != nil {
		t.Fatal(err)
	}
	a.between(t, func() error {
		return sqlitestore.Restore(t.Context(), a.c, sqlitestore.Restoring{File: "app", Backup: backup})
	})
	// Another host with another password, and then back to before the restore.
	if _, err := set(t, a, a.mail, alice, withPassword(get(t, a, a.mail).Tag, "new", "today")); err != nil {
		t.Fatal(err)
	}
	if _, err := set(t, a, a.place, alice, settings.Input[address]{Value: address{URL: "https://today"}}); err != nil {
		t.Fatal(err)
	}
	a.between(t, func() error { return sqlitestore.Back(t.Context(), a.c, "") })
	if got := get(t, a, a.place); got.Value.URL != "https://today" || got.Offered != nil {
		t.Errorf("the address is %+v, want today's", got)
	}
	if p, state := password(t, a); p != "then" || state != settings.Usable || get(t, a, a.mail).Value.Host != "old" {
		t.Errorf("the password is %q, %s, want the one of the old host", p, state)
	}
	if get(t, a, a.mail).Tag == st.Tag {
		t.Error("the tag is one from before")
	}
}

func TestChanges_theNewestStay(t *testing.T) {
	a := newApp(t, sealed.NewEphemeral())
	if err := a.db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		for i := range 1010 {
			if _, err := a.mail.Change(ctx, tx, alice, func(m *mail) error { m.From = fmt.Sprint(i); return nil }); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.db.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		first, err := a.all.Changes(ctx, tx, 0, 2000)
		if err != nil {
			return err
		}
		next, err := a.all.Changes(ctx, tx, first[9].ID, 5)
		if len(first) != 1000 || first[0].ID != 1010 || len(next) != 5 || next[0].ID != first[10].ID {
			t.Errorf("%d lines from %d on, then %d", len(first), first[0].ID, len(next))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestOpenSealed_movedText(t *testing.T) {
	s := sealed.NewEphemeral()
	text, err := settings.Seal(s, "connections", "a", 1, masked.NewSecret("x"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := settings.OpenSealed(s, "connections", "a", 1, text); err != nil || got.Reveal() != "x" {
		t.Errorf("OpenSealed() = %q, %v", got.Reveal(), err)
	}
	for _, tt := range []struct {
		table, row string
		binding    int64
		text       string
	}{{"connections", "b", 1, text}, {"doors", "a", 1, text}, {"connections", "a", 2, text}, {"connections", "a", 1, ""}} {
		if _, err := settings.OpenSealed(s, tt.table, tt.row, tt.binding, tt.text); !errors.Is(err, settings.ErrDoesNotOpen) {
			t.Errorf("%v: error = %v, want %v", tt, err, settings.ErrDoesNotOpen)
		}
	}
}
