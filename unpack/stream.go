package unpack

import (
	"cmp"
	"errors"
	"io"
	"sync"
	"sync/atomic"

	"github.com/cplieger/go/unpack/internal/ingress"
)

// stream is Decompress's stream: the one place a verdict is reached, kept, and handed out. Its Read meters the decoded
// bytes against maxOut, charging the bytes a read returned before it looks at any failure that came with them, and
// projects every failure into one the package builds. Its first result other than data, io.EOF included, is every
// later result, so no decoder and no source is read again after the stream failed or ended.
type stream struct {
	ctxErr  func() error
	src     io.Reader       // the decoded stream
	in      *ingress.Reader // the caller's source behind the boundary
	dec     io.Closer       // the Decoder's stream; nil for Raw, Gz and Bz2
	err     error           // the terminal Read result; touched only by the reading goroutine
	verdict error           // the end's verdict, io.EOF or a failure; written inside once by the Read that claimed the end
	maxOut  int64
	room    int64 // the bytes maxOut still allows
	once    sync.Once
	state   atomic.Uint32 // the lifecycle; Close and the source boundary read it from any goroutine
	f       Format
	maxDict uint32
}

// The stream's lifecycle. The Read that reaches the end claims the stream as ending, closes the decoder and certifies
// the end, then marks it ended. A failed Read, the caller's Close or a failed setup marks it stopped. An end a Decoder
// reports after stopped is no end of the stream, and once the stream is ended or stopped the source boundary admits no
// read; while it is ending, a Decoder's Close may still read its input.
const (
	open uint32 = iota
	ending
	ended
	stopped
)

// errClosed is the result of a Read that Close interrupted or followed before the end.
var errClosed = errors.New("unpack: the stream is closed")

func (s *stream) Read(p []byte) (int, error) {
	if s.err != nil {
		return 0, again(s.err)
	}
	n, err := s.read(p)
	if err == nil {
		return n, nil
	}
	s.err = err
	s.state.CompareAndSwap(open, stopped)
	return n, again(err)
}

// read is one Read before the latch. The probe byte past the room may land in p, which io.Reader lets a Read use; it
// is never counted in n.
func (s *stream) read(p []byte) (int, error) {
	if err := s.halted(); err != nil {
		return 0, err
	}
	if int64(len(p)) > s.room {
		p = p[:s.room+1] // one byte past the room tells an overrun from a stream that ends at the limit
	}
	n, err := s.src.Read(p)
	if herr := s.halted(); herr != nil {
		return 0, herr
	}
	if int64(n) > s.room {
		return 0, &LimitError{Limit: MaxBytes, At: s.maxOut}
	}
	s.room -= int64(n)
	switch {
	case err == nil:
		return n, nil
	case !end(err):
		return 0, s.refusal(err)
	}
	if err := s.finish(); err != io.EOF { //nolint:errorlint // the sentinel itself, the certified end
		return 0, err
	}
	return n, io.EOF
}

// halted is the context's error once it is done, else errClosed once the stream is ended or stopped. The source
// boundary asks it before and after each read, from whatever goroutine a Decoder reads on. The state is sampled first,
// so a cancellation already visible when the stop is seen wins.
func (s *stream) halted() error {
	st := s.state.Load()
	if err := s.ctxErr(); err != nil {
		return err
	}
	if st == ended || st == stopped {
		return errClosed
	}
	return nil
}

// finish claims the end of the stream and returns its verdict: io.EOF, or the failure that decides against it. Only the
// Read that wins open to ending can certify io.EOF.
func (s *stream) finish() error {
	if !s.state.CompareAndSwap(open, ending) {
		return cmp.Or(s.ctxErr(), errClosed)
	}
	s.finalize(true)
	s.state.Store(ended)
	return s.verdict
}

// finalize closes the decoder exactly once and, at the end of the stream, certifies the end: a failed Close, such as
// a child that exited non-zero, decides against it, then the context once it is done, then a source failure that the
// decoder reported as the end instead.
func (s *stream) finalize(atEnd bool) {
	s.once.Do(func() {
		var cerr error
		if s.dec != nil {
			cerr = s.dec.Close()
		}
		if !atEnd {
			return
		}
		switch {
		case cerr != nil:
			s.verdict = s.refusal(cerr)
		case s.ctxErr() != nil:
			s.verdict = s.ctxErr()
		case s.in.Failed():
			s.verdict = corrupt(s.f)
		default:
			s.verdict = io.EOF
		}
	})
}

// Close stops the stream and closes the decoder once. After the end it reports the end's verdict, nil for a whole
// stream; before the end it returns nil, so a decoder closed mid-stream, a killed child included, fails for that
// reason alone. A Close during the end's certification waits for it.
func (s *stream) Close() error {
	s.state.CompareAndSwap(open, stopped)
	s.finalize(false)
	if s.state.Load() == stopped || end(s.verdict) {
		return nil
	}
	return again(s.verdict)
}

// refusal projects err, which a source, a decoder or the decoder's Close returned: the context's error once it is
// done, else for a dictionary refusal, a non-nil *LimitError returned as is, a new one built with the maxDict the
// decoder was given, so no value the decoder chose reaches the caller, else a corrupt stream. The chain is not walked,
// so no method of err runs, and err is dropped.
func (s *stream) refusal(err error) error {
	if err == nil {
		return nil
	}
	if cerr := s.ctxErr(); cerr != nil {
		return cerr
	}
	if le, ok := err.(*LimitError); ok && le != nil && le.Limit == MaxDict { //nolint:errorlint // the error itself, by contract
		return &LimitError{Limit: MaxDict, At: int64(s.maxDict)}
	}
	return corrupt(s.f)
}
