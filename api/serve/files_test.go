package serve

import (
	"strings"
	"testing"
	"testing/fstest"
)

// An address inside the page answers with the page, anything else that is no
// file is missing.
func TestFiles(t *testing.T) {
	file := func(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }
	r := serving(t, atHome, func(c *Config) {
		c.Page = nil
		c.Files = fstest.MapFS{"index.html": file("the page"), "assets/app-3f9c2b1a.js": file("run()"), "icon.svg": file("<svg/>"), "assets/my-application.js": file("old()"), "service-3f9c2b1a.js": file("sw()"), ".env": file("secret"), "assets/.map": file("secret")}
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
	_, _, _, head := r.ask(t, "GET", enc+"/icon.svg")
	if status, _, body, _ := r.ask(t, "GET", enc+"/icon.svg", "If-None-Match: "+head.Get("ETag")); status != 304 || body != "" {
		t.Error("unchanged:", status, body)
	}
}
