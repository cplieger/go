package httpclient

import (
	"context"
	"io"
	"net/http"
	"time"
)

// TransportConfig configures [NewRetryRoundTripper] and [NewRetry]. The zero
// value is ready to use.
type TransportConfig struct {
	// Observer gets each try and the end of each request. The transport logs
	// nothing itself.
	Observer Observer
	// CheckRetry, when set, decides in place of the package's own rule whether to
	// try again, by the response or the error of the last try. An error of its own
	// ends the request with that. The attempts and the body still limit it.
	CheckRetry func(ctx context.Context, resp *http.Response, err error) (bool, error)
	// OnRetry runs before each further try, retry 1 for the first of them, with
	// what the try before gave. req has the caller's credentials on it.
	OnRetry func(retry int, req *http.Request, resp *http.Response, err error)
	// MaxAttempts is how often a request is sent in all: 0 for 3, below 0 for once.
	MaxAttempts int
	// BaseDelay is the wait before the second try, as for [WithBaseDelay].
	BaseDelay time.Duration
	// RetryNonIdempotent repeats every method. By default these are repeated: GET,
	// HEAD, OPTIONS, TRACE, and any request with an Idempotency-Key header, which
	// its server must then honor.
	RetryNonIdempotent bool
}

type retryTransport struct {
	next http.RoundTripper
	cfg  TransportConfig
}

var direct = Transport()

// NewRetryRoundTripper returns a transport that sends a request through next
// again when it failed or got a status of [IsRetryableStatus], after the wait of
// its Retry-After, at most [RetryAfterCap]. A nil next is one [Transport] that
// all such transports share.
//
// A request with a body is repeated only when it has a GetBody. When the tries
// run out, the last answer comes back without an error, a 503 too, so check its
// status. A body that breaks off later is not seen here.
func NewRetryRoundTripper(next http.RoundTripper, cfg TransportConfig) http.RoundTripper {
	if next == nil {
		next = direct
	}
	switch {
	case cfg.MaxAttempts == 0:
		cfg.MaxAttempts = defaultAttempts
	case cfg.MaxAttempts < 0:
		cfg.MaxAttempts = 1
	}
	if cfg.BaseDelay <= 0 {
		cfg.BaseDelay = defaultBaseDelay
	}
	return &retryTransport{next: next, cfg: cfg}
}

// NewRetry returns a client on [NewRetryRoundTripper] with a redirect policy, and
// panics without one: http.Client would follow a redirect anywhere. It has no
// Timeout, which would span all tries, so give each request a context that ends:
// a server that goes silent would hold it for ever.
func NewRetry(base http.RoundTripper, policy func(*http.Request, []*http.Request) error, cfg TransportConfig) *http.Client {
	if policy == nil {
		panic("httpclient.NewRetry: nil redirect policy")
	}
	return &http.Client{Transport: NewRetryRoundTripper(base, cfg), CheckRedirect: policy}
}

// CloseIdleConnections lets http.Client.CloseIdleConnections through.
func (t *retryTransport) CloseIdleConnections() {
	if c, ok := t.next.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

// repeatable reports whether req may be sent twice, and can be.
func (t *retryTransport) repeatable(req *http.Request) bool {
	if req.Body != nil && req.Body != http.NoBody && req.GetBody == nil {
		return false
	}
	switch req.Method {
	case "", http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	}
	return t.cfg.RetryNonIdempotent || req.Header.Get("Idempotency-Key") != ""
}

func (t *retryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	repeatable := t.repeatable(req)
	var (
		resp    *http.Response
		failure error
		again   bool
	)
	// drop gives an answer up. It does not read the rest: net/http does that by
	// itself after Close, within 50 ms, and a server that stalls inside its error
	// page would hold the next try up.
	drop := func() {
		if resp != nil {
			_ = resp.Body.Close()
			resp = nil
		}
	}
	l := loop{observer: t.cfg.Observer, attempts: t.cfg.MaxAttempts, baseDelay: t.cfg.BaseDelay}
	l.judge = func(err error) (bool, time.Duration) {
		if resp != nil {
			return again, min(ParseRetryAfterResponse(resp), RetryAfterCap)
		}
		return again, askedWait(err)
	}
	l.before = func(tried int) {
		if t.cfg.OnRetry != nil {
			t.cfg.OnRetry(tried, req, resp, failure)
		}
		drop()
	}
	_, err := l.run(ctx, func(a *Attempt) error {
		resp, failure = t.send(req, a) //nolint:bodyclose // the caller closes it, or drop
		again = false
		if !repeatable {
			return failure
		}
		var err error
		if again, err = t.worthRetry(ctx, resp, failure); err != nil {
			again = false
			return LogSafeError(&stageError{stage: "check retry", err: err})
		}
		return failure
	})
	if err != nil {
		drop()
		return nil, err
	}
	return resp, nil
}

func (t *retryTransport) worthRetry(ctx context.Context, resp *http.Response, err error) (bool, error) {
	switch {
	case t.cfg.CheckRetry != nil:
		return t.cfg.CheckRetry(ctx, resp, err)
	case err != nil:
		return transient(err, true), nil
	}
	return IsRetryableStatus(resp.StatusCode), nil
}

// send is one try. The caller's request is not touched, as a RoundTripper must.
func (t *retryTransport) send(req *http.Request, a *Attempt) (*http.Response, error) {
	try := req.Clone(req.Context())
	if a.Number > 1 && req.GetBody != nil {
		body, err := req.GetBody()
		if err != nil {
			return nil, LogSafeError(&stageError{stage: "rewind request body", err: err})
		}
		try.Body = body
	}
	resp, err := t.next.RoundTrip(try)
	if err == io.EOF {
		err = errHungUp
	}
	if err != nil {
		return nil, LogSafeError(tripError(req.Context(), err))
	}
	if resp.Body == nil { // allowed by http.Client
		resp.Body = http.NoBody
	}
	a.Status, a.RetryAfter = resp.StatusCode, min(ParseRetryAfterResponse(resp), RetryAfterCap)
	return resp, nil
}

// stageError names the step of the transport that failed on code of the app,
// whose error can say anything.
type stageError struct {
	err   error
	stage string
}

func (e *stageError) Error() string { return "httpclient: " + e.stage }
func (e *stageError) Unwrap() error { return e.err }
