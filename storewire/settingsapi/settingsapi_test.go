package settingsapi_test

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/storewire/settingsapi"
)

type (
	text string
	port int
	mail struct {
		Host    text          `json:"host"`
		User    text          `json:"user"`
		Headers map[text]text `json:"headers"`
		Port    port          `json:"port"`
	}
	mailSecrets struct {
		Password httpwire.Secret `json:"password,omitzero"`
	}
	site struct {
		Address text `json:"address"`
	}
	scan struct {
		Report bool `json:"report"`
		Hours  port `json:"hours"`
	}
	everything struct {
		Mail settingsapi.View[mail] `json:"mail"`
		Site settingsapi.View[site] `json:"site"`
		Scan settingsapi.View[scan] `json:"scan"`
	}
)

func (text) Bytes() (lo, hi int)   { return 0, 64 }
func (port) Range() (lo, hi int64) { return 1, 65535 }

const hint = "AAAAAAAAAAAAAAAAAAAAAA"

// app is an app with three sections: one with a secret, one that belongs to the
// installation, and one whose rule reads the first.
type app struct {
	of     *settingsapi.Set
	set    *sqlitestore.Set
	api    *httpwire.API
	mail   *settings.Section[mail]
	log    bytes.Buffer
	config func() sqlitestore.Config
	serve  func(testing.TB)
	// lacks is a right that the caller does not have.
	lacks string
	// only is the one right that the caller has, "" for every one but lacks.
	only string
	// later are steps that a newer version of the app has.
	later []sqlitestore.Step
	// key says that an API key makes the call, and old that the person has signed in long ago.
	key, old bool
	// last is the context of the last call in which a right was asked for.
	last context.Context //nolint:containedctx // a test goes on with it after the call
	// saved are the calls of Saved.
	saved []string
}

func (a *app) Admit(r *http.Request, _ string, access httpwire.Access, _ bool) httpwire.Admission {
	p, scheme := httpwire.SessionPrincipal("s:"+cmp.Or(r.Header.Get("Sid"), "1"), hint, nil), "session"
	if a.key {
		p, scheme = httpwire.KeyPrincipal("k:1", nil), "key"
	}
	if scopes := access.Scopes(); len(scopes) > 0 && !slices.ContainsFunc(scopes, a.has) || !slices.Contains(access.Schemes, scheme) {
		return httpwire.Refuse(p, &httpwire.Error{Code: "auth_forbidden", Message: "no"}, "")
	}
	return httpwire.Admitted(r.Context(), p, scheme)
}

func (a *app) has(right string) bool {
	return a.only == "" && right != a.lacks || right == a.only && right != ""
}

func (a *app) Person(context.Context, string) error {
	if a.old {
		return &httpwire.Error{Code: "auth_forbidden", Message: "sign in again"}
	}
	return nil
}

// KeyMay lets every key take every action, which opens no section without RemoveByKey.
func (*app) KeyMay(context.Context, string) bool { return true }

func (*app) Codes(httpwire.Access) []errcode.Code { return []errcode.Code{"auth_forbidden"} }

func newApp(t testing.TB, edit ...func(*settingsapi.Set)) *app {
	t.Helper()
	return appIn(t, filepath.Join(t.TempDir(), "live"), sqlitestore.Create, edit...)
}

func TestWhatRemovesAsksFor(t *testing.T) {
	yes, moves := func(_, _ site) []string { return []string{"address"} }, []settingsapi.SectionEffect{{Effect: settingsapi.Deletes, Fields: []string{"address"}}}
	local := func() *settings.Section[site] { return &settings.Section[site]{Name: "site", Local: true} }
	for name, row := range map[string]settingsapi.Row{
		"nothing to ask for":          &settingsapi.Section[site, settingsapi.NoSecrets]{Section: local(), Removes: yes, Effects: moves},
		"a right and nobody who asks": &settingsapi.Section[site, settingsapi.NoSecrets]{Section: local(), RemoveRight: "move"},
		"a key and no right for it":   &settingsapi.Section[site, settingsapi.NoSecrets]{Section: local(), Removes: yes, Effects: moves, RemoveAction: "move", RemoveByKey: true},
		"a key and nothing deleted":   &settingsapi.Section[site, settingsapi.NoSecrets]{Section: local(), RemoveByKey: true},
	} {
		var set settingsapi.Set
		newApp(t, func(s *settingsapi.Set) { set = *s })
		set.Rows = []settingsapi.Row{row}
		if _, err := settingsapi.Adapter(set); err == nil || !strings.Contains(err.Error(), "Remove") {
			t.Errorf("%s: %v, want it refused", name, err)
		}
	}

	// Without May nobody can say who has another right than the one of the set.
	one := settings.Section[site]{Name: "site", Local: true}
	sections, err := settings.New("test", sealed.New([32]byte{1}), httpwire.FieldsRefused, &one)
	if err != nil {
		t.Fatal(err)
	}
	for right, want := range map[string]bool{"settings": true, "history.delete": false} {
		var set settingsapi.Set
		newApp(t, func(s *settingsapi.Set) { set = *s })
		set.Settings, set.Tables, set.May, set.Read.Scope = sections, nil, nil, "settings"
		set.Rows = []settingsapi.Row{&settingsapi.Section[site, settingsapi.NoSecrets]{Section: &one, Removes: yes, Effects: moves, RemoveRight: right}}
		if _, err := settingsapi.Adapter(set); (err == nil) != want {
			t.Errorf("the right %q in a set without May: %v", right, err)
		}
	}
}

// A shorter time for a history deletes some of it, so it asks for the right to delete, in a
// save. The test after it has the file.
func TestASaveThatDeletesAsksForItsRight(t *testing.T) {
	a := newApp(t, func(s *settingsapi.Set) {
		for _, r := range s.Rows {
			if r, is := r.(*settingsapi.Section[scan, settingsapi.NoSecrets]); is {
				r.Removes, r.RemoveRight, r.Effects = fewerHours, "history.delete", byHours
			}
		}
	})
	a.lacks = "history.delete"
	save := func(hours string) (tag string, status int, code errcode.Code) {
		tag = view[scan](t, a.call(t, http.MethodGet, "scan", "", "")).Tag
		got := a.call(t, http.MethodPut, "scan", tag, `{"value":{"hours":`+hours+`,"report":false}}`)
		return tag, got.status, got.code
	}
	was, status, code := save("23") // the default is 24
	if status == http.StatusOK || code != settingsapi.CodeRightMissing {
		t.Errorf("a shorter time without the right: %d %s", status, code)
	}
	if tag, status, _ := save("30"); status != http.StatusOK || tag != was {
		t.Errorf("a longer time: %d, and the refused save has left another tag: %v", status, tag != was)
	}
	a.lacks = "nothing"
	if _, status, _ := save("5"); status != http.StatusOK {
		t.Errorf("a shorter time with the right: %d", status)
	}
}

// The log of an app hears of every change in the step of the save, by hand and by a file, and
// of nothing else. What it cannot write down is not saved.
func TestEveryChangeIsNoted(t *testing.T) {
	var heard []string
	var full error
	a := newApp(t, func(s *settingsapi.Set) {
		s.Noted = func(ctx context.Context, tx *sqlitestore.Tx, section string, changed []string) error {
			// Its tx is that of the save: nobody else can see the new port yet.
			port, _, err := sqlitestore.One(ctx, tx, func(r *sql.Rows) (p string, err error) { err = r.Scan(&p); return p, err }, "select json_extract(body, '$.port') from settings_sections where name = ?", section)
			heard = append(heard, section+" "+strings.Join(changed, " ")+" "+port)
			return errors.Join(err, full)
		}
	})
	save := func(section, body string) answer {
		t.Helper()
		return a.call(t, http.MethodPut, section, view[mail](t, a.call(t, http.MethodGet, section, "", "")).Tag, body)
	}
	wants := func(what string, want ...string) {
		t.Helper()
		if !slices.Equal(heard, want) {
			t.Errorf("%s: it has heard %q, want %q", what, heard, want)
		}
		heard = nil
	}
	body := `{"value":{"host":"mail.example.org","port":26,"user":"","headers":{}},"secrets":{"password":"made-up"}}`
	tag := view[mail](t, a.call(t, http.MethodGet, "mail", "", "")).Tag
	if got := a.call(t, http.MethodPut, "mail", tag, body); got.status != http.StatusOK {
		t.Fatalf("%d %s", got.status, got.body)
	}
	wants("a save with a password", "mail host port secrets.password 26")
	a.call(t, http.MethodPut, "mail", tag, body)
	wants("the same save sent again")
	save("mail", `{"value":{"host":"mail.example.org","port":26,"user":"","headers":{}}}`)
	wants("a save that changes nothing")
	save("mail", `{"value":{"host":"mail.example.org","port":0,"user":"","headers":{}}}`)
	wants("a save that is refused")

	file := a.call(t, http.MethodGet, "export", "", "").body
	other := strings.Replace(file, `"port": 26`, `"port": 27`, 1)
	if got := a.call(t, http.MethodPost, "import", "", other); other == file || got.status != http.StatusOK {
		t.Fatalf("%d %s", got.status, got.body)
	}
	wants("a file, which brings no password to another port", "mail port secrets.password 27")
	full = errors.New("the log is full")
	if got := save("mail", `{"value":{"host":"mail.example.org","port":28,"user":"","headers":{}}}`); got.status != http.StatusInternalServerError {
		t.Errorf("a save that nobody can write down: %d %s", got.status, got.body)
	}
	if got := a.call(t, http.MethodPost, "import", "", file); got.status != http.StatusInternalServerError {
		t.Errorf("a file that nobody can write down: %d %s", got.status, got.body)
	}
	if now := view[mail](t, a.call(t, http.MethodGet, "mail", "", "")); now.Value.Port != 27 {
		t.Errorf("the port is %d after that, want 27", now.Value.Port)
	}
}

var byHours = []settingsapi.SectionEffect{{Effect: settingsapi.Deletes, Fields: []string{"hours"}}}

func fewerHours(was, now scan) (fields []string) {
	if now.Hours < was.Hours {
		fields = []string{"hours"}
	}
	return fields
}

// A file that keeps a history for a shorter time deletes as a save does, so it is asked the
// same. One that does not asks for nothing more.
func TestAFileThatDeletesAsksForWhatASaveAsksFor(t *testing.T) {
	var importer settingsapi.Importer
	a := newApp(t, func(s *settingsapi.Set) {
		for _, r := range s.Rows {
			if r, is := r.(*settingsapi.Section[scan, settingsapi.NoSecrets]); is {
				r.Removes, r.Effects, r.RemoveRight, r.RemoveAction, r.Importer = fewerHours, byHours, "history.delete", "shorten_history", &importer
			}
		}
	})
	hours := func() int {
		t.Helper()
		return int(view[scan](t, a.call(t, http.MethodGet, "scan", "", "")).Value.Hours)
	}
	save := func(h string) answer {
		t.Helper()
		return a.call(t, http.MethodPut, "scan", view[scan](t, a.call(t, http.MethodGet, "scan", "", "")).Tag, `{"value":{"hours":`+h+`,"report":false}}`)
	}
	view[scan](t, save("40"))
	file := a.call(t, http.MethodGet, "export", "", "").body
	shorter, longer := strings.Replace(file, `"hours": 40`, `"hours": 30`, 1), strings.Replace(file, `"hours": 40`, `"hours": 50`, 1)
	if shorter == file || longer == file {
		t.Fatalf("the file: %s", file)
	}
	for name, tc := range map[string]struct {
		key, old bool
		lacks    string
		code     errcode.Code
	}{
		"a key":                             {key: true, code: httpwire.CodePersonRequired},
		"a key that may delete nothing":     {key: true, lacks: "history.delete", code: httpwire.CodePersonRequired},
		"a person who may delete nothing":   {lacks: "history.delete", code: settingsapi.CodeRightMissing},
		"a person who has signed in before": {old: true, code: "auth_forbidden"},
	} {
		a.key, a.old, a.lacks = tc.key, tc.old, tc.lacks
		if got := a.call(t, http.MethodPost, "import", "", shorter); got.code != tc.code || !reflect.DeepEqual(got.fields, map[string]errcode.Code{"scan.hours": tc.code}) {
			t.Errorf("%s brings a shorter time in: %d %s", name, got.status, got.body)
		}
		if got := save("30"); got.code != tc.code || !reflect.DeepEqual(got.fields, map[string]errcode.Code{"value.hours": tc.code}) {
			t.Errorf("%s saves a shorter time: %d %s", name, got.status, got.body)
		}
		if got := a.call(t, http.MethodPost, "import", "", file); got.status != http.StatusOK || hours() != 40 {
			t.Errorf("%s brings the same time in: %d %s, and there are %d hours", name, got.status, got.body, hours())
		}
	}

	a.key, a.old, a.lacks = true, false, "nothing"
	if got := a.call(t, http.MethodPost, "import", "", longer); got.status != http.StatusOK || hours() != 50 {
		t.Errorf("a key brings a longer time in: %d %s", got.status, got.body)
	}
	key := httpwire.Detached(a.last)
	read := func(context.Context, *settings.Settings, map[string]settings.GiveRows) ([]byte, error) {
		return []byte(shorter), nil
	}
	_, err := importer.Import(key, read)
	if e, is := errors.AsType[*settingsapi.RefusedError](err); !is || len(e.Fields) != 1 || e.Fields[0].Path != "scan.hours" || e.Fields[0].Code != httpwire.CodePersonRequired || hours() != 50 {
		t.Errorf("a key by an Importer: %v", err)
	}
	a.key = false
	if got := a.call(t, http.MethodPost, "import", "", shorter); got.status != http.StatusOK || hours() != 30 {
		t.Errorf("a person who has just signed in: %d %s", got.status, got.body)
	}
	view[scan](t, save("40"))
	if _, err := importer.Import(httpwire.Detached(a.last), read); err != nil || hours() != 30 {
		t.Errorf("a person by an Importer: %v", err)
	}
}

// breakStored puts a text in the place of a stored number, as another version may have it.
func (a *app) breakStored(t *testing.T, path string) {
	t.Helper()
	db, err := a.set.DB("app")
	if err == nil {
		err = db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := tx.ExecContext(ctx, "update settings_sections set body = json_set(body, ?, 'many')", path)
			return err
		})
	}
	if err != nil {
		t.Fatal(err)
	}
}

