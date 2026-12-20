package httpclient

import (
	"net/http"
	"time"
)

// Attempt is one try a door made: one call of Do's function, one GetBytes
// request, or one RetryRoundTripper round trip.
type Attempt struct {
	// Start is when the try began: Do's function call, or the send for
	// GetBytes (after the request build and WithHeaders) and the transport
	// (after any rewind and PrepareRetry); a try that failed before its send
	// keeps the moment it began.
	Start time.Time
	// Err is the try's error as LogSafeError renders it, so no *url.Error's
	// raw URL reaches the observer, and LogSafeError's documented wrappers
	// survive; any other wrapper above a *url.Error, a Do caller's own
	// included, is dropped. It is nil when the try succeeded; for the
	// transport, a response of any status is a success and Status carries it.
	Err error
	// Duration runs from Start to the answer or the error. GetBytes includes
	// the body read; the transport stops at the response headers.
	Duration time.Duration
	// RetryAfter is the response's Retry-After, capped at RetryAfterCap, zero
	// when there is none. Do reads it from the function's error before the
	// redaction: its longest RetryAfterHint when positive, else the
	// RetryAfter of the *StatusError Status names.
	RetryAfter time.Duration
	// Wait is the sleep the door starts before the next try: the backoff, a
	// Retry-After or a rate-limit wait. It is zero when the call ends after
	// this try. A context that ends during the sleep stops the call, so that
	// try keeps its Wait with no try after it, and the Outcome carries the
	// context's error.
	Wait time.Duration
	// Number is the try's place in the call, 1 for the first.
	Number int
	// Status is the HTTP status, zero when no response arrived. Do reads it
	// from the function's error before the redaction: of its *StatusErrors,
	// the one that decides the retry, a status the client would not retry
	// alone before a 429 before the rest, the lowest code among equals.
	Status int
	// Cause is CauseOf(Err).
	Cause Cause
}

// Outcome is a whole call: what the door returned, and the tries it took.
type Outcome struct {
	// Err is the error the door returned, as LogSafeError renders it; nil on
	// success. A transport call that returned a response, of any status, has
	// a nil Err.
	Err error
	// Duration runs from the call's start to its return, every try and wait
	// included.
	Duration time.Duration
	// Attempts is the number of tries, which is the number of Attempt calls.
	Attempts int
}

// Observer receives each Attempt of a call and then its Outcome, on the
// calling goroutine and outside any lock; concurrent calls on one door call
// it concurrently, so funcs that share state synchronize. A func returns
// quickly and never calls back into the door, and a nil func is skipped. The
// records hold no URL or host, and their errors pass through LogSafeError, so
// one observer per client names the upstream; derive a failure class from Err
// with IsTransient, IsPermanent, a *StatusError's Code or CauseOf
// (docs/retries.md, "Observing calls").
type Observer struct {
	Attempt func(Attempt)
	Outcome func(Outcome)
}

// observerOption implements Option for WithObserver.
type observerOption Observer

func (o observerOption) applyDo(c *loopConfig) { c.observer = Observer(o) }
func (o observerOption) applyGet(c *getConfig) { o.applyDo(&c.loopConfig) }

// WithObserver sets the Observer that Do or GetBytes reports each attempt
// and the call's outcome to. Default: none. The transport takes one through
// TransportConfig.Observer.
func WithObserver(o Observer) Option { return observerOption(o) }

// observation is one call's state on its way to an Observer: the attempt in
// progress and the call's start. With neither func set it is off: every
// method returns at once, except end, which only its gated callers reach.
type observation struct {
	obs     Observer
	start   time.Time
	attempt Attempt
	on      bool
}

// newObservation returns the observation by value, so a door's local copy
// stays on its stack.
func newObservation(obs Observer) observation {
	o := observation{obs: obs, on: obs.Attempt != nil || obs.Outcome != nil}
	if o.on {
		o.start = time.Now()
	}
	return o
}

// begin opens attempt n, 0-based as schedule.run counts.
func (o *observation) begin(n int) {
	if o.on {
		o.attempt = Attempt{Number: n + 1, Start: time.Now()}
	}
}

// sending restamps the open attempt's start at its send, so GetBytes's request
// build and WithHeaders, and the transport's rewind and PrepareRetry, do not
// count as the upstream's time.
func (o *observation) sending() {
	if o.on {
		o.attempt.Start = time.Now()
	}
}

// end closes the open attempt with its error, redacted, its status and its
// Retry-After. Its callers check on first, so they skip their own parsing.
func (o *observation) end(err error, status int, retryAfter time.Duration) {
	a := &o.attempt
	a.Duration = time.Since(a.Start)
	a.Err = LogSafeError(err)
	a.Status, a.RetryAfter, a.Cause = status, retryAfter, CauseOf(a.Err)
}

// endErr closes the open attempt from its error alone, as Do sees a try,
// and returns the facts the error's one walk found. With an observer the
// walk is the reduction's, so the record and the verdict read one answer.
func (o *observation) endErr(err error) facts {
	if !o.on {
		return scanOf(err)
	}
	reduced := LogSafeError(err)
	f := scanOf(reduced)
	status, retryAfter := errStatus(f)
	o.end(reduced, status, retryAfter)
	return f
}

// endResponse closes the open attempt from a round trip's result: resp's
// status and capped Retry-After when one arrived, with or without err.
func (o *observation) endResponse(resp *http.Response, err error) {
	if resp == nil {
		o.endHeader(err, 0, nil)
		return
	}
	o.endHeader(err, resp.StatusCode, resp.Header)
}

// endHeader closes the open attempt from a status and the header it came
// with, zero and nil when no response arrived, reading the header's
// Retry-After capped.
func (o *observation) endHeader(err error, status int, header http.Header) {
	if o.on {
		o.end(err, status, ParseRetryAfter(header.Get("Retry-After")))
	}
}

// settle reports the open attempt with the wait that follows it; schedule.run
// calls it once per attempt.
func (o *observation) settle(wait time.Duration) {
	if o.on && o.obs.Attempt != nil {
		o.attempt.Wait = wait
		o.obs.Attempt(o.attempt)
	}
}

// finish reports the call's outcome with err redacted and returns err
// unchanged, so a door can end with return o.finish(err).
func (o *observation) finish(err error) error { return o.finishAs(err, err) }

// finishAs reports rec, redacted, as the outcome and returns ret: a door whose
// returned error wraps a cause reduces the cause first and reports that.
func (o *observation) finishAs(ret, rec error) error {
	if o.on && o.obs.Outcome != nil {
		o.obs.Outcome(Outcome{Err: LogSafeError(rec), Duration: time.Since(o.start), Attempts: o.attempt.Number})
	}
	return ret
}

// errStatus reads the status and Retry-After a Do error carries: the code of
// the *StatusError that decides its retry, and the longest RetryAfterHint or
// else that status's Retry-After, capped at RetryAfterCap.
func errStatus(f facts) (status int, retryAfter time.Duration) {
	retryAfter = f.hint.v
	if f.status.ok {
		status = f.status.v.code
		if retryAfter <= 0 {
			retryAfter = f.status.v.wait
		}
	}
	return status, min(max(retryAfter, 0), RetryAfterCap)
}
