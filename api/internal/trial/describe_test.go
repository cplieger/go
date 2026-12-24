package trial

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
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
		var small bytes.Buffer
		_ = json.Compact(&small, []byte(c.file))
		if same := bytes.Equal(h.Describe(), small.Bytes()); same != c.fits || strings.Contains(string(h.Describe()), comment) != c.fits || strings.Contains(log.String(), "Config.Description") == c.fits {
			t.Errorf("%s: handed out %v, want %v; log %q", what, same, c.fits, log)
		}
		w := httptest.NewRecorder()
		h.Bare().ServeHTTP(w, httptest.NewRequest("GET", "/api/health", nil))
		if w.Code != 200 {
			t.Error(what, "stops the app")
		}
	}
}