// A page says what a save deletes before anybody presses Save.
func TestACheckWarnsOfWhatTheSaveDeletes(t *testing.T) {
	a := newApp(t, func(s *settingsapi.Set) {
		for _, r := range s.Rows {
			if r, is := r.(*settingsapi.Section[scan, settingsapi.NoSecrets]); is {
				r.Removes, r.Effects, r.RemoveRight, r.ReadRight = fewerHours, byHours, "history.delete", "history_read"
				r.Warns = []errcode.Code{settingsapi.CodeDeletes} // as an app that had it before
			}
		}
	})
	for hours, want := range map[string]string{ // the default is 24
		"23": `{"fields":{},"warnings":[{"code":"save_deletes","field":"value.hours"}]}`,
		"24": `{"fields":{},"warnings":[]}`,
		"25": `{"fields":{},"warnings":[]}`,
	} {
		for _, lacks := range []string{"nothing", "history.delete"} {
			a.lacks = lacks
			if got := a.call(t, http.MethodPost, "scan/check", "", `{"value":{"hours":`+hours+`,"report":false}}`); got.body != want {
				t.Errorf("%s hours, without the right %q: %s, want %s", hours, lacks, got.body, want)
			}
		}
	}
	if got := a.call(t, http.MethodPost, "scan/check", "", `{"value":{"report":false}}`); got.status != http.StatusOK || strings.Contains(got.body, "save_deletes") {
		t.Errorf("a form that is not finished: %d %s", got.status, got.body)
	}
	if got := a.call(t, http.MethodPost, "scan/check", "", `{"value":{"hours":23,"report":true}}`); !strings.Contains(got.body, "scan_no_mail") || strings.Contains(got.body, "save_deletes") {
		t.Errorf("a form that is refused deletes nothing: %d %s", got.status, got.body)
	}
	a.lacks = "history_read"
	if got := a.call(t, http.MethodPost, "scan/check", "", `{"value":{"hours":23,"report":false}}`); !strings.Contains(got.body, "save_deletes") {
		t.Errorf("whoever may save the section may read it, and hears that the save deletes: %d %s", got.status, got.body)
	}
	a.lacks = "nothing"
	if v := view[scan](t, a.call(t, http.MethodGet, "scan", "", "")); v.Value.Hours != 24 {
		t.Errorf("after the checks there are %d hours", v.Value.Hours)
	}
}

// The number is of the history, which a right to save the section does not open.
func TestWhoeverMayOnlySaveHearsNoNumber(t *testing.T) {
	a := newApp(t, func(s *settingsapi.Set) {
		r, _ := s.Rows[2].(*settingsapi.Section[scan, settingsapi.NoSecrets])
		r.Removes, r.Effects, r.RemoveRight, r.ReadRight = fewerHours, byHours, "history.delete", "history_read"
		r.Losses = func(context.Context, sqlitestore.Queryer, scan, string) (settingsapi.Loss, error) {
			return settingsapi.Loss{Count: 212}, nil
		}
	})
	for lacks, want := range map[string]string{
		"nothing":      `{"fields":{},"warnings":[{"code":"save_deletes","field":"value.hours","count":212}]}`,
		"history_read": `{"fields":{},"warnings":[{"code":"save_deletes","field":"value.hours"}]}`,
	} {
		a.lacks = lacks
		if got := a.call(t, http.MethodPost, "scan/check", "", `{"value":{"hours":23,"report":false}}`); got.body != want {
			t.Errorf("without the right %q: %s, want %s", lacks, got.body, want)
		}
	}
}

// "212 runs, the oldest from 3 March", and nothing where nothing goes.
func TestACheckSaysHowMuchTheSaveDeletes(t *testing.T) {
	march := time.Date(2026, 3, 3, 8, 0, 0, 0, time.UTC)
	broken := errors.New("the disk does not answer")
	a := newApp(t, func(s *settingsapi.Set) {
		for _, r := range s.Rows {
			if r, is := r.(*settingsapi.Section[scan, settingsapi.NoSecrets]); is {
				r.Removes, r.RemoveRight, r.Effects = fewerHours, "history.delete", byHours
				r.Losses = func(ctx context.Context, q sqlitestore.Queryer, now scan, field string) (l settingsapi.Loss, err error) {
					if field != "hours" {
						t.Errorf("asked for the field %q", field)
					}
					switch now.Hours {
					case 23: // nothing is that old yet
						return l, nil
					case 22:
						return settingsapi.Loss{Count: 1}, nil
					case 21:
						return l, broken
					}
					l, _, err = sqlitestore.One(ctx, q, func(r *sql.Rows) (settingsapi.Loss, error) {
						l := settingsapi.Loss{OldestAt: march}
						return l, r.Scan(&l.Count)
					}, "select 212")
					return l, err
				}
			}
		}
	})
	for hours, want := range map[string]string{
		"20": `{"fields":{},"warnings":[{"oldest_at":"2026-03-03T08:00:00Z","code":"save_deletes","field":"value.hours","count":212}]}`,
		"22": `{"fields":{},"warnings":[{"code":"save_deletes","field":"value.hours","count":1}]}`,
		"23": `{"fields":{},"warnings":[]}`,
	} {
		var got, wanted any
		body := a.call(t, http.MethodPost, "scan/check", "", `{"value":{"hours":`+hours+`,"report":false}}`).body
		if err := errors.Join(json.Unmarshal([]byte(body), &got), json.Unmarshal([]byte(want), &wanted)); err != nil || !reflect.DeepEqual(got, wanted) {
			t.Errorf("%s hours: %s, %v, want %s", hours, body, err, want)
		}
	}
	if got := a.call(t, http.MethodPost, "scan/check", "", `{"value":{"hours":21,"report":false}}`); got.status != http.StatusInternalServerError {
		t.Errorf("a count that fails: %d %s", got.status, got.body)
	}
	a.lacks = "history.delete"
	if got := a.call(t, http.MethodPut, "scan", view[scan](t, a.call(t, http.MethodGet, "scan", "", "")).Tag, `{"value":{"hours":23,"report":false}}`); got.code != settingsapi.CodeRightMissing {
		t.Errorf("a save that deletes nothing yet asks for its right as well: %d %s", got.status, got.body)
	}
	if v := view[scan](t, a.call(t, http.MethodGet, "scan", "", "")); v.Value.Hours != 24 {
		t.Errorf("after the refused save there are %d hours, want 24", v.Value.Hours)
	}
}

// Two entries that no path can name are told at the map, and nobody knows whether they mean
// the same things. Of a stored value that cannot be read nobody knows how much goes either.
func TestACheckOfAMapSaysOnlyANumberThatHolds(t *testing.T) {
	var removes []string
	section := &settings.Section[map[string]scan]{Name: "machines", Default: func() map[string]scan { return map[string]scan{} }}
	a := newApp(t, func(s *settingsapi.Set) {
		var err error
		if s.Settings, err = settings.New("test", nil, httpwire.FieldsRefused, section); err != nil {
			t.Fatal(err)
		}
		s.Tables, s.Rows = nil, []settingsapi.Row{&settingsapi.Section[map[string]scan, settingsapi.NoSecrets]{
			Section: section, RemoveAction: "shorten_history",
			Effects: []settingsapi.SectionEffect{{Effect: settingsapi.Deletes}},
			Removes: func(_, _ map[string]scan) []string { return removes },
			Losses: func(_ context.Context, _ sqlitestore.Queryer, _ map[string]scan, field string) (settingsapi.Loss, error) {
				if !slices.Contains(removes, field) {
					t.Errorf("asked for %q, which Removes does not name", field)
				}
				return settingsapi.Loss{Count: 5, OldestAt: time.Date(2026, 3, 3, 8, 0, 0, 0, time.UTC)}, nil
			},
		}}
	})
	const value = `{"nas":{"hours":9,"report":false},"/config":{"hours":9,"report":false}}`
	const number, none = `,"count":5,"oldest_at":"2026-03-03T08:00:00Z"`, ""
	check := func(name string, want map[string]string) {
		t.Helper()
		body := a.call(t, http.MethodPost, "machines/check", "", `{"value":`+value+`}`).body
		for field, more := range want {
			if w := `{"code":"save_deletes","field":"` + field + `"` + more + `}`; !strings.Contains(body, w) {
				t.Errorf("%s: %s, want %s in it", name, body, w)
			}
		}
		if n := strings.Count(body, "save_deletes"); n != len(want) {
			t.Errorf("%s: %d warnings in %s, want %d", name, n, body, len(want))
		}
	}
	view[map[string]scan](t, a.call(t, http.MethodPut, "machines", view[map[string]scan](t, a.call(t, http.MethodGet, "machines", "", "")).Tag, `{"value":`+value+`}`))
	removes = []string{"[nas]", "[/config]", "[nas]"} // one of them by two conditions
	check("each at a place of its own", map[string]string{"value[nas]": number, "value": number})
	removes = []string{"[/config].hours", "[/config].report"}
	check("two at the map", map[string]string{"value": none})
	a.breakStored(t, `$."/config".hours`)
	removes = nil
	check("one that cannot be read", map[string]string{"value": none})
	removes = []string{"[/data]"}
	check("and another at the same place", map[string]string{"value": none})
}

// "Delete the history" takes a key with the right, or a person who has just signed in. A
// shorter time for it asks for the same.
func TestAKeyWithTheRightDeletesByASaveToo(t *testing.T) {
	a := newApp(t, func(s *settingsapi.Set) {
		for _, r := range s.Rows {
			if r, is := r.(*settingsapi.Section[scan, settingsapi.NoSecrets]); is {
				r.Removes, r.Effects, r.RemoveRight, r.RemoveAction, r.RemoveByKey = fewerHours, byHours, "history.delete", "shorten_history", true
			}
		}
	})
	file := func(hours string) string {
		t.Helper()
		b := a.call(t, http.MethodGet, "export", "", "").body
		was := view[scan](t, a.call(t, http.MethodGet, "scan", "", "")).Value.Hours
		return strings.Replace(b, `"hours": `+strconv.Itoa(int(was)), `"hours": `+hours, 1)
	}
	save := func(hours string) answer {
		t.Helper()
		return a.call(t, http.MethodPut, "scan", view[scan](t, a.call(t, http.MethodGet, "scan", "", "")).Tag, `{"value":{"hours":`+hours+`,"report":false}}`)
	}
	view[scan](t, save("40"))
	for name, tc := range map[string]struct {
		key, old bool
		lacks    string
		code     errcode.Code
	}{
		"a key without the right":           {key: true, lacks: "history.delete", code: settingsapi.CodeRightMissing},
		"a person without the right":        {lacks: "history.delete", code: settingsapi.CodeRightMissing},
		"a person who has signed in before": {old: true, code: "auth_forbidden"},
	} {
		a.key, a.old, a.lacks = tc.key, tc.old, tc.lacks
		if got := save("30"); got.code != tc.code || got.fields["value.hours"] != tc.code {
			t.Errorf("%s: %d %s", name, got.status, got.body)
		}
		if got := a.call(t, http.MethodPost, "import", "", file("30")); got.code != tc.code || got.fields["scan.hours"] != tc.code {
			t.Errorf("%s, by a file: %d %s", name, got.status, got.body)
		}
	}
	a.key, a.old, a.lacks = true, false, "nothing"
	view[scan](t, save("30"))
	if got := a.call(t, http.MethodPost, "import", "", file("20")); got.status != http.StatusOK {
		t.Errorf("a key with the right, by a file: %d %s", got.status, got.body)
	}
	a.key = false
	view[scan](t, save("10"))
}

// A section that is a map names an entry by its key. One whose key no refusal can hold is told
// at the map.
func TestADeletionInAMapIsToldAtItsEntry(t *testing.T) {
	section := &settings.Section[map[string]scan]{Name: "machines", Default: func() map[string]scan { return map[string]scan{} }}
	a := newApp(t, func(s *settingsapi.Set) {
		var err error
		if s.Settings, err = settings.New("test", nil, httpwire.FieldsRefused, section); err != nil {
			t.Fatal(err)
		}
		s.Tables, s.Rows = nil, []settingsapi.Row{&settingsapi.Section[map[string]scan, settingsapi.NoSecrets]{
			Section: section, RemoveAction: "shorten_history",
			Effects: []settingsapi.SectionEffect{{Effect: settingsapi.Deletes}},
			Removes: func(was, now map[string]scan) (fields []string) {
				for name, m := range was {
					if now[name].Hours < m.Hours {
						fields = append(fields, "["+name+"].hours")
					}
				}
				return fields
			},
		}}
	})
	save := func(value string) answer {
		t.Helper()
		return a.call(t, http.MethodPut, "machines", view[map[string]scan](t, a.call(t, http.MethodGet, "machines", "", "")).Tag, `{"value":`+value+`}`)
	}
	view[map[string]scan](t, save(`{"nas":{"hours":9,"report":false},"/config":{"hours":9,"report":false},"/data":{"hours":9,"report":false}}`))
	if got := a.call(t, http.MethodPost, "machines/check", "", `{"value":{}}`); strings.Count(got.body, `"field":"value"`) != 1 || strings.Count(got.body, "save_deletes") != 2 {
		t.Errorf("the check says %s, want one warning at the machine and one at the map", got.body)
	}
	file := a.call(t, http.MethodGet, "export", "", "").body
	a.old = true
	for _, tc := range []struct{ nas, config, save, file string }{{"8", "9", "value[nas].hours", "machines[nas].hours"}, {"9", "8", "value", "machines"}} {
		got := save(`{"nas":{"hours":` + tc.nas + `,"report":false},"/config":{"hours":` + tc.config + `,"report":false},"/data":{"hours":9,"report":false}}`)
		if want := (map[string]errcode.Code{tc.save: "auth_forbidden"}); got.code != "auth_forbidden" || !reflect.DeepEqual(got.fields, want) {
			t.Errorf("%d %s, want it at %s", got.status, got.body, tc.save)
		}
		var whole map[string]any
		if err := json.Unmarshal([]byte(file), &whole); err != nil {
			t.Fatal(err)
		}
		machines := whole["sections"].(map[string]any)["machines"].(map[string]any)                                                            //nolint:forcetypeassert // a file of our own
		machines["nas"].(map[string]any)["hours"], machines["/config"].(map[string]any)["hours"] = json.Number(tc.nas), json.Number(tc.config) //nolint:forcetypeassert // the same
		shorter, err := json.Marshal(whole)
		if err != nil {
			t.Fatal(err)
		}
		got = a.call(t, http.MethodPost, "import", "", string(shorter))
		if want := (map[string]errcode.Code{tc.file: "auth_forbidden"}); got.code != "auth_forbidden" || !reflect.DeepEqual(got.fields, want) {
			t.Errorf("by a file: %d %s, want it at %s", got.status, got.body, tc.file)
		}
	}
}

