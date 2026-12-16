package unpack

import (
	"context"
	"io"
	"sync"
	"sync/atomic"
)

// watched is an open [Decoder] stream closed exactly once: at its end, by the caller, or when the call's context is
// done, which makes a pending Read return. It is the decoder seam: every error the decoder returns, from Read or from
// Close, passes through refusal, so none reaches the caller.
type watched struct {
	rc      io.ReadCloser
	b       *budget
	err     error // rc.Close's result, written inside once
	end     error // the terminal Read result, sticky; touched only by the reading goroutine
	stop    func() bool
	maxDict uint32
	once    sync.Once
	ended   atomic.Bool // Read saw the end of the stream; read by Close, which may run on another goroutine
}

func watch(ctx context.Context, b *budget, maxDict uint32, rc io.ReadCloser) *watched {
	w := &watched{rc: rc, b: b, maxDict: maxDict}
	w.stop = context.AfterFunc(ctx, w.shut)
	return w
}

func (w *watched) shut() { w.once.Do(func() { w.err = w.rc.Close() }) }

// Read closes the decoder at the end of the stream, so a child that exited non-zero fails the read that would have
// returned io.EOF, and every later Read returns that same result without touching the closed decoder. An end seen
// once the context is done is the context's error: the watch's Close can end a killed child's output with io.EOF,
// which is no complete stream. The bytes the decoder returned with a failure are returned with its projection, so the
// meter above charges them first.
func (w *watched) Read(p []byte) (int, error) {
	if w.end != nil {
		return 0, w.end
	}
	n, err := w.rc.Read(p)
	switch {
	case err == nil:
		return n, nil
	case !end(err):
		return n, w.b.refusal(w.maxDict, err)
	}
	if cerr := w.b.ctxErr(); cerr != nil {
		w.end = cerr
		return n, cerr
	}
	w.ended.Store(true)
	w.end = io.EOF
	if cerr := w.Close(); cerr != nil {
		w.end = cerr
	}
	return n, w.end
}

// Close stops the watch and closes the decoder. Its error counts only once the stream has ended: a decoder closed
// mid-stream, a killed child included, fails for that reason alone.
func (w *watched) Close() error {
	w.stop()
	w.shut()
	if w.ended.Load() && w.err != nil {
		return w.b.refusal(w.maxDict, w.err)
	}
	return nil
}

// refusal projects err, which a Decoder given maxDict returned. A dictionary refusal, a non-nil *LimitError returned
// as is, is rebuilt with the maxDict the decoder was given, so no value the decoder chose reaches the caller. The
// chain is not walked, so no method of the decoder's error runs. Anything else, any other limit included, is
// projected.
func (b *budget) refusal(maxDict uint32, err error) error {
	if le, ok := err.(*LimitError); ok && le != nil && le.Limit == MaxDict && b.ctxErr() == nil { //nolint:errorlint // the error itself, by contract
		return b.limit(MaxDict, int64(maxDict))
	}
	return b.project(err)
}
