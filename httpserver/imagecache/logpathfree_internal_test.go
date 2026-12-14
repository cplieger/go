package imagecache

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// canaryCache is a Cache whose root's own path holds a credential-shaped
// element, logging to the returned buffer.
func canaryCache(t *testing.T, fetch func(context.Context, Key) (Image, bool, error)) (*Cache, string, *bytes.Buffer) {
	t.Helper()
	if fetch == nil {
		fetch = func(context.Context, Key) (Image, bool, error) { return Image{}, false, nil }
	}
	dir := filepath.Join(t.TempDir(), "tok3n-abc123")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	c := newCacheAt(t, dir, Options{Fetch: fetch})
	var buf bytes.Buffer
	c.logger = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return c, dir, &buf
}

// assertLogFree fails unless log holds want and none of the canary's parts.
func assertLogFree(t *testing.T, log, want string, canaries ...string) {
	t.Helper()
	if !strings.Contains(log, want) {
		t.Errorf("log = %q, want it to hold %q", log, want)
	}
	for _, s := range append(canaries, "tok3n-abc123") {
		if strings.Contains(log, s) {
			t.Errorf("log = %q, want it free of %q", log, s)
		}
	}
}

// A kept file that cannot be read logs its name and the operating
// system's reason, never the read error naming the cache root's path.
func TestLogPathFree_ServeFileReadFailed(t *testing.T) {
	c, dir, buf := canaryCache(t, nil)
	if err := os.Mkdir(filepath.Join(dir, "kept"), 0o700); err != nil {
		t.Fatal(err)
	}
	if c.serveFile(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/img", http.NoBody), &entry{name: "kept"}) {
		t.Fatal("serveFile(a directory) = true, want false")
	}
	assertLogFree(t, buf.String(), `msg="imagecache: read failed" file=kept reason="is a directory"`)
}

// A kept file whose header does not parse logs only its name.
func TestLogPathFree_ServeFileUnreadable(t *testing.T) {
	c, dir, buf := canaryCache(t, nil)
	if err := os.WriteFile(filepath.Join(dir, "kept"), []byte("not a cache file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c.serveFile(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/img", http.NoBody), &entry{name: "kept"}) {
		t.Fatal("serveFile(garbage) = true, want false")
	}
	log := buf.String()
	assertLogFree(t, log, `msg="imagecache: cache file unreadable" file=kept`)
	if strings.Contains(log, "err=") {
		t.Errorf("log = %q, want no error value", log)
	}
}

// A failed Fetch logs the operating system's reason, never the app's error,
// whose text can carry the upstream URL with its credentials and query.
func TestLogPathFree_FetchFailed(t *testing.T) {
	const upstream = "https://user:pa55@upstream.example/poster?apikey=s3cr3t"
	fetch := func(context.Context, Key) (Image, bool, error) {
		return Image{}, false, &url.Error{Op: "Get", URL: upstream, Err: syscall.ECONNREFUSED}
	}
	c, _, buf := canaryCache(t, fetch)
	serveBody(t, c, Key{Space: "s", ID: "1", File: "f"})
	assertLogFree(t, buf.String(), `msg="imagecache: fetch failed" space=s file=f reason="connection refused"`,
		"pa55", "s3cr3t", "upstream.example")
}
