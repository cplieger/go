package httpclient

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"time"
)

const (
	defaultAttempts  = 3
	defaultBaseDelay = time.Second
	defaultMaxBody   = 10 << 20
)

// Option configures [Do] and [GetBytes].
type Option func(*config)

type config struct {
	observer       Observer
	logger         *slog.Logger
	setHeaders     func(*http.Request)
	exhaustedLevel *slog.Level
	retrying       string // the text of the line before another try
	exhausted      string // and of the one after the last
	attrs          []any  // of every line
	attempts       int
	baseDelay      time.Duration
	attemptTimeout time.Duration
	rateLimitWait  time.Duration
	maxBody        int64
	rateLimits     bool // a 429 is worth another try
}

func newConfig(opts []Option) *config {
	c := &config{
		logger:    slog.Default(),
		attempts:  defaultAttempts,
		baseDelay: defaultBaseDelay,
		maxBody:   defaultMaxBody,
	}
	for _, o := range opts {
		if o != nil {
			o(c)
		}
	}
	return c
}

// WithMaxAttempts sets how often a call is tried in all, 3 by default and at
// least once.
func WithMaxAttempts(n int) Option { return func(c *config) { c.attempts = max(n, 1) } }

// WithBaseDelay sets the wait before the second try, a second by default. It
// doubles before each further one, and each wait is a random one between its
// half and its whole.
func WithBaseDelay(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.baseDelay = d
		}
	}
}

// WithLogger sets the logger, slog.Default() by default.
func WithLogger(l *slog.Logger) Option {
	return func(c *config) {
		if l != nil {
			c.logger = l
		}
	}
}

// WithLabel names the call on its log lines, as the attribute "operation".
func WithLabel(name string) Option {
	return func(c *config) {
		if name != "" {
			c.attrs = append(c.attrs, "operation", name)
		}
	}
}

// WithExhaustedLevel sets the level of the line that says all tries failed. By
// default it is Warn, and Debug for a call that is tried only once: whoever
// repeats that one reports it. Use it when your own code reports the failure.
func WithExhaustedLevel(l slog.Level) Option { return func(c *config) { c.exhaustedLevel = &l } }

// WithObserver reports each try and the end of the call.
func WithObserver(o Observer) Option { return func(c *config) { c.observer = o } }

// WithAttemptTimeout ends each try after d, unless the caller's context ends
// before, and repeats a try that it ended. The function of [Do] must use the
// context it is given, and be done with it when it returns: read a body to its
// end inside.
func WithAttemptTimeout(d time.Duration) Option { return func(c *config) { c.attemptTimeout = d } }

// WithRateLimitRetry makes [Do] repeat a 429 too, after the wait the server asked
// for, at most maxWait, or after maxWait when it asked for none. A maxWait of 0
// or less is [RetryAfterCap].
func WithRateLimitRetry(maxWait time.Duration) Option {
	return func(c *config) {
		if maxWait <= 0 {
			maxWait = RetryAfterCap
		}
		c.rateLimits, c.rateLimitWait = true, maxWait
	}
}

// WithHeaders sets the function that puts headers on each request of [GetBytes].
// Do makes its own requests and does not call it.
func WithHeaders(set func(*http.Request)) Option { return func(c *config) { c.setHeaders = set } }

// WithMaxBodyBytes sets the largest body [GetBytes] returns, 10 MB by default. Do
// reads its own bodies and does not look at it.
func WithMaxBodyBytes(n int64) Option {
	return func(c *config) {
		if n > 0 {
			c.maxBody = n
		}
	}
}

// Attempt is one try of a call.
type Attempt struct {
	Start time.Time
	// Err is why it failed, through [LogSafeError]; nil when it did not. To the
	// transport an answer of any status is none: see Status.
	Err error
	// Duration is the time to the result: for the transport the headers, for
	// GetBytes the end of the body.
	Duration time.Duration
	// RetryAfter is the wait the server asked for, at most [RetryAfterCap].
	RetryAfter time.Duration
	// Wait is the wait that follows before the next try, 0 when none follows.
	Wait time.Duration
	// Number is 1 for the first try.
	Number int
	// Status is the status of the answer, 0 when none came. Do knows it only from
	// a *[StatusError] its function returned, so there a success has 0 too.
	Status int
	Cause  Cause
}

// Outcome is the end of a call.
type Outcome struct {
	// Err is why the call failed, through [LogSafeError]; nil when it did not.
	Err error
	// Duration is the time of all tries and waits.
	Duration time.Duration
	Attempts int
}

// Observer gets each try of a call and then its end, on the goroutine of the
// call. Calls that run at once report at once. A nil func is left out. Nothing in
// a report names the server, so give each server its own Observer.
type Observer struct {
	Attempt func(Attempt)
	Outcome func(Outcome)
}

