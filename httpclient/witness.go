package httpclient

import (
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
)

// Unsent reports whether err proves that nothing of its request reached a server, so
// that a write can be sent again without running twice. False means only that it may
// have. Errors of [NewRetryRoundTripper] and [WitnessSend] can prove it: no connection
// came about, or it failed before the first header was written. Over several tries it
// speaks for all of them. After [Do] or [GetBytes] it speaks for the last try alone.
func Unsent(err error) bool { return factsOf(err).found&(foundUnsent|foundLeft) == foundUnsent }

// WitnessSend returns a RoundTripper over next whose errors [Unsent] can judge, for a
// client without retries. [NewRetryRoundTripper] does the same by itself. It proves
// nothing over a next that is not net/http's and reports nothing to
// [httptrace.ClientTrace].
func WitnessSend(next http.RoundTripper) http.RoundTripper { return witnessed{next: next} }

type witnessed struct{ next http.RoundTripper }

func (w witnessed) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err, unsent := watchSend(w.next, req)
	if unsent {
		err = &sendError{Err: err}
	}
	return resp, err
}

// CloseIdleConnections closes next's idle connections where it can.
func (w witnessed) CloseIdleConnections() { closeIdle(w.next) }

// watchSend makes one round trip and reports whether its error proves the request
// unsent.
func watchSend(next http.RoundTripper, req *http.Request) (resp *http.Response, err error, unsent bool) { //nolint:revive // the error stays beside its response
	ctx := req.Context()
	var asked, connected, wrote atomic.Bool
	resp, err = next.RoundTrip(req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn:          func(string) { asked.Store(true) },
		GotConn:          func(httptrace.GotConnInfo) { connected.Store(true) },
		WroteHeaderField: func(string, []string) { wrote.Store(true) },
	})))
	switch {
	case err == nil, !asked.Load(), wrote.Load():
		return resp, err, false
	case connected.Load() && ctx.Err() != nil:
		// HTTP/2 returns from an ended context while its writer may still send the
		// headers. In every other case net/http waits for its writer.
		return resp, err, false
	}
	// A redirect's hop follows a request that a server has answered.
	return resp, err, req.Response == nil
}

// sendError marks an error as [Unsent]'s proof, or takes that proof away where a try
// before this one left. It says nothing else.
type sendError struct {
	Err  error
	src  *source // the place a view rebuilt it for
	left bool
}

func (e *sendError) Error() string { return e.Err.Error() }

func (e *sendError) Unwrap() error { return e.Err }

func (e *sendError) placeOf() *source { return e.src }

// Timeout keeps the answer of the error it marks.
func (e *sendError) Timeout() bool { return isTimeout(e.Err) }
