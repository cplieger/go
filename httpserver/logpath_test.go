package httpserver_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cplieger/go/core/slogx/capture"
	"github.com/cplieger/go/httpserver/v3"
)

const hookKey = "k-made-up-3f9ab2"

// pathsOf serves each target through mux and answers what the log records as its path.
func pathsOf(t *testing.T, h http.Handler, method string, targets []string, opts ...httpserver.LogOption) (paths []string, rec *capture.Recorder) {
	t.Helper()
	log, rec := capture.New()
	served := httpserver.Logging(append([]httpserver.LogOption{httpserver.WithLogger(log)}, opts...)...)(h)
	for _, target := range targets {
		served.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, target, http.NoBody))
	}
	for _, r := range rec.Records() {
		if r.Message != "httpserver.request.answered" {
			continue
		}
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == "path" {
				paths = append(paths, a.Value.String())
			}
			return true
		})
	}
	if len(paths) != len(targets) {
		t.Fatalf("%d paths for %d requests", len(paths), len(targets))
	}
	return paths, rec
}

// A value of a path stands in the log where it is a number or the app knows it. The rest of
// the table is what a log had before.
func TestLogging_routesInThePath(t *testing.T) {
	mux := http.NewServeMux()
	for _, p := range []string{
		"/{$}", "GET /api/items/{id}", "POST /hooks/{key}", "/hooks/{key}/files/{rest...}", "/api/beats/{beat}/ping", "/lists/{list}/", "/lists/{list}/{$}",
		"example.com/at/{key}", "/assets/", "/exact",
	} {
		mux.HandleFunc(p, func(http.ResponseWriter, *http.Request) {})
	}
	known := httpserver.WithPathValue("beat", func(v string) bool { return v == "cronbackup" || v == "a b" || v == "a/b" })
	long := strings.Repeat("9", 20)
	for sent, want := range map[string]string{
		"/":                                       "/",
		"/api/items/77":                           "/api/items/77",
		"/api/items/0123456789012345678":          "/api/items/0123456789012345678",
		"/api/items/" + long:                      "/api/items/{id}",
		"/api/items/77x":                          "/api/items/{id}",
		"/api/items/-7":                           "/api/items/{id}",
		"/api/items/%37%37":                       "/api/items/77",
		"/api/items/%D9%A7":                       "/api/items/{id}", // an Arabic seven
		"/api/items/" + hookKey:                   "/api/items/{id}",
		"/hooks/" + hookKey + "/files/a/b.txt":    "/hooks/{key}/files/a/b.txt",
		"/hooks/" + hookKey + "/files/":           "/hooks/{key}/files/",
		"/hooks//" + hookKey + "/files/a":         "/hooks/{key}/files/a", // the mux sends it to the clean one
		"/api/beats/cronbackup/ping":              "/api/beats/cronbackup/ping",
		"/api/beats/a%20b/ping":                   "/api/beats/a b/ping",
		"/api/beats/a%2Fb/ping":                   "/api/beats/a/b/ping",
		"/api/beats/other/ping":                   "/api/beats/{beat}/ping",
		"/lists/" + hookKey:                       "/lists/{list}/", // the mux adds the slash
		"/lists/" + hookKey + "/":                 "/lists/{list}/",
		"/lists/" + hookKey + "/x":                "/lists/{list}/x",
		"/lists/7/x":                              "/lists/7/x",
		"/lists/7/x/y/":                           "/lists/7/x/y/",
		"/lists/" + hookKey + "/x/../y/":          "/lists/{list}/y/",
		"http://example.com/at/" + hookKey:        "/at/{key}",
		"/assets/app.js":                          "/assets/app.js",
		"/assets//a/../b":                         "/assets//a/../b",
		"/exact":                                  "/exact",
		"/wp-login.php":                           "/wp-login.php",
		"/hook/misspelt":                          "/hook/misspelt",
		"/hooks/" + hookKey + "?token=in-a-query": "/hooks/" + hookKey, // another method, so no route
	} {
		if got, _ := pathsOf(t, mux, http.MethodGet, []string{sent}, known); got[0] != want {
			t.Errorf("%s is recorded as %q, want %q", sent, got[0], want)
		}
	}
	if got, _ := pathsOf(t, mux, http.MethodPost, []string{"/hooks/" + hookKey}, known); got[0] != "/hooks/{key}" {
		t.Errorf("a hook is recorded as %q", got[0])
	}
}

