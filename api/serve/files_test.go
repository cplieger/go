package serve

import (
	"compress/gzip"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cplieger/go/api"
)

// An address inside the page answers with the page, anything else that is no
// file is missing.
func TestFiles(t *testing.T) {
	file := func(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }
	r := serving(t, atHome, func(c *Config) {
		c.Page = nil
		c.Files = fstest.MapFS{"index.html": file("the page"), "assets/app-3f9c2b1a.js": file("run()"), "icon.svg": file("<svg/>"), "photo.jpg": file("a photo"), "assets/my-application.js": file("old()"), "service-3f9c2b1a.js": file("sw()"), ".env": file("secret"), "assets/.map": file("secret")}
	})
	enc := "https://" + r.s.HTTPS.String()
	const person = "Accept: text/html,application/xhtml+xml,*/*;q=0.8"
	for _, c := range []struct {
		what, path string
		heads      []string
		status     int
		says, kind string
		keeps      string
	}{
		{"the page", "/", []string{person}, 200, "the page", "text/html; charset=utf-8", "no-cache"},
		{"an address inside it", "/settings/log", []string{person}, 200, "the page", "text/html; charset=utf-8", "no-cache"},
		{"with a dot in it", "/titles/a.b", []string{person}, 200, "the page", "text/html; charset=utf-8", "no-cache"},
		{"a folder", "/assets", []string{person}, 200, "the page", "text/html; charset=utf-8", "no-cache"},
		{"a script", "/assets/app-3f9c2b1a.js", nil, 200, "run()", "text/javascript; charset=utf-8", "public, max-age=31536000, immutable"},
		{"a script with a word for a hash", "/assets/my-application.js", nil, 200, "old()", "text/javascript; charset=utf-8", "no-cache"},
		{"a script outside the folder", "/service-3f9c2b1a.js", nil, 200, "sw()", "text/javascript; charset=utf-8", "no-cache"},
		{"a script of an older version", "/assets/app-00000000.js", []string{"Accept: */*"}, 404, "not_found", "application/json", "no-store"},
		{"a picture", "/icon.svg", nil, 200, "<svg/>", "image/svg+xml", "no-cache"},
		{"a photo", "/photo.jpg", nil, 200, "a photo", "image/jpeg", "no-cache"},
		{"a picture that is not there", "/other.svg", []string{"Accept: image/svg+xml"}, 404, "not_found", "application/json", "no-store"},
		{"what begins with a dot", "/.env", nil, 404, "not_found", "application/json", "no-store"},
		{"further down too", "/assets/.map", nil, 404, "not_found", "application/json", "no-store"},
		{"no call", "/api/nothing", []string{person}, 404, "not_found", "application/json", "no-store"},
	} {
		status, _, body, head := r.ask(t, "GET", enc+c.path, c.heads...)
		if status != c.status || !strings.Contains(body, c.says) || head.Get("Content-Type") != c.kind || head.Get("Cache-Control") != c.keeps {
			t.Errorf("%s: %d %q %s, %s", c.what, status, body, head.Get("Content-Type"), head.Get("Cache-Control"))
		}
		if c.status == 200 && (head.Get("Content-Security-Policy") != strict || head.Get("ETag") == "") {
			t.Errorf("%s: %v", c.what, head)
		}
	}
	if status, _, body, _ := r.ask(t, "GET", enc+"/index.html", person); status != 200 || body != "the page" {
		t.Error("the page by its file name:", status, body)
	}
	_, _, _, head := r.ask(t, "GET", enc+"/icon.svg")
	if status, _, body, _ := r.ask(t, "GET", enc+"/icon.svg", "If-None-Match: "+head.Get("ETag")); status != 304 || body != "" {
		t.Error("unchanged:", status, body)
	}
}

// The page's own files go out packed to a browser that takes them so, each
// form under its own tag, and an answer of a call never does.
func TestFilesPacked(t *testing.T) {
	script := strings.Repeat("run(); ", 500)
	r := serving(t, atHome, func(c *Config) {
		c.Page, c.Files = nil, fstest.MapFS{"index.html": {Data: []byte("<!doctype html>" + strings.Repeat("<p>the page</p>", 99))}, "main.js": {Data: []byte(script)}, "small.js": {Data: []byte("1")}, "docs/index.html": {Data: []byte("more")}}
	})
	r.client.Transport.(*http.Transport).DisableCompression = true
	enc := "https://" + r.s.HTTPS.String()
	const packs = "Accept-Encoding: br, gzip"
	unpack := func(body string) string {
		z, err := gzip.NewReader(strings.NewReader(body))
		if err != nil {
			return err.Error()
		}
		b, _ := io.ReadAll(z)
		return string(b)
	}
	status, _, body, head := r.ask(t, "GET", enc+"/main.js", packs)
	if status != 200 || head.Get("Content-Encoding") != "gzip" || head.Get("Vary") != "Accept-Encoding" || len(body) > 200 || unpack(body) != script || head.Get("Content-Security-Policy") != strict {
		t.Error("packed:", status, len(body), head)
	}
	if status, _, body, _ := r.ask(t, "GET", enc+"/main.js", packs, "If-None-Match: "+head.Get("ETag")); status != 304 || body != "" {
		t.Error("packed and unchanged:", status, body)
	}
	_, _, body, whole := r.ask(t, "GET", enc+"/main.js")
	if body != script || whole.Get("Content-Encoding") != "" || whole.Get("ETag") == head.Get("ETag") || whole.Get("Vary") != "Accept-Encoding" {
		t.Error("whole:", len(body), whole)
	}
	if status, _, body, head := r.ask(t, "GET", enc+"/main.js", packs, "Range: bytes=0-5"); status != 206 || body != "run();" || head.Get("Content-Encoding") != "" {
		t.Error("a part:", status, body, head)
	}
	if _, _, body, head := r.ask(t, "GET", enc+"/settings/log", packs, "Accept: text/html"); !strings.Contains(unpack(body), "the page") || head.Get("Cache-Control") != "no-cache" {
		t.Error("an address inside the page:", head)
	}
	for _, path := range []string{"/small.js", "/docs/index.html", "/api/me"} {
		if _, _, _, head := r.ask(t, "GET", enc+path, packs, small); head.Get("Content-Encoding") != "" {
			t.Error("packed for nothing:", path)
		}
	}
	h, err := api.New(api.Config{Title: "t", Version: "1.0"})
	if err != nil {
		t.Fatal(err)
	}
	c := Config{Name: "t", Data: t.TempDir(), HTTPS: "127.0.0.1:0", Plain: "127.0.0.1:0", Ops: "127.0.0.1:0", Log: slog.New(slog.DiscardHandler), Files: os.DirFS(filepath.Join(t.TempDir(), "gone"))}
	if s, err := open(t.Context(), h, c, atHome); err == nil {
		_ = s.Close()
		t.Error("it starts without its page")
	}
}
