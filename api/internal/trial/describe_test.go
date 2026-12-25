package trial

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/cplieger/go/api"
)

// An agent with an address and a key finds every call without anything else,
// also where neither Go nor the source is.
func TestDescribesItself(t *testing.T) {
	t.Setenv("PATH", "")
	e := start(t)
	if _, _, err := e.api.Generate(); err == nil {
		t.Fatal("the source is still here, so this test proves nothing")
	}
	a := e.do(t, "GET", "/api/openapi.json", "", read)
	if a.status != 200 || a.body != string(e.api.Describe()) || a.head.Get("Content-Type") != "application/json" || !strings.Contains(a.body, `"Saves a title."`) {
		t.Errorf("%d %s %.300s", a.status, a.head.Get("Content-Type"), a.body)
	}
	if again := e.do(t, "GET", "/api/openapi.json", "", read, "If-None-Match: "+a.head.Get("ETag")); again.status != 304 {
		t.Error("unchanged:", again.status)
	}
	if stranger := e.do(t, "GET", "/api/openapi.json", ""); stranger.status != 401 {
		t.Error("a stranger:", stranger.status)
	}
}

// The embedded file is handed out with its comments while it fits, and never
// once it says something else than the app does.
func TestEmbeddedDescription(t *testing.T) {
	t.Parallel()
	h, err := api.New(NewApp(0).Config())
	if err != nil {
		t.Fatal(err)
	}
	file, _, err := h.Generate()
	if err != nil {
		t.Fatal(err)
	}
	const comment = "Goes up with every save."
	for what, c := range map[string]struct {
		file string
		fits bool
	}{
		"as written":           {string(file), true},
		"another comment":      {strings.Replace(string(file), comment, comment+" Always.", 1), true},
		"a limit less":         {strings.Replace(string(file), `"maxLength": 500`, `"maxLength": 50`, 1), false},
		"a call less":          {strings.Replace(string(file), `"/api/me"`, `"/api/whoami"`, 1), false},
		"another sentence":     {strings.Replace(string(file), "Saves a title.", "Deletes a title.", 1), false},
		"a field nobody has":   {strings.Replace(string(file), `"revision": {`, `"description": {"type": "string"}, "revision": {`, 1), false},
		"the version before":   {strings.Replace(string(file), `"version": "1.3"`, `"version": "1.2"`, 1), false},
		"nothing that is JSON": {"{", false},
	} {
		if what != "as written" && c.file == string(file) {
			t.Fatal(what, "changed nothing")
		}
		log := &lines{}
		cfg := NewApp(0).Config()
		cfg.Log, cfg.Description = slog.New(slog.NewTextHandler(log, nil)), []byte(c.file)
		h, err := api.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		h.Bare() // as an app that serves
		var small bytes.Buffer
		_ = json.Compact(&small, []byte(c.file))
		if same := bytes.Equal(h.Describe(), small.Bytes()); same != c.fits || strings.Contains(string(h.Describe()), comment) != c.fits || strings.Contains(log.String(), "Config.Description") == c.fits {
			t.Errorf("%s: handed out %v, want %v; log %q", what, same, c.fits, log)
		}
		w := httptest.NewRecorder()
		h.Bare().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/health", nil))
		if w.Code != 200 {
			t.Error(what, "stops the app")
		}
	}
}

