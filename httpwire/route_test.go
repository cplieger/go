package httpwire_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// RFC 9110 section 15.5.6: a 405 carries Allow, listing the methods the
// target resource supports; a GET row also answers HEAD.
func TestRoutingAnswersMethodNotAllowedWithAllow(t *testing.T) {
	api := newCase(t).mustBuild(t)
	for name, tc := range map[string]struct{ method, path, allow string }{
		"a read path":                    {http.MethodPost, "/api/jobs/abc", "GET, HEAD"},
		"a path with a read and a write": {http.MethodDelete, "/api/jobs", "GET, HEAD, POST"},
		"a write path":                   {http.MethodGet, "/api/settings", "PUT"},
		"an OPTIONS request":             {http.MethodOptions, "/api/jobs", "GET, HEAD, POST"},
	} {
		t.Run(name, func(t *testing.T) {
			rec := serve(api, tc.method, tc.path, "")
			if rec.Code != http.StatusMethodNotAllowed {
				t.Errorf("status = %d, want 405", rec.Code)
			}
			if got := rec.Header().Get("Allow"); got != tc.allow {
				t.Errorf("Allow = %q, want %q", got, tc.allow)
			}
			if env := envelopeOf(t, rec); env.Code != "method_not_allowed" {
				t.Errorf("code = %q, want method_not_allowed", env.Code)
			}
		})
	}
}

func TestRoutingAnswersNotFound(t *testing.T) {
	api := newCase(t).mustBuild(t)
	for name, path := range map[string]string{
		"an unknown path":       "/api/nothing",
		"the prefix":            "/api",
		"the prefix with slash": "/api/",
		"outside the prefix":    "/other",
		"a trailing slash":      "/api/jobs/",
		"a deeper path":         "/api/jobs/a/b",
		"an empty segment":      "/api//jobs",
		"a dot segment":         "/api/./jobs",
	} {
		t.Run(name, func(t *testing.T) {
			rec := serve(api, http.MethodGet, path, "")
			if rec.Code != http.StatusNotFound {
				t.Errorf("status = %d, want 404", rec.Code)
			}
			if rec.Header().Get("Allow") != "" || rec.Header().Get("Location") != "" {
				t.Errorf("a not_found answer carries Allow %q, Location %q", rec.Header().Get("Allow"), rec.Header().Get("Location"))
			}
			if env := envelopeOf(t, rec); env.Code != "not_found" {
				t.Errorf("code = %q, want not_found", env.Code)
			}
		})
	}
}

func TestRoutingReachesEachKindOfRow(t *testing.T) {
	api := newCase(t).mustBuild(t)
	t.Run("a JSON row", func(t *testing.T) {
		if rec := serve(api, http.MethodGet, "/api/jobs/abc", ""); rec.Code != http.StatusOK || rec.Body.String() != "{\"id\":\"one\"}\n" {
			t.Errorf("GET job.get = %d %q", rec.Code, rec.Body.String())
		}
	})
	t.Run("a GET row answers HEAD", func(t *testing.T) {
		if rec := serve(api, http.MethodHead, "/api/jobs/abc", ""); rec.Code != http.StatusOK {
			t.Errorf("HEAD job.get = %d", rec.Code)
		}
	})
	t.Run("a Raw row", func(t *testing.T) {
		rec := serveSession(api, http.MethodPost, "/api/archive/export", "")
		if rec.Code != http.StatusOK || rec.Body.String() != "PK" || rec.Header().Get("Content-Type") != "application/zip" {
			t.Errorf("POST archive.export = %d %q %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
		}
	})
	t.Run("a Redirect row", func(t *testing.T) {
		rec := serve(api, http.MethodGet, "/api/sso", "")
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/signed-in" {
			t.Errorf("GET auth.sso = %d Location %q", rec.Code, rec.Header().Get("Location"))
		}
	})
	t.Run("a Stream row", func(t *testing.T) {
		rec := serve(api, http.MethodGet, "/api/stream", "")
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/event-stream" {
			t.Errorf("GET live.stream = %d %q", rec.Code, rec.Header().Get("Content-Type"))
		}
	})
}

