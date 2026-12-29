package imagecache

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/core/filesafe"
)

// TestServeTakesARefetchThatRacedItsOpen checks that a kept file whose open
// races a background refetch's rename is answered with the refetched image
// and no second fetch: the upstream fails from then on, so a second fetch
// would answer 503 with the image on disk.
func TestServeTakesARefetchThatRacedItsOpen(t *testing.T) {
	first, second := pngImage('a'), pngImage('b')
	var calls atomic.Int32
	release := make(chan struct{})
	fetch := func(ctx context.Context, _ Key) (Image, bool, error) {
		switch calls.Add(1) {
		case 1:
			return first, true, nil
		case 2:
			select {
			case <-release:
				return second, true, nil
			case <-ctx.Done():
				return Image{}, false, ctx.Err()
			}
		}
		return Image{}, false, errors.New("upstream down")
	}
	c := newCacheAt(t, t.TempDir(), Options{Fetch: fetch})
	k := Key{Space: "s", ID: "1", File: "poster.png"}
	name := fileName(k)
	serveOnce(t, c, k)
	c.mu.Lock()
	c.index[name].fetched = time.Now().Add(-2 * c.refresh)
	c.mu.Unlock()

	// The stale lookup starts the refetch, which waits on release; the
	// open lets it go, waits for it to publish and answers the race
	// filesafe gives a name renamed over between its looks.
	prev := openCacheFile
	t.Cleanup(func() { openCacheFile = prev })
	raced := false
	openCacheFile = func(r *os.Root, n string) (*os.File, os.FileInfo, error) {
		if raced || n != name {
			return prev(r, n)
		}
		raced = true
		c.mu.Lock()
		fl := c.flights[name]
		c.mu.Unlock()
		if fl == nil {
			t.Fatal("no refetch in flight at the open")
		}
		close(release)
		select {
		case <-fl.done:
		case <-time.After(10 * time.Second):
			t.Fatal("the refetch did not finish")
		}
		return nil, nil, fmt.Errorf("%w: the name changed while it was being opened", filesafe.ErrRaced)
	}
	rec := serveOnce(t, c, k)
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), second.Data) {
		t.Errorf("Serve answered %d with %d bytes, want 200 with the refetched image", rec.Code, rec.Body.Len())
	}
	if n := calls.Load(); n != 2 {
		t.Errorf("Fetch called %d times, want 2: the first fetch and the refetch", n)
	}
}

// TestServeRevalidatesAgainstTheFileItOpens checks that If-None-Match is
// read against the ETag of the file the request opens, the one a 200 would
// send, and not against an older index entry.
func TestServeRevalidatesAgainstTheFileItOpens(t *testing.T) {
	dir := t.TempDir()
	c := newCacheAt(t, dir, Options{Fetch: func(context.Context, Key) (Image, bool, error) { return pngImage('a'), true, nil }})
	k := Key{Space: "s", ID: "1", File: "poster.png"}
	serveOnce(t, c, k)
	next := pngImage('b')
	writeCacheFile(t, dir, k, next)
	etag := etagOf(sha256.Sum256(next.Data))
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/img", http.NoBody)
	req.Header.Set("If-None-Match", etag)
	c.Serve(rec, req, k)
	if rec.Code != http.StatusNotModified || rec.Header().Get("ETag") != etag {
		t.Errorf("Serve answered %d with ETag %q, want 304 with the opened file's %q", rec.Code, rec.Header().Get("ETag"), etag)
	}
}

func serveOnce(t *testing.T, c *Cache, k Key) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	c.Serve(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/img", http.NoBody), k)
	return rec
}