// What comes in by an Importer asks for every right that a file asks for.
func TestAnImporterAsksForTheRightsOfAFile(t *testing.T) {
	var importer settingsapi.Importer
	var left time.Duration
	a := newApp(t, func(s *settingsapi.Set) {
		s.Saving = func(ctx context.Context, _ *sqlitestore.Tx) error {
			if until, is := ctx.Deadline(); is {
				left = time.Until(until)
			}
			return nil
		}
		for _, r := range s.Rows {
			if r, is := r.(*settingsapi.Section[site, settingsapi.NoSecrets]); is {
				r.Importer = &importer
			}
		}
	})
	for right, may := range map[string]bool{"nothing": true, "settings": false, "connections": false} {
		a.lacks = right
		e, refused := errors.AsType[*httpwire.Error](importer.May(t.Context()))
		if refused == may || refused && e.Code != settingsapi.CodeRightMissing {
			t.Errorf("without the right %q: %v", right, e)
		}
	}
	a.lacks = "nothing"
	then := "nothing"
	read := func(ctx context.Context, s *settings.Settings, tables map[string]settings.GiveRows) ([]byte, error) {
		a.lacks = then
		db, err := a.set.DB("app")
		if err != nil {
			return nil, err
		}
		return s.Export(ctx, db, tables)
	}
	if _, err := importer.Import(t.Context(), read); err != nil || left <= 0 || left > 5*time.Minute {
		t.Errorf("an import: %v, and its save has %v, want an end that no page gives it", err, left)
	}
	then = "connections"
	_, err := importer.Import(t.Context(), read)
	if _, is := errors.AsType[*settingsapi.RefusedError](err); !is {
		t.Errorf("a right that went while the file was read: %v", err)
	}
}

func appIn(t testing.TB, dir string, open func(context.Context, sqlitestore.Config) (*sqlitestore.Set, error), edit ...func(*settingsapi.Set)) *app {
	t.Helper()
	a := &app{lacks: "nothing"}
	seal := sealed.New([32]byte{1}) // the same after a restart
	a.mail = &settings.Section[mail]{
		Name: "mail", Default: func() mail { return mail{Port: 25} },
		Secrets: []settings.Secret{{Name: "password", For: []string{"host", "port", "user"}}},
		Check: func(f settings.Findings, m mail) {
			if m.User == "root" {
				f.Refuse("user", "mail_no_root", "user")
			}
		},
	}
	siteSection := &settings.Section[site]{Name: "site", Local: true}
	scanSection := &settings.Section[scan]{Name: "scan", Default: func() scan { return scan{Hours: 24} }}
	sections, err := settings.New("test", seal, httpwire.FieldsRefused, a.mail, siteSection, scanSection)
	if err != nil {
		t.Fatal(err)
	}
	notes := sqlitestore.Step{SQL: "create table hosts(name text primary key) strict"}
	set := settingsapi.Set{
		Name: "settings", Settings: sections, File: func() (*sqlitestore.DB, error) { return a.set.DB("app") },
		Read: httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "read"},
		Save: httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "settings"},
		Who:  func(context.Context) string { return "ada" },
		May:  func(ctx context.Context, right string) bool { a.last = ctx; return a.has(right) },
		Tables: []settingsapi.Table{{Name: "hosts", Take: func(ctx context.Context, tx *sqlitestore.Tx, rows []map[string]any) error {
			for _, r := range rows {
				if _, err := tx.ExecContext(ctx, "insert into hosts values(?) on conflict do nothing", r["name"]); err != nil {
					return err
				}
			}
			return nil
		}}},
		Rows: []settingsapi.Row{
			&settingsapi.Section[mail, mailSecrets]{
				Section: a.mail, Title: "Mail", SaveRight: "connections",
				Codes: []errcode.Code{"mail_no_root", "mail_no_password", "mail_unknown_host"}, Warns: []errcode.Code{"mail_in_the_open"},
				Rule: func(ctx context.Context, q sqlitestore.Queryer, f *settingsapi.Findings, _ *mail, m mail) error {
					if m.User != "" && f.Secret("password") == settings.NotSet {
						f.RefuseSecret("password", "mail_no_password", "user")
					}
					if m.Port == 25 {
						f.Warn("mail_in_the_open")
					}
					if m.Host == "nowhere" {
						return &httpwire.Error{Code: "mail_unknown_host", Message: "no such host"}
					}
					return nil
				},
				Saved: func(ctx context.Context, tx *sqlitestore.Tx, st settings.Stored[mail]) error {
					a.saved = append(a.saved, strings.Join(st.Changed, " "))
					_, err := tx.ExecContext(ctx, "insert into hosts values(?) on conflict do nothing", string(st.Value.Host))
					return err
				},
			},
			&settingsapi.Section[site, settingsapi.NoSecrets]{Section: siteSection},
			&settingsapi.Section[scan, settingsapi.NoSecrets]{
				Section: scanSection, Codes: []errcode.Code{"scan_no_mail"},
				Rule: func(ctx context.Context, q sqlitestore.Queryer, f *settingsapi.Findings, _ *scan, s scan) error {
					m, err := a.mail.Get(ctx, q)
					if s.Report && (m.Host == "" || m.Port == 25) {
						f.Refuse("report", "scan_no_mail", "report")
					}
					return err
				},
			},
			settingsapi.All[everything]{},
		},
	}
	for _, e := range edit {
		e(&set)
	}
	a.config = func() sqlitestore.Config {
		return sqlitestore.Config{Dir: dir, Version: "test", Files: []sqlitestore.File{{Name: "app", Parts: []sqlitestore.Part{set.Settings.Part(), settingsapi.Part(), {Name: "app", Steps: append([]sqlitestore.Step{notes}, a.later...)}}}}}
	}
	_, fresh := os.Stat(dir)
	if a.set, err = open(t.Context(), a.config()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.set.Close(context.Background()) })
	a.of = &set
	a.begin(t, fresh == nil)
	adapter, err := settingsapi.Adapter(set)
	if err != nil {
		t.Fatal(err)
	}
	own := httpwire.Spec{Status: http.StatusUnprocessableEntity, Remediation: "Change it.", NoEffect: true}
	catalog, err := httpwire.NewCatalog(map[errcode.Code]httpwire.Spec{
		"auth_forbidden": {Status: http.StatusForbidden, Remediation: "Ask.", NoEffect: true, PreLookup: true},
		"mail_no_root":   own, "mail_no_password": own, "mail_unknown_host": own, "mail_in_the_open": own, "scan_no_mail": own, "scan_no_folder": own,
	})
	if err != nil {
		t.Fatal(err)
	}
	table := &httpwire.Table{
		Prefix: "/api", Catalog: catalog, Schemes: []httpwire.Scheme{{Name: "session", Kind: httpwire.SchemeAPIKeyCookie, Param: "sid"}, {Name: "key", Kind: httpwire.SchemeBearer}},
		Adapters: []httpwire.AdapterUse{{Adapter: adapter, Mount: rowNames(adapter)}},
	}
	a.serve = func(t testing.TB) {
		t.Helper()
		a.start(t, table, seal)
	}
	a.serve(t)
	return a
}

// begin is the first word of the app to its store.
func (a *app) begin(t testing.TB, hasData bool) {
	t.Helper()
	a.inSave(t, func(ctx context.Context, tx *sqlitestore.Tx) error { return a.of.Begin(ctx, tx, hasData) })
}

