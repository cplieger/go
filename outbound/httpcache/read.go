package httpcache

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"

	"github.com/cplieger/go/outbound/httpclient"
)

// maxNotModified is how much of a 304's body is read. A 304 has none.
const maxNotModified = 8 << 20

// ReadConfig configures one [Read].
type ReadConfig struct {
	// Discarded gets the header of each answer that the read drops, for a client
	// that watches its rate limit; nil for not.
	Discarded func(http.Header)
	// Variant names what the client keeps, such as the type it decodes into. Reads
	// with different ones do not share.
	Variant string
	// Store turns the cache on for this read.
	Store bool
	// Resend asks once more, for the whole answer, when a 304 cannot be served.
	Resend bool
}

// Read is one read through a [Cache], for one goroutine.
type Read struct {
	err      error
	cache    *Cache
	kept     *entry // what the read leaves in the cache
	held     *entry // what it asked the server about
	key      string // "" while nothing was sent through the cache
	cfg      ReadConfig
	gen      int
	billed   bool // the request had no Authorization header
	serves   bool
	answered bool
	sent     bool
	done     bool
	hit      bool
	get      bool // it may be sent twice
}

// Begin starts a read. A client then calls, in this order: Send; [Read.Answered]
// once it has the whole body; [Read.Serve], whose body it decodes when there is
// one; [Read.Keep] when it did decode a 200; and [Read.Finish] in every case.
func (c *Cache) Begin(cfg ReadConfig) *Read {
	cfg.Store = cfg.Store && c.max > 0
	return &Read{cache: c, cfg: cfg, gen: c.generation()}
}

// Send sends the request through send, and a GET once more without a validator
// when the server answers 304 and nothing kept may be served for it. send builds the
// request, calls prepare on it once it has all its headers, and sends what
// prepare returns. A read is sent once.
func (r *Read) Send(send func(prepare func(*http.Request) *http.Request) (*http.Response, error)) (*http.Response, error) {
	if r.sent {
		return nil, errors.New("httpcache: a Read is sent once")
	}
	r.sent = true
	resp, err := send(func(req *http.Request) *http.Request { return r.prepare(req, true) })
	if err != nil || resp.StatusCode != http.StatusNotModified {
		return resp, err
	}
	err = buffer(resp)
	if err == nil && r.held != nil && r.answersIt(resp) && r.held.servedBy(r.cache.held, resp.Header) && r.gen == r.cache.generation() {
		r.serves = true
		return resp, nil
	}
	if !r.cfg.Resend || !r.get {
		return r.unlessFailed(resp, err)
	}
	r.discard(resp)
	if r.key != "" {
		r.cache.put(r.key, r.gen, nil)
	}
	resp, err = send(func(req *http.Request) *http.Request { return r.prepare(req, false) })
	if err != nil || resp.StatusCode != http.StatusNotModified {
		return resp, err
	}
	return r.unlessFailed(resp, buffer(resp))
}

// buffer reads the body of a 304 and puts it back.
func buffer(resp *http.Response) error {
	body, err := httpclient.ReadLimitedBody(resp.Body, maxNotModified)
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return err
}

func (r *Read) unlessFailed(resp *http.Response, err error) (*http.Response, error) {
	if err != nil {
		r.discard(resp)
		return nil, err
	}
	return resp, nil
}

func (r *Read) discard(resp *http.Response) {
	if r.cfg.Discarded != nil {
		r.cfg.Discarded(resp.Header)
	}
}

// prepare names the request and, when ask is set, adds the validator of what is
// kept for it.
func (r *Read) prepare(req *http.Request, ask bool) *http.Request {
	r.key, r.held = "", nil
	r.get = req.Method == http.MethodGet && (req.Body == nil || req.Body == http.NoBody)
	if !r.cfg.Store || !r.get || noStore(req.Header) {
		return req
	}
	r.key = key(r.cfg.Variant, req)
	r.billed = req.Header.Get("Authorization") == ""
	if !ask {
		return req
	}
	r.held = r.cache.lookup(r.key)
	switch {
	case r.held == nil:
	case r.held.etag != "":
		req.Header.Set("If-None-Match", r.held.etag)
	default:
		req.Header.Set("If-Modified-Since", r.held.modified)
	}
	return req
}

// answersIt reports whether resp answers the request that was prepared. After a
// redirect, or when a transport beneath changed the request, it answers another
// one, and the kept answer has nothing to do with it.
func (r *Read) answersIt(resp *http.Response) bool {
	return r.key != "" && resp.Request != nil && resp.Request.Method == http.MethodGet && key(r.cfg.Variant, resp.Request) == r.key
}

// Answered says that the client has the whole answer, and reports whether State
// counts the read.
func (r *Read) Answered() bool {
	r.answered = r.key != ""
	return r.answered
}

// Serve returns the header and a copy of the body of the kept answer when the
// server's 304 allows it, live being the 304's header. Otherwise ok is false, and
// a 304 is the client's to treat as one.
func (r *Read) Serve(live http.Header) (header http.Header, body []byte, ok bool) {
	if !r.serves || r.done {
		return nil, nil, false
	}
	e := r.held.refreshed(r.cache.held, live)
	header = e.header(live)
	if !noStore(live) {
		r.kept = e
	}
	return header, e.copyBody(), true
}

// Keep keeps what kept returns for resp, a 200 the client decoded, when it may be
// kept at all: kept is not called otherwise.
func (r *Read) Keep(resp *http.Response, kept func() ([]byte, error)) {
	if r.done || resp.StatusCode != http.StatusOK || !r.answersIt(resp) {
		return
	}
	e := newEntry(r.key, r.cache.held, resp.Header)
	if e == nil {
		return
	}
	if body, err := kept(); err == nil {
		e.body = bytes.Clone(body)
		r.kept = e
	}
}

// Finish ends the read; ok says whether it succeeded. What was kept for the
// request goes unless this read vouched for it. A context that has ended fails
// the read and is returned. hit reports that the kept answer served it.
func (r *Read) Finish(ctx context.Context, ok bool) (hit bool, err error) {
	if r.done {
		return r.hit, r.err
	}
	r.done, r.err = true, ctx.Err()
	ok = ok && r.err == nil
	if !ok {
		r.kept = nil
	}
	if r.key != "" {
		r.cache.put(r.key, r.gen, r.kept)
	}
	if r.answered {
		r.hit = r.serves && ok
		r.cache.count(r.hit, r.billed)
	}
	return r.hit, r.err
}