// A description of older calls is said once the calls are served, not in the
// run that writes it anew.
func TestOutdatedDescription(t *testing.T) {
	t.Parallel()
	log := &lines{}
	h, err := api.New(api.Config{Title: "t", Version: "1.0", Log: slog.New(slog.NewTextHandler(log, nil)), Description: []byte(`{"paths":{}}`), Calls: []api.Call{
		{Name: "x.get", Method: "GET", Path: "/a", Needs: api.Public, About: "x", Handle: api.Do(nothing[none])},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.Generate(); err != nil || log.String() != "" {
		t.Error("the run that repairs it:", err, log.String())
	}
	h.Bare()
	h.Bare()
	if n := strings.Count(log.String(), "Config.Description is not of these calls"); n != 1 {
		t.Error("said", n, "times:", log.String())
	}
}

// What a person or a frugal agent reads instead of the JSON.
func TestReference(t *testing.T) {
	t.Parallel()
	e := start(t)
	a := e.do(t, "GET", "/api/reference", "", read)
	if a.status != 200 || a.head.Get("Content-Type") != "text/plain; charset=utf-8" || len(a.body)*3 > len(e.api.Describe())*2 {
		t.Errorf("%d %s, %d bytes; the description has %d", a.status, a.head.Get("Content-Type"), len(a.body), len(e.api.Describe()))
	}
	for _, part := range []string{
		"# Trial, version 1.3 of its calls\n\nSend your key",
		"- `people.manage`: Add, change and remove people. (grave, fresh)\n",
		"\n\ngrave: a key holds it only when it was named for it.\nfresh: a person signs in again for it.\n",
		"### titles.save\n\n`PUT /api/titles/{id}` needs titles.edit. Saves a title.\n",
		"- header If-Match: string. The ETag header of the answer to titles.get, as it came.",
		"- path id: integer, from 1\n",
		"- answers 200: Title with ETag\n",
		"- refuses with: no_such_title, changed, tag_needed\n",
		"From every call that needs a key or sign-in: other_caller, sign_in_needed.\nFrom every call that needs a permission: fresh_sign_in_needed, permission_needed.\nFrom every call that is no GET: other_site, too_large, too_slow, wrong_content_type.\n",
		"`GET /api/health` is open to everybody. Says",
		"- query limit: integer, 1 to 200 (may be left out)",
		"- old after a change of: titles\n",
		"- answers 200: image/png\n",
		"- answers 200: Note as text/event-stream. Server-sent events",
		"- waits up to 2 s\n",
		"### Language\n\nIn answers new words may come.\n\nOne of en, fr, de.\n",
		"- tags: list of string, up to 10 entries\n",
		"From every call: internal_error, not_found, wrong_method, ",
		"- `changed` (412): It changed since you read it. Read again.\n",
		"- `not_integer`: Send a whole number.\n",
	} {
		if !strings.Contains(a.body, part) {
			t.Errorf("the reference lacks %q", part)
		}
	}
	if stranger := e.do(t, "GET", "/api/reference", ""); stranger.status != 401 {
		t.Error("a stranger:", stranger.status)
	}
	links := e.do(t, "GET", "/.well-known/api-catalog", "")
	if links.status != 200 || links.head.Get("Content-Type") != "application/linkset+json" || !strings.Contains(links.body, `"/api/openapi.json"`) || strings.Contains(links.body, "Trial") {
		t.Errorf("the catalogue: %d %v %s", links.status, links.head, links.body)
	}
	if dir := os.Getenv("PAGE_DIR"); dir != "" {
		_ = os.WriteFile(filepath.Join(dir, "reference.md"), []byte(a.body), 0o600)
	}
}

// Every fault a request can have is in the list, or nobody could look it up.
func TestFieldCodesAreListed(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"decode.go", "once.go"} {
		b, err := os.ReadFile("../../" + file)
		if err != nil {
			t.Fatal(err)
		}
		found := regexp.MustCompile(`(?:k\.add\([^\n]*, "([a-z_]+)", (?:nil|s)\)|(?:Code: |Faulty\([^\n]*, )"([a-z_]+)")`).FindAllStringSubmatch(string(b), -1)
		if len(found) == 0 {
			t.Error("none found in", file)
		}
		for _, m := range found {
			if code := m[1] + m[2]; api.FieldCodes[code] == "" {
				t.Errorf("%s: %q is not in FieldCodes", file, code)
			}
		}
	}
}

// A save whose tag no caller can know stops the start; a field that holds the
// tag is enough.
func TestTagNobodyKnows(t *testing.T) {
	t.Parallel()
	type blind struct{ Read api.IfMatch }
	type named struct {
		Read api.IfMatch `from:"revision"`
	}
	guard := func(*http.Request, string) (*api.Who, error) { return nil, nil }
	try := func(h api.Handler) (*api.API, error) {
		return api.New(api.Config{Title: "t", Version: "1.0", Guard: guard, Calls: []api.Call{one("PUT", "/a", h)}})
	}
	if _, err := try(api.Do(func(context.Context, blind) (api.None, error) { return api.None{}, nil })); err == nil || !strings.Contains(err.Error(), "nobody can know its IfMatch") {
		t.Error(err)
	}
	h, err := try(api.Do(func(context.Context, named) (api.None, error) { return api.None{}, nil }))
	if err != nil || !strings.Contains(string(h.Describe()), "The revision of what you last read, in double quotes.") {
		t.Error(err)
	}
}
