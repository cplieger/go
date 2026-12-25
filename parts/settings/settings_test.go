package settings_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/copies"
	"github.com/cplieger/bolttable/v2/settings"
	"github.com/cplieger/go/api"
	copycalls "github.com/cplieger/go/parts/copies"
	calls "github.com/cplieger/go/parts/settings"
)

type feed struct {
	URL string          `json:"url" min:"1" max:"99" form:"address"`
	Key settings.Secret `json:"key,omitempty" for:"url"` //nolint:modernize // api reads from it that the field may be left out
}

type look struct {
	Dark bool `json:"dark"`
}

// tooDark makes the look refuse to be dark, from inside a save.
var tooDark atomic.Bool

type app struct {
	*httptest.Server
	stored *settings.Section[feed]
	db     *bolttable.DB
	set    *copies.Set
}

// full is a refusal of the look's own.
var full = api.Code{Name: "too_dark", Status: 409, About: "It is dark already."}

// start serves two sections: feed, whose reading needs feed.read, and look,
// which anybody signed in reads. The key of a caller is the list of what they
// hold.
func start(t *testing.T) *app {
	t.Helper()
	schema := bolttable.Must(bolttable.NewSchema("t"))
	all := bolttable.Must(settings.New(bolttable.Must(schema.Namespace("app", bolttable.NamespaceOptions{ID: "app"})), "app.settings"))
	a := bolttable.Must(settings.Define(all, "feed", settings.Options[feed]{About: "The feed.", Read: "feed.read", Edit: "feed.edit", Default: feed{URL: "https://a.example"}}))
	b := bolttable.Must(settings.Define(all, "look", settings.Options[look]{About: "The look.", Read: api.SignedIn, Edit: "look.edit", Within: func(_ context.Context, _ *bolttable.Tx, _, v *look) error {
		if v.Dark && tooDark.Load() {
			return api.Refuse(full, "")
		}
		return nil
	}}))
	db, err := bolttable.Open(t.Context(), filepath.Join(t.TempDir(), "t.db"), schema, bolttable.Options{Name: "t"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, end := context.WithTimeout(context.Background(), 5*time.Second)
		defer end()
		if err := db.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	changes := api.NewChanges("1")
	perms := []api.Permission{}
	for _, p := range []string{"feed.read", "feed.edit", "look.edit"} {
		perms = append(perms, api.Permission{Name: p, About: "x"})
	}
	perms = append(perms, api.Permission{Name: "feed.secrets", About: "x", Grave: true}, copycalls.Restore)
	set := &copies.Set{App: "t", Version: "1", Folder: filepath.Join(t.TempDir(), "copies"), Stores: []copies.Store{{DB: db, Name: "t.db"}}}
	h, err := api.New(api.Config{
		Title: "t", Version: "1.0", Permissions: perms, Changes: changes, FieldCodes: calls.FieldCodes,
		Calls: calls.Calls(calls.Config{All: all, DB: db, Changes: changes, Copies: &copycalls.Config{Set: set, DB: db}}, calls.Of(a, "feed.secrets"), calls.Of(b, "", full)),
		Guard: func(r *http.Request, need string) (*api.Who, error) {
			holds := strings.Fields(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			if need != api.SignedIn && !slices.Contains(holds, need) {
				e := api.Refuse(api.PermissionNeeded, "")
				e.Detail = map[string]any{"permission": need}
				return nil, e
			}
			return &api.Who{Context: context.Background(), ID: "1", Name: "ann", Holds: holds}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(h.Bare())
	t.Cleanup(func() { h.Stop(); s.Close() })
	return &app{s, a, db, set}
}

func (a *app) ask(t *testing.T, holds, method, path, body, tag string) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(method, a.URL+"/api/settings"+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer x "+holds)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if tag != "" {
		req.Header.Set("If-Match", tag)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b), res.Header.Get("ETag")
}

const every = "feed.read feed.edit look.edit"

// Before the first save there is no time to show, and by says that nobody was there.
func TestNobodyHasSavedYet(t *testing.T) {
	a := start(t)
	code, before, tag := a.ask(t, every, "GET", "/feed", "", "")
	if code != 200 || strings.Contains(before, `"at"`) || !strings.Contains(before, `"by":""`) {
		t.Errorf("before: %d %s, want no time and an empty by", code, before)
	}
	if code, after, _ := a.ask(t, every, "PUT", "/feed", `{"url":"https://a.example","key":{"value":"hidden"}}`, tag); code != 200 || !strings.Contains(after, `"at":"20`) || !strings.Contains(after, `"by":"ann"`) {
		t.Errorf("after: %d %s, want when and who", code, after)
	}
}

// Each sees and changes only what they may.
func TestWhoMay(t *testing.T) {
	a := start(t)
	_, _, tag := a.ask(t, every, "GET", "/feed", "", "")
	if s, b, _ := a.ask(t, every, "PUT", "/feed", `{"url":"https://a.example","key":{"value":"hidden"}}`, tag); s != 200 || !strings.Contains(b, `"key":{"set":true}`) || !strings.Contains(b, `"by":"ann"`) {
		t.Fatal(s, b)
	}
	_, export, _ := a.ask(t, every, "GET", "/export", "", "")
	for _, c := range []struct {
		what, holds, method, path, body string
		status                          int
		says, not                       string
	}{
		{"all sections", every, "GET", "", "", 200, `"name":"feed"`, "hidden"},
		{"only the look", "", "GET", "", "", 200, `"name":"look"`, `"name":"feed"`},
		{"the history", every, "GET", "/history", "", 200, `"section":"feed"`, "hidden"},
		{"nothing of the feed's history", "", "GET", "/history", "", 200, `"items":[]`, "feed"},
		{"no export of half of it", "", "GET", "/export", "", 403, `"permission":"feed.read"`, "example"},
		{"no saving", "feed.read", "PUT", "/feed", `{"url":"https://b.example"}`, 403, `"permission":"feed.edit"`, ""},
		{"no trying", "feed.read", "POST", "/feed/try", `{"url":"https://b.example"}`, 403, `"permission":"feed.edit"`, ""},
		{"no import over it", "look.edit", "POST", "/import", export, 403, `"permission":"feed.edit"`, ""},
		{"an import of what is there", every, "POST", "/import?dry=true", export, 200, `"changes":[]`, ""},
		{"a section nobody knows", every, "POST", "/import", `{"settings":"app.settings","made":"2026-12-24T00:00:00Z","sections":{"other":{"form":1,"value":{}}}}`, 400, `"path":"sections.other","code":"unknown"`, ""},
	} {
		s, b, _ := a.ask(t, c.holds, c.method, c.path, c.body, tag)
		if s != c.status || !strings.Contains(b, c.says) || c.not != "" && strings.Contains(b, c.not) {
			t.Errorf("%s: %d %s", c.what, s, b)
		}
	}
	if strings.Contains(export, "hidden") {
		t.Error("the secret is in the export")
	}
}

// A stored secret goes to another address only by somebody who may do that.
func TestSecretStaysAtItsAddress(t *testing.T) {
	a := start(t)
	_, _, tag := a.ask(t, every, "GET", "/feed", "", "")
	_, _, tag = a.ask(t, every, "PUT", "/feed", `{"url":"https://a.example","key":{"value":"hidden"}}`, tag)
	const moved = `{"url":"https://evil.example","key":{"set":true}}`
	for _, c := range [][2]string{{"PUT", "/feed"}, {"POST", "/feed/try"}} {
		if s, b, _ := a.ask(t, every, c[0], c[1], moved, tag); s != 400 || !strings.Contains(b, `"path":"key","code":"secret_needed"`) {
			t.Error(c, s, b)
		}
	}
	if s, b, _ := a.ask(t, every+" feed.secrets", "PUT", "/feed", moved, tag); s != 200 {
		t.Error(s, b)
	}
	if cur, err := a.stored.Read(t.Context(), a.db); err != nil || cur.Value.Key.Text() != "hidden" || cur.Value.URL != "https://evil.example" {
		t.Error("the secret did not go along:", err)
	}
	if s, b, _ := a.ask(t, every, "PUT", "/feed", `{"url":"https://a.example"}`, tag); s != 412 {
		t.Error("over a save it did not see:", s, b)
	}
}

// Open pages hear which section was saved, and nothing of a mere try.
func TestTells(t *testing.T) {
	a := start(t)
	req, _ := http.NewRequest(http.MethodGet, a.URL+"/api/changes", nil)
	req.Header.Set("Authorization", "Bearer x")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	lines := bufio.NewScanner(res.Body)
	next := func() (m api.ChangeMessage) {
		for lines.Scan() {
			if d, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
				_ = json.Unmarshal([]byte(d), &m)
				return m
			}
		}
		t.Fatal("the line ended")
		return m
	}
	if m := next(); m.What != "ready" {
		t.Fatal(m)
	}
	a.ask(t, every, "POST", "/feed/try", `{"url":"https://b.example"}`, "")
	_, _, tag := a.ask(t, every, "GET", "/look", "", "")
	a.ask(t, every, "PUT", "/look", `{"dark":true}`, tag)
	if m := next(); m.Kind != calls.Kind || m.ID != "look" {
		t.Error(m)
	}
}

// The settings alone come back from a copy, secrets too, for whoever may
// restore and may change every section, and a refusal of a section stays one.
func TestFromCopy(t *testing.T) {
	a := start(t)
	defer tooDark.Store(false)
	put := func(path, body string) {
		t.Helper()
		_, _, tag := a.ask(t, every, "GET", path, "", "")
		if s, b, _ := a.ask(t, every, "PUT", path, body, tag); s != 200 {
			t.Fatal(s, b)
		}
	}
	put("/feed", `{"url":"https://a.example","key":{"value":"hidden"}}`)
	put("/look", `{"dark":true}`)
	made, err := a.set.Make(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	put("/feed", `{"url":"https://b.example","key":{"value":"other"}}`)
	put("/look", `{"dark":false}`)

	const restorer = every + " copies.restore"
	from := "/from-copy/" + made.Name
	for _, c := range []struct {
		what, holds, path string
		status            int
		says              string
	}{
		{"without the grave permission", every, from, 403, `"permission":"copies.restore"`},
		{"without the right to one section", "feed.read feed.edit copies.restore", from, 403, `"permission":"look.edit"`},
		{"a copy nobody made", restorer, "/from-copy/20200101-000000", 404, "no_such_copy"},
		{"only asked", restorer, from + "?dry=true", 200, `"path":"look.dark"`},
	} {
		if s, b, _ := a.ask(t, c.holds, "POST", c.path, "", ""); s != c.status || !strings.Contains(b, c.says) || strings.Contains(b, "hidden") {
			t.Errorf("%s: %d %s", c.what, s, b)
		}
	}
	tooDark.Store(true)
	if s, b, _ := a.ask(t, restorer, "POST", from, "", ""); s != 409 || !strings.Contains(b, "too_dark") {
		t.Error("the section's own refusal:", s, b)
	}
	if cur, err := a.stored.Read(t.Context(), a.db); err != nil || cur.Value.Key.Text() != "other" {
		t.Error("something changed before it was wanted:", cur.Value.URL, err)
	}
	tooDark.Store(false)
	if s, b, _ := a.ask(t, restorer, "POST", from, "", ""); s != 200 || strings.Contains(b, "hidden") {
		t.Error(s, b)
	}
	if cur, err := a.stored.Read(t.Context(), a.db); err != nil || cur.Value.Key.Text() != "hidden" || cur.Value.URL != "https://a.example" || cur.By != "ann" {
		t.Error("not as in the copy:", cur.Value.URL, cur.By, err)
	}

	if err := os.WriteFile(filepath.Join(a.set.Path(made.Name), "t.db"), []byte("rubbish"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, b, _ := a.ask(t, restorer, "POST", from, "", ""); s != 409 || !strings.Contains(b, "copy_damaged") {
		t.Error("a damaged copy:", s, b)
	}
}

// An import that a section refuses says so, too.
func TestImportRefusedByASection(t *testing.T) {
	a := start(t)
	defer tooDark.Store(false)
	tooDark.Store(true)
	s, b, _ := a.ask(t, every, "POST", "/import", `{"settings":"app.settings","made":"2026-12-24T00:00:00Z","sections":{"look":{"form":1,"value":{"dark":true}}}}`, "")
	if s != 409 || !strings.Contains(b, "too_dark") {
		t.Error(s, b)
	}
}
