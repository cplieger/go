package httpclient

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
)

// Unsent reports whether err proves that no server can have run its request, so that a
// write can be sent again without running twice. False means only that one may have.
// Errors of [NewRetryRoundTripper] and [WitnessSend] can prove it: no connection came
// about, or it failed before the first header was written. Over several tries it speaks
// for all of them. After [Do] or [GetBytes] it speaks for the last try alone, and of
// the errors of two calls joined into one it says nothing.
func Unsent(err error) bool { return factsOf(err).found&(foundUnsent|foundLeft) == foundUnsent }

// WitnessSend returns a RoundTripper over next whose errors [Unsent] can judge, for a
// client without retries or below a RoundTripper of your own. [NewRetryRoundTripper]
// does the same for the transport it stands on. Only an [*http.Transport] is watched,
// also under [StallTimeout]: over any other next it proves nothing.
func WitnessSend(next http.RoundTripper) http.RoundTripper { return witnessed{next: next} }

type witnessed struct{ next http.RoundTripper }

func (w witnessed) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err, unsent := watchSend(w.next, req)
	// http.Client looks for this very type to say that a server speaks plain HTTP.
	if _, plain := err.(tls.RecordHeaderError); unsent && !plain { //nolint:errorlint // as http.Client looks
		err = &sendError{Err: err}
	}
	return resp, err
}

// CloseIdleConnections closes next's idle connections where it can.
func (w witnessed) CloseIdleConnections() { closeIdle(w.next) }

// watched reports whether rt tells every hook of a trace. Another transport may leave
// one out.
func watched(rt http.RoundTripper) bool {
	switch rt := rt.(type) {
	case *http.Transport:
		return true
	case *stallTimeout:
		return watched(rt.next)
	}
	return false
}

// ownEnd is err, or ctx's own error once ctx has ended for a cause of its caller's:
// net/http answers with that cause, and an errgroup's is the error of another call.
func ownEnd(ctx context.Context, err error) error {
	if ended := ctx.Err(); err != nil && ended != nil && context.Cause(ctx) != ended {
		return ended
	}
	return err
}

// watchSend makes one round trip and reports whether its error proves the request
// unsent.
func watchSend(next http.RoundTripper, req *http.Request) (resp *http.Response, err error, unsent bool) { //nolint:revive // the error stays beside its response
	ctx := req.Context()
	if !watched(next) {
		resp, err = next.RoundTrip(req)
		return resp, ownEnd(ctx, err), false
	}
	var asked, connected, wrote atomic.Bool
	resp, err = next.RoundTrip(req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn:          func(string) { asked.Store(true) },
		GotConn:          func(httptrace.GotConnInfo) { connected.Store(true) },
		WroteHeaderField: func(string, []string) { wrote.Store(true) },
	})))
	err = ownEnd(ctx, err)
	switch {
	case err == nil, !asked.Load(), wrote.Load():
		// A protocol registered with the transport asks for no connection.
		return resp, err, false
	case connected.Load() && (ctx.Err() != nil || req.Cancel != nil): //nolint:staticcheck // a caller may still use Cancel
		// HTTP/2 returns from a cancelled request while its writer may still send the
		// headers. In every other case net/http waits for its writer.
		return resp, err, false
	}
	// A redirect's hop follows a request that a server has answered.
	return resp, err, req.Response == nil
}

// afterSends takes the proof away from err where a try of its call left, for an error a
// hook of the caller's handed in.
func afterSends(err error, left bool) error {
	if left && Unsent(err) {
		return &sendError{Err: err, left: true}
	}
	return err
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
