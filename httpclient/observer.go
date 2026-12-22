package httpclient

import "time"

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
	// when there is none; it is read once, when the response arrives. Do reads
	// it from the function's error, in the one read that decides the retry:
	// its longest RetryAfterHint when positive, else the RetryAfter of the
	// *StatusError Status names, and zero for an error that read cannot
	// finish.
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
	// from the function's error, in the one read that decides the retry: of
	// its *StatusErrors, the one that decides, a status the client would not
	// retry alone before a 429 before the rest, the lowest code among equals,
	// and zero for an error that read cannot finish.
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

// end closes the open attempt with what its door read once: the reduced
// error, the status, the capped Retry-After and the cause.
func (o *observation) end(diag error, status int, retryAfter time.Duration, cause Cause) {
	if !o.on {
		return
	}
	a := &o.attempt
	a.Duration = time.Since(a.Start)
	a.Err, a.Status, a.RetryAfter, a.Cause = diag, status, retryAfter, cause
}

// settle reports the open attempt with the wait that follows it; schedule.run
// calls it once per attempt.
func (o *observation) settle(wait time.Duration) {
	if o.on && o.obs.Attempt != nil {
		o.attempt.Wait = wait
		o.obs.Attempt(o.attempt)
	}
}

// finish reports the call's outcome and returns ret, so a door can end with
// return o.finish(ret, diag): diag is ret as the door's read reduced it, nil
// for an error the door did not read, such as a context's, which is reduced
// here.
func (o *observation) finish(ret, diag error) error {
	if o.on && o.obs.Outcome != nil {
		if diag == nil {
			diag = LogSafeError(ret)
		}
		o.obs.Outcome(Outcome{Err: diag, Duration: time.Since(o.start), Attempts: o.attempt.Number})
	}
	return ret
}

// errStatus reads a Do error's [Attempt.Status] and [Attempt.RetryAfter]:
// none for an error not read whole, whose deciding status and wait may lie
// past the read.
func errStatus(f facts) (status int, retryAfter time.Duration) {
	if !f.whole() {
		return 0, 0
	}
	retryAfter = f.hint.v
	if f.status.ok {
		status = f.status.v.code
		if retryAfter <= 0 {
			retryAfter = f.status.v.wait
		}
	}
	return status, min(max(retryAfter, 0), RetryAfterCap)
}