func (a *app) inSave(t testing.TB, do func(context.Context, *sqlitestore.Tx) error) {
	t.Helper()
	db, err := a.set.DB("app")
	if err == nil {
		err = db.Save(t.Context(), do)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// start serves the app, as it does when its program starts.
func (a *app) start(t testing.TB, table *httpwire.Table, seal *sealed.Sealer) {
	t.Helper()
	keys, err := httpserver.NewKeyedRateLimiter(httpserver.KeyedRate{})
	if err != nil {
		t.Fatal(err)
	}
	a.api, err = httpwire.New(table, nil, httpwire.WithKeyRate(keys), httpwire.WithLogger(slog.New(slog.NewTextHandler(&a.log, nil))), httpwire.WithSchema([]byte(`{"openapi":"3.1.0"}`)), httpwire.WithGuard(a),
		httpwire.WithSealer(seal), httpwire.WithCursorOwner(func(httpwire.Principal) string { return "u:1" }))
	if err != nil {
		t.Fatal(err)
	}
}

// again closes the file and opens it, as a restart does.
func (a *app) again(t testing.TB) {
	t.Helper()
	if err := a.set.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	set, err := sqlitestore.Open(context.Background(), a.config())
	if err != nil {
		t.Fatal(err)
	}
	a.set = set
	a.serve(t)
}

func rowNames(a *httpwire.Adapter) (all []string) {
	for i := range a.Endpoints {
		all = append(all, a.Endpoints[i].Name)
	}
	return all
}

type answer struct {
	header http.Header
	body   string
	code   errcode.Code
	fields map[string]errcode.Code
	status int
}

func (a *app) request(t testing.TB, method, path, tag, body string) *http.Request {
	t.Helper()
	ctx := httpserver.WithTestAuthorityCovering(t.Context(), "example.com", httpserver.CredentialNames{EveryWrite: true})
	r := httptest.NewRequestWithContext(ctx, method, "/api/settings/"+path, strings.NewReader(body))
	if method != http.MethodGet {
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Wire-Version", "1.0")
		if !a.key {
			r.Header.Set("Account-Expect", `"`+hint+`"`)
		}
	}
	if tag != "" {
		r.Header.Set("If-Match", `"`+tag+`"`)
	}
	return r
}

// call sends one request, with If-Match where tag is given.
func (a *app) call(t testing.TB, method, path, tag, body string) answer {
	t.Helper()
	rec := httptest.NewRecorder()
	a.api.ServeHTTP(rec, a.request(t, method, path, tag, body))
	out := answer{status: rec.Code, body: strings.TrimSpace(rec.Body.String()), header: rec.Header(), fields: map[string]errcode.Code{}}
	var env struct {
		Code   errcode.Code `json:"code"`
		Fields []struct {
			Path string       `json:"path"`
			Code errcode.Code `json:"code"`
		} `json:"fields"`
	}
	if rec.Code >= http.StatusBadRequest && json.Unmarshal(rec.Body.Bytes(), &env) == nil {
		out.code = env.Code
		for _, f := range env.Fields {
			out.fields[f.Path] = f.Code
		}
	}
	return out
}

func view[T any](t testing.TB, a answer) settingsapi.View[T] {
	t.Helper()
	var v settingsapi.View[T]
	if a.status != http.StatusOK || json.Unmarshal([]byte(a.body), &v) != nil {
		t.Fatalf("%d %s, want a section", a.status, a.body)
	}
	return v
}

func TestASectionIsReadAndSaved(t *testing.T) {
	a := newApp(t)
	v := view[mail](t, a.call(t, http.MethodGet, "mail", "", ""))
	if v.Value.Port != 25 || v.Tag == "" || v.Saved != nil || v.Secrets["password"] != "not_set" {
		t.Errorf("before the first save: %+v", v)
	}
	body := `{"value":{"headers":{},"host":"mail.example.org","user":"ada","port":587},"secrets":{"password":"geheim"}}`
	got := a.call(t, http.MethodPut, "mail", v.Tag, body)
	w := view[mail](t, got)
	if w.Value.Host != "mail.example.org" || w.Tag == v.Tag || w.Saved == nil || w.Saved.By != "ada" || w.Secrets["password"] != "usable" || strings.Contains(got.body, "geheim") {
		t.Errorf("after it: %s", got.body)
	}
	if again := view[mail](t, a.call(t, http.MethodGet, "mail", "", "")); !reflect.DeepEqual(again, w) {
		t.Errorf("the next read answers %+v, the save %+v", again, w)
	}
	if want := []string{"host port user secrets.password"}; !slices.Equal(a.saved, want) {
		t.Errorf("Saved heard %q, want %q", a.saved, want)
	}

	// A repeat after a lost answer is known, and saves nothing.
	if r := view[mail](t, a.call(t, http.MethodPut, "mail", v.Tag, body)); r.Tag != w.Tag || len(a.saved) != 1 {
		t.Errorf("a repeat answers the tag %s and Saved ran %d times, want %s and once", r.Tag, len(a.saved), w.Tag)
	}
	if r := a.call(t, http.MethodPut, "mail", v.Tag, `{"value":{"headers":{},"user":"","host":"","port":26}}`); r.code != "stale_version" {
		t.Errorf("another save under the old tag: %d %s, want stale_version", r.status, r.body)
	}
	c := view[mail](t, a.call(t, http.MethodPut, "mail", w.Tag, `{"value":{"headers":{},"user":"","host":"","port":26},"clear":["password"]}`))
	if c.Secrets["password"] != "not_set" {
		t.Errorf("a cleared secret is %s", c.Secrets["password"])
	}
}

// What a save refuses its check says, by the same path and code.
func TestTheCheckSaysWhatTheSaveSays(t *testing.T) {
	for name, tc := range map[string]struct {
		path, body string
		want       map[string]errcode.Code
		code       errcode.Code // of a refusal without a field
	}{
		"nothing is wrong":                     {"mail", `{"value":{"headers":{},"user":"","host":"m","port":25}}`, nil, ""},
		"the section's own check":              {"mail", `{"value":{"headers":{},"host":"","user":"root","port":25},"secrets":{"password":"x"}}`, map[string]errcode.Code{"value.user": "mail_no_root"}, ""},
		"a secret that is missing":             {"mail", `{"value":{"headers":{},"host":"","user":"ada","port":25}}`, map[string]errcode.Code{"secrets.password": "mail_no_password"}, ""},
		"a type":                               {"mail", `{"value":{"headers":{},"user":"","host":"","port":0}}`, map[string]errcode.Code{"value.port": "range"}, ""},
		"a secret among the plain values":      {"mail", `{"value":{"user":"","host":"","port":25,"headers":{"Authorization":"Bearer x"}}}`, map[string]errcode.Code{"value.headers": settings.FieldOpenSecret}, ""},
		"a name in clear that nobody knows":    {"mail", `{"value":{"headers":{},"user":"","host":"","port":25},"clear":["token"]}`, map[string]errcode.Code{"clear[0]": "unknown"}, ""},
		"a secret that is sent and cleared":    {"mail", `{"value":{"headers":{},"user":"","host":"","port":25},"secrets":{"password":"x"},"clear":["password"]}`, map[string]errcode.Code{"clear[0]": "duplicate"}, ""},
		"a rule over another section":          {"scan", `{"value":{"report":true,"hours":1}}`, map[string]errcode.Code{"value.report": "scan_no_mail"}, ""},
		"an error of the rule":                 {"mail", `{"value":{"headers":{},"user":"","host":"nowhere","port":1}}`, nil, "mail_unknown_host"},
		"a section with no secrets takes none": {"scan", `{"value":{"report":false,"hours":1},"secrets":{"password":"x"}}`, map[string]errcode.Code{"secrets": "unknown"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			a := newApp(t)
			tag := view[map[string]any](t, a.call(t, http.MethodGet, tc.path, "", "")).Tag
			check := a.call(t, http.MethodPost, tc.path+"/check", "", tc.body)
			save := a.call(t, http.MethodPut, tc.path, tag, tc.body)
			if tc.code != "" {
				if check.code != tc.code || save.code != tc.code {
					t.Errorf("the check answers %s and the save %s, want %s", check.body, save.body, tc.code)
				}
				return
			}
			var said httpwire.Checked
			if err := json.Unmarshal([]byte(check.body), &said); err != nil || check.status != http.StatusOK {
				// A member nobody knows refuses the check as it does the save.
				if check.code != "invalid_body" || !reflect.DeepEqual(check.fields, tc.want) || !reflect.DeepEqual(save.fields, tc.want) {
					t.Fatalf("the check answers %d %s and the save %v, want %v", check.status, check.body, save.fields, tc.want)
				}
				return
			}
			fields := map[string]errcode.Code{}
			for at, f := range said.Fields {
				fields[at] = f.Code
			}
			if !reflect.DeepEqual(fields, orEmpty(tc.want)) || !reflect.DeepEqual(save.fields, orEmpty(tc.want)) {
				t.Errorf("the check says %v and the save %d %v, want %v", fields, save.status, save.fields, tc.want)
			}
			if (save.status == http.StatusOK) != (len(tc.want) == 0) {
				t.Errorf("the save answers %d %s", save.status, save.body)
			}
		})
	}
}

func orEmpty(m map[string]errcode.Code) map[string]errcode.Code {
	if m == nil {
		return map[string]errcode.Code{}
	}
	return m
}

func TestTheHistoryTheListAndAllOfThem(t *testing.T) {
	a := newApp(t)
	tag := view[scan](t, a.call(t, http.MethodGet, "scan", "", "")).Tag
	for _, hours := range []string{"1", "2", "3", "4", "5"} {
		tag = view[scan](t, a.call(t, http.MethodPut, "scan", tag, `{"value":{"report":false,"hours":`+hours+`}}`)).Tag
	}
	list := a.call(t, http.MethodGet, "sections", "", "")
	if want := `{"name":"scan","title":"scan","invalid":false,"secret_missing":false,"offered":false,"effects":[]}`; list.status != http.StatusOK || !strings.Contains(list.body, `"name":"mail","title":"Mail"`) || !strings.Contains(list.body, `"by":"ada"},`+want[1:]) {
		t.Errorf("the sections: %s", list.body)
	}
	type page struct {
		httpwire.List[settingsapi.Change]
	}
	read := func(query string) (p page) {
		t.Helper()
		got := a.call(t, http.MethodGet, "changes"+query, "", "")
		if err := json.Unmarshal([]byte(got.body), &p); err != nil || got.status != http.StatusOK {
			t.Fatalf("the history: %d %s", got.status, got.body)
		}
		return p
	}
	first := read("?limit=2")
	second := read("?limit=2&cursor=" + first.NextCursor)
	back := read("?limit=2&cursor=" + second.PrevCursor)
	ids := func(p page) (all []string) {
		for _, c := range p.Items {
			all = append(all, c.ID)
		}
		return all
	}
	if !slices.Equal(ids(first), []string{"5", "4"}) || !slices.Equal(ids(second), []string{"3", "2"}) || !slices.Equal(ids(back), ids(first)) || first.Total != 5 || second.Offset != 2 {
		t.Errorf("the pages are %v, %v and back %v of %d", ids(first), ids(second), ids(back), first.Total)
	}
	if c := first.Items[0]; c.By != "ada" || c.Section != "scan" || !slices.Equal(c.Fields, []string{"hours"}) {
		t.Errorf("a line is %+v", c)
	}
	var all everything
	if got := a.call(t, http.MethodGet, "all", "", ""); got.status != http.StatusOK || json.Unmarshal([]byte(got.body), &all) != nil || all.Scan.Value.Hours != 5 || all.Mail.Value.Port != 25 || all.Scan.Tag != tag {
		t.Errorf("all of them: %d %s", got.status, got.body)
	}
}

func TestAFileGoesOutAndComesIn(t *testing.T) {
	a := newApp(t)
	tag := view[mail](t, a.call(t, http.MethodGet, "mail", "", "")).Tag
	view[mail](t, a.call(t, http.MethodPut, "mail", tag, `{"value":{"headers":{},"host":"one.example.org","user":"ada","port":25},"secrets":{"password":"geheim"}}`))
	tag = view[site](t, a.call(t, http.MethodGet, "site", "", "")).Tag
	view[site](t, a.call(t, http.MethodPut, "site", tag, `{"value":{"address":"old.example.org"}}`))
	tag = view[scan](t, a.call(t, http.MethodGet, "scan", "", "")).Tag
	view[scan](t, a.call(t, http.MethodPut, "scan", tag, `{"value":{"report":false,"hours":3}}`))
	file := a.call(t, http.MethodGet, "export", "", "")
	if file.status != http.StatusOK || strings.Contains(file.body, "geheim") || !strings.Contains(file.header.Get("Content-Disposition"), "settings.json") || !strings.Contains(file.body, "one.example.org") {
		t.Fatalf("the file: %d %v %s", file.status, file.header, file.body)
	}

	other := newApp(t)
	got := other.call(t, http.MethodPost, "import", "", file.body)
	var said settingsapi.Imported
	if err := json.Unmarshal([]byte(got.body), &said); err != nil || got.status != http.StatusOK {
		t.Fatalf("the import: %d %s", got.status, got.body)
	}
	if !slices.Equal(said.Sections, []string{"mail", "scan"}) || !slices.Equal(said.Kept, []string{"site"}) || !slices.Equal(said.SecretsMissing, []string{"mail.password"}) || len(other.saved) != 1 || other.saved[0] != "host user secrets.password" {
		t.Errorf("the import says %s, and Saved ran %d times", got.body, len(other.saved))
	}
	if v := view[site](t, other.call(t, http.MethodGet, "site", "", "")); v.Value.Address != "" || v.Offered == nil || v.Offered.Address != "old.example.org" {
		t.Errorf("what belongs to the installation: %+v", v)
	}
	for name, tc := range map[string]struct {
		from, to string
		code     errcode.Code
		field    string
	}{
		"the section's own check":  {`"ada"`, `"root"`, "invalid_body", "mail.user"},
		"an error of its rule":     {"one.example.org", "nowhere", "mail_unknown_host", ""},
		"a file of another app":    {`"app": "test"`, `"app": "else"`, "settings_file_foreign", ""},
		"a value outside its type": {`"port": 25`, `"port": 0`, "invalid_body", "mail.port"},
		"a refusal of a rule":      {`"report": false`, `"report": true`, "invalid_body", "scan.report"},
		"no file of settings":      {`"settings_file": 1`, `"settings_file": 9`, "settings_file_foreign", ""},
	} {
		if !strings.Contains(file.body, tc.from) {
			t.Fatalf("%s: the file has no %s: %s", name, tc.from, file.body)
		}
		got := other.call(t, http.MethodPost, "import", "", strings.Replace(file.body, tc.from, tc.to, 1))
		if got.code != tc.code || tc.field != "" && got.fields[tc.field] == "" {
			t.Errorf("%s: %d %s, want %s at %q", name, got.status, got.body, tc.code, tc.field)
		}
	}
}

// Somebody saves the settings as a file, and brings them in where the app is newer.
func TestAFileOfAnOlderVersionComesIn(t *testing.T) {
	a := newApp(t)
	tag := view[mail](t, a.call(t, http.MethodGet, "mail", "", "")).Tag
	view[mail](t, a.call(t, http.MethodPut, "mail", tag, `{"value":{"headers":{},"host":"one.example.org","user":"ada","port":25},"secrets":{"password":"geheim"}}`))
	file := a.call(t, http.MethodGet, "export", "", "").body

	other := newApp(t)
	other.later = []sqlitestore.Step{
		{SQL: "update settings_sections set body = json_set(body, '$.port', 587) where name = 'mail'; update hosts set name = name || '.today'"},
		{SQL: "create table short(name text primary key check (length(name) < 40)) strict; insert into short select name from hosts"},
	}
	other.again(t)
	got := other.call(t, http.MethodPost, "import", "", file)
	var said settingsapi.Imported
	if err := json.Unmarshal([]byte(got.body), &said); err != nil || got.status != http.StatusOK || !slices.Equal(said.Sections, []string{"mail"}) || !slices.Equal(said.SecretsMissing, []string{"mail.password"}) {
		t.Fatalf("the import: %d %s", got.status, got.body)
	}
	if v := view[mail](t, other.call(t, http.MethodGet, "mail", "", "")); v.Value.Host != "one.example.org" || v.Value.Port != 587 {
		t.Errorf("the section is %+v, want its port as the newer version has it", v.Value)
	}
	db, err := other.set.DB("app")
	if err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := db.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		return tx.QueryRowContext(ctx, "select count(*) from hosts where name = 'one.example.org.today'").Scan(&rows)
	}); err != nil || rows != 1 {
		t.Errorf("the table has %d rows as the newer version has them, %v", rows, err)
	}

	for name, tc := range map[string]struct {
		from, to string
		code     errcode.Code
		says     string
	}{
		"a row that the table never took":       {`"name": "one.example.org"`, `"name": null`, settingsapi.CodeRuleFile, "hosts.name"},
		"a row that breaks a rule of the newer": {`"name": "one.example.org"`, `"name": "` + strings.Repeat("a", 50) + `"`, settingsapi.CodeRuleFile, "length(name)"},
		"a column that never was":               {`"name": "one.example.org"`, `"nobody": "one.example.org"`, settingsapi.CodeOtherFile, ""},
		"a step that reads differently now":     {`"app": "1 `, `"app": "1 0`, settingsapi.CodeOldFile, ""},
	} {
		if !strings.Contains(file, tc.from) {
			t.Fatalf("%s: the file has no %s: %s", name, tc.from, file)
		}
		crafted := strings.NewReplacer(tc.from, tc.to, "one.example.org", "two.example.org").Replace(file)
		if got := other.call(t, http.MethodPost, "import", "", crafted); got.code != tc.code || !strings.Contains(got.body, tc.says) {
			t.Errorf("%s: %d %s, want %s about %q", name, got.status, got.body, tc.code, tc.says)
		}
	}
	newer := other.call(t, http.MethodGet, "export", "", "").body
	if strings.Contains(newer, "two.example.org") {
		t.Errorf("a refused file has left something: %s", newer)
	}
	if got := a.call(t, http.MethodPost, "import", "", newer); got.code != settingsapi.CodeNewerFile {
		t.Errorf("a file of a newer version: %d %s", got.status, got.body)
	}
}

// Whoever may save the settings, and not the connections, changes nothing of
// them by a file either.
func TestAFileAsksForEveryRightInIt(t *testing.T) {
	a := newApp(t)
	file := a.call(t, http.MethodGet, "export", "", "").body
	a.lacks = "connections"
	if got := a.call(t, http.MethodPost, "import", "", file); got.code != settingsapi.CodeRightMissing || !strings.Contains(got.body, "connections") {
		t.Errorf("the import without a right: %d %s", got.status, got.body)
	}
	if got := a.call(t, http.MethodPut, "mail", "x", `{"value":{"headers":{},"user":"","host":"","port":25}}`); got.code != "auth_forbidden" {
		t.Errorf("the save without its right: %d %s", got.status, got.body)
	}
	a = newApp(t, func(s *settingsapi.Set) {
		s.Rows[0].(*settingsapi.Section[mail, mailSecrets]).ReadRight = "secrets"
	})
	tag := view[mail](t, a.call(t, http.MethodGet, "mail", "", "")).Tag
	view[mail](t, a.call(t, http.MethodPut, "mail", tag, `{"value":{"headers":{},"user":"","host":"","port":26}}`))
	a.lacks = "secrets"
	for _, path := range []string{"export", "all"} {
		if got := a.call(t, http.MethodGet, path, "", ""); got.code != settingsapi.CodeRightMissing || got.header.Get("Content-Disposition") != "" {
			t.Errorf("%s without a right: %d %v %s", path, got.status, got.header, got.body)
		}
	}
	for _, path := range []string{"sections", "changes"} {
		if got := a.call(t, http.MethodGet, path, "", ""); got.status != http.StatusOK || strings.Contains(got.body, "mail") {
			t.Errorf("%s without a right: %d %s", path, got.status, got.body)
		}
	}
}

// Whoever lacks the right of a section that belongs to the installation moves the
// rest: that section is not in their file, and theirs offers nothing for it.
func TestAFileWithoutWhatBelongsToTheInstallation(t *testing.T) {
	apart := func(s *settingsapi.Set) {
		for _, r := range s.Rows {
			if r, is := r.(*settingsapi.Section[site, settingsapi.NoSecrets]); is {
				r.ReadRight, r.SaveRight = "see_site", "admin"
			}
		}
	}
	a := newApp(t, apart)
	tag := view[site](t, a.call(t, http.MethodGet, "site", "", "")).Tag
	view[site](t, a.call(t, http.MethodPut, "site", tag, `{"value":{"address":"old.example.org"}}`))
	tag = view[scan](t, a.call(t, http.MethodGet, "scan", "", "")).Tag
	view[scan](t, a.call(t, http.MethodPut, "scan", tag, `{"value":{"report":false,"hours":3}}`))
	whole := a.call(t, http.MethodGet, "export", "", "").body
	a.lacks = "see_site"
	part := a.call(t, http.MethodGet, "export", "", "")
	if part.status != http.StatusOK || strings.Contains(part.body, "old.example.org") || strings.Contains(part.body, `"site"`) || !strings.Contains(part.body, `"scan"`) || !strings.Contains(whole, "old.example.org") {
		t.Errorf("the file of somebody who may not see the section: %d %s, and the whole one: %s", part.status, part.body, whole)
	}

	if got := a.call(t, http.MethodGet, "all", "", ""); got.code != settingsapi.CodeRightMissing {
		t.Errorf("all sections for somebody who may not see one: %d %s", got.status, got.body)
	}

	for lacks, offered := range map[string]bool{"admin": false, "": true} {
		other := newApp(t, apart)
		other.lacks = lacks
		var said settingsapi.Imported
		got := other.call(t, http.MethodPost, "import", "", whole)
		if err := json.Unmarshal([]byte(got.body), &said); err != nil || got.status != http.StatusOK || !slices.Contains(said.Sections, "scan") || !slices.Equal(said.Kept, []string{"site"}) || slices.Contains(said.Absent, "site") {
			t.Errorf("the import without the right %q: %d %s", lacks, got.status, got.body)
		}
		if v := view[site](t, other.call(t, http.MethodGet, "site", "", "")); v.Value.Address != "" || (v.Offered != nil) != offered {
			t.Errorf("the section after an import without the right %q: %+v, want an offer: %v", lacks, v, offered)
		}
	}
}

