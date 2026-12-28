package unpack

import (
	"io"
	"sync/atomic"
	"time"
)

// budget is one call's spend against its Limits, and the only way the call counts an entry or reads past its input:
// every entry and created parent is charged through entry, every declared size through declared, and the decoded
// stream and each entry's content read through its meters, each before the work it bounds.
//
// It is also the call's one error projection: whatever a source, a decoder or a standard library parser returned
// becomes the context's error, a *LimitError, or a failure this package built.
type budget struct {
	ctxErr   func() error
	fault    *LimitError // the first limit this budget raised, which a parser above it may have hidden
	in       *ingress    // the call's stream, nil for a zip
	lim      Limits
	f        Format
	entries  int64
	streamed int64
	written  int64
	stepped  int64 // the declared sizes of the tar entries that were stepped over, in every walk
	names    int64
	used     time.Duration // of the processor, by the children of this call
}

// project is err, which a source, a decoder or a parser returned, as the call reports it: the context's error once
// the context is done, else an error of this package as it is, else what a parser hid: the limit this budget raised,
// or the source's failure. Anything else is a corrupt stream, and err is dropped unread.
func (b *budget) project(err error) error {
	if cerr := b.ctxErr(); cerr != nil {
		return cerr
	}
	switch err.(type) { //nolint:errorlint // this package's own values, never wrapped
	case *failure, *LimitError:
		return err
	}
	switch {
	case b.fault != nil:
		return b.fault
	case b.in != nil && b.in.failed.Load():
		return unreadable
	}
	return corrupt(b.f)
}

// limit raises the crossing of l, configured at at, and keeps the first one raised for project.
func (b *budget) limit(l Limit, at int64) error {
	if b.fault == nil {
		b.fault = &LimitError{Limit: l, At: at}
	}
	return b.project(b.fault)
}

// entry charges one entry, an archive entry or a created parent, against MaxEntries.
func (b *budget) entry() error {
	b.entries++
	if b.entries > b.lim.MaxEntries {
		return b.limit(MaxEntries, b.lim.MaxEntries)
	}
	return nil
}

// declared checks an entry's declared content size, -1 when it does not fit an int64, against MaxEntryBytes before
// any of the content is read.
func (b *budget) declared(size int64) error {
	if size < 0 || size > b.lim.MaxEntryBytes {
		return b.limit(MaxEntryBytes, b.lim.MaxEntryBytes)
	}
	return nil
}

// input is src, the caller's stream, as the call reads it.
func (b *budget) input(src io.Reader) *ingress {
	b.in = &ingress{r: src, ctxErr: b.ctxErr}
	return b.in
}

// stream meters the decoded stream against MaxBytes.
func (b *budget) stream(r io.Reader) io.Reader {
	return &meter{r: r, b: b, total: &b.streamed, limit: MaxBytes, at: b.lim.MaxBytes}
}

// content meters one entry's content against MaxEntryBytes and, when it is written, the call's written content
// against MaxBytes.
func (b *budget) content(r io.Reader, written bool) io.Reader {
	var n int64
	r = &meter{r: r, b: b, total: &n, limit: MaxEntryBytes, at: b.lim.MaxEntryBytes}
	if written {
		r = &meter{r: r, b: b, total: &b.written, limit: MaxBytes, at: b.lim.MaxBytes}
	}
	return r
}

// meter counts the bytes read through it into total, failing past at, and projects every error but io.EOF.
type meter struct {
	r     io.Reader
	b     *budget
	total *int64
	at    int64
	limit Limit
}

// Read returns no data with the limit error: io.ReadFull drops an error that arrives with the bytes it asked for, so
// the limit would pass unseen. The context is checked after the read before anything else, so a cancellation wins
// over the end or the overrun that read produced.
func (m *meter) Read(p []byte) (int, error) {
	if err := m.b.ctxErr(); err != nil {
		return 0, err
	}
	if *m.total > m.at {
		return 0, m.b.limit(m.limit, m.at)
	}
	if room := m.at - *m.total; int64(len(p))-1 > room {
		p = p[:room+1]
	}
	n, err := m.r.Read(p)
	*m.total += int64(n)
	if cerr := m.b.ctxErr(); cerr != nil {
		return 0, cerr
	}
	if *m.total > m.at {
		return 0, m.b.limit(m.limit, m.at)
	}
	if err == nil || end(err) {
		return n, err
	}
	return 0, m.b.project(err)
}

// ingress is the caller's stream. Each read checks the call's context before and after it, and only io.EOF itself ends
// it: any other error, one that wraps io.EOF or the source's own cancellation included, is a failure of the source,
// with no bytes. Its first error is every later one, so a source is not read again after it. A read already blocked in
// the source returns only when the source does. [Command] reads it from a goroutine of its own, so failed is atomic.
type ingress struct {
	r      io.Reader
	ctxErr func() error
	err    error
	failed atomic.Bool
}

func (g *ingress) Read(p []byte) (int, error) {
	if g.err != nil {
		return 0, g.err
	}
	n, err := g.read(p)
	g.err = err
	return n, err
}

func (g *ingress) read(p []byte) (int, error) {
	if err := g.ctxErr(); err != nil {
		return 0, err
	}
	n, err := g.r.Read(p)
	if cerr := g.ctxErr(); cerr != nil {
		return 0, cerr
	}
	if err == nil || end(err) {
		return n, err
	}
	g.failed.Store(true)
	return 0, unreadable // no byte that came with a failure is used
}

// atEnd is nil when the source has ended, reading on when it has not said so yet. A byte more is what the decoder left
// behind.
func (g *ingress) atEnd() error {
	var b [1]byte
	_, err := io.ReadFull(g, b[:])
	switch {
	case end(err):
		return nil
	case err == nil:
		return errLeft
	}
	return err
}

var errLeft = refuse(0, "the input goes on after the end of the stream")

// sourceAt is a source read at any place as ingress reads a stream: the context is checked around each read, a full
// read is whole with no error or io.EOF itself, a short one ending at io.EOF itself is the end, and anything else, a
// full read with another error included, is a failure of the source with no bytes.
type sourceAt struct {
	r      io.ReaderAt
	ctxErr func() error
}

func (s *sourceAt) ReadAt(p []byte, off int64) (int, error) {
	if err := s.ctxErr(); err != nil {
		return 0, err
	}
	n, err := s.r.ReadAt(p, off)
	if cerr := s.ctxErr(); cerr != nil {
		return 0, cerr
	}
	switch {
	case err != nil && !end(err):
		return 0, unreadable
	case n == len(p):
		return n, nil
	case end(err):
		return n, io.EOF
	}
	return 0, unreadable // a short read with no error breaks the io.ReaderAt contract
}
