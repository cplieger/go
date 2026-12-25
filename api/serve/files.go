package serve

import (
	"cmp"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"strings"

	"github.com/cplieger/go/httpserver/v3"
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

func keeps(name string) string {
	if forever(name) {
		return "public, max-age=31536000, immutable"
	}
	return "no-cache" // kept, and asked for anew every time
}

// files serves the folder of a built page, read once now, and packed for a
// browser that takes it so. An address inside the page that somebody opens or
// loads anew is no file, and gets the page, which knows what to show there.
// Anything else that is no file goes to missing: a script of an older version
// must not be answered with a page.
func files(folder fs.FS, missing http.Handler) (http.Handler, error) {
	static, err := httpserver.StaticHandler(folder, httpserver.WithStaticCacheControl(keeps))
	if err != nil {
		return nil, fmt.Errorf("serve: Config.Files: %w", err)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := cmp.Or(strings.TrimPrefix(r.URL.Path, "/"), index)
		if !isFile(folder, name) && strings.Contains(r.Header.Get("Accept"), "text/html") {
			name = index
		}
		if !isFile(folder, name) {
			missing.ServeHTTP(w, r)
			return
		}
		if path.Base(name) == index { // a folder's own page is asked for by the folder
			name = strings.TrimSuffix(name, index)
		}
		to, in := *r.URL, *r
		to.Path = "/" + name
		in.URL = &to
		static.ServeHTTP(w, &in)
	}), nil
}

// isFile reports a file, never a folder or what begins with a dot.
func isFile(folder fs.FS, name string) bool {
	if !fs.ValidPath(name) || strings.HasPrefix(name, ".") || strings.Contains(name, "/.") {
		return false
	}
	is, err := fs.Stat(folder, name)
	return err == nil && !is.IsDir()
}