// The list says what the app cannot work without and nobody has set: one of a group is
// enough, a table counts with its first row, and a section only while it is whole.
func TestWhatTheAppLacks(t *testing.T) {
	a := newApp(t, func(s *settingsapi.Set) { s.Needs = [][]string{{"scan", "site"}, {"hosts"}, {"mail"}} })
	lacks := func(when, want string) {
		t.Helper()
		if got := a.call(t, http.MethodGet, "sections", "", ""); !strings.Contains(got.body, `"missing":`+want+`,"confirmed":true`) {
			t.Errorf("%s: %s, want %s missing", when, got.body, want)
		}
	}
	save := func(section, value string) {
		t.Helper()
		got := a.call(t, http.MethodGet, section, "", "")
		var v struct {
			Tag string `json:"tag"`
		}
		if err := json.Unmarshal([]byte(got.body), &v); err != nil {
			t.Fatal(err)
		}
		if got = a.call(t, http.MethodPut, section, v.Tag, value); got.status != http.StatusOK {
			t.Fatalf("%s: %d %s", section, got.status, got.body)
		}
	}
	lacks("a new app", `[["scan","site"],["hosts"],["mail"]]`)
	save("site", `{"value":{"address":"one.example.org"}}`)
	lacks("one of two is enough", `[["hosts"],["mail"]]`)
	save("mail", `{"value":{"headers":{},"host":"one.example.org","user":"","port":25}}`)
	lacks("the save has put a host into the table", `[]`)
	all := newApp(t, func(s *settingsapi.Set) {
		s.Needs = [][]string{{"hosts"}}
		s.Tables[0].IsSet = func(context.Context, *sqlitestore.Tx) (bool, error) { return true, nil }
	})
	if got := all.call(t, http.MethodGet, "sections", "", ""); !strings.Contains(got.body, `"missing":[],"confirmed":true`) {
		t.Errorf("a table that says itself that it is set: %s", got.body)
	}
	fussy := newApp(t, func(s *settingsapi.Set) {
		s.Needs = [][]string{{"hosts"}}
		s.Tables[0].IsSet = func(context.Context, *sqlitestore.Tx) (bool, error) { return false, nil }
	})
	view[mail](t, fussy.call(t, http.MethodPut, "mail", view[mail](t, fussy.call(t, http.MethodGet, "mail", "", "")).Tag, `{"value":{"headers":{},"host":"one.example.org","user":"","port":25}}`))
	if got := fussy.call(t, http.MethodGet, "sections", "", ""); !strings.Contains(got.body, `"missing":[["hosts"]],"confirmed":true`) {
		t.Errorf("a table with a row that says itself that it is not set: %s", got.body)
	}

	joined := false
	hosts := newApp(t, func(s *settingsapi.Set) {
		s.Needs = [][]string{{"machine", "scan"}, {"machine"}}
		s.Has = map[string]func(context.Context, *sqlitestore.Tx) (bool, error){"machine": func(context.Context, *sqlitestore.Tx) (bool, error) { return joined, nil }}
	})
	for want := `"missing":[["machine","scan"],["machine"]],"confirmed":true`; ; want, joined = `"missing":[],"confirmed":true`, true {
		if got := hosts.call(t, http.MethodGet, "sections", "", ""); !strings.Contains(got.body, want) {
			t.Errorf("what the app answers for itself, %v: %s", joined, got.body)
		}
		if joined {
			break
		}
	}

	// A file has no secret, so the section that comes in with it is not whole. Who may not
	// read it hears its name all the same.
	view[mail](t, a.call(t, http.MethodPut, "mail", view[mail](t, a.call(t, http.MethodGet, "mail", "", "")).Tag, `{"value":{"headers":{},"host":"one.example.org","user":"ada","port":25},"secrets":{"password":"geheim"}}`))
	file := a.call(t, http.MethodGet, "export", "", "").body
	other := newApp(t, func(s *settingsapi.Set) {
		s.Needs = [][]string{{"mail"}}
		s.Rows[0].(*settingsapi.Section[mail, mailSecrets]).ReadRight = "secrets"
	})
	if got := other.call(t, http.MethodPost, "import", "", file); got.status != http.StatusOK {
		t.Fatalf("the import: %d %s", got.status, got.body)
	}
	other.lacks = "secrets"
	if got := other.call(t, http.MethodGet, "sections", "", ""); !strings.Contains(got.body, `"missing":[["mail"]],"confirmed":true`) || strings.Contains(got.body, `"name":"mail"`) {
		t.Errorf("a section whose secret has to be typed again: %s", got.body)
	}

	has := func(context.Context, *sqlitestore.Tx) (bool, error) { return true, nil }
	type hasAll = map[string]func(context.Context, *sqlitestore.Tx) (bool, error)
	for name, tc := range map[string]struct {
		needs [][]string
		has   hasAll
	}{
		"a name of nothing":                {[][]string{{"scan", "sonar"}}, nil},
		"an empty group":                   {[][]string{{}}, nil},
		"a section that Has names too":     {[][]string{{"scan"}}, hasAll{"scan": has}},
		"a table that Has names too":       {[][]string{{"hosts"}}, hasAll{"hosts": has}},
		"a name of Has that nobody needs":  {[][]string{{"scan"}}, hasAll{"machine": has}},
		"a name of Has without a function": {[][]string{{"machine"}}, hasAll{"machine": nil}},
	} {
		var set settingsapi.Set
		newApp(t, func(s *settingsapi.Set) { set = *s })
		set.Needs, set.Has = tc.needs, tc.has
		if _, err := settingsapi.Adapter(set); err == nil || !strings.Contains(err.Error(), "Needs") {
			t.Errorf("%s: %v, want it refused", name, err)
		}
	}
}

// A table says itself what its rows look like in the file, and gets them back like that.
func TestATableGivesItsRows(t *testing.T) {
	var took []map[string]any
	a := newApp(t, func(s *settingsapi.Set) {
		s.Tables[0].Give = func(ctx context.Context, tx *sqlitestore.Tx) ([]map[string]any, error) {
			var name string
			err := tx.QueryRowContext(ctx, "select name from hosts").Scan(&name)
			return []map[string]any{{"address": "https://" + name, "owners": []string{"ada"}}}, err
		}
		s.Tables[0].Take = func(_ context.Context, _ *sqlitestore.Tx, rows []map[string]any) error {
			took = rows
			return nil
		}
	})
	view[mail](t, a.call(t, http.MethodPut, "mail", view[mail](t, a.call(t, http.MethodGet, "mail", "", "")).Tag, `{"value":{"headers":{},"host":"one.example.org","user":"","port":25}}`))
	file := a.call(t, http.MethodGet, "export", "", "")
	if !strings.Contains(file.body, "https://one.example.org") {
		t.Fatalf("the file: %d %s", file.status, file.body)
	}
	if got := a.call(t, http.MethodPost, "import", "", file.body); got.status != http.StatusOK {
		t.Fatalf("the import: %d %s", got.status, got.body)
	}
	if want := []map[string]any{{"address": "https://one.example.org", "owners": []any{"ada"}}}; !reflect.DeepEqual(took, want) {
		t.Errorf("the table gets %v, want %v", took, want)
	}
}

// A table of the app asks for its rights in both directions.
func TestAFileAsksForTheRightsOfATable(t *testing.T) {
	a := newApp(t, func(s *settingsapi.Set) { s.Tables[0].ReadRight, s.Tables[0].SaveRight = "see_hosts", "edit_hosts" })
	file := a.call(t, http.MethodGet, "export", "", "").body
	a.lacks = "see_hosts"
	if got := a.call(t, http.MethodGet, "export", "", ""); got.code != settingsapi.CodeRightMissing {
		t.Errorf("the file for somebody who may not see its table: %d %s", got.status, got.body)
	}
	a.lacks = "edit_hosts"
	if got := a.call(t, http.MethodPost, "import", "", file); got.code != settingsapi.CodeRightMissing {
		t.Errorf("a file from somebody who may not edit its table: %d %s", got.status, got.body)
	}
}

// A section can ask for a sign-in of a moment ago and for no right. Whoever saves the
// others by hand then makes it an offer.
func TestAnOfferForASectionWithoutARight(t *testing.T) {
	a := newApp(t, func(s *settingsapi.Set) {
		for _, r := range s.Rows {
			if r, is := r.(*settingsapi.Section[site, settingsapi.NoSecrets]); is {
				r.SaveAccess = httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, PersonOnly: true, RecentAuth: httpwire.RecentFullSignIn}
			}
		}
		may := s.May
		s.May = func(ctx context.Context, right string) bool { return right != "" && may(ctx, right) }
	})
	tag := view[site](t, a.call(t, http.MethodGet, "site", "", "")).Tag
	view[site](t, a.call(t, http.MethodPut, "site", tag, `{"value":{"address":"old.example.org"}}`))
	file := strings.Replace(a.call(t, http.MethodGet, "export", "", "").body, "old.example.org", "new.example.org", 1)
	if got := a.call(t, http.MethodPost, "import", "", file); got.status != http.StatusOK {
		t.Fatalf("the import: %d %s", got.status, got.body)
	}
	if v := view[site](t, a.call(t, http.MethodGet, "site", "", "")); v.Offered == nil || v.Offered.Address != "new.example.org" {
		t.Errorf("the section after it: %+v, want an offer", v)
	}
}

// The kit plays the client that got no answer: again at once, after a restart,
// four times at once, after somebody else's save.
func TestARepeatedSaveLandsOnce(t *testing.T) {
	a := newApp(t)
	first := true
	const host = `{"value":{"host":"%","user":"","port":26,"headers":{}},"secrets":{"password":"geheim"}}`
	httpwiretest.Resend(t, &httpwiretest.Rewrite{
		Start: func() *httpwire.API {
			if !first {
				a.again(t)
			}
			first = false
			return a.api
		},
		Write:  a.request(t, http.MethodPut, "mail", "", strings.Replace(host, "%", "one", 1)),
		Change: a.request(t, http.MethodPut, "mail", "", strings.Replace(host, "%", "two", 1)),
		Reads:  []*http.Request{a.request(t, http.MethodGet, "mail", "", ""), a.request(t, http.MethodGet, "changes", "", "")},
		Other: func(r *http.Request) *http.Request {
			r = r.Clone(r.Context())
			r.Header.Set("Sid", "2")
			return r
		},
	})
}

// Odd values, each sent to the check and to the save of an app of its own.
func TestCheckAndSaveAgreeOnOddValues(t *testing.T) {
	for _, body := range []string{
		`{}`, `{"value":null}`, `{"value":{}}`, `{"value":[]}`,
		`{"value":{"host":null,"user":"","port":25,"headers":{}}}`,
		`{"value":{"host":"","user":"","port":"25","headers":{}}}`,
		`{"value":{"host":"","user":"","port":25,"headers":null}}`,
		`{"value":{"host":"","user":"root","port":0,"headers":{}}}`,
		`{"value":{"host":"","user":"root","port":25,"headers":{"X-App":"a","Authorization":"b"}}}`,
		`{"value":{"host":"","user":"","port":25,"headers":{"a].b[c":"x","/config":"y"}}}`,
		`{"value":{"host":"","user":"ada","port":25,"headers":{}},"secrets":{"password":""}}`,
		`{"value":{"host":"","user":"ada","port":25,"headers":{}},"secrets":{"password":null}}`,
		`{"value":{"host":"","user":"ada","port":25,"headers":{}},"secrets":{"password":7}}`,
		`{"value":{"host":"","user":"ada","port":25,"headers":{}},"secrets":{"password":"x"},"clear":[]}`,
		`{"value":{"host":"","user":"ada","port":25,"headers":{}},"secrets":{"password":"` + strings.Repeat("x", 5000) + `"}}`,
		`{"value":{"host":"","user":"","port":25,"headers":{}},"clear":["password","password"]}`,
		`{"value":{"host":"","user":"","port":25,"headers":{}},"clear":[""]}`,
		`{"value":{"host":"","user":"","port":25,"headers":{}},"other":1}`,
	} {
		t.Run(body[:min(len(body), 90)], func(t *testing.T) {
			a := newApp(t)
			tag := view[mail](t, a.call(t, http.MethodGet, "mail", "", "")).Tag
			httpwiretest.Check(t, a.api, a.request(t, http.MethodPut, "mail", tag, body))
		})
	}
}

// What was wrong before an update keeps nobody from saving something else, in
// the check as in the save, and a person reads it in the section.
func TestAStricterVersionLetsTheRestBeSaved(t *testing.T) {
	strict := false
	a := newApp(t, func(s *settingsapi.Set) {
		row, _ := s.Rows[0].(*settingsapi.Section[mail, mailSecrets])
		row.Rule = func(_ context.Context, _ sqlitestore.Queryer, f *settingsapi.Findings, was *mail, m mail) error {
			if strict && m.Host == "old" {
				f.Refuse("host", "mail_unknown_host", "host")
			}
			if was != nil && was.Host == "old" && m.Host == "" {
				f.Refuse("host", "mail_no_root", "host")
			}
			return nil
		}
	})
	body := func(host, port string) string {
		return `{"value":{"host":"` + host + `","user":"","port":` + port + `,"headers":{}}}`
	}
	tag := view[mail](t, a.call(t, http.MethodGet, "mail", "", "")).Tag
	tag = view[mail](t, a.call(t, http.MethodPut, "mail", tag, body("old", "26"))).Tag
	strict = true
	if got := a.call(t, http.MethodPost, "mail/check", "", body("old", "27")); got.body != `{"fields":{},"warnings":[{"code":"mail_unknown_host","field":"value.host"}]}` {
		t.Errorf("the check of another field answers %s, want a warning", got.body)
	}
	tag = view[mail](t, a.call(t, http.MethodPut, "mail", tag, body("old", "27"))).Tag
	if got := a.call(t, http.MethodPut, "mail", tag, body("", "27")); got.fields["value.host"] != "mail_no_root" {
		t.Errorf("a rule that compares with before: %d %s", got.status, got.body)
	}
}

