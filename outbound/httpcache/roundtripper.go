package httpcache

import (
	"bytes"
	"errors"
	"io"
	"net/http"

	"github.com/cplieger/go/outbound/httpclient"
)

// RoundTripper is a cache under an http.Client. A served answer reaches the
// caller as a 200 with the kept body.
type RoundTripper struct {
	next  http.RoundTripper
	cache *Cache
}

// direct is the transport every nil next shares.
var direct = httpclient.Transport()

// NewRoundTripper returns a cache that sends through next: a retrying transport,
// or one that counts what reaches the server. For a nil next it is one
// [httpclient.Transport] that all such caches share.
func NewRoundTripper(next http.RoundTripper, cfg Config) *RoundTripper {
	if next == nil {
		next = direct
	}
	return &RoundTripper{next: next, cache: New(cfg)}
}

// State returns what the cache did and holds.
func (t *RoundTripper) State() State { return t.cache.State() }

// CloseIdleConnections lets http.Client.CloseIdleConnections through.
func (t *RoundTripper) CloseIdleConnections() {
	if c, ok := t.next.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

// RoundTrip sends a GET through the cache. Any other request, and a GET with a
// body or a validator of its own, goes to next as it is.
func (t *RoundTripper) RoundTrip(orig *http.Request) (*http.Response, error) {
	if orig.Method != http.MethodGet || hasValidator(orig.Header) || orig.Body != nil && orig.Body != http.NoBody {
		return t.next.RoundTrip(orig)
	}
	ctx := orig.Context()
	read := t.cache.Begin(ReadConfig{Store: true, Resend: true})
	resp, err := read.Send(func(prepare func(*http.Request) *http.Request) (*http.Response, error) {
		resp, err := t.next.RoundTrip(prepare(orig.Clone(ctx)))
		if err == nil && resp.Body == nil { // allowed by http.Client
			resp.Body = http.NoBody
		}
		return resp, err
	})
	if err != nil {
		if _, ended := read.Finish(ctx, false); ended != nil {
			err = ended
		}
		return nil, err
	}
	header, body, ok := read.Serve(resp.Header)
	if ok {
		read.Answered()
		resp = served(resp, header, body)
	} else if ok = t.keep(read, resp); ok {
		read.Answered()
	}
	resp.Request = orig
	if _, err := read.Finish(ctx, ok); err != nil {
		resp.Body.Close()
		return nil, err
	}
	return resp, nil
}

var errNotKept = errors.New("not kept")

// keep reads and keeps the body of an answer that may be kept, and reports
// whether nothing failed.
func (t *RoundTripper) keep(read *Read, resp *http.Response) bool {
	var failed error
	read.Keep(resp, func() ([]byte, error) {
		if resp.Header.Get("Content-Encoding") != "" {
			return nil, errNotKept // the 304 need not say it again
		}
		limit := t.cache.max / entryShare
		body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		failed = err
		// The caller gets what was read, then the rest or the error.
		rest := io.Reader(resp.Body)
		if err != nil {
			rest = failedReader{err}
		}
		resp.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(body), rest), resp.Body}
		if int64(len(body)) > limit {
			return nil, errNotKept
		}
		return body, err
	})
	return failed == nil
}

type failedReader struct{ err error }

func (f failedReader) Read([]byte) (int, error) { return 0, f.err }

// served is the 200 made of a 304 and the kept answer.
func served(notModified *http.Response, header http.Header, body []byte) *http.Response {
	header.Del("Content-Length")
	header.Del("Content-Encoding")
	return &http.Response{
		Status: "200 OK", StatusCode: http.StatusOK,
		Proto: notModified.Proto, ProtoMajor: notModified.ProtoMajor, ProtoMinor: notModified.ProtoMinor,
		Header: header, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)),
		TLS: notModified.TLS,
	}
}
