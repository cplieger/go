package imagecache

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"strconv"
	"time"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/httpserver/v3"
)

const cacheControl = "private, max-age=86400"

// Serve answers k's image: a kept one at once (refetching it in the
// background once older than Refresh), else one fetched under r's context,
// with callers of one key sharing one fetch. A 200 carries the image's type,
// a strong ETag and Cache-Control: private, max-age=86400, a matching
// If-None-Match answers 304 and a failed If-Match 412. Errors go through
// Options.Errors: image_not_found 404 when the upstream has no such image or a
// key part is over 128 bytes, image_unavailable 503 with Retry-After: 60 when
// it cannot give one now and nothing is kept.
func (c *Cache) Serve(w http.ResponseWriter, r *http.Request, k Key) {
	if part, n := longPart(k); part != "" {
		c.log().Warn("imagecache.key.too_long", "detail", "a part of a key may have 128 bytes", "part", part, "len", n)
		c.notFound(w, r)
		return
	}
	fl, ok := c.serveKept(w, r, k, fileName(k))
	switch {
	case !ok:
		c.unavailable(w, r)
		return
	case fl == nil:
		return
	}
	select {
	case <-fl.done:
	case <-r.Context().Done():
		c.leave(fl)
		c.unavailable(w, r)
		return
	}
	switch fl.res {
	case resImage:
		etag := etagOf(sha256.Sum256(fl.img.Data))
		if !conditional(w, r, etag) {
			send(w, r, fl.img.Type, etag, int64(len(fl.img.Data)), bytes.NewReader(fl.img.Data))
		}
	case resNotFound:
		c.notFound(w, r)
	default:
		c.unavailable(w, r)
	}
}

// serveKept answers name's kept image, or returns the flight the request
// waits on, and false when it needs one and the cache is shut down. Each
// decision reads the index under mu: an entry other than the last one whose
// file failed is tried outside the lock, its refetch started when older than
// Refresh; else that entry becomes an orphan and the request joins the key's
// flight in the same hold. A refetch indexes its image before it drops its
// flight, so a request whose open raced its rename finds one or the other.
func (c *Cache) serveKept(w http.ResponseWriter, r *http.Request, k Key, name string) (*flight, bool) {
	var failed *entry
	c.mu.Lock()
	for {
		e := c.index[name]
		if e == nil || e == failed {
			if e != nil {
				c.unindexLocked(e)
				c.orphans[name] = struct{}{}
			}
			fl, ok := c.joinLocked(r, k, name)
			c.mu.Unlock()
			return fl, ok
		}
		if time.Since(e.fetched) > c.refresh {
			c.refetchLocked(r, k, name)
		}
		c.mu.Unlock()
		if c.serveFile(w, r, e) {
			return nil, true
		}
		failed = e
		c.mu.Lock()
	}
}

// serveFile answers from e's file, 412 when If-Match fails its ETag, 304 when
// If-None-Match matches it, and false when it is gone or unreadable and
// nothing was written. Only the regular file found at the name is read, and
// type, ETag and length come from that file, which a concurrent refetch or
// eviction cannot change under it.
func (c *Cache) serveFile(w http.ResponseWriter, r *http.Request, e *entry) bool {
	f, st, err := openCacheFile(c.root, e.name)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, filesafe.ErrRaced) {
			c.log().Warn("imagecache.file.open_failed", "file", e.name, "reason", logReason(err))
		}
		return false
	}
	defer f.Close()
	buf := make([]byte, min(st.Size(), headerCap))
	if _, err = io.ReadFull(f, buf); err != nil {
		c.log().Warn("imagecache.file.read_failed", "file", e.name, "reason", logReason(err))
		return false
	}
	h, hlen, err := parseHeader(buf, st.Size())
	if err != nil {
		c.log().Warn("imagecache.file.damaged", "file", e.name)
		return false
	}
	if etag := etagOf(h.sum); !conditional(w, r, etag) {
		send(w, r, h.typ, etag, h.n, io.NewSectionReader(f, int64(hlen), h.n))
	}
	return true
}

// openCacheFile is every cache file read's open; tests swap it to publish a
// refetch between a lookup and the open.
var openCacheFile = filesafe.OpenRegularInRootNoFollow

// conditional answers 412 when If-Match fails etag (RFC 9110 section 13.1.1)
// and 304 when If-None-Match matches it (section 13.1.2); a 304 carries the
// headers a 200 would cache by (section 15.4.5).
func conditional(w http.ResponseWriter, r *http.Request, etag string) bool {
	h := w.Header()
	if httpserver.IfMatchFails(r.Header, etag) {
		h.Set("ETag", etag)
		w.WriteHeader(http.StatusPreconditionFailed)
		return true
	}
	if !httpserver.IfNoneMatch(r.Header, etag) {
		return false
	}
	h.Set("ETag", etag)
	h.Set("Cache-Control", cacheControl)
	w.WriteHeader(http.StatusNotModified)
	return true
}

func send(w http.ResponseWriter, r *http.Request, typ, etag string, n int64, body io.Reader) {
	h := w.Header()
	h.Set("Content-Type", typ)
	h.Set("Content-Length", strconv.FormatInt(n, 10))
	h.Set("ETag", etag)
	h.Set("Cache-Control", cacheControl)
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = io.CopyN(w, body, n)
	}
}

func (c *Cache) notFound(w http.ResponseWriter, r *http.Request) {
	c.errs(w, r, http.StatusNotFound, "image_not_found", "image not found")
}

func (c *Cache) unavailable(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Retry-After", "60")
	c.errs(w, r, http.StatusServiceUnavailable, "image_unavailable", "image unavailable")
}