// The version before kept a history for ever as -1, and this one calls that malformed. Whoever
// puts 30 in its place deletes, though 30 is more.
func TestAValueThatTheAppNoLongerTakesCanDelete(t *testing.T) {
	type history struct {
		Days int `json:"days"`
	}
	section := &settings.Section[history]{Name: "history", Default: func() history { return history{Days: 90} }, Check: func(f settings.Findings, v history) {
		if v.Days < 0 {
			f.Refuse("days", errcode.FieldMalformed, "days")
		}
	}}
	a := newApp(t, func(s *settingsapi.Set) {
		var err error
		if s.Settings, err = settings.New("test", nil, httpwire.FieldsRefused, section); err != nil {
			t.Fatal(err)
		}
		s.Tables, s.Rows = nil, []settingsapi.Row{&settingsapi.Section[history, settingsapi.NoSecrets]{
			Section: section, RemoveRight: "history.delete", Effects: []settingsapi.SectionEffect{{Effect: settingsapi.Deletes, Fields: []string{"days"}}},
			Removes: func(was, now history) []string {
				if now.Days < was.Days {
					return []string{"days"}
				}
				return nil
			},
		}}
	})
	tag := func() string { return view[history](t, a.call(t, http.MethodGet, "history", "", "")).Tag }
	view[history](t, a.call(t, http.MethodPut, "history", tag(), `{"value":{"days":100}}`))
	a.inSave(t, func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "update settings_sections set body = json_set(body, '$.days', -1) where name = 'history'")
		return err
	})
	a.lacks = "history.delete"
	if got := a.call(t, http.MethodPut, "history", tag(), `{"value":{"days":30}}`); got.code != settingsapi.CodeRightMissing {
		t.Errorf("30 days in place of for ever: %d %s, want that it asks for the right to delete", got.status, got.body)
	}
}

// An update has moved the limit of a field that each machine has. One machine has more stored
// than it takes now: no job goes by that, and all others go on.
func TestAnEntryBeyondItsLimitIsNotValid(t *testing.T) {
	section := &settings.Section[map[string]scan]{Name: "machines", Default: func() map[string]scan { return map[string]scan{} }}
	a := newApp(t, func(s *settingsapi.Set) {
		var err error
		if s.Settings, err = settings.New("test", nil, httpwire.FieldsRefused, section); err != nil {
			t.Fatal(err)
		}
		s.Tables, s.Rows = nil, []settingsapi.Row{&settingsapi.Section[map[string]scan, settingsapi.NoSecrets]{Section: section}}
	})
	save := func(tag, value string) answer {
		t.Helper()
		return a.call(t, http.MethodPut, "machines", tag, `{"value":`+value+`}`)
	}
	read := func() settingsapi.View[map[string]scan] {
		t.Helper()
		return view[map[string]scan](t, a.call(t, http.MethodGet, "machines", "", ""))
	}
	view[map[string]scan](t, save(read().Tag, `{"nas":{"hours":9,"report":false},"attic":{"hours":4,"report":false}}`))
	a.inSave(t, func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "update settings_sections set body = json_set(body, '$.nas.hours', 0) where name = 'machines'")
		return err
	})
	a.inSave(t, func(ctx context.Context, tx *sqlitestore.Tx) error {
		if _, err := section.Get(ctx, tx, "[nas].hours"); !errors.Is(err, settings.ErrInvalid) {
			t.Errorf("a job gets the hours of nas: %v, want ErrInvalid", err)
		}
		v, err := section.Get(ctx, tx, "[attic].hours")
		if err != nil || v["attic"].Hours != 4 {
			t.Errorf("the hours of the attic are %v, %v, want 4", v["attic"].Hours, err)
		}
		return nil
	})
	v := read()
	if len(v.Invalid) != 1 || v.Invalid[0].Path != "value[nas].hours" || v.Invalid[0].Code != errcode.FieldRange {
		t.Errorf("the page hears of %+v, want the range of value[nas].hours", v.Invalid)
	}
	v = view[map[string]scan](t, save(v.Tag, `{"nas":{"hours":3,"report":false},"attic":{"hours":5,"report":false}}`))
	if len(v.Invalid) != 0 {
		t.Errorf("a save that sets it right leaves %+v", v.Invalid)
	}
	file := regexp.MustCompile(`("hours":\s*)5`).ReplaceAllString(a.call(t, http.MethodGet, "export", "", "").body, "${1}0")
	if got := a.call(t, http.MethodPost, "import", "", file); got.fields["machines[attic].hours"] != errcode.FieldRange || len(got.fields) != 1 {
		t.Errorf("a file with another wrong one: %d %s, want the range of machines[attic].hours", got.status, got.body)
	}
}

// The report goes into a folder that can lie on a share. The save looks at it before its turn,
// and the check says nothing about it.
func TestASaveLooksAtTheServerBeforeItsTurn(t *testing.T) {
	var a *app
	there, asked, share := false, 0, error(nil)
	a = newApp(t, func(s *settingsapi.Set) {
		for _, r := range s.Rows {
			if r, is := r.(*settingsapi.Section[scan, settingsapi.NoSecrets]); is {
				r.Look = func(ctx context.Context, now scan) (any, error) {
					asked++
					if now.Hours != 7 {
						t.Errorf("it looks for %+v, want the hours of the save", now)
					}
					// Another save has its turn meanwhile.
					db, err := s.File()
					if err == nil {
						err = db.Save(context.WithoutCancel(ctx), func(context.Context, *sqlitestore.Tx) error { return nil })
					}
					return there, errors.Join(err, share)
				}
				r.Codes = append(r.Codes, "scan_no_folder")
				r.Rule = func(ctx context.Context, _ sqlitestore.Queryer, f *settingsapi.Findings, _ *scan, _ scan) error {
					if is, looked := settingsapi.Looked(ctx).(bool); looked && !is {
						f.Refuse("hours", "scan_no_folder", "hours")
					}
					return nil
				}
			}
		}
	})
	tag := view[scan](t, a.call(t, http.MethodGet, "scan", "", "")).Tag
	const body = `{"value":{"hours":7,"report":false}}`
	if got := a.call(t, http.MethodPost, "scan/check", "", body); got.body != `{"fields":{},"warnings":[]}` || asked != 0 {
		t.Errorf("the check says %s and has looked %d times, want nothing", got.body, asked)
	}
	if got := a.call(t, http.MethodPut, "scan", tag, body); got.fields["value.hours"] != "scan_no_folder" || asked != 1 {
		t.Errorf("without the folder: %d %s, looked %d times", got.status, got.body, asked)
	}
	there = true
	if got := a.call(t, http.MethodPut, "scan", tag, body); got.status != http.StatusOK {
		t.Errorf("with it: %d %s", got.status, got.body)
	}
	// The answer was lost, and the share has gone when the page sends the save again.
	share = errors.New("the share does not answer")
	if got := a.call(t, http.MethodPut, "scan", tag, body); got.status != http.StatusOK {
		t.Errorf("sent again, though it has landed: %d %s", got.status, got.body)
	}
	tag = view[scan](t, a.call(t, http.MethodGet, "scan", "", "")).Tag
	if got := a.call(t, http.MethodPut, "scan", tag, `{"value":{"hours":7,"report":true}}`); got.status != http.StatusInternalServerError {
		t.Errorf("a new save beside a share that is gone: %d %s", got.status, got.body)
	}
}

// A program reads the section, changes one field and sends it back. A null that somebody chose,
// such as "for ever", stays one, also out of a file.
func TestWhatASectionAnswersCanBeSentBack(t *testing.T) {
	type hours struct {
		Hours port `json:"hours"`
	}
	type agent struct {
		Memory httpwire.Null[port]  `json:"memory"` // null is "by itself"
		Days   httpwire.Null[port]  `json:"days"`   // null is "for ever"
		Left   *httpwire.Null[port] `json:"left"`
		Jobs   []*hours             `json:"jobs"`
		ByName map[string]*hours    `json:"by_name"`
	}
	section := &settings.Section[agent]{Name: "agent", Default: func() agent { return agent{Days: httpwire.Null[port]{V: 30, Valid: true}} }}
	a := newApp(t, func(s *settingsapi.Set) {
		var err error
		if s.Settings, err = settings.New("test", nil, httpwire.FieldsRefused, section); err != nil {
			t.Fatal(err)
		}
		s.Tables, s.Rows = nil, []settingsapi.Row{&settingsapi.Section[agent, settingsapi.NoSecrets]{Section: section}}
	})
	holds := func(value string) (tag string) {
		t.Helper()
		got := a.call(t, http.MethodGet, "agent", "", "")
		if !strings.Contains(got.body, `"value":`+value) {
			t.Fatalf("the section answers %s, want %s", got.body, value)
		}
		return view[agent](t, got).Tag
	}
	save := func(tag, value string) {
		t.Helper()
		if got := a.call(t, http.MethodPut, "agent", tag, `{"value":`+value+`}`); got.status != http.StatusOK {
			t.Fatalf("%s is refused: %s", value, got.body)
		}
	}
	first := `{"memory":null,"days":30,"left":null,"jobs":null,"by_name":null}`
	forEver := `{"memory":512,"days":null,"left":7,"jobs":[null,{"hours":2}],"by_name":{"nas":null}}`
	week := `{"memory":null,"days":7,"left":null,"jobs":[],"by_name":{}}`
	save(holds(first), first)
	save(holds(first), forEver)
	save(holds(forEver), forEver)
	file := a.call(t, http.MethodGet, "export", "", "").body
	save(holds(forEver), strings.Replace(week, `"left":null,`, "", 1))
	holds(week)
	got := a.call(t, http.MethodPost, "import", "", file)
	if want := `"changed":{"agent":["by_name[nas]","days","jobs","left","memory"]}`; got.status != http.StatusOK || !strings.Contains(got.body, want) {
		t.Errorf("the file: %d %s, want %s", got.status, got.body, want)
	}
	holds(forEver)
}

func TestAdapterRefusesAPointerInASection(t *testing.T) {
	type hours struct {
		Hours port `json:"hours"`
	}
	type limit struct {
		Limit *port `json:"limit"`
	}
	type embedded struct {
		*hours
		Report bool `json:"report"`
	}
	type deep struct {
		Jobs map[string][]*limit `json:"jobs"`
	}
	type inNull struct {
		Rest *httpwire.Null[limit] `json:"rest"`
	}
	type unsent struct {
		Kept *port `json:"-"`
		Hour port  `json:"hour"`
	}
	refused(t, limit{}, "limit")
	refused(t, embedded{}, "*settingsapi_test.hours")
	refused(t, deep{}, "jobs.limit")
	refused(t, inNull{}, "rest.limit")
	refused(t, unsent{}, "")
}

// refused holds a section of v's type to being refused for the pointer at, "" for none. One that
// the app reads and saves by calls of its own is never refused for it.
func refused[T any](t *testing.T, _ T, at string) {
	t.Helper()
	section := &settings.Section[T]{Name: "jobs"}
	all, err := settings.New("test", nil, func(any) (errcode.FieldErrors, error) { return nil, nil }, section)
	if err != nil {
		t.Fatal(err)
	}
	for _, own := range []bool{false, true} {
		var set settingsapi.Set
		newApp(t, func(s *settingsapi.Set) { set = *s })
		set.Settings, set.Tables, set.Rows = all, nil, []settingsapi.Row{&settingsapi.Section[T, settingsapi.NoSecrets]{Section: section, OwnCalls: own}}
		_, err = settingsapi.Adapter(set)
		if says := `the pointer "` + at + `" is answered as null`; at == "" || own {
			if err != nil {
				t.Errorf("calls of its own: %t; Adapter = %v, want no error", own, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("Adapter = %v, want the pointer %q", err, at)
		}
	}
}

func TestAdapterRefusesASetThatCannotWork(t *testing.T) {
	section := func(name string) *settings.Section[scan] {
		return &settings.Section[scan]{Name: name, Default: func() scan { return scan{Hours: 24} }}
	}
	type wrong struct {
		Token httpwire.Secret `json:"token,omitzero"`
	}
	type plain struct {
		Token string `json:"token"`
	}
	for want, edit := range map[string]func(*settingsapi.Set){
		"it needs Settings, File and Who": func(s *settingsapi.Set) { s.Who = nil },
		"do not know what the types say": func(s *settingsapi.Set) {
			s.Settings, _ = settings.New("test", nil, nil, section("scan"))
		},
		"the section \"extra\" has no row": func(s *settingsapi.Set) {
			s.Settings, _ = settings.New("test", nil, httpwire.FieldsRefused, section("scan"), section("extra"))
		},
		"the row \"mail\" has no section": func(s *settingsapi.Set) {
			s.Settings, _ = settings.New("test", nil, httpwire.FieldsRefused, section("scan"))
		},
		"cannot be named \"import\"": func(s *settingsapi.Set) {
			s.Rows = append(s.Rows, &settingsapi.Section[scan, settingsapi.NoSecrets]{Section: section("import")})
		},
		"names no section of the store": func(s *settingsapi.Set) { s.Rows = append(s.Rows, &settingsapi.Section[scan, settingsapi.NoSecrets]{}) },
		"has the secrets [\"token\"]": func(s *settingsapi.Set) {
			s.Rows = append(s.Rows, &settingsapi.Section[scan, wrong]{Section: section("more")})
		},
		"plain.Token is no httpwire.Secret": func(s *settingsapi.Set) {
			s.Rows = append(s.Rows, &settingsapi.Section[scan, plain]{Section: section("more")})
		},
		"so the set needs May": func(s *settingsapi.Set) { s.May = nil },
		"ask for two rights": func(s *settingsapi.Set) {
			s.May, s.Tables = nil, nil
			for _, r := range s.Rows {
				if r, is := r.(*settingsapi.Section[mail, mailSecrets]); is {
					r.SaveRight = ""
				}
			}
		},
		"everything lacks the section \"more\"": func(s *settingsapi.Set) {
			s.Rows = append(s.Rows, &settingsapi.Section[scan, settingsapi.NoSecrets]{Section: section("more")})
		},
		"is no View of a section of that name": func(s *settingsapi.Set) {
			s.Rows = append(s.Rows, settingsapi.All[struct {
				Mail settingsapi.View[scan] `json:"mail"`
			}]{})
		},
		"the table \"hosts\"": func(s *settingsapi.Set) { s.Save.Scope = ""; s.Tables[0].SaveRight = "connections" },
	} {
		var set settingsapi.Set
		newApp(t, func(s *settingsapi.Set) { set = *s })
		set.Rows, set.Tables = slices.Clone(set.Rows), slices.Clone(set.Tables)
		edit(&set)
		if _, err := settingsapi.Adapter(set); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Adapter = %v, want %q", err, want)
		}
	}
	if _, err := settingsapi.Adapter(); err == nil {
		t.Error("Adapter takes no set at all")
	}
}

// A history that lost its oldest lines while somebody paged through it answers
// an empty page with a way back.
func TestAHistoryThatLostLinesWhileSomebodyPages(t *testing.T) {
	a := newApp(t)
	tag := view[scan](t, a.call(t, http.MethodGet, "scan", "", "")).Tag
	for i := range 6 {
		tag = view[scan](t, a.call(t, http.MethodPut, "scan", tag, `{"value":{"report":false,"hours":`+strconv.Itoa(i+1)+`}}`)).Tag
	}
	page := func(query string) (p httpwire.List[settingsapi.Change]) {
		t.Helper()
		got := a.call(t, http.MethodGet, "changes"+query, "", "")
		if got.status != http.StatusOK || json.Unmarshal([]byte(got.body), &p) != nil {
			t.Fatalf("%d %s", got.status, got.body)
		}
		return p
	}
	next := page("?limit=4").NextCursor
	db, err := a.set.DB("app")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, "delete from settings_changes where id < 4")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	empty := page("?limit=4&cursor=" + next)
	if len(empty.Items) != 0 || empty.PrevCursor == "" || empty.NextCursor != "" {
		t.Fatalf("after the lines went: %+v", empty)
	}
	if back := page("?limit=4&cursor=" + empty.PrevCursor); len(back.Items) == 0 || back.Items[len(back.Items)-1].ID != "4" {
		t.Errorf("the way back: %+v", back)
	}
}

