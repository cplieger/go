package httpclient

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"
)

// CheckRetry is the signature for a retry policy function.
// It receives the context, the response (may be nil on transport error), and
// the error (nil on successful response). It returns whether to retry and an
// optional error to short-circuit with.
// Mirrors hashicorp/go-retryablehttp CheckRetry.
type CheckRetry func(ctx context.Context, resp *http.Response, err error) (bool, error)

// OnRetry is called before each retry attempt (not the initial request).
// attempt is 1-indexed (first retry = 1). resp may be nil on transport errors.
// req is the request as sent, credential headers included, so a library that
// hands a hook to its own callers passes [Observer] instead.
type OnRetry func(attempt int, req *http.Request, resp *http.Response, err error)

// PrepareRetry is called before each retry to allow request mutation
// (e.g., re-signing with a fresh token). Mirrors go-retryablehttp PrepareRetry.
type PrepareRetry func(req *http.Request) error

// TransportConfig configures a RetryRoundTripper (and, through NewRetry,
// the retrying client). The zero value is ready to use: three total attempts,
// one-second base delay, the default retry policy, no hooks, no elapsed ceiling, and
// replay of the safe methods and keyed requests only.
type TransportConfig struct {
	// Observer receives one Attempt per try and one Outcome per RoundTrip, a
	// request the transport sends once included. The transport logs nothing
	// itself, so Observer and OnRetry are where to watch it.
	Observer Observer
	// CheckRetry overrides the retry policy. nil means the default policy:
	// an error [IsTransient] accepts, or a status [IsRetryableStatus] accepts.
	// It gets the round trip's error reduced, as [LogSafeError] renders it;
	// an error the transport cannot read whole is not retried, whatever it
	// says.
	CheckRetry CheckRetry
	// OnRetry is a hook called before each retry attempt, with the request
	// and the failed attempt's response or error. The request carries the
	// caller's credential headers; Observer is the redacted record.
	OnRetry OnRetry
	// PrepareRetry is called before each retry to mutate the cloned request
	// (e.g. refresh an auth token).
	PrepareRetry PrepareRetry
	// MaxAttempts is the TOTAL attempt count including the initial request.
	// Zero means unset and takes the default of 3; a NEGATIVE value
	// means exactly one attempt (a zero struct field cannot distinguish absent
	// from zero, so try-once is spelled as a negative).
	MaxAttempts int
	// BaseDelay is the initial backoff delay; non-positive means
	// the default of one second. Waits are equal-jitter with overflow-safe
	// doubling, and a retryable response's Retry-After header (capped at
	// RetryAfterCap) overrides the computed wait.
	BaseDelay time.Duration
	// MaxElapsedTime is a hard ceiling on total time across retries,
	// including any honored Retry-After: when now+wait would meet or pass it,
	// the round-tripper aborts with [ErrMaxElapsed] instead of sleeping. It is
	// checked BETWEEN attempts and cannot interrupt a stalled in-flight
	// attempt; bound single attempts on the base transport (e.g.
	// ResponseHeaderTimeout) and the whole call with the request context.
	// Zero means no ceiling.
	MaxElapsedTime time.Duration
	// RetryNonIdempotent extends retries from the safe methods and keyed
	// requests to every method (POST, PUT, PATCH, DELETE and the rest).
	RetryNonIdempotent bool
}

// RetryRoundTripper implements http.RoundTripper with automatic retry: of the
// safe methods, of any request carrying a non-empty Idempotency-Key header,
// and with TransportConfig.RetryNonIdempotent of every request. A request
// whose body has no GetBody to rewind it is sent once.
//
// Unlike hashicorp/go-retryablehttp, it takes a plain *http.Request and counts
// total attempts (TransportConfig.MaxAttempts), not retries.
//
// The zero value retries over the transport NewRetryRoundTripper(nil, ...)
// uses, with the TransportConfig{} defaults; NewRetryRoundTripper sets the
// rest.
type RetryRoundTripper struct {
	observer           Observer
	next               http.RoundTripper
	checkRetry         CheckRetry
	onRetry            OnRetry
	prepareRetry       PrepareRetry
	baseDelay          time.Duration
	maxAttempts        int
	maxElapsedTime     time.Duration
	retryNonIdempotent bool
}