// Behind the gate of a port the mux gets a copy of the request.
func TestLogging_routesBehindACopy(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/beats/{beat}", func(http.ResponseWriter, *http.Request) {})
	copied := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := r.WithContext(r.Context())
		defer func() { r.Pattern = c.Pattern }()
		mux.ServeHTTP(w, c)
	})
	got, _ := pathsOf(t, copied, http.MethodGet, []string{"/api/beats/mine", "/api/beats/8", "/api/beats/x"}, httpserver.WithPathValue("beat", func(v string) bool { return v == "mine" }))
	if strings.Join(got, " ") != "/api/beats/mine /api/beats/8 /api/beats/{beat}" {
		t.Errorf("the paths are %q", got)
	}
}

func TestWithPathValue(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/a/{x}/{y}", func(http.ResponseWriter, *http.Request) {})
	yes, no := func(string) bool { return true }, func(string) bool { return false }
	var asked []string
	for name, tt := range map[string]struct {
		opts []httpserver.LogOption
		want string
	}{
		"nobody knows":             {nil, "/a/{x}/{y}"},
		"by its name":              {[]httpserver.LogOption{httpserver.WithPathValue("y", yes)}, "/a/{x}/two"},
		"both":                     {[]httpserver.LogOption{httpserver.WithPathValue("x", yes), httpserver.WithPathValue("y", yes)}, "/a/one/two"},
		"the last one":             {[]httpserver.LogOption{httpserver.WithPathValue("x", yes), httpserver.WithPathValue("x", no)}, "/a/{x}/{y}"},
		"nil says nothing":         {[]httpserver.LogOption{httpserver.WithPathValue("x", yes), httpserver.WithPathValue("x", nil)}, "/a/one/{y}"},
		"the app's own policy":     {[]httpserver.LogOption{httpserver.WithPathValue("x", yes), httpserver.WithPathFunc(func(*http.Request) string { return "mine" })}, "mine"},
		"below a prefix of keys":   {[]httpserver.LogOption{httpserver.WithPathValue("x", yes), httpserver.WithTemplatePathsUnder("/a/")}, "/a/{x}/{y}"},
		"beside a prefix of keys":  {[]httpserver.LogOption{httpserver.WithPathValue("x", yes), httpserver.WithTemplatePathsUnder("/b/")}, "/a/one/{y}"},
		"the prefix after the own": {[]httpserver.LogOption{httpserver.WithPathFunc(func(*http.Request) string { return "mine" }), httpserver.WithTemplatePathsUnder("/a/")}, "/a/{x}/{y}"},
		"the own after the prefix": {[]httpserver.LogOption{httpserver.WithTemplatePathsUnder("/a/"), httpserver.WithPathFunc(func(*http.Request) string { return "mine" })}, "mine"},
	} {
		if got, _ := pathsOf(t, mux, http.MethodGet, []string{"/a/one/two"}, tt.opts...); got[0] != tt.want {
			t.Errorf("%s: %q, want %q", name, got[0], tt.want)
		}
	}

	ask := httpserver.WithPathValue("x", func(v string) bool { asked = append(asked, v); return true })
	long := strings.Repeat("x", 129)
	got, _ := pathsOf(t, mux, http.MethodGet, []string{"/a/" + long + "/1", "/a/12/1", "/a/one/1"}, ask)
	if strings.Join(asked, " ") != "one" || got[0] != "/a/{x}/1" {
		t.Errorf("asked about %q, and the first path is %q", asked, got[0])
	}
}

// A function of the app that panics costs neither the answer nor a key.
func TestWithPathValue_panics(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/hooks/{key}", func(http.ResponseWriter, *http.Request) {})
	got, rec := pathsOf(t, mux, http.MethodGet, []string{"/hooks/" + hookKey}, httpserver.WithPathValue("key", func(string) bool { panic(hookKey) }))
	if got[0] != "(path-redaction-failed)" || rec.Count("httpserver.path_transform.panicked") != 1 || rec.AttrContains("", "", hookKey) {
		t.Errorf("the path is %q, the log says %q", got[0], rec.Messages())
	}
}
