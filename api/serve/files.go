package serve

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"
)

// index is the page itself.
const index = "index.html"

// hashed is a file whose name changes with its content, as build tools write
// them: assets/app-3f9c2b1a.js. A hash without a digit or a capital is taken
// for a word, and only asked for once more than needed: the other mistake would
// keep an old script in every browser for a year.
var hashed = regexp.MustCompile(`^assets/.*[-.][A-Za-z0-9_-]*[A-Z0-9][A-Za-z0-9_-]*\.[a-z0-9]+$`)

func forever(name string) bool {
	stem := strings.TrimSuffix(name, path.Ext(name))
	return hashed.MatchString(name) && len(stem)-strings.LastIndexAny(stem, "-.") > 8
}

// kinds are the types a system may not know or know otherwise.
var kinds = map[string]string{
	".html": "text/html; charset=utf-8", ".js": "text/javascript; charset=utf-8", ".css": "text/css; charset=utf-8", ".svg": "image/svg+xml",
	".json": "application/json", ".webmanifest": "application/manifest+json", ".woff2": "font/woff2", ".ico": "image/x-icon", ".txt": "text/plain; charset=utf-8",
}

// files serves the folder of a built page. An address inside the page that
// somebody opens or loads anew is no file, and gets the page, which knows what
// to show there. Anything else that is no file goes to missing: a script of an
// older version must not be answered with a page.
func files(folder fs.FS, missing http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := cmp.Or(strings.TrimPrefix(r.URL.Path, "/"), index)
		body, err := read(folder, name)
		if err != nil && strings.Contains(r.Header.Get("Accept"), "text/html") {
			name = index
			body, err = read(folder, name)
		}
		if err != nil {
			missing.ServeHTTP(w, r)
			return
		}
		h := w.Header()
		h.Set("Content-Type", cmp.Or(kinds[path.Ext(name)], mime.TypeByExtension(path.Ext(name)), "application/octet-stream"))
		h.Set("ETag", fmt.Sprintf(`"%x"`, sha256.Sum256(body))[:18]+`"`)
		h.Set("Cache-Control", "no-cache") // kept, and asked for anew every time
		if forever(name) {
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
	})
}

// read gives a file, never a folder or what begins with a dot.
func read(folder fs.FS, name string) ([]byte, error) {
	if !fs.ValidPath(name) || strings.HasPrefix(name, ".") || strings.Contains(name, "/.") {
		return nil, fs.ErrNotExist
	}
	return fs.ReadFile(folder, name)
}