// NewRetryRoundTripper creates a RetryRoundTripper wrapping next with the
// given configuration. A nil next means one transport shared by every
// RetryRoundTripper without a base, with [New]'s settings and no proxy.
// TransportConfig{} gives the defaults (see its field docs).
func NewRetryRoundTripper(next http.RoundTripper, cfg TransportConfig) *RetryRoundTripper {
	if next == nil {
		next = sharedDirect
	}
	if w, ok := next.(witnessed); ok {
		next = w.next // watched here
	}
	return &RetryRoundTripper{
		observer:           cfg.Observer,
		next:               next,
		checkRetry:         cfg.CheckRetry,
		onRetry:            cfg.OnRetry,
		prepareRetry:       cfg.PrepareRetry,
		baseDelay:          cfg.BaseDelay,
		maxAttempts:        cfg.MaxAttempts,
		maxElapsedTime:     cfg.MaxElapsedTime,
		retryNonIdempotent: cfg.RetryNonIdempotent,
	}
}

// idempotencyKeyHeader is the header a client sets so its server can dedup
// a repeated non-idempotent request (draft-ietf-httpapi-idempotency-key-header).
const idempotencyKeyHeader = "Idempotency-Key"

// isSafeMethod reports a safe method (RFC 9110 section 9.2.1); an empty
// method is GET.
func isSafeMethod(method string) bool {
	switch method {
	case "", http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	}
	return false
}

// canRetry reports whether this request may be sent more than once: its
// method or its idempotency key allows it, and a body it carries can be
// rewound through GetBody.
func (rt *RetryRoundTripper) canRetry(req *http.Request) bool {
	if !isSafeMethod(req.Method) && !rt.retryNonIdempotent && req.Header.Get(idempotencyKeyHeader) == "" {
		return false
	}
	return req.Body == nil || req.Body == http.NoBody || req.GetBody != nil
}

// schedule returns the transport's budget: a zero MaxAttempts takes
// defaultMaxAttempts and a negative one means one attempt.
func (rt *RetryRoundTripper) schedule() schedule {
	s := schedule{attempts: rt.maxAttempts, baseDelay: rt.baseDelay, maxElapsed: rt.maxElapsedTime}
	switch {
	case s.attempts == 0:
		s.attempts = defaultMaxAttempts
	case s.attempts < 0:
		s.attempts = 1
	}
	if s.baseDelay <= 0 {
		s.baseDelay = defaultBaseDelay
	}
	return s
}

func (rt *RetryRoundTripper) transport() http.RoundTripper {
	if rt.next != nil {
		return rt.next
	}
	return sharedDirect
}