// loop is the one retry loop, of Do, GetBytes and the transport.
type loop struct {
	observer Observer
	// judge says whether the try that ended with err is worth another one, and
	// how long the server asked to wait, 0 for not.
	judge func(err error) (again bool, wait time.Duration)
	// before runs before the wait for the next try.
	before    func(tried int)
	attempts  int
	baseDelay time.Duration
}

// run returns the error of the last try, or the context's when that ended before
// a next one could begin, and whether the tries ran out.
func (l *loop) run(ctx context.Context, try func(*Attempt) error) (exhausted bool, err error) {
	start := time.Now()
	tried := 0
	err = ctx.Err()
	if err != nil {
		return false, err // the caller has gone
	}
	for backoff := l.baseDelay; ; backoff = SafeDouble(backoff) {
		tried++
		a := Attempt{Number: tried, Start: time.Now()}
		err = try(&a)
		a.Duration = time.Since(a.Start)
		again, wait := l.judge(err)
		ended := again && ctx.Err() != nil
		exhausted = again && !ended && tried >= l.attempts
		if !again || exhausted || ended {
			l.report(&a, err)
			if ended {
				err = ctx.Err()
			}
			break
		}
		if a.Wait = wait; wait <= 0 {
			a.Wait = JitteredBackoff(backoff)
		}
		l.report(&a, err)
		l.before(tried)
		if err = SleepCtx(ctx, a.Wait); err != nil {
			break
		}
	}
	if l.observer.Outcome != nil {
		l.observer.Outcome(Outcome{Err: LogSafeError(err), Duration: time.Since(start), Attempts: tried})
	}
	return exhausted, err
}

func (l *loop) report(a *Attempt, err error) {
	if l.observer.Attempt == nil {
		return
	}
	a.Err, a.Cause = LogSafeError(err), CauseOf(err)
	if a.Status == 0 {
		a.Status, a.RetryAfter = statusOf(err), askedWait(err)
	}
	l.observer.Attempt(*a)
}

// statusOf is the code of the *StatusError in err, 0 for none.
func statusOf(err error) int {
	if tree(err) != nil {
		if e, ok := errors.AsType[*StatusError](err); ok {
			return e.Code
		}
	}
	return 0
}

// askedWait is the wait err asks for, 0 for none.
func askedWait(err error) time.Duration {
	if tree(err) != nil {
		if h, ok := errors.AsType[RetryAfterHint](err); ok {
			return max(0, min(h.RetryAfterHint(), RetryAfterCap))
		}
	}
	return 0
}

// Do calls fn until it succeeds, at most three times by default, with a growing
// wait in between. It repeats what [IsTransient] accepts, after the wait the
// error asks for when it is a [RetryAfterHint], as a *[StatusError] is. It
// returns fn's last error as it is, or the context's when that has ended.
//
// It does not know what fn sends: for a request that must not be done twice, mark
// a failure after it was sent with [Permanent].
func Do[T any](ctx context.Context, fn func(context.Context) (T, error), opts ...Option) (T, error) {
	c := newConfig(opts)
	c.retrying, c.exhausted = "httpclient: request failed, retrying", "httpclient: retries exhausted"
	result, _, err := repeat(ctx, c, func(ctx context.Context, _ *Attempt) (T, error) { return fn(ctx) })
	return result, err
}

// repeat is Do; exhausted reports that the tries ran out.
func repeat[T any](ctx context.Context, c *config, fn func(context.Context, *Attempt) (T, error)) (result T, exhausted bool, err error) {
	l := loop{observer: c.observer, attempts: c.attempts, baseDelay: c.baseDelay}
	l.judge = func(err error) (bool, time.Duration) {
		if err != nil && ctx.Err() != nil {
			return true, 0 // the loop then returns the context's error
		}
		return c.judge(err)
	}
	var last error
	l.before = func(tried int) {
		c.log(ctx, slog.LevelDebug, c.retrying, last, "attempt", tried, "max", c.attempts)
	}
	exhausted, err = l.run(ctx, func(a *Attempt) error {
		result, last = bounded(ctx, c.attemptTimeout, a, fn)
		return last
	})
	if exhausted {
		level := slog.LevelWarn
		if c.attempts == 1 {
			level = slog.LevelDebug
		}
		if c.exhaustedLevel != nil {
			level = *c.exhaustedLevel
		}
		c.log(ctx, level, c.exhausted, err, "attempts", c.attempts)
	}
	if err != nil {
		var zero T
		return zero, exhausted, err
	}
	return result, false, nil
}