// RFC 3986 section 5.2.4 removes "." and ".." segments, so a path value
// that is one of them, or empty, names no resource of its row.
func TestDotSegmentPathValue(t *testing.T) {
	c := newCase(t)
	reached := 0
	c.binds["job.get"] = httpwire.Bind("job.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
		reached++
		return job{}, nil
	})
	api := c.mustBuild(t)
	for name, path := range map[string]string{
		"an escaped dot-dot": "/api/jobs/%2E%2E",
		"an escaped dot":     "/api/jobs/%2E",
		"a dot":              "/api/jobs/.",
		"a dot-dot":          "/api/jobs/..",
		"an empty value":     "/api/jobs/",
	} {
		t.Run(name, func(t *testing.T) {
			rec := serve(api, http.MethodGet, path, "")
			if rec.Code != http.StatusNotFound {
				t.Errorf("status = %d, want 404", rec.Code)
			}
			if env := envelopeOf(t, rec); env.Code != "not_found" {
				t.Errorf("code = %q, want not_found", env.Code)
			}
		})
	}
	if reached != 0 {
		t.Errorf("the handler ran %d times for a dot segment or empty path value", reached)
	}
}

func TestRoutingAMatchedWildcardIsTheRow(t *testing.T) {
	c := newCase(t)
	var got string
	c.binds["job.get"] = httpwire.Bind("job.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
		got = "reached"
		return job{}, nil
	})
	api := c.mustBuild(t)
	if rec := serve(api, http.MethodGet, "/api/jobs/a%2Fb", ""); rec.Code != http.StatusOK || got != "reached" {
		t.Errorf("an escaped slash inside one segment answered %d, handler %q", rec.Code, got)
	}
}

// A logger or metric outside the API reads the route from the request it
// holds, so ServeHTTP sets the matched row's pattern on the caller's
// request, as httpserver's gates do, and "" for any other answer, as
// http.ServeMux does for its own 404 and 405.
func TestRoutingSetsTheRowPatternOnTheCallersRequest(t *testing.T) {
	c := newCase(t)
	c.binds["archive.export"] = bindHandler("archive.export", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	}))
	row(c.tb, "auth.sso").SetsCredential = true
	api := c.mustBuild(t)
	c.opts["floor"] = httpwire.WithClientFloor(httpwire.ClientFloor{
		Below:   func(string) bool { return true },
		Message: func(v string) string { return "install a client newer than " + v },
	})
	floored := c.mustBuild(t)
	for name, tc := range map[string]struct{ method, path, want string }{
		"a read row":                           {http.MethodGet, "/api/jobs/abc", "GET /api/jobs/{id}"},
		"a HEAD to a read row":                 {http.MethodHead, "/api/jobs/abc", "GET /api/jobs/{id}"},
		"a write row":                          {http.MethodPut, "/api/settings", "PUT /api/settings"},
		"a row that aborts":                    {http.MethodPost, "/api/archive/export", "POST /api/archive/export"},
		"a path no row has":                    {http.MethodGet, "/api/nothing", ""},
		"a method no row has":                  {http.MethodDelete, "/api/settings", ""},
		"a HEAD to a row setting a credential": {http.MethodHead, "/api/sso", ""},
		"a client below the floor":             {http.MethodGet, "/api/jobs/abc", ""},
	} {
		t.Run(name, func(t *testing.T) {
			var got string
			outer := http.NewServeMux()
			outer.Handle("/api/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer func() {
					got = r.Pattern
					if v := recover(); v != nil && v != http.ErrAbortHandler {
						panic(v)
					}
				}()
				if name == "a client below the floor" {
					r.Header.Set("Fixture-Version", "1")
					floored.ServeHTTP(w, r)
					return
				}
				api.ServeHTTP(w, r)
			}))
			serveSession(outer, tc.method, tc.path, "")
			if got != tc.want {
				t.Errorf("the caller's r.Pattern = %q, want %q", got, tc.want)
			}
		})
	}
}