// RoundTrip implements http.RoundTripper: it retries an eligible request on a
// failure its policy accepts, honoring Retry-After on every retried status
// (RFC 9110 defines it for 503 and 3xx, RFC 6585 for 429), and never mutates req.
//
// When retries run out the last response comes back with a nil error, even a
// retryable 503: the caller must close its body and check resp.StatusCode.
// An error the transport cannot read whole is never retried, whatever a
// CheckRetry of yours says.
func (rt *RetryRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	obs := newObservation(rt.observer)
	if !rt.canRetry(req) {
		if !obs.on {
			t := rt.roundTripOnce(req, false)
			return t.resp, t.err
		}
		obs.begin(0)
		t := rt.observedTrip(&obs, req, false)
		obs.settle(0)
		return t.resp, obs.finish(t.err, t.err)
	}
	ctx := req.Context()
	var t trip
	left := false // whether a try before this one may have reached the server
	_, stopErr := rt.schedule().run(ctx, func(n int) (bool, time.Duration) {
		obs.begin(n)
		tryReq, buildErr := rt.buildAttemptRequest(ctx, req, n)
		if buildErr != nil {
			a := readOnce(buildErr)
			t = trip{err: a.err, f: a.f}
			obs.end(t.err, 0, 0, t.f.cause())
			return true, 0
		}
		t = rt.observedTrip(&obs, tryReq, left)
		left = left || t.f.found&(foundUnsent|foundLeft|foundCut) != foundUnsent
		retry, checkErr := rt.retry(ctx, &t)
		switch {
		case checkErr != nil:
			drainResp(t.resp)
			t = trip{err: LogSafeError(newStageError("check retry", checkErr))}
			return true, 0
		case !retry, t.err != nil && !t.f.whole():
			return true, 0
		case ctx.Err() != nil:
			drainResp(t.resp)
			t = trip{err: endedAfter(ctx.Err(), left)}
			return true, 0
		}
		return false, t.wait
	}, func(retry int, _ time.Duration) {
		if rt.onRetry != nil {
			rt.onRetry(retry, req, t.resp, t.err)
		}
		drainResp(t.resp)
	}, obs.settle)
	switch {
	case errors.Is(stopErr, ErrMaxElapsed) && t.err != nil:
		e := LogSafeError(newElapsedError(afterSends(t.err, left)))
		return nil, obs.finish(e, e)
	case errors.Is(stopErr, ErrMaxElapsed):
		return nil, obs.finish(ErrMaxElapsed, nil)
	case stopErr != nil:
		return nil, obs.finish(endedAfter(stopErr, left), nil)
	}
	last := afterSends(t.err, left)
	return t.resp, obs.finish(last, last)
}

// retry is the policy's verdict on one round trip: a CheckRetry of yours, or
// the default, a transport error [IsTransient] accepts or a status
// [IsRetryableStatus] accepts, read from the round trip's one read.
func (rt *RetryRoundTripper) retry(ctx context.Context, t *trip) (bool, error) {
	if rt.checkRetry != nil {
		return rt.checkRetry(ctx, t.resp, t.err)
	}
	if t.err != nil {
		return t.f.transient(), nil
	}
	return t.resp != nil && IsRetryableStatus(t.resp.StatusCode), nil
}

// trip is one round trip as the transport read it: the response, or the
// error reduced and its facts, and the response's capped Retry-After, read
// once when it arrived.
type trip struct {
	resp *http.Response
	err  error
	f    facts
	wait time.Duration
}

// observedTrip sends one attempt, timed from its send, and closes the
// observation's open attempt with its result.
func (rt *RetryRoundTripper) observedTrip(obs *observation, req *http.Request, left bool) trip {
	obs.sending()
	t := rt.roundTripOnce(req, left)
	status := 0
	if t.resp != nil {
		status = t.resp.StatusCode
	}
	obs.end(t.err, status, t.wait, t.f.cause())
	return t
}

// roundTripOnce sends one attempt through the base transport, naming its bare
// io.EOF hang-up so CheckRetry, OnRetry and the caller all see a reset, and
// reading what the transport returned once: it is the boundary this
// package's diagnostics enter from outside, so no text it cannot vouch for
// leaves here. Its error is [Unsent]'s proof only when no try before it left.
func (rt *RetryRoundTripper) roundTripOnce(req *http.Request, left bool) trip {
	resp, err, unsent := watchSend(rt.transport(), req) //nolint:bodyclose // the body goes back to the caller in the trip, or drainResp closes it in pause or on a stop
	t := trip{resp: resp}
	if resp != nil {
		t.wait = ParseRetryAfter(resp.Header.Get("Retry-After"))
	}
	if err != nil {
		a := readTrip(req.Context(), nameHangUp(err), resp != nil, unsent, left)
		t.err, t.f = a.err, a.f
	}
	return t
}

