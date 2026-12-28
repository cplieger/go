package httpclient

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
)

// Unsent reports whether err proves that no server can have run its request, so that a
// write can be sent again without running twice. False means only that one may have.
// Errors of [NewRetryRoundTripper] and [WitnessSend] can prove it: no connection came
// about, or it failed before the first header was written. Over several tries it speaks
// for all of them. After [Do] or [GetBytes] it speaks for the last try alone, and of
// the errors of two calls joined into one it says nothing. An [http.Client] also returns
// what your own CheckRedirect or GetBody fails with: the error of another call there
// speaks for that call. [WithNext] takes the proof away, and so does the Timeout of an
// http.Client: bound the request's context instead.
func Unsent(err error) bool {
	// An error too large to read whole may hold the word that a try left.
	return factsOf(err).found&(foundUnsent|foundLeft|foundCut) == foundUnsent
}

// WitnessSend returns a RoundTripper over next whose errors [Unsent] can judge, for a
// client without retries or below a RoundTripper of your own. [NewRetryRoundTripper]
// does the same for the transport it stands on. Only an [*http.Transport] is watched,
// also under [StallTimeout]. Over any other next the proof is that of the WitnessSend
// below it, and next must send all it sends through that one and with the request's
// context: nothing here sees what goes another way. A RoundTripper of your own that
// sends more than once needs a second WitnessSend around it, or the error speaks for
// its last try alone. A nil next is a [Transport]'s default.
func WitnessSend(next http.RoundTripper) http.RoundTripper {
	if next == nil {
		next = sharedDirect
	}
	return witnessed{next: next}
}

type witnessed struct{ next http.RoundTripper }

func (w witnessed) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err, unsent := watchSend(w.next, req)
	if unsent {
		// http.Client says so of the bare error alone, and the mark would hide it.
		if tlsErr, ok := err.(tls.RecordHeaderError); ok && string(tlsErr.RecordHeader[:]) == "HTTP/" { //nolint:errorlint // as http.Client looks
			err = http.ErrSchemeMismatch
		}
		// The rules that retry a hang-up know net/http's bare io.EOF only without a mark on it.
		err = &sendError{Err: nameHangUp(err)}
	}
	return resp, err
}

// CloseIdleConnections closes next's idle connections where it can.
func (w witnessed) CloseIdleConnections() { closeIdle(w.next) }

// netTransport is the net/http transport rt sends through, or nil. Another transport may
// leave a hook of the trace out.
func netTransport(rt http.RoundTripper) *http.Transport {
	switch rt := rt.(type) {
	case *http.Transport:
		return rt
	case *stallTimeout:
		return netTransport(rt.next)
	}
	return nil
}

// ownEnd is err, or ctx's own error where err is the cause a caller ended ctx with:
// net/http answers with that cause, and an errgroup's is the error of another call.
func ownEnd(ctx context.Context, err error) error {
	ended := ctx.Err()
	if err == nil || ended == nil {
		return err
	}
	if cause := context.Cause(ctx); cause != ended && errors.Is(err, cause) {
		return ended
	}
	return err
}

// sendCount counts what the witnesses below one round trip saw: every send as it
// begins, and again once it is proven that it never left.
type sendCount struct{ begun, unsent atomic.Int32 }

type sendCountKey struct{}

func (c *sendCount) proven() bool {
	unsent := c.unsent.Load()
	return unsent > 0 && unsent == c.begun.Load()
}

// watchSend makes one round trip and reports whether its error proves the request
// unsent. Where it does not, the error keeps no proof of another call, which the cause
// of a context or the request's own body can carry.
func watchSend(next http.RoundTripper, req *http.Request) (resp *http.Response, err error, unsent bool) { //nolint:revive // the error stays beside its response
	ctx := req.Context()
	if above, ok := ctx.Value(sendCountKey{}).(*sendCount); ok {
		above.begun.Add(1)
		defer func() {
			if unsent {
				above.unsent.Add(1)
			}
		}()
	}
	if ended := endedBefore(req); ended != nil {
		return nil, ended, req.Response == nil
	}
	if t := netTransport(next); t != nil {
		resp, err, unsent = watchTransport(t, next, req)
	} else {
		var below sendCount
		resp, err = next.RoundTrip(req.WithContext(context.WithValue(ctx, sendCountKey{}, &below)))
		unsent = below.proven()
	}
	if err == nil {
		if resp != nil && resp.Body != nil && resp.Body != http.NoBody {
			// A body one can write to is a connection of its own, as after a 101.
			if _, writes := resp.Body.(io.Writer); !writes {
				resp.Body = &ownBody{ReadCloser: resp.Body, ctx: req.Context}
			}
		}
		return resp, nil, false
	}
	// A redirect's hop follows a request that a server has answered.
	unsent = unsent && req.Response == nil
	return resp, afterSends(ownEnd(ctx, err), !unsent), unsent
}