func (c *config) judge(err error) (bool, time.Duration) {
	if !c.rateLimits || statusOf(err) != http.StatusTooManyRequests || IsPermanent(err) {
		return transient(err, true), askedWait(err)
	}
	if c.rateLimitWait == 0 {
		return true, askedWait(err)
	}
	limited, _ := errors.AsType[*StatusError](err)
	if wait := limited.RetryAfter(); wait > 0 {
		return true, min(wait, c.rateLimitWait)
	}
	return true, c.rateLimitWait
}

// bounded is one try of fn, ended after d when d is above 0.
func bounded[T any](ctx context.Context, d time.Duration, a *Attempt, fn func(context.Context, *Attempt) (T, error)) (T, error) {
	if d <= 0 {
		return fn(ctx, a)
	}
	attempt, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	result, err := fn(attempt, a)
	if err != nil && attempt.Err() != nil && ctx.Err() == nil && isTimeout(err) {
		err = AttemptTimeout(err)
	}
	return result, err
}

// log writes a line about a failed try. It names the failure by its cause and
// status, since fn's error can hold anything.
func (c *config) log(ctx context.Context, level slog.Level, msg string, err error, attrs ...any) {
	attrs = append(slices.Concat(c.attrs, attrs), "cause", CauseOf(err).String(), "status", statusOf(err))
	c.logger.Log(ctx, level, msg, attrs...)
}

// slowAnswer is the time after which GetBytes logs a successful try as slow.
const slowAnswer = 10 * time.Second

// GetBytes gets a URL and returns the body, at most 10 MB by default. It repeats
// what [IsTransient] accepts and a 429, after the wait the server asks for; a body
// that is cut off is a failure like any other. A status other than 2xx is a
// *[StatusError]. The error has been through [LogSafeError]. The client must have
// a redirect policy, as [New]'s has, and its Timeout bounds one try. Inside a Do
// of your own pass WithMaxAttempts(1), or the tries multiply.
func GetBytes(ctx context.Context, client *http.Client, reqURL string, opts ...Option) ([]byte, error) {
	c := newConfig(opts)
	c.retrying, c.exhausted = "http request failed, will retry", "http retries exhausted"
	c.rateLimits = true
	c.attrs = append(c.attrs, "url", logOrigin(reqURL))
	start := time.Now()
	body, exhausted, err := repeat(ctx, c, func(ctx context.Context, a *Attempt) ([]byte, error) {
		return c.get(ctx, client, reqURL, a)
	})
	if exhausted {
		return nil, &exhaustedError{err: LogSafeError(err), after: time.Since(start).Round(time.Millisecond)}
	}
	return body, LogSafeError(err)
}

func (c *config) get(ctx context.Context, client *http.Client, reqURL string, a *Attempt) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, http.NoBody)
	if err != nil {
		return nil, err
	}
	if c.setHeaders != nil {
		c.setHeaders(req)
	}
	sent := time.Now()
	resp, err := client.Do(req)
	if resp != nil { // with err too: a redirect that the policy refused
		a.Status, a.RetryAfter = resp.StatusCode, min(ParseRetryAfterResponse(resp), RetryAfterCap)
	}
	if err != nil {
		return nil, tripError(ctx, err)
	}
	if err = CheckStatus(resp); err != nil {
		_ = resp.Body.Close()
		return nil, err
	}
	body, err := ReadLimitedBody(resp.Body, c.maxBody)
	if err != nil {
		return nil, tripError(ctx, err)
	}
	if took := time.Since(sent); took > slowAnswer {
		c.logger.WarnContext(ctx, "slow upstream response", slices.Concat(c.attrs, []any{"duration", took.Round(time.Millisecond)})...)
	}
	return body, nil
}

// tripError marks a timeout of one request as the end of the attempt when the
// caller's context has not ended: then another bound did it, the client's, the
// transport's or the dialer's. An error with a verdict of its own keeps it.
func tripError(ctx context.Context, err error) error {
	if err == nil || ctx.Err() != nil || !isTimeout(err) {
		return err
	}
	if _, judged := verdictOf(err); judged {
		return err
	}
	return AttemptTimeout(err)
}

// logOrigin is the part of a URL a log line may have.
func logOrigin(reqURL string) string {
	u, err := url.Parse(reqURL)
	if err != nil {
		return "[unparseable url]"
	}
	return u.Scheme + "://" + u.Host
}

// exhaustedError is GetBytes's error after its last try.
type exhaustedError struct {
	err   error
	after time.Duration
}

func (e *exhaustedError) Error() string {
	return "retries exhausted after " + e.after.String() + ": " + e.err.Error()
}

func (e *exhaustedError) Unwrap() error { return e.err }