// No answer, no line of the log, no history and no file has a secret in it.
func TestASecretIsNowhere(t *testing.T) {
	a := newApp(t)
	const planted = "correct-horse-battery"
	tag := view[mail](t, a.call(t, http.MethodGet, "mail", "", "")).Tag
	body := `{"value":{"host":"one","user":"ada","port":26,"headers":{}},"secrets":{"password":"` + planted + `"}}`
	var said []string
	for _, c := range []struct {
		method, path, tag, body string
		status                  int
	}{
		{http.MethodPost, "mail/check", "", body, http.StatusOK},
		{http.MethodPut, "mail", tag, body, http.StatusOK},
		{http.MethodPut, "mail", "old", body, http.StatusPreconditionFailed},
		{http.MethodPut, "mail", tag, strings.Replace(body, "26", "0", 1), http.StatusBadRequest},
		{http.MethodPost, "mail/check", "", strings.Replace(body, `"ada"`, `"root"`, 1), http.StatusOK},
		{http.MethodGet, "mail", "", "", http.StatusOK},
		{http.MethodGet, "sections", "", "", http.StatusOK},
		{http.MethodGet, "changes", "", "", http.StatusOK},
		{http.MethodGet, "export", "", "", http.StatusOK},
		{http.MethodGet, "all", "", "", http.StatusOK},
	} {
		got := a.call(t, c.method, c.path, c.tag, c.body)
		if got.status != c.status {
			t.Fatalf("%s %s: %d %s, want %d", c.method, c.path, got.status, got.body, c.status)
		}
		said = append(said, got.body)
	}
	said = append(said, a.log.String())
	for _, s := range said {
		if strings.Contains(s, planted) {
			t.Errorf("the secret stands in %s", s)
		}
	}
}

// The app has started without a key. A password cannot be kept, and everything else can.
func TestASecretWithoutAKeyIsRefusedByItsOwnCode(t *testing.T) {
	a := newApp(t, func(s *settingsapi.Set) {
		all := make([]settings.Definition, 0, len(s.Rows))
		for _, r := range s.Rows {
			switch r := r.(type) {
			case *settingsapi.Section[mail, mailSecrets]:
				all = append(all, r.Section)
			case *settingsapi.Section[site, settingsapi.NoSecrets]:
				all = append(all, r.Section)
			case *settingsapi.Section[scan, settingsapi.NoSecrets]:
				all = append(all, r.Section)
			}
		}
		var err error
		if s.Settings, err = settings.New("test", sealed.New([32]byte{}), httpwire.FieldsRefused, all...); err != nil {
			t.Fatal(err)
		}
	})
	tag := view[mail](t, a.call(t, http.MethodGet, "mail", "", "")).Tag
	value := `"value":{"host":"one","user":"","port":26,"headers":{}}`
	if got := a.call(t, http.MethodPut, "mail", tag, `{`+value+`,"secrets":{"password":"made-up"}}`); got.status != http.StatusServiceUnavailable || got.code != settingsapi.CodeNoKey {
		t.Errorf("with a password: %d %s, want %s", got.status, got.body, settingsapi.CodeNoKey)
	}
	if v := view[mail](t, a.call(t, http.MethodPut, "mail", tag, `{`+value+`}`)).Value; v.Host != "one" {
		t.Errorf("without one: %+v", v)
	}
}

// The kit serves each row and holds its answers to what the table declares.
func TestTheCallsKeepTheirContract(t *testing.T) {
	a := newApp(t)
	tag := view[mail](t, a.call(t, http.MethodGet, "mail", "", "")).Tag
	good := `{"value":{"host":"one","user":"ada","port":26,"headers":{}},"secrets":{"password":"x"}}`
	view[mail](t, a.call(t, http.MethodPut, "mail", tag, good))
	tag = view[mail](t, a.call(t, http.MethodGet, "mail", "", "")).Tag
	file := a.call(t, http.MethodGet, "export", "", "").body
	httpwiretest.Contract(t, a.api, []httpwiretest.Case{
		{Row: "settings.mail.get", Request: a.request(t, http.MethodGet, "mail", "", "")},
		{Row: "settings.mail.save", Request: a.request(t, http.MethodPut, "mail", tag, good)},
		{Row: "settings.mail.save", Request: a.request(t, http.MethodPut, "mail", "old", good)},
		{Row: "settings.mail.save.check", Request: a.request(t, http.MethodPost, "mail/check", "", good)},
		{Row: "settings.site.get", Request: a.request(t, http.MethodGet, "site", "", "")},
		{Row: "settings.scan.save.check", Request: a.request(t, http.MethodPost, "scan/check", "", `{}`)},
		{Row: "settings.sections", Request: a.request(t, http.MethodGet, "sections", "", "")},
		{Row: "settings.changes", Request: a.request(t, http.MethodGet, "changes", "", "")},
		{Row: "settings.export", Request: a.request(t, http.MethodGet, "export", "", "")},
		{Row: "settings.import", Request: a.request(t, http.MethodPost, "import", "", file)},
		{Row: "settings.import", Request: a.request(t, http.MethodPost, "import", "", "{}")},
		{Row: "settings.import.check", Request: a.request(t, http.MethodPost, "import/check", "", strings.Replace(file, `"port": 26`, `"port": 25`, 1))},
		{Row: "settings.import.check", Request: a.request(t, http.MethodPost, "import/check", "", "{}")},
		{Row: "settings.all", Request: a.request(t, http.MethodGet, "all", "", "")},
	})
}

// A section can be a map of things by name. What was wrong with one of them
// before keeps nobody from saving another.
func TestASectionThatIsAMap(t *testing.T) {
	for name, strict := range map[string]bool{"before the update": false, "after it": true} {
		t.Run(name, func(t *testing.T) {
			kinds := &settings.Section[map[text]scan]{Name: "kinds", Default: func() map[text]scan { return map[text]scan{} }}
			on := false
			a := newApp(t, func(s *settingsapi.Set) {
				var err error
				if s.Settings, err = settings.New("test", nil, httpwire.FieldsRefused, kinds); err != nil {
					t.Fatal(err)
				}
				s.Tables, s.Rows = nil, []settingsapi.Row{&settingsapi.Section[map[text]scan, settingsapi.NoSecrets]{
					Section: kinds, Codes: []errcode.Code{"scan_no_mail"},
					Rule: func(_ context.Context, _ sqlitestore.Queryer, f *settingsapi.Findings, _ *map[text]scan, now map[text]scan) error {
						for name, k := range now {
							if on && k.Hours > 100 {
								f.Refuse("["+string(name)+"].hours", "scan_no_mail", "["+string(name)+"].hours")
							}
						}
						return nil
					},
				}}
			})
			tag := view[map[text]scan](t, a.call(t, http.MethodGet, "kinds", "", "")).Tag
			tag = view[map[text]scan](t, a.call(t, http.MethodPut, "kinds", tag, `{"value":{"big":{"report":false,"hours":200},"small":{"report":false,"hours":1}}}`)).Tag
			on = strict
			other := view[map[text]scan](t, a.call(t, http.MethodPut, "kinds", tag, `{"value":{"big":{"report":false,"hours":200},"small":{"report":false,"hours":2}}}`))
			got := a.call(t, http.MethodPut, "kinds", other.Tag, `{"value":{"big":{"report":false,"hours":300},"small":{"report":false,"hours":2}}}`)
			if want := map[bool]errcode.Code{true: "scan_no_mail"}[strict]; got.fields["value"] != want {
				t.Errorf("%d %s, want %q at value", got.status, got.body, want)
			}
		})
	}
}

// A form that is only known while the app runs has its fields in a map.
func TestASectionThatIsAFormOfTheApp(t *testing.T) {
	form := &settings.Section[map[string]any]{
		Name: "forge", Default: func() map[string]any { return map[string]any{} },
		Check: func(f settings.Findings, v map[string]any) {
			if v["host"] == "nowhere" {
				f.Refuse("host", "scan_no_mail", "host")
			}
		},
	}
	a := newApp(t, func(s *settingsapi.Set) {
		var err error
		if s.Settings, err = settings.New("test", nil, httpwire.FieldsRefused, form); err != nil {
			t.Fatal(err)
		}
		s.Tables, s.Rows = nil, []settingsapi.Row{&settingsapi.Section[map[string]any, settingsapi.NoSecrets]{Section: form, Codes: []errcode.Code{"scan_no_mail"}}}
	})
	tag := view[map[string]any](t, a.call(t, http.MethodGet, "forge", "", "")).Tag
	if got := a.call(t, http.MethodPut, "forge", tag, `{"value":{"host":"nowhere"}}`); got.fields["value"] != "scan_no_mail" {
		t.Errorf("%d %s, want scan_no_mail at value", got.status, got.body)
	}
	if v := view[map[string]any](t, a.call(t, http.MethodPut, "forge", tag, `{"value":{"host":"here"}}`)); v.Value["host"] != "here" {
		t.Errorf("saved %+v", v)
	}
}

// An import into a new app runs Saved also for a section that is at its
// defaults, and a rule about a secret holds up no file.
func TestAnImportSavesWhatFollows(t *testing.T) {
	a := newApp(t)
	tag := view[mail](t, a.call(t, http.MethodGet, "mail", "", "")).Tag
	view[mail](t, a.call(t, http.MethodPut, "mail", tag, `{"value":{"host":"","user":"","port":25,"headers":{}}}`))
	other := newApp(t)
	if got := other.call(t, http.MethodPost, "import", "", a.call(t, http.MethodGet, "export", "", "").body); got.status != http.StatusOK || !slices.Equal(other.saved, []string{""}) {
		t.Errorf("%d %s, and Saved heard %q, want it once with nothing changed", got.status, got.body, other.saved)
	}

	strict := newApp(t, func(s *settingsapi.Set) {
		row, _ := s.Rows[0].(*settingsapi.Section[mail, mailSecrets])
		row.Rule = func(_ context.Context, _ sqlitestore.Queryer, f *settingsapi.Findings, _ *mail, m mail) error {
			if m.User != "" && f.Secret("password") != settings.Usable {
				f.RefuseSecret("password", "mail_no_password", "user")
			}
			return nil
		}
	})
	tag = view[mail](t, a.call(t, http.MethodGet, "mail", "", "")).Tag
	view[mail](t, a.call(t, http.MethodPut, "mail", tag, `{"value":{"host":"one","user":"ada","port":26,"headers":{}},"secrets":{"password":"x"}}`))
	got := strict.call(t, http.MethodPost, "import", "", a.call(t, http.MethodGet, "export", "", "").body)
	if got.status != http.StatusOK || !strings.Contains(got.body, `"secrets_missing":["mail.password"]`) {
		t.Errorf("%d %s, want the file taken and the password asked for", got.status, got.body)
	}
	v := view[mail](t, strict.call(t, http.MethodGet, "mail", "", ""))
	if got := strict.call(t, http.MethodPut, "mail", v.Tag, `{"value":{"host":"one","user":"ada","port":27,"headers":{}}}`); got.status != http.StatusOK {
		t.Errorf("another field beside a password that is still to be typed: %d %s", got.status, got.body)
	}
}

// A section with calls of the app's own has none here, and a file brings it in
// under its right and its rule all the same.
func TestASectionWithCallsOfTheAppsOwn(t *testing.T) {
	a := newApp(t, func(s *settingsapi.Set) {
		row, _ := s.Rows[0].(*settingsapi.Section[mail, mailSecrets])
		row.OwnCalls = true
	})
	if got := a.call(t, http.MethodGet, "mail", "", ""); got.status != http.StatusNotFound {
		t.Errorf("settings.mail.get: %d %s, want no such call", got.status, got.body)
	}
	file := a.call(t, http.MethodGet, "export", "", "").body
	a.lacks = "connections"
	if got := a.call(t, http.MethodPost, "import", "", file); got.code != settingsapi.CodeRightMissing {
		t.Errorf("the import without the section's right: %d %s", got.status, got.body)
	}
}