// endedBefore is the error of a context that ended before req was sent, with the body
// closed as a round tripper has to. net/http asks for no connection then either, but
// shows nothing of it.
func endedBefore(req *http.Request) error {
	err := req.Context().Err()
	if err != nil && req.Body != nil {
		_ = req.Body.Close()
	}
	return err
}

// watchTransport is one round trip through next, which ends at t, and whether an error
// of it proves the request unsent.
func watchTransport(t *http.Transport, next http.RoundTripper, req *http.Request) (*http.Response, error, bool) { //nolint:revive // as watchSend
	ctx := req.Context()
	var asked, connected, wrote atomic.Bool
	resp, err := next.RoundTrip(req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn:          func(string) { asked.Store(true) },
		GotConn:          func(httptrace.GotConnInfo) { connected.Store(true) },
		WroteHeaderField: func(string, []string) { wrote.Store(true) },
	})))
	switch {
	case !asked.Load(), wrote.Load():
		// A protocol registered with the transport asks for no connection.
		return resp, err, false
	case connected.Load() && (ctx.Err() != nil || req.Cancel != nil): //nolint:staticcheck // a caller may still use Cancel
		// HTTP/2 returns from a cancelled request while its writer may still send the
		// headers. In every other case net/http waits for its writer.
		return resp, err, false
	}
	return resp, err, !ownProtocols(t)
}

// ownProtocols reports whether the caller gave t a protocol of its own, which need not
// tell the trace's hooks. It is for after a round trip, whose first one fills the map.
func ownProtocols(t *http.Transport) bool {
	for _, start := range t.TLSNextProto {
		name := runtime.FuncForPC(reflect.ValueOf(start).Pointer()).Name()
		if !strings.HasPrefix(name, "net/http.") && !strings.HasPrefix(name, "golang.org/x/net/http2.") {
			return true
		}
	}
	return false
}

// ownBody is the body of an answer whose read errors are its own call's.
type ownBody struct {
	io.ReadCloser
	ctx func() context.Context
}

func (b *ownBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF { //nolint:errorlint // a body ends with the bare io.EOF
		err = afterSends(ownEnd(b.ctx(), err), true)
	}
	return n, err
}

// afterSends takes the proof away from err where a try of its call left: a hook of the
// caller's can hand in the error of an earlier try.
func afterSends(err error, left bool) error {
	if left && Unsent(err) {
		return &sendError{Err: err, left: true}
	}
	return err
}

// endedAfter marks err, which ended a call between two tries, with the proof that no try
// before it left.
func endedAfter(err error, left bool) error {
	if left {
		return err
	}
	return &sendError{Err: err}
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

// peelSend takes the send marks off the top of err, or off what one *url.Error there
// holds, for the rules that look at the top alone. Two witnesses leave two marks.
func peelSend(err error) (mark *sendError, bare error) {
	u, underURL := err.(*url.Error)
	bare = err
	if underURL && u != nil {
		bare = u.Err
	}
	for {
		m, ok := bare.(*sendError)
		if !ok || m == nil {
			break
		}
		mark = &sendError{Err: m.Err, left: m.left || mark != nil && mark.left}
		bare = m.Err
	}
	switch {
	case mark == nil:
		return nil, err
	case underURL:
		return mark, &url.Error{Op: u.Op, URL: u.URL, Err: bare}
	}
	return mark, bare
}

// remark puts mark back over err.
func remark(err error, mark *sendError) error {
	if mark == nil {
		return err
	}
	return &sendError{Err: err, left: mark.left}
}
