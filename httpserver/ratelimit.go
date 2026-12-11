package httpserver

import (
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/cplieger/go/errcode"
)

// RateLimitOption configures RateLimiter.
type RateLimitOption func(*rateLimitConfig)

// rateLimitConfig holds resolved RateLimiter configuration.
type rateLimitConfig struct {
	when      func(*http.Request) bool
	responder ErrorResponder
	code      errcode.Code
	msg       string
}

// WithRateLimitError sets the error code and message written in the 429 JSON
// envelope (via WriteError). Defaults to "rate_limited" / "rate limit
// exceeded". A code outside CodeSpecs carries an empty remediation.
func WithRateLimitError(code errcode.Code, msg string) RateLimitOption {
	return func(c *rateLimitConfig) {
		c.code, c.msg = code, msg
	}
}

// WithRateLimitResponder sets the ErrorResponder that writes the 429 when a
// request is denied, WriteError by default, for example to answer on another
// content type. It runs with Retry-After already set on w, owns the status and
// headers, and receives the code and message WithRateLimitError sets. A nil
// responder is ignored.
func WithRateLimitResponder(fn ErrorResponder) RateLimitOption {
	return func(c *rateLimitConfig) {
		if fn != nil {
			c.responder = fn
		}
	}
}

// WithRateLimitWhen restricts limiting to requests for which pred returns true;
// every other request passes through without consuming a token. Use it to gate
// a single method+path on a handler that multiplexes several — for example,
// throttle only POST and leave GET/DELETE on the same path unthrottled. A nil
// predicate is ignored, so the default (limit every request) stands.
func WithRateLimitWhen(pred func(*http.Request) bool) RateLimitOption {
	return func(c *rateLimitConfig) {
		if pred != nil {
			c.when = pred
		}
	}
}

// RateLimiter returns middleware that throttles requests through one token
// bucket shared by every request and client: burst tokens, initially full, one
// more every interval, one per admitted request. An empty bucket answers 429
// rate_limited (WithRateLimitError, WithRateLimitResponder) with a Retry-After
// of the seconds until the missing fraction of a token refills, at least 1,
// and does not call next. A non-positive burst or interval returns next
// unwrapped. Per-client limits are KeyedRateLimiter's.
func RateLimiter(burst int, interval time.Duration, opts ...RateLimitOption) Middleware {
	if burst <= 0 || interval <= 0 {
		// "Off": return the handler untouched, so a zero from config means
		// "no limit" without the caller special-casing it.
		return func(next http.Handler) http.Handler { return next }
	}
	c := &rateLimitConfig{code: "rate_limited", msg: "rate limit exceeded"}
	for _, o := range opts {
		if o != nil {
			o(c)
		}
	}
	if c.responder == nil {
		c.responder = WriteError
	}
	// Convert at the seam, leaving the tokenBucket internals in refillPerSec
	// terms: interval > 0 and finite (an int64 duration) and burst >= 1, so
	// refillPerSec is always finite and positive and float64(burst) >= 1 — no
	// guard or clamp is needed.
	refillPerSec := 1 / interval.Seconds()
	b := &tokenBucket{burst: float64(burst), refillPerSec: refillPerSec}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c.when != nil && !c.when(r) {
				next.ServeHTTP(w, r)
				return
			}
			if ok, retryAfter := b.allow(); !ok {
				w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
				c.responder(w, r, http.StatusTooManyRequests, c.code, c.msg)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// tokenBucket is a minimal mutex-guarded token bucket with no external
// dependency: a float pool that refills continuously at refillPerSec and is
// capped at burst.
type tokenBucket struct {
	last         time.Time
	tokens       float64
	burst        float64
	refillPerSec float64
	mu           sync.Mutex
}

// allow refills the bucket for the elapsed wall-clock time and consumes one
// token. It reads the clock under the lock and delegates the pure
// refill/consume math to allowLocked. On a deny it also computes the
// Retry-After hint from the same locked state, so the decision and the hint
// are one consistent snapshot (retryAfter is 0 on an admit).
func (b *tokenBucket) allow() (ok bool, retryAfterSecs int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.allowLocked(time.Now()) {
		return true, 0
	}
	return false, b.retryAfterSecondsLocked()
}

// allowLocked refills the bucket for the time since the last call, capped at
// burst, then takes a token if one is there; the caller holds b.mu. A now
// before the last reading counts as zero elapsed and re-anchors at now, as
// x/time/rate's advance does, so the pool never goes negative and refill never
// stalls.
func (b *tokenBucket) allowLocked(now time.Time) bool {
	if b.last.IsZero() {
		b.tokens = b.burst
	} else {
		if now.Before(b.last) {
			b.last = now
		}
		b.tokens += now.Sub(b.last).Seconds() * b.refillPerSec
		if b.tokens > b.burst {
			b.tokens = b.burst
		}
	}
	b.last = now
	if b.tokens >= 1 {
		b.tokens--
		return true
	}
	return false
}

// retryAfterSecondsLocked returns the whole seconds for the missing fraction
// of a token to accrue, rounded up and at least 1 (x/time/rate's
// durationFromTokens approach). The caller holds b.mu, so the deficit is the
// one that produced the deny.
func (b *tokenBucket) retryAfterSecondsLocked() int {
	deficit := 1 - b.tokens
	if deficit <= 0 {
		return 1
	}
	secs := int(math.Ceil(deficit / b.refillPerSec))
	if secs < 1 {
		return 1
	}
	return secs
}

// Failed-auth preset tuning: ten immediate attempts absorb an operator
// retrying a rotated credential by hand, and the 6s refill turns a guessing
// run at wire speed into ten attempts a minute. One home for the numbers so
// the services guarding the same shape cannot drift apart.
const (
	failedAuthBurst    = 10
	failedAuthInterval = 6 * time.Second // time to accrue one attempt token
)

const (
	// failedAuthCode is the preset's 429 envelope code. It is not a
	// parameter of the preset because the code is what an operator's log
	// queries and alert rules key on across services, and the three consumers
	// that hand-wrote this preset had already converged on this exact string
	// while their messages deliberately differ; a WithRateLimitError in the
	// preset's opts replaces it.
	failedAuthCode errcode.Code = "too_many_auth_failures"
	// failedAuthDefaultMsg is what an empty msg falls back to: true of any
	// credential, and deliberately silent about which one was presented.
	failedAuthDefaultMsg = "too many failed authentication attempts"
)

// FailedAuthRateLimit throttles requests for which when reports a failed
// credential through one aggregate bucket (burst 10, one token per 6s),
// answering 429 too_many_auth_failures with msg, empty meaning "too many
// failed authentication attempts". A nil when limits every request. opts apply
// after the preset's own, so a non-nil WithRateLimitWhen or a
// WithRateLimitError replaces its predicate or envelope. docs/middleware.md
// has the rest.
func FailedAuthRateLimit(when func(*http.Request) bool, msg string, opts ...RateLimitOption) Middleware {
	if msg == "" {
		msg = failedAuthDefaultMsg
	}
	// No nil branch on when: WithRateLimitWhen ignores a nil predicate, so a
	// nil here leaves RateLimiter's default (draw a token from every request)
	// in place, which is exactly the documented meaning. Re-checking it would
	// be a second reading of the same rule, free to disagree with the first.
	all := make([]RateLimitOption, 0, 2+len(opts))
	all = append(all, WithRateLimitWhen(when), WithRateLimitError(failedAuthCode, msg))
	return RateLimiter(failedAuthBurst, failedAuthInterval, append(all, opts...)...)
}
