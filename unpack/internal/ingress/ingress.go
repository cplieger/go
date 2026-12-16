// Package ingress is the one boundary between a caller's reader and the decoders of unpack and its xz and zstd
// packages.
package ingress

import (
	"io"
	"sync/atomic"
)

// Reader reads a caller's reader so that only io.EOF itself ends it. Any other error, one that wraps io.EOF included,
// becomes the Reader's failed value with no bytes, so no byte that came with a failure is decoded and the caller's
// error is dropped unread. When done returns an error, before or after a read, that error is the result and the
// read's bytes are dropped. The first error the Reader returns, io.EOF included, is its result ever after: the
// caller's reader is not read again, even by a decoder that keeps parsing past a failure.
type Reader struct {
	r      io.Reader
	done   func() error
	failed error
	err    error
	fault  atomic.Bool // the Reader returned failed; read from any goroutine
}

// New returns a Reader of r that fails as failed and stops once done returns an error.
func New(r io.Reader, done func() error, failed error) *Reader {
	return &Reader{r: r, done: done, failed: failed}
}

func (g *Reader) Read(p []byte) (int, error) {
	if g.err != nil {
		return 0, g.err
	}
	if err := g.done(); err != nil {
		g.err = err
		return 0, err
	}
	n, err := g.r.Read(p)
	if derr := g.done(); derr != nil {
		g.err = derr
		return 0, derr
	}
	switch err { //nolint:errorlint // the sentinel itself: an error that wraps io.EOF is a failure
	case nil:
		return n, nil
	case io.EOF:
		g.err = io.EOF
		return n, io.EOF
	}
	g.err = g.failed
	g.fault.Store(true)
	return 0, g.failed
}

// Failed reports whether the caller's reader failed, so a stream can refuse an end that a decoder reported after
// losing that failure. It is safe to call from any goroutine.
func (g *Reader) Failed() bool { return g.fault.Load() }
