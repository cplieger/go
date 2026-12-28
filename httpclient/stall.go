package httpclient

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync/atomic"
	"time"
)

// StallTimeout is a round tripper over next that gives up an answer whose body
// stops coming: when one read of it waits longer than d, the request ends and the
// read fails with an error that [IsTransient] accepts and [CauseOf] calls
// [CauseTimeout]. The length of the whole answer does not matter, and time the
// caller spends between two reads does not count. Where net/http unpacks a gzip
// answer by itself, one read can wait for 32 KB of unpacked text, so d has to
// cover that at the slowest speed you accept. It bounds
// nothing before the body: ResponseHeaderTimeout does. next has to end a read
// when the request's context ends, as net/http's transport does. A nil next is a
// [Transport]'s default, and a d of zero or less adds no bound. Do not use it for a
// stream that is quiet by nature, such as server-sent events without a heartbeat.
func StallTimeout(next http.RoundTripper, d time.Duration) http.RoundTripper {
	if next == nil {
		next = sharedDirect
	}
	if d <= 0 {
		return next
	}
	return &stallTimeout{next: next, d: d}
}

type stallTimeout struct {
	next http.RoundTripper
	d    time.Duration
}

func (s *stallTimeout) RoundTrip(r *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithCancel(r.Context())
	bounded := r.WithContext(ctx)
	resp, err := s.next.RoundTrip(bounded)
	if err != nil || resp.Body == nil || resp.Body == http.NoBody || resp.StatusCode == http.StatusSwitchingProtocols {
		cancel() // after a 101 the body is the connection, which the request no longer bounds
	} else {
		resp.Body = &stallBody{body: resp.Body, caller: r.Context, cancel: cancel, d: s.d}
	}
	if resp != nil && resp.Request == bounded {
		resp.Request = r
	}
	return resp, err
}

func (s *stallTimeout) CloseIdleConnections() { closeIdle(s.next) }

// stallBody is a body that a timer watches while a read waits.
type stallBody struct {
	caller  func() context.Context
	body    io.ReadCloser
	cancel  context.CancelFunc
	d       time.Duration
	stalled atomic.Bool
}

func (b *stallBody) Read(p []byte) (int, error) {
	timer := time.AfterFunc(b.d, func() {
		b.stalled.Store(true)
		b.cancel()
	})
	n, err := b.body.Read(p)
	timer.Stop()
	if err == nil {
		return n, nil
	}
	if b.stalled.Load() && !errors.Is(err, io.EOF) && b.caller().Err() == nil {
		err = errStalled
	}
	b.cancel() // the body has ended, whether or not the caller closes it
	if !errors.Is(err, io.EOF) {
		err = ownEnd(b.caller(), err)
	}
	return n, err
}

func (b *stallBody) Close() error {
	defer b.cancel()
	return b.body.Close()
}

// stallError is a stalled body's error.
type stallError struct{ error }

func (stallError) Timeout() bool     { return true }
func (stallError) Temporary() bool   { return true }
func (stallError) IsTransient() bool { return true }

var errStalled = stallError{errors.New("httpclient: the answer stopped coming in the middle of its body")}