// Saving stands in front of every write, also of one that would change nothing,
// and its refusal is one of the call's own.
func TestSavingIsAskedInEveryWrite(t *testing.T) {
	var refuses bool
	var heard []string
	var a *app
	a = newApp(t, func(s *settingsapi.Set) {
		s.Codes = []errcode.Code{"scan_no_mail"}
		s.Saving = func(ctx context.Context, tx *sqlitestore.Tx) error {
			m, err := a.mail.Get(ctx, tx) // it reads the file as it was
			heard = append(heard, "saving over "+string(m.Host))
			if refuses {
				return &httpwire.Error{Code: "scan_no_mail", Message: "no longer an owner"}
			}
			return err
		}
	})
	const body = `{"value":{"headers":{},"host":"one","user":"","port":26}}`
	v := view[mail](t, a.call(t, http.MethodGet, "mail", "", ""))
	if got := a.call(t, http.MethodPost, "mail/check", "", body); got.status != http.StatusOK || len(heard) != 0 {
		t.Errorf("a check, which writes nothing: %d %s, and Saving heard %q", got.status, got.body, heard)
	}
	view[mail](t, a.call(t, http.MethodPut, "mail", v.Tag, body))
	view[mail](t, a.call(t, http.MethodPut, "mail", v.Tag, body))
	file := a.call(t, http.MethodGet, "export", "", "").body
	if got := a.call(t, http.MethodPost, "import", "", file); got.status != http.StatusOK {
		t.Fatalf("the import: %d %s", got.status, got.body)
	}
	if want := []string{"saving over ", "saving over one", "saving over one"}; !slices.Equal(heard, want) {
		t.Errorf("a save, its repeat and a file: Saving heard %q, want %q", heard, want)
	}

	refuses = true
	saved := len(a.saved)
	now := view[mail](t, a.call(t, http.MethodGet, "mail", "", ""))
	for name, got := range map[string]answer{
		"a save":                   a.call(t, http.MethodPut, "mail", now.Tag, `{"value":{"headers":{},"host":"two","user":"","port":26}}`),
		"a repeat":                 a.call(t, http.MethodPut, "mail", v.Tag, body),
		"a file":                   a.call(t, http.MethodPost, "import", "", file),
		"a section with no Codes":  a.call(t, http.MethodPut, "site", view[site](t, a.call(t, http.MethodGet, "site", "", "")).Tag, `{"value":{"address":"x"}}`),
		"a file that changes none": a.call(t, http.MethodPost, "import", "", newApp(t).call(t, http.MethodGet, "export", "", "").body),
	} {
		if got.code != "scan_no_mail" {
			t.Errorf("%s while Saving refuses: %d %s", name, got.status, got.body)
		}
	}
	if after := view[mail](t, a.call(t, http.MethodGet, "mail", "", "")); !reflect.DeepEqual(after, now) || len(a.saved) != saved {
		t.Errorf("after the refusals: %+v and %d calls of Saved, want %+v and %d", after, len(a.saved), now, saved)
	}
	table := a.api.Table()
	for i := range table.Endpoints {
		ep := &table.Endpoints[i]
		writes := strings.HasSuffix(ep.Name, ".save") || strings.HasSuffix(ep.Name, ".import") || strings.HasSuffix(ep.Name, ".confirm")
		if !strings.HasSuffix(ep.Name, ".check") && ep.Name != "settings.scan.save" && slices.Contains(ep.Errors, "scan_no_mail") != writes {
			t.Errorf("%s publishes %v, want Saving's code where the call writes", ep.Name, ep.Errors)
		}
	}
}

// The app hears of what has landed before the page does, and not of what has
// not.
func TestLandedRunsBeforeTheAnswer(t *testing.T) {
	var a *app
	var heard []string
	var leave context.CancelFunc
	var rec *httptest.ResponseRecorder
	a = newApp(t, func(s *settingsapi.Set) {
		s.Landed = func(ctx context.Context) error {
			if rec.Body.Len() > 0 {
				t.Error("the page has its answer before the app knows")
			}
			db, err := s.File()
			if err != nil {
				t.Fatal(err)
			}
			leave() // the page is gone, and what follows from the save goes on
			var m mail
			if err := db.Read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) (err error) { m, err = a.mail.Get(ctx, tx); return err }); err != nil {
				t.Errorf("what has landed cannot be read: %v", err)
			}
			heard = append(heard, string(m.Host))
			return nil
		}
	})
	send := func(method, path, tag, body string) (status int) {
		r := a.request(t, method, path, tag, body)
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		leave = cancel
		rec = httptest.NewRecorder()
		a.api.ServeHTTP(rec, r.WithContext(ctx))
		return rec.Code
	}
	const body = `{"value":{"headers":{},"host":"one","user":"","port":26}}`
	first := view[mail](t, a.call(t, http.MethodGet, "mail", "", "")).Tag
	for _, step := range []struct {
		name, method, path, tag, body string
		status                        int
		heard                         []string
	}{
		{"a save", http.MethodPut, "mail", first, body, http.StatusOK, []string{"one"}},
		{"its repeat", http.MethodPut, "mail", first, body, http.StatusOK, []string{"one"}},
		{"another save under the old tag", http.MethodPut, "mail", first, strings.Replace(body, "one", "two", 1), http.StatusPreconditionFailed, nil},
		{"a refused save", http.MethodPut, "mail", "now", strings.Replace(body, `"user":""`, `"user":"root"`, 1), http.StatusBadRequest, nil},
		{"a refused file", http.MethodPost, "import", "", "{}", http.StatusUnprocessableEntity, nil},
	} {
		heard = nil
		if step.tag == "now" {
			step.tag = view[mail](t, a.call(t, http.MethodGet, "mail", "", "")).Tag
		}
		if got := send(step.method, step.path, step.tag, step.body); got != step.status || !slices.Equal(heard, step.heard) {
			t.Errorf("%s: %d, and Landed heard %q, want %d and %q", step.name, got, heard, step.status, step.heard)
		}
	}
	file := a.call(t, http.MethodGet, "export", "", "").body
	heard = nil
	if got := send(http.MethodPost, "import", "", strings.Replace(file, "one", "three", 1)); got != http.StatusOK || !slices.Equal(heard, []string{"three"}) {
		t.Errorf("a file: %d, and Landed heard %q, want the new value", got, heard)
	}
}

// Nobody reads that a save is done while the app does not go by it, and of two
// saves the newer one is taken over last.
func TestTheAppTakesASaveOver(t *testing.T) {
	const body = `{"value":{"headers":{},"host":"one","user":"","port":26}}`
	var a *app
	var takeOver func() error
	a = newApp(t, func(s *settingsapi.Set) { s.Landed = func(context.Context) error { return takeOver() } })
	host := func() text { return view[mail](t, a.call(t, http.MethodGet, "mail", "", "")).Value.Host }

	tag := view[mail](t, a.call(t, http.MethodGet, "mail", "", "")).Tag
	for name, f := range map[string]func() error{"an error": func() error { return sqlitestore.ErrClosed }, "a panic": func() error { panic("made-up") }} {
		takeOver = f
		if got := a.call(t, http.MethodPut, "mail", tag, body); got.status != http.StatusInternalServerError || got.code != httpwire.CodeInternalError {
			t.Errorf("%s: %d %s, want internal_error, which does not say that nothing was saved", name, got.status, got.body)
		}
		if is := host(); is != "one" {
			t.Errorf("%s: the file has %q, want what was saved", name, is)
		}
	}
	var now text
	takeOver = func() error { now = host(); return nil }
	saved := view[mail](t, a.call(t, http.MethodPut, "mail", tag, body))
	if saved.Value.Host != "one" || now != "one" {
		t.Errorf("the save sent again: %+v, and the app goes by %q", saved, now)
	}

	// The first one is slow, and a second save lands meanwhile.
	var runs atomic.Int32
	var older sync.WaitGroup
	begun, second := make(chan struct{}), make(chan struct{})
	takeOver = func() error {
		is := host()
		if runs.Add(1) == 1 {
			close(begun)
			for host() != "three" {
				time.Sleep(time.Millisecond)
			}
			select {
			case <-second: // only without the lock
			case <-time.After(100 * time.Millisecond):
			}
		} else {
			defer close(second)
		}
		now = is
		return nil
	}
	first := a.request(t, http.MethodPut, "mail", saved.Tag, strings.Replace(body, "one", "two", 1))
	older.Go(func() { a.api.ServeHTTP(httptest.NewRecorder(), first) })
	<-begun
	view[mail](t, a.call(t, http.MethodPut, "mail", view[mail](t, a.call(t, http.MethodGet, "mail", "", "")).Tag, strings.Replace(body, "one", "three", 1)))
	older.Wait()
	if now != "three" {
		t.Errorf("after two saves the app goes by %q, want the newer one", now)
	}
}

// A form says how many things a save concerns, and a file that is taken in warns
// of nothing.
func TestAWarningOfTheSettingsSaysHowMany(t *testing.T) {
	a := newApp(t, func(s *settingsapi.Set) {
		r, _ := s.Rows[0].(*settingsapi.Section[mail, mailSecrets])
		r.Rule = func(_ context.Context, _ sqlitestore.Queryer, f *settingsapi.Findings, _ *mail, m mail) error {
			f.WarnCount("mail_in_the_open", int(m.Port)-25)
			return nil
		}
	})
	for port, want := range map[string]string{"28": `"warnings":[{"code":"mail_in_the_open","count":3}]`, "25": `"warnings":[]`} {
		got := a.call(t, http.MethodPost, "mail/check", "", `{"value":{"headers":{},"host":"m","user":"","port":`+port+`}}`)
		if got.status != http.StatusOK || !strings.Contains(got.body, want) {
			t.Errorf("port %s: %d %s, want %s", port, got.status, got.body, want)
		}
	}
	if got := a.call(t, http.MethodPost, "import", "", a.call(t, http.MethodGet, "export", "", "").body); got.status != http.StatusOK {
		t.Errorf("a file: %d %s", got.status, got.body)
	}
}

// A section of the installation can ask for more than the others: only its own
// save does, and no file of settings gets past it.
// Somebody gives an API key one right alone. It reads each section that it may save, and no
// other one.
func TestAKeyWithOneRightReadsWhatItSaves(t *testing.T) {
	a := newApp(t, func(s *settingsapi.Set) {
		r, _ := s.Rows[2].(*settingsapi.Section[scan, settingsapi.NoSecrets])
		r.ReadRight = "history_read"
	})
	httpwiretest.AccessReads(t, a.api)
	a.key = true
	saves := map[string]string{"settings": "site scan", "connections": "mail", "read": "", "history_read": "", "other": ""}
	reads := map[string]string{"settings": "site scan", "connections": "mail", "read": "mail site", "history_read": "scan", "other": ""}
	values := map[string]string{"mail": `{"value":{"headers":{},"user":"","host":"","port":26}}`, "site": `{"value":{"address":"a.example.org"}}`, "scan": `{"value":{"hours":24,"report":false}}`}
	for _, right := range []string{"settings", "connections", "read", "history_read", "other"} {
		a.only = right
		for section, value := range values {
			got := a.call(t, http.MethodGet, section, "", "")
			if want := slices.Contains(strings.Fields(reads[right]), section); (got.status == http.StatusOK) != want {
				t.Errorf("a key with %s alone reads %s: %d %s", right, section, got.status, got.body)
			}
			var v struct {
				Tag string `json:"tag"`
			}
			_ = json.Unmarshal([]byte(got.body), &v) // a refusal has none
			got = a.call(t, http.MethodPut, section, cmp.Or(v.Tag, "x"), value)
			if want := slices.Contains(strings.Fields(saves[right]), section); (got.status == http.StatusOK) != want {
				t.Errorf("a key with %s alone saves %s: %d %s", right, section, got.status, got.body)
			}
		}
	}
}

// Another right that opens the set's reads opens no section with a right of its own.
func TestASectionWithARightOfItsOwnIsOpenedByNoOther(t *testing.T) {
	a := newApp(t, func(s *settingsapi.Set) {
		s.Read.Or = []string{"audit"}
		r, _ := s.Rows[2].(*settingsapi.Section[scan, settingsapi.NoSecrets])
		r.ReadRight = "history_read"
	})
	want := map[string][]string{
		"settings.sections": {"read", "audit"}, "settings.site.get": {"read", "audit", "settings"},
		"settings.mail.get": {"read", "audit", "connections"}, "settings.scan.get": {"history_read", "settings"},
	}
	for _, ep := range a.api.Table().Endpoints {
		if w, ok := want[ep.Name]; ok && !slices.Equal(ep.Access.Scopes(), w) {
			t.Errorf("%s opens with %q, want %q", ep.Name, ep.Access.Scopes(), w)
		}
		delete(want, ep.Name)
	}
	if len(want) > 0 {
		t.Errorf("no such calls: %v", want)
	}
}

func TestASectionWithAnAccessOfItsOwn(t *testing.T) {
	person := httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, Scope: "admin", PersonOnly: true, RecentAuth: httpwire.RecentFullSignIn}
	siteRow := func(s *settingsapi.Set) *settingsapi.Section[site, settingsapi.NoSecrets] {
		i := slices.IndexFunc(s.Rows, func(r settingsapi.Row) bool {
			_, is := r.(*settingsapi.Section[site, settingsapi.NoSecrets])
			return is
		})
		r, _ := s.Rows[i].(*settingsapi.Section[site, settingsapi.NoSecrets])
		return r
	}
	a := newApp(t, func(s *settingsapi.Set) { siteRow(s).SaveAccess = person })
	for _, ep := range a.api.Table().Endpoints {
		if want := ep.Name == "settings.site.save" || ep.Name == "settings.confirm"; (ep.Access.RecentAuth != 0) != want {
			t.Errorf("%s asks for %+v", ep.Name, ep.Access)
		}
		if ep.Name == "settings.site.get" && len(ep.Access.Or) != 0 {
			t.Errorf("a key reads what only a person may save: %+v", ep.Access)
		}
	}
	var set settingsapi.Set
	newApp(t, func(s *settingsapi.Set) { set = *s })
	siteRow(&set).SaveAccess = httpwire.Access{PersonOnly: true, Scope: "admin"}
	adapter, err := settingsapi.Adapter(set)
	if err != nil {
		t.Fatal(err)
	}
	for _, ep := range adapter.Endpoints {
		if ep.Name == "settings.site.save" && ep.Access.Class != 0 {
			t.Errorf("an access without a class became %+v", ep.Access)
		}
	}
	for name, edit := range map[string]func(*settingsapi.Set){
		"a section that a file changes": func(s *settingsapi.Set) {
			r, _ := s.Rows[0].(*settingsapi.Section[mail, mailSecrets])
			r.SaveRight, r.SaveAccess = "", person
		},
		"two rights":    func(s *settingsapi.Set) { r := siteRow(s); r.SaveAccess, r.SaveRight = person, "other" },
		"nobody to ask": func(s *settingsapi.Set) { siteRow(s).SaveAccess = person; s.May = nil },
	} {
		var set settingsapi.Set
		newApp(t, func(s *settingsapi.Set) { set = *s })
		set.Rows = slices.Clone(set.Rows)
		edit(&set)
		if _, err := settingsapi.Adapter(set); err == nil || !strings.Contains(err.Error(), "SaveAccess") {
			t.Errorf("%s: %v, want it refused", name, err)
		}
	}
}