// buildAttemptRequest clones req for a single attempt. The caller's request is
// never mutated (RoundTripper contract). On retries (attempt > 0) it rewinds the
// body via GetBody and applies the PrepareRetry hook.
func (rt *RetryRoundTripper) buildAttemptRequest(ctx context.Context, req *http.Request, attempt int) (*http.Request, error) {
	tryReq := req.Clone(ctx)
	if attempt == 0 {
		return tryReq, nil
	}
	if req.GetBody != nil {
		body, bodyErr := req.GetBody()
		if bodyErr != nil {
			return nil, newStageError("rewind request body", bodyErr)
		}
		tryReq.Body = body
	}
	if rt.prepareRetry != nil {
		if prepErr := rt.prepareRetry(tryReq); prepErr != nil {
			return nil, newStageError("prepare retry", prepErr)
		}
	}
	return tryReq, nil
}

// stageError names the step of a call whose own failure text is not this
// package's: the body rewind, PrepareRetry, the retry check or the response
// read. It renders the step alone, since the cause is a caller's or a peer's
// and may carry a URL or a path, and unwraps to that cause from a box, so
// nothing renders it even under %#v; LogSafeError keeps the step around the
// reduced cause, so an observed error still says which step failed rather
// than reading as the upstream's.
type stageError struct {
	err   *valueBox[error]
	src   *source // the place a view rebuilt it for
	stage string
}

func newStageError(stage string, cause error) *stageError {
	return &stageError{err: boxValue(cause), stage: stage}
}

func (e *stageError) Error() string { return "httpclient: " + e.stage }

func (e *stageError) Unwrap() error { return unbox(e.err) }

func (e *stageError) placeOf() *source { return e.src }

func (e *stageError) Timeout() bool { return isTimeout(e.Unwrap()) }

// elapsedError is the MaxElapsedTime stop that follows a failed attempt. It
// renders the sentinel alone, since the ceiling that produced it is the
// caller's own configuration, and matches what its view admits of
// ErrMaxElapsed and of the last attempt's reduced error.
type elapsedError struct {
	err  *valueBox[error]
	src  *source // the place a view rebuilt it for
	kids []error // what that view shows of ErrMaxElapsed and the cause
}

func newElapsedError(cause error) *elapsedError {
	return &elapsedError{err: boxValue(cause)}
}

func (*elapsedError) Error() string { return ErrMaxElapsed.Error() }

func (e *elapsedError) cause() error { return unbox(e.err) }

func (e *elapsedError) placeOf() *source { return e.src }

func (e *elapsedError) Unwrap() []error {
	if e.src != nil {
		return slices.Clone(e.kids)
	}
	return []error{ErrMaxElapsed, e.cause()}
}

func (e *elapsedError) Timeout() bool { return isTimeout(e) }

// CloseIdleConnections closes the base transport's idle connections where it
// can, so [http.Client.CloseIdleConnections] reaches them.
func (rt *RetryRoundTripper) CloseIdleConnections() { closeIdle(rt.transport()) }

// drainResp drains and closes a response body if present.
func drainResp(resp *http.Response) {
	if resp != nil && resp.Body != nil {
		DrainClose(resp.Body)
	}
}

// NewRetry returns an *http.Client whose Transport is a
// RetryRoundTripper over base (nil as in [NewRetryRoundTripper]) and whose
// CheckRedirect is policy. It panics on a nil policy, because nil means
// net/http's follow-anywhere default; pass DefaultRedirectPolicy,
// RefuseAllRedirects or a RedirectPolicy. It sets no Client.Timeout, which
// would cap the whole retry sequence: bound one attempt on the base transport
// and the total with a context deadline or TransportConfig.MaxElapsedTime.
func NewRetry(base http.RoundTripper, policy CheckRedirect, cfg TransportConfig) *http.Client {
	if policy == nil {
		panic("httpclient.NewRetry: nil redirect policy (pass DefaultRedirectPolicy, RefuseAllRedirects, or a RedirectPolicy allowlist)")
	}
	return &http.Client{
		Transport:     NewRetryRoundTripper(base, cfg),
		CheckRedirect: policy,
	}
}

// closeIdle closes rt's idle connections where rt has a CloseIdleConnections
// method, as [http.Client.CloseIdleConnections] does.
func closeIdle(rt http.RoundTripper) {
	if c, ok := rt.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}
