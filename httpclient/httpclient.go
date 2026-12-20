package httpclient

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"net/textproto"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Transient is the interface an error implements to report whether it
// represents a transient (retryable) failure. It embeds error because every
// value this interface can ever name IS one: it is read through
// [errors.As]/[errors.AsType] over an error tree, whose nodes are errors by
// construction, so a non-error implementation is unreachable. Declaring the
// error half makes the type say that, keeps Error() available on a recovered
// value for diagnostics, and is what lets a caller write
// errors.AsType[Transient](err) — [errors.AsType] constrains its type
// parameter to error, where the older [errors.As] accepted any target. Same
// shape as [net.Error].
type Transient interface {
	error
	IsTransient() bool
}

// RetryAfterHint is implemented by errors that carry an explicit wait duration
// for the next retry, typically a parsed and capped Retry-After. When fn's
// returned error is transient AND implements this interface with a positive
// duration, Do waits that duration before the next attempt instead of its
// jittered exponential backoff. The exponential base still advances, so a
// later transient error without a hint resumes the normal progression. The
// hint MUST already be capped by the implementer (e.g. via ParseRetryAfter);
// Do sleeps on it verbatim and applies no ceiling of its own, so an uncapped
// value is an unbounded-wait hazard.
//
// It embeds error for the same reason [Transient] does: the interface is read
// through [errors.As]/[errors.AsType] over an error tree, so it can only ever
// name an error.
type RetryAfterHint interface {
	error
	RetryAfterHint() time.Duration
}

// Sentinels a *[StatusError] matches with errors.Is, by its Code.
var (
	// ErrUnauthorized matches a 401.
	ErrUnauthorized = errors.New("unauthorized")
	// ErrForbidden matches a 403.
	ErrForbidden = errors.New("forbidden")
	// ErrRateLimited matches a 429.
	ErrRateLimited = errors.New("rate limited")
	// ErrServerError matches a 5xx, and a status of 600 or more, which RFC 9110
	// section 15 says to process as a 5xx. Which of them are retried is
	// [IsRetryableStatus]'s rule.
	ErrServerError = errors.New("server error")
)

// --- Boxed error values ---

// valueBox holds a value an error carries behind a pointer, so the error's
// own structural output reaches an address and never the value: fmt prints a
// nested pointer as one, and encoding/json skips an unexported field. An
// accessor is the one way to read it.
type valueBox[T any] struct{ v T }

func boxValue[T any](v T) *valueBox[T] { return &valueBox[T]{v: v} }

// unbox reads b's value, the zero value for a nil box, so an error a caller
// built as a literal still answers its accessors.
func unbox[T any](b *valueBox[T]) T {
	if b == nil {
		var zero T
		return zero
	}
	return b.v
}

// --- HTTP status errors ---

// StatusError is the error [CheckStatus] and [GetBytes] return for a non-2xx
// response. Match a status class with errors.Is against [ErrUnauthorized],
// [ErrForbidden], [ErrRateLimited] or [ErrServerError], or read Code.
// [NewStatusError] builds one.
type StatusError struct {
	// retryAfter holds what [StatusError.RetryAfter] answers.
	retryAfter *valueBox[time.Duration]
	// origin holds what [StatusError.RequestOrigin] answers.
	origin *valueBox[string]
	// Code is the response's status code. It is the one peer-selected value
	// this package keeps in an exported field, so that a caller branches on
	// it and a serialized error carries it; docs/security-model.md records
	// the exception.
	Code int
}

var _ Transient = (*StatusError)(nil)

// NewStatusError returns the error for a response with status code and the
// Retry-After retryAfter, raw and uncapped as the response carried it.
func NewStatusError(code int, retryAfter time.Duration) *StatusError {
	return &StatusError{Code: code, retryAfter: boxValue(retryAfter)}
}

func (e *StatusError) Error() string { return "HTTP " + strconv.Itoa(e.Code) }

// RetryAfter returns the response's Retry-After, raw and uncapped, zero when
// absent or malformed. The server controls it (CWE-400): bound it before
// sleeping on it, as Do's rate-limit options do. It is a method because a
// field would put a peer-chosen number in a JSON log record of the error.
func (e *StatusError) RetryAfter() time.Duration { return unbox(e.retryAfter) }

// RequestOrigin returns the scheme and host of the URL [GetBytes] was given,
// as [RedirectRefusedError].Origin is spelled, and empty for a [CheckStatus]
// answer or an error built by [NewStatusError]. It is a method because a
// field would put the caller's own host in a JSON log record of the error.
func (e *StatusError) RequestOrigin() string { return unbox(e.origin) }

// Is matches the sentinel for e's Code.
func (e *StatusError) Is(target error) bool {
	switch target {
	case ErrUnauthorized:
		return e.Code == http.StatusUnauthorized
	case ErrForbidden:
		return e.Code == http.StatusForbidden
	case ErrRateLimited:
		return e.Code == http.StatusTooManyRequests
	case ErrServerError:
		return e.Code >= 500
	}
	return false
}

// IsTransient reports whether [Do] retries e by default: [IsRetryableStatus]
// less 429, which only a rate-limit option retries.
func (e *StatusError) IsTransient() bool {
	return e.Code != http.StatusTooManyRequests && IsRetryableStatus(e.Code)
}

// newStatusError builds the *StatusError for resp, a non-2xx response to a
// request for reqURL, whose origin the error keeps for an explicit read.
func newStatusError(resp *http.Response, reqURL string) *StatusError {
	se := NewStatusError(resp.StatusCode, ParseRetryAfterResponse(resp))
	if reqURL != "" {
		se.origin = boxValue(redactOrigin(reqURL))
	}
	return se
}

// redactOrigin returns rawURL's origin as [originOf] serializes it, the
// userinfo, path, query and fragment dropped, so a secret in any of them never
// renders. It is the one rendering of a request URL this package writes to a
// log line or an error, and it shares its serializer with
// [RedirectRefusedError].Origin so both spell one origin one way.
func redactOrigin(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "[unparseable url]"
	}
	return originOf(u)
}

// ResponseTooLargeError is returned by GetBytes when the response body exceeds
// the configured maximum (WithMaxBodyBytes, default 10 MB). The
// body is not returned: a truncated payload indistinguishable from a complete
// one is a silent-corruption hazard, so GetBytes fails loud instead.
// [NewResponseTooLargeError] builds one.
type ResponseTooLargeError struct {
	// limit holds what [ResponseTooLargeError.Limit] answers.
	limit *valueBox[int64]
}

// NewResponseTooLargeError returns the error for a body that exceeded limit.
func NewResponseTooLargeError(limit int64) *ResponseTooLargeError {
	return &ResponseTooLargeError{limit: boxValue(limit)}
}

func (*ResponseTooLargeError) Error() string { return "response body exceeds its limit" }

// Limit returns the cap that was exceeded. It is a method because a field
// would put the caller's configured limit in a JSON log record of the error.
func (e *ResponseTooLargeError) Limit() int64 { return unbox(e.limit) }

// --- Permanent marking ---

// permanentError wraps an error to declare it never retryable. It is
// unexported, like the transient and attempt-timeout marks, because the mark
// is read through [IsPermanent] and [IsTransient] rather than by type; errors.Is
// and errors.As still reach the wrapped error through Unwrap.
type permanentError struct{ Err error }

func (e *permanentError) Error() string { return e.Err.Error() }
func (e *permanentError) Unwrap() error { return e.Err }
func (e *permanentError) Timeout() bool { return isTimeout(e.Err) }

// Permanent wraps err so that no retry door repeats it, whatever else it
// carries: [IsTransient] reports false for it, and the rate-limit options do
// not retry a marked 429. Returns nil for nil input. It is the mirror of
// [AttemptTimeout], which forces the opposite verdict.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return &permanentError{Err: err}
}

// IsPermanent reports whether err, or an error it wraps, was marked by
// [Permanent].
func IsPermanent(err error) bool {
	_, ok := errors.AsType[*permanentError](err)
	return ok
}

// --- Transient marking ---

// transientError wraps an error to declare it retryable. It is unexported
// because the mark is read through the [Transient] interface (and so through
// [IsTransient]) rather than by type: a consumer asking "is this retryable"
// must get the same answer for a marked error and for its own Transient
// implementation.
type transientError struct{ Err error }

var _ Transient = (*transientError)(nil)

func (e *transientError) Error() string { return e.Err.Error() }
func (e *transientError) Unwrap() error { return e.Err }
func (e *transientError) Timeout() bool { return isTimeout(e.Err) }

// IsTransient implements Transient: the caller marked this error retryable.
func (*transientError) IsTransient() bool { return true }

// MarkTransient wraps err so [IsTransient] reports true, overriding a
// non-transient verdict already on it, for a failure your operation knows
// self-heals where the status rule cannot see it (a server fault inside a 200
// envelope). [Permanent], a *[StatusError] for 401, 403 or 429, a caller
// context error and a proxy's CONNECT refusal still win; for a per-attempt
// deadline use [AttemptTimeout].
// Returns nil for nil input.
func MarkTransient(err error) error {
	if err == nil {
		return nil
	}
	return &transientError{Err: err}
}

// --- AttemptTimeout ---

// attemptTimeoutError marks a timeout as the expiry of a bound that governed
// ONE attempt. It WRAPS the error rather than replacing it, so both things a
// caller needs survive the mark: the cause that says which phase stalled (a
// dial, the TLS handshake, the response headers) and the
// errors.Is(err, context.DeadlineExceeded) match the caller's own callers test
// for. That match is exactly why IsTransient has to consult this mark before
// its caller-context rejection — the marked cause typically CARRIES the
// sentinel, which the rejection reads as terminal.
type attemptTimeoutError struct{ Err error }

func (e *attemptTimeoutError) Error() string { return "attempt timeout: " + e.Err.Error() }
func (e *attemptTimeoutError) Unwrap() error { return e.Err }

// Timeout reports true: the mark declares that the attempt's bound expired,
// whatever the error under it says.
func (*attemptTimeoutError) Timeout() bool { return true }

// IsTransient implements Transient: a bound that governed a single attempt
// expired, which is a retryable failure by construction.
func (*attemptTimeoutError) IsTransient() bool { return true }

// AttemptTimeout wraps err to declare that the timeout it reports bounded ONE
// attempt rather than the caller's total budget, so the retry doors retry it:
// [IsTransient] reports true for it after [Permanent] and a *[StatusError] for
// 401, 403 or 429 and ahead of the caller-context rejection, and [CauseOf]
// reads CauseTimeout where no earlier cause names it. Mark only a bound you
// installed over one attempt; [WithAttemptTimeout] does it for you, and
// docs/timeouts.md says when to reach for it. Returns nil for nil input. It is
// the mirror of [Permanent], which forces the opposite verdict.
func AttemptTimeout(err error) error {
	if err == nil {
		return nil
	}
	return &attemptTimeoutError{Err: err}
}

// IsAttemptTimeout reports whether err (or any wrapped error) was marked by
// [AttemptTimeout] as a per-attempt timeout.
func IsAttemptTimeout(err error) bool {
	_, ok := errors.AsType[*attemptTimeoutError](err)
	return ok
}

// --- Constants ---

// RetryAfterCap is the longest wait ParseRetryAfter returns, so the longest
// Retry-After GetBytes and the retrying transport honor.
// ParseRetryAfterResponse and StatusError.RetryAfter keep the raw value; Do's
// rate-limit options cap it at their maxWait, and a non-positive maxWait takes
// RetryAfterCap. Its value is part of the v1 API, so a caller may derive its
// own bounds from it (a server timeout covering the longest Retry-After wait
// of GetBytes or the transport).
const RetryAfterCap = 60 * time.Second

// The retry and body defaults are unexported so tuning one is not an API
// change; the option and field docs state each value.
const (
	// defaultBaseDelay is the production base for exponential-backoff retry.
	defaultBaseDelay = time.Second
	// defaultMaxAttempts caps the retry doors at three total attempts.
	defaultMaxAttempts = 3
	// defaultMaxBodyBytes caps response bodies at 10 MB.
	defaultMaxBodyBytes int64 = 10 << 20
)

// drainLimit caps body drain reads for connection reuse.
const drainLimit = 64 << 10

// redirectCap is the number of redirects a shipped policy follows by default.
const redirectCap = 5

// --- Retry-After parsing ---

// maxRetryAfterDateLen bounds what is handed to [http.ParseTime].
//
// This is a DELIBERATE REFUSAL of pathological input, not a claim of
// equivalence, and the distinction matters because an earlier version of this
// comment got it wrong. It asserted that no value this refuses could have parsed
// as a date. That is false: time.RFC850's zone element accepts GMT followed by a
// sign and an UNBOUNDED run of digits (parseSignedOffset into leadingInt), so
// "Monday, 02-Jan-38 15:04:05 GMT+" plus forty zeros plus "23" is 73 bytes long
// and parses. Under this bound it returns 0 instead. A 6.2M-execution
// differential fuzz did not find that, because the generator never built a valid
// RFC850 date carrying a zero-padded offset; it was found by reading the
// stdlib's parser.
//
// So the bound trades a behaviour change on input no server sends for the
// removal of a real amplification. Every date format ParseTime accepts is short
// - IMF-fixdate 29 characters, RFC850 with the longest weekday 33, asctime 24 -
// and a legitimate numeric zone offset fits inside that. What is refused is a
// date whose zone offset is padded past 64 bytes, which carries the same
// semantic value as its unpadded spelling.
//
// The amplification being removed is the reason to accept that trade. Each of
// ParseTime's three failed layout attempts CLONES the input into the error it
// returns: measured, ParseTime alone accounts for 6.3 MB of allocation on a 1 MB
// header, and the allocation COUNT stays flat whatever the length, so no metric
// the weekly benchmark tracker charts could see it. The header is
// upstream-controlled and an upstream that is already failing is the one sending
// it.
//
// TestParseRetryAfterRefusesAPaddedZoneOffset pins the divergence so it stays a
// decision rather than becoming a surprise.
const maxRetryAfterDateLen = 64

// looksLikeDeltaSeconds reports whether h has the shape strconv.ParseInt
// accepts at base 10: an optional sign followed by at least one ASCII digit.
//
// It is a pre-filter rather than an optimization of the parse. Handing a long
// non-numeric value straight to ParseInt makes IT clone the whole string into a
// *strconv.NumError that is discarded, which is the same amplification the date
// bound above exists to prevent. A scan costs nothing and there is no length
// bound to be had here, because a delta-seconds value may carry unlimited
// leading zeros and still parse.
func looksLikeDeltaSeconds(h string) bool {
	if h == "" {
		return false
	}
	if h[0] == '+' || h[0] == '-' {
		h = h[1:]
	}
	if h == "" {
		return false
	}
	for i := range len(h) {
		if h[i] < '0' || h[i] > '9' {
			return false
		}
	}
	return true
}

// maxInt64Digits is the number of digits in math.MaxInt64 (9223372036854775807).
// A delta-seconds value with more SIGNIFICANT digits than this cannot fit an
// int64, so strconv.ParseInt would return a range error and the value would end
// up as zero. Deciding that from the digit count instead keeps the oversized
// string away from ParseInt, which clones its whole input into the error it
// builds; leading zeros are stripped first because they are unbounded and carry
// no magnitude.
const maxInt64Digits = 19

// deltaSeconds interprets h, already known to have the delta-seconds shape, as a
// Retry-After wait. Zero for anything non-positive or out of range, matching
// what the two parsers between them used to return for the same input.
func deltaSeconds(h string) time.Duration {
	// Every negative value ends as zero (a wait in the past is no wait), so it
	// never needs parsing at all.
	if h[0] == '-' {
		return 0
	}
	h = strings.TrimPrefix(h, "+")
	// TrimLeft returns a substring, so this costs nothing.
	if h = strings.TrimLeft(h, "0"); h == "" {
		return 0 // all zeros, however many
	}
	if len(h) > maxInt64Digits {
		return 0
	}
	n, err := strconv.ParseInt(h, 10, 64)
	if err != nil {
		// Nineteen digits can still exceed MaxInt64. The clone ParseInt makes
		// here is of a 19-byte string, not of the header.
		return 0
	}
	if n <= 0 {
		return 0
	}
	// int64 guard is correct on 32-bit platforms: ParseInt(...,10,64)
	// keeps parsing and the guard in int64 space, so a large delta-seconds
	// value is capped rather than (as strconv.Atoi did) failing with a
	// range error above the platform int max on GOARCH=386 and falling
	// through to HTTP-date parsing.
	const maxSecs = (1<<63 - 1) / int64(time.Second)
	if n > maxSecs {
		return time.Duration(maxSecs) * time.Second
	}
	return time.Duration(n) * time.Second
}

// parseRetryAfterValue parses a Retry-After header value (delta-seconds or
// HTTP-date) into an uncapped, non-negative duration. Returns zero for
// missing, malformed, or past values. It is the shared core for both
// ParseRetryAfter (capped) and ParseRetryAfterResponse (uncapped).
func parseRetryAfterValue(h string) time.Duration {
	h = strings.TrimSpace(h)
	if h == "" {
		return 0
	}
	if looksLikeDeltaSeconds(h) {
		return deltaSeconds(h)
	}
	if len(h) > maxRetryAfterDateLen {
		return 0
	}
	if t, err := http.ParseTime(h); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

// ParseRetryAfter parses a Retry-After header value (delta-seconds or HTTP-date).
// Returns zero for missing/malformed values. Caps at RetryAfterCap for safety
// (prevents unbounded waits in retry loops). For raw uncapped values, use
// ParseRetryAfterResponse.
func ParseRetryAfter(h string) time.Duration {
	return min(parseRetryAfterValue(h), RetryAfterCap)
}

// ParseRetryAfterResponse parses the Retry-After header from an *http.Response.
// Returns zero if absent or unparseable. Does NOT cap — preserves the raw
// duration for [StatusError]'s RetryAfter, so callers make their own decisions.
// For capped values suitable for retry loops, use ParseRetryAfter. A nil resp
// returns zero.
func ParseRetryAfterResponse(resp *http.Response) time.Duration {
	if resp == nil {
		return 0
	}
	return parseRetryAfterValue(resp.Header.Get("Retry-After"))
}

// --- Status checking ---

// CheckStatus returns nil for a 2xx and a *[StatusError] carrying no URL for
// every other status, so its text carries no URL into a log. A 3xx, such as a
// 304 or a redirect the client did not follow (see [RefuseAllRedirects]), is
// reported as a failure, not a completed request.
func CheckStatus(resp *http.Response) error {
	if succeeded(resp.StatusCode) {
		return nil
	}
	return newStatusError(resp, "")
}

// succeeded reports whether code is in the 2xx success band.
func succeeded(code int) bool { return code >= 200 && code < 300 }

// IsRetryableStatus is the one status rule every retry door applies: true for
// 408, 429 and 500 to 599 less the codes whose answer repeats, false for every
// other status. A code of 600 or more is a server error ([ErrServerError]) but
// not a valid status, so it is not retried. [GetBytes] and the
// [RetryRoundTripper]'s default policy call it on each response, and
// [StatusError.IsTransient] reports it less 429.
func IsRetryableStatus(code int) bool {
	switch code {
	case http.StatusRequestTimeout, http.StatusTooManyRequests:
		return true
	// Each is settled by its definition: RFC 9110 sections 15.6.2 and 15.6.6,
	// RFC 2295 section 8.1, RFC 5842 section 7.2, RFC 2774 section 7, RFC 6585
	// section 6. An unregistered 5xx reads as 500 (RFC 9110 section 15).
	case http.StatusNotImplemented, http.StatusHTTPVersionNotSupported,
		http.StatusVariantAlsoNegotiates, http.StatusLoopDetected,
		http.StatusNotExtended, http.StatusNetworkAuthenticationRequired:
		return false
	}
	return code >= 500 && code <= 599
}

// --- Backoff helpers ---

// JitteredBackoff returns a duration in [backoff/2, backoff] using the "equal
// jitter" strategy (per AWS Builders' Library). Full jitter and decorrelated
// jitter are intentionally not provided — equal jitter is the recommended
// default for HTTP retry as it avoids thundering herd while maintaining a
// minimum backoff floor.
func JitteredBackoff(backoff time.Duration) time.Duration {
	if backoff <= 0 {
		return backoff
	}
	// rand.N is generic over any integer kind, so the draw happens in
	// time.Duration itself rather than round-tripping through int64. half is at
	// most MaxInt64/2, so half+1 cannot overflow.
	half := backoff / 2
	return half + rand.N(half+1) //nolint:gosec // G404: jitter, not crypto
}

// SafeDouble doubles a duration, guarding against int64 overflow.
func SafeDouble(d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	doubled := d * 2
	if doubled < d {
		return time.Duration(1<<63 - 1)
	}
	return doubled
}

// SleepCtx sleeps for d or returns early on context cancellation.
func SleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	select {
	case <-ctx.Done():
		t.Stop()
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// ContextWithDefaultTimeout bounds ctx by def ONLY when ctx carries no
// deadline; a deadline the caller already set is the authoritative budget
// and is never undercut (or extended). A def <= 0 means "no default" and
// leaves ctx unbounded. The returned cancel is always non-nil and must be
// called (a no-op on the passthrough paths), matching context.WithTimeout's
// contract.
//
// It is the per-request timeout rule for an API client: per-attempt bounds
// live on the transport (ResponseHeaderTimeout), the total budget is the
// caller's ctx, and this default applies only when the caller brought no
// budget of its own. Extracted from the identical requestContext helpers in
// the plexapi and arrapi client libraries.
func ContextWithDefaultTimeout(ctx context.Context, def time.Duration) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok || def <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, def)
}

// --- Transient classification ---

// IsTransient reports whether err is worth another attempt. The first rule
// that applies decides: a [Permanent] mark, then a *[StatusError] for 401, 403
// or 429, never; an [AttemptTimeout] mark, always; the caller's own expired or
// canceled context, never; a proxy failure, always for [ProxyUnavailable] and
// never for [ProxyAuthRequired] or [ProxyRefused]; a [Transient], its own
// verdict; else true when [CauseOf] is DNS, refused, reset or timeout. The
// caller's deadline is the sentinel itself in the chain, so an
// [http.Client.Timeout] or a ResponseHeaderTimeout is retried.
func IsTransient(err error) bool {
	if err == nil {
		return false
	}
	if IsPermanent(err) {
		return false
	}
	// Checked by code rather than through Transient so a MarkTransient wrapper
	// cannot make a credential or rate-limit answer retryable.
	if se, ok := errors.AsType[*StatusError](err); ok {
		switch se.Code {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests:
			return false
		}
	}
	// Ordered ahead of the context-error rejection on purpose: the mark exists
	// on errors that DO carry context.DeadlineExceeded (the wrapper keeps the
	// deadline visible to a caller's errors.Is), so the rejection below would
	// otherwise decide first and no mark could ever be seen. Permanent still
	// outranks it above — Permanent(AttemptTimeout(err)) is not retried.
	if IsAttemptTimeout(err) {
		return true
	}
	// A context error means the CALLER's budget is gone: terminal. Only code
	// holding both contexts can tell a caller's deadline from a per-attempt
	// one, which is why nothing here tries to infer it — AttemptTimeout above
	// is how the code that installed the bound says so.
	if isCallerContextError(err) {
		return false
	}
	// A proxy's refusal has no cause to judge, and like a status it outranks a
	// MarkTransient wrapper.
	if pce, ok := ProxyConnectErrorOf(err); ok {
		switch pce.reason {
		case ProxyUnavailable:
			return true
		case ProxyAuthRequired, ProxyRefused:
			return false
		case ProxyDialFailed, ProxyLookupFailed, ProxyTLSFailed:
			// A proxy not reached falls through to the checks below.
		}
	}
	if t, ok := errors.AsType[Transient](err); ok {
		return t.IsTransient()
	}
	// The transient causes are failures of this connection or this attempt; a
	// TLS refusal and an oversized body repeat identically.
	switch CauseOf(err) {
	case CauseDNS, CauseRefused, CauseReset, CauseTimeout:
		return true
	case CauseUnknown, CauseTLS, CauseTooLarge:
	}
	return false
}

// isCallerContextError reports whether err says the caller's own context
// ended, which is terminal. A cancellation counts by errors.Is. A deadline
// counts only as the sentinel value itself, found by identity, or as a
// network error that itself reports one, since net/http's own timeouts and a
// Dialer.Timeout match context.DeadlineExceeded without being the caller's
// (docs/timeouts.md, "How httpclient tells them apart").
func isCallerContextError(err error) bool {
	if errors.Is(err, context.Canceled) {
		return true
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if inTree(err, func(e error) bool { return e == context.DeadlineExceeded }) { //nolint:errorlint // identity is the whole point: errors.Is would consult Is methods.
		return true
	}
	return inTree(err, netDeadline)
}

// netDeadline reports a *net.OpError or *net.DNSError that itself reports a
// deadline, so a deadline one join branch matches and a network error in
// another are not read as one caller's deadline.
func netDeadline(err error) bool {
	switch e := err.(type) {
	case *net.OpError:
		return e != nil && errors.Is(e, context.DeadlineExceeded)
	case *net.DNSError:
		return e != nil && errors.Is(e, context.DeadlineExceeded)
	}
	return false
}

// inTree reports whether match holds for err or any error in its tree,
// consulting no Is or As method: the "is this actually there" walk [errors.Is]
// and [errors.As] cannot express once an error in the chain answers for a value
// it does not hold (see isCallerContextError). It follows Unwrap() error and
// Unwrap() []error, the boxed cause of a *[ProxyConnectError], which keeps
// it out of the printable chain, and a reduced error's copy and children.
func inTree(err error, match func(error) bool) bool {
	for err != nil {
		if match(err) {
			return true
		}
		switch x := err.(type) {
		case *diagError:
			if x.trusted && match(unbox(x.own)) {
				return true
			}
			return slices.ContainsFunc(x.children, func(e error) bool { return inTree(e, match) })
		case *ProxyConnectError:
			err = unbox(x.cause)
		case interface{ Unwrap() error }:
			err = x.Unwrap()
		case interface{ Unwrap() []error }:
			return slices.ContainsFunc(x.Unwrap(), func(e error) bool { return inTree(e, match) })
		default:
			return false
		}
	}
	return false
}

// --- Body helpers ---

// Drain reads and discards up to 64 KB of a response body so its connection
// can be reused, on HTTP/2 too, where net/http does not drain on Close. A
// failed drain forfeits only that reuse: it logs one bare Debug line on
// slog.Default(), or on [GetBytes]'s [WithLogger] for the bodies it drains,
// and never the read error, whose text the far end writes
// (docs/security-model.md, "Why drain errors are not logged").
func Drain(body io.ReadCloser) { drain(body, slog.Default()) }

func drain(body io.ReadCloser, log *slog.Logger) {
	if _, err := io.CopyN(io.Discard, body, drainLimit); err != nil && !errors.Is(err, io.EOF) {
		log.Debug("failed to drain response body")
	}
}

// DrainClose reads remaining bytes (up to drainLimit) from rc before closing it.
// It inherits [Drain]'s logging contract: a failed drain logs a bare Debug line
// carrying no remote-authored text.
func DrainClose(rc io.ReadCloser) { drainClose(rc, slog.Default()) }

func drainClose(rc io.ReadCloser, log *slog.Logger) {
	drain(rc, log)
	rc.Close()
}

// ReadLimitedBody reads body up to limit bytes, always closes body, and returns
// the bytes read. It reads one byte past limit to detect an over-limit body and
// returns *ResponseTooLargeError (with nil bytes) rather than a silently
// truncated payload — a truncated body indistinguishable from a complete one is
// a corruption hazard. A limit of math.MaxInt64 means "effectively unlimited"
// and is guarded against probe-size overflow.
//
// It is the same cap+1 read GetBytes applies internally, exposed for callers
// that issue their own request and decode outside GetBytes but still want the
// fail-loud size bound. On any error the body is already closed.
func ReadLimitedBody(body io.ReadCloser, limit int64) ([]byte, error) {
	defer body.Close()
	probe := limit
	if probe < math.MaxInt64 {
		probe++
	}
	data, err := io.ReadAll(io.LimitReader(body, probe))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, NewResponseTooLargeError(limit)
	}
	return data, nil
}

// --- Redirect allowlist (functional options) ---

// redirectCfg holds internal configuration for the redirect policy.
type redirectCfg struct {
	next            CheckRedirect
	allowedHosts    []string
	allowedSuffixes []string
	schemes         []string
	maxHops         int
	schemesSet      bool
	sameHost        bool
	sameOrigin      bool
	preserveMethod  bool
}

// RedirectOption configures a redirect policy built by [RedirectPolicy]. It
// is sealed like [DoOption]: only this package's With* redirect options
// implement it.
type RedirectOption interface{ applyRedirect(*redirectCfg) }

// redirectOptionFunc adapts a func to RedirectOption for the shipped options.
type redirectOptionFunc func(*redirectCfg)

func (f redirectOptionFunc) applyRedirect(c *redirectCfg) { f(c) }

// WithAllowedHosts sets the exact hostnames allowed as redirect targets. A
// name matches without regard to ASCII case; an IP address entry, written
// without brackets ("2001:db8::a", "fe80::1%eth0"), matches by address, its
// IPv6 zone exactly. An empty entry matches nothing.
func WithAllowedHosts(hosts ...string) RedirectOption {
	return redirectOptionFunc(func(c *redirectCfg) { c.allowedHosts = hosts })
}

// WithAllowedSuffixes sets the domain suffixes allowed (e.g. ".docker.com").
// A suffix matches a host name only, never an IP literal.
func WithAllowedSuffixes(suffixes ...string) RedirectOption {
	return redirectOptionFunc(func(c *redirectCfg) { c.allowedSuffixes = suffixes })
}

// WithMaxHops makes the policy follow at most n redirects in one request and
// refuse the next with [RedirectTooMany]. n <= 0 means the default, 5. It is
// the policy's only hop cap: no other option, [WithSchemes] included, changes
// it.
func WithMaxHops(n int) RedirectOption {
	return redirectOptionFunc(func(c *redirectCfg) { c.maxHops = n })
}

// WithSchemes limits the schemes a followed hop may use to the listed ones,
// matched without regard to ASCII case; a hop to any other scheme is refused
// with [RedirectScheme]. An empty entry matches nothing, so a call listing no
// scheme refuses every hop. It grants no target and leaves the downgrade rule
// and the hop cap ([WithMaxHops], default 5) as they are. Without it the
// policy does not judge the scheme. The last call wins.
func WithSchemes(schemes ...string) RedirectOption {
	return redirectOptionFunc(func(c *redirectCfg) { c.schemes, c.schemesSet = schemes, true })
}

// WithNext runs next, the caller's own redirect hook, on every hop the policy
// allows. When next answers nil the policy judges the hop again, since next
// may rewrite req.URL, and a refusal then is the same [*RedirectRefusedError]
// the first check gives. A first-check refusal skips next, next's own error is
// returned as it is, and Referer is deleted after next, so next cannot put it
// back. It grants no target. A nil next means no hook; the last call wins.
func WithNext(next CheckRedirect) RedirectOption {
	return redirectOptionFunc(func(c *redirectCfg) { c.next = next })
}

// WithSameHost permits a redirect whose target host equals the original
// request's host, as [WithSameOrigin] compares hosts, beside any allowlist
// entries. It follows that host on any port and an http->https upgrade there,
// so a custom auth header can reach another service on the host;
// [WithSameOrigin] keeps it on one origin. An https->http hop is still
// refused. Later options win, so a later WithSameHost(false) turns the
// permission back off.
func WithSameHost(same bool) RedirectOption {
	return redirectOptionFunc(func(c *redirectCfg) { c.sameHost = same })
}

// WithSameOrigin permits a redirect to the original request's origin: its
// scheme, its port (absent reads 80 for http, 443 for https) and its host, a
// name compared ASCII case-insensitively and an IP literal by address with its
// IPv6 zone, a local implementation-defined identifier (RFC 4007 section 11.2),
// compared byte for byte. Unlike [WithSameHost] it refuses another port and an
// http->https upgrade. When set, the origin alone decides a hop to the original
// host, whatever [WithSameHost] or [WithAllowedHosts] say; the allowlist and
// the downgrade rule judge other hosts, and a refusal is [RedirectOtherOrigin].
func WithSameOrigin(same bool) RedirectOption {
	return redirectOptionFunc(func(c *redirectCfg) { c.sameOrigin = same })
}

// WithPreserveMethod refuses, when true, a hop that would change the request
// method, as net/http does to a POST, PUT, PATCH or DELETE across a 301, 302 or
// 303 (RFC 9110 §15.4, https://go.dev/issue/18570). It returns
// [http.ErrUseLastResponse], so the caller gets the 3xx with a nil error, as
// with [RefuseAllRedirects]. The method is compared with the original request
// (via[0]) and an empty via fails closed. The hop cap, target and downgrade
// refusals take precedence, and it grants nothing: with no allowlist,
// [WithSameHost] or [WithSameOrigin] every redirect is still refused.
func WithPreserveMethod(preserve bool) RedirectOption {
	return redirectOptionFunc(func(c *redirectCfg) { c.preserveMethod = preserve })
}

// asciiLower lowercases only ASCII letters A-Z, leaving every other byte
// unchanged. URI schemes and reg-names fold ASCII case (RFC 3986 §6.2.2.1);
// strings.ToLower must NOT be used here because it folds each invalid UTF-8
// byte to U+FFFD, collapsing distinct hosts (e.g. "\xfe" and "\xae") into one
// allowlist-matching equivalence class — a redirect-allowlist bypass. It also
// allocates only when an uppercase letter is present (hostnames are normally
// already lowercase), so the common path is zero-allocation.
func asciiLower(s string) string {
	var b []byte
	for i := range len(s) {
		c := s[i]
		if 'A' <= c && c <= 'Z' {
			if b == nil {
				b = []byte(s)
			}
			b[i] = c + ('a' - 'A')
		}
	}
	if b == nil {
		return s
	}
	return string(b)
}

// RedirectReason names the rule of a redirect policy that refused a hop.
type RedirectReason int

const (
	// RedirectNotAllowed means the policy follows no redirect at all (no
	// allowlist, no WithSameHost(true), no WithSameOrigin(true)).
	RedirectNotAllowed RedirectReason = iota + 1
	// RedirectOtherOrigin means the target is neither an allowed host nor, under
	// WithSameHost or WithSameOrigin, the original request's host or origin.
	RedirectOtherOrigin
	// RedirectDowngrade means an https->http hop to an otherwise allowed target.
	RedirectDowngrade
	// RedirectTooMany means the hop would exceed the policy's hop cap.
	RedirectTooMany
	// RedirectScheme means the hop's scheme is not one [WithSchemes] lists.
	RedirectScheme
)

var redirectReasonNames = [...]string{
	RedirectNotAllowed:  "not_allowed",
	RedirectOtherOrigin: "other_origin",
	RedirectDowngrade:   "downgrade",
	RedirectTooMany:     "too_many",
	RedirectScheme:      "scheme",
}

// String returns the reason's snake_case name, as [Cause.String] does, or
// RedirectReason(n) for a value outside the constants.
func (r RedirectReason) String() string {
	if r >= RedirectNotAllowed && int(r) < len(redirectReasonNames) {
		return redirectReasonNames[r]
	}
	return "RedirectReason(" + strconv.Itoa(int(r)) + ")"
}

// RedirectRefusedError is a shipped redirect policy's hard refusal of one hop:
// the hop cap, scheme, target permission and downgrade checks of a policy
// [RedirectPolicy] builds and of [DefaultRedirectPolicy] answer one, so a
// caller tells them apart with [errors.As] and Reason alone.
// [RefuseAllRedirects] and a [WithPreserveMethod] refusal answer
// [http.ErrUseLastResponse] instead. An [http.Client] returns it inside a
// [*url.Error], and it is never transient.
type RedirectRefusedError struct {
	// resolved holds what [RedirectRefusedError.ResolvedOrigin] answers.
	resolved *valueBox[string]
	// Origin is the redirect target's origin when the peer's own Location
	// header supplied the authority: "scheme://host" plus ":port" when the
	// port is not the scheme's default, escaped so [url.Parse] reads it
	// back, and never its userinfo, path or query. It is empty when
	// net/http resolved that authority from the request this package was
	// given, the case [RedirectRefusedError.ResolvedOrigin] answers. It is
	// a field, and Error renders it nowhere, because a caller that logs or
	// serializes it is recording text an upstream chose knowingly.
	Origin string
	// Reason is the rule that refused the hop.
	Reason RedirectReason
}

// ResolvedOrigin returns the refused hop's origin as net/http resolved it:
// Origin when the peer's Location carried an authority, and the origin of
// the request this package was given when it did not. It is a method because
// the inherited case is the caller's own authority, which a field would put
// in a JSON log record of the error. An error built as a literal answers its
// Origin.
func (e *RedirectRefusedError) ResolvedOrigin() string {
	if e.resolved == nil {
		return e.Origin
	}
	return unbox(e.resolved)
}

// Error renders the refusal from Reason alone.
func (e *RedirectRefusedError) Error() string {
	switch e.Reason {
	case RedirectNotAllowed:
		return "redirects not allowed"
	case RedirectTooMany:
		return "too many redirects"
	case RedirectDowngrade:
		return "refusing scheme downgrade"
	case RedirectScheme:
		return "refusing redirect to a scheme not allowed"
	default:
		return "refusing redirect to a target not allowed"
	}
}

// refuseHop builds the refusal of the hop req would make. Origin carries the
// target's origin only when the peer's own Location supplied the authority,
// because net/http resolves a relative one against the request this package
// was given (net/http/client.go, Client.do), which makes that authority the
// caller's; ResolvedOrigin answers the resolved origin either way.
func refuseHop(req *http.Request, reason RedirectReason) *RedirectRefusedError {
	e := &RedirectRefusedError{resolved: boxValue(originOf(req.URL)), Reason: reason}
	if peerSuppliedAuthority(req) {
		e.Origin = unbox(e.resolved)
	}
	return e
}

// peerSuppliedAuthority reports whether the Location header of the response
// that produced req carried an authority of its own. A request with no
// Response carries no provenance to read, which counts as inherited: a
// caller can hand a policy a request it built itself.
func peerSuppliedAuthority(req *http.Request) bool {
	if req.Response == nil {
		return false
	}
	ref, err := url.Parse(req.Response.Header.Get("Location"))
	return err == nil && ref.Host != ""
}

// originOf serializes u's origin as a URL [url.Parse] reads back: the
// lowercased scheme, the host as the target wrote it (not case-folded, so a
// caller redacting a credential from Origin finds its bytes), and the port
// only when it is not the scheme's default, so one host reads one way whether
// or not the URL spelled :443 out. [url.URL.String] escapes the host as a URL
// does: an IPv6 zone's % reads %25, a non-ASCII byte %XX.
//
// It is the package's one origin serializer: [RedirectRefusedError].Origin,
// every log line's url attribute and [StatusError]'s rendering all come
// through here, so none of them can spell an origin its own way.
func originOf(u *url.URL) string {
	if u == nil {
		return ""
	}
	scheme := asciiLower(u.Scheme)
	host := u.Hostname()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port := u.Port(); port != "" && port != defaultPort(scheme) {
		host += ":" + port
	}
	return (&url.URL{Scheme: scheme, Host: host}).String()
}

// defaultPort is the port an absent one means for scheme (lowercased), or ""
// for a scheme net/http does not dial.
func defaultPort(scheme string) string {
	switch scheme {
	case schemeHTTP:
		return "80"
	case schemeHTTPS:
		return "443"
	}
	return ""
}

const (
	schemeHTTP  = "http"
	schemeHTTPS = "https"
)

// hostKey is a host's identity for every redirect decision, comparable with
// ==. An IP literal sets addr only, so it compares by address with its IPv6
// zone exact (RFC 4007 section 11.2 leaves the zone format to the
// implementation, and net resolves a zone by its exact interface name) and no
// name rule, such as a suffix, ever matches it. A reg-name sets name only,
// ASCII-lowercased (RFC 3986 section 6.2.2.1).
type hostKey struct {
	addr netip.Addr
	name string
}

// hostKeyOf returns the identity of hostname as [url.URL.Hostname] gives it,
// its IPv6 zone already percent-decoded and never decoded again, or false
// when it is empty.
func hostKeyOf(hostname string) (hostKey, bool) {
	if hostname == "" {
		return hostKey{}, false
	}
	if addr, err := netip.ParseAddr(hostname); err == nil {
		return hostKey{addr: addr}, true
	}
	return hostKey{name: asciiLower(hostname)}, true
}

// matchesSuffix reports whether k is a name equal to suffix without its
// leading "." or ending in suffix, which must be dot-prefixed.
func (k hostKey) matchesSuffix(suffix string) bool {
	return k.name != "" && (k.name == suffix[1:] || strings.HasSuffix(k.name, suffix))
}

// originKey is a URL's origin, the RFC 6454 section 4 origin tuple with its
// host compared as hostKey compares it, comparable with ==. port is the
// effective port, 0 when the URL has none and its scheme no default.
type originKey struct {
	host   hostKey
	scheme string
	port   uint16
}

// originKeyOf returns u's origin, or false for a nil or host-less URL or a
// port outside 0-65535, which no dialer reaches.
func originKeyOf(u *url.URL) (originKey, bool) {
	if u == nil {
		return originKey{}, false
	}
	host, ok := hostKeyOf(u.Hostname())
	if !ok {
		return originKey{}, false
	}
	o := originKey{host: host, scheme: asciiLower(u.Scheme)}
	port := u.Port()
	if port == "" {
		port = defaultPort(o.scheme)
	}
	if port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			return originKey{}, false
		}
		o.port = uint16(n)
	}
	return o, true
}

// RedirectPolicy returns a [CheckRedirect] built from opts, nil ones skipped.
// It follows a redirect only to an allowed target (a WithAllowedHosts entry,
// a WithAllowedSuffixes match, the original host under WithSameHost or origin
// under WithSameOrigin) and never https->http, so an auth header Go forwards
// never rides a cleartext hop; with no permission every redirect is refused.
// WithMaxHops caps hops, WithSchemes limits schemes, WithNext adds a hook. A
// hard refusal is a [*RedirectRefusedError]; WithPreserveMethod(true) answers
// http.ErrUseLastResponse for a method change. No followed hop carries a Referer.
func RedirectPolicy(opts ...RedirectOption) CheckRedirect {
	cfg := redirectCfg{}
	for _, o := range opts {
		if o != nil {
			o.applyRedirect(&cfg)
		}
	}
	if len(cfg.allowedHosts) == 0 && len(cfg.allowedSuffixes) == 0 && !cfg.sameHost && !cfg.sameOrigin {
		return func(req *http.Request, _ []*http.Request) error {
			return refuseHop(req, RedirectNotAllowed)
		}
	}
	maxHops := cfg.maxHops
	if maxHops <= 0 {
		maxHops = redirectCap
	}
	rp := &resolvedRedirect{
		schemes:        schemesOf(cfg.schemes, cfg.schemesSet),
		next:           cfg.next,
		allowedHosts:   hostKeysOf(cfg.allowedHosts),
		suffixes:       normalizeSuffixes(cfg.allowedSuffixes),
		maxHops:        maxHops,
		sameHost:       cfg.sameHost,
		sameOrigin:     cfg.sameOrigin,
		preserveMethod: cfg.preserveMethod,
	}
	return rp.check
}

// resolvedRedirect is a compiled redirect policy: RedirectPolicy resolves
// its options into one of these once and returns its check method as the
// http.Client CheckRedirect.
type resolvedRedirect struct {
	next CheckRedirect
	// schemes is nil when the policy does not judge the scheme.
	schemes        []string
	allowedHosts   []hostKey
	suffixes       []string
	maxHops        int
	sameHost       bool
	sameOrigin     bool
	preserveMethod bool
}

// check implements the CheckRedirect contract for a resolved policy: it
// judges the hop, runs next and judges again, then deletes Referer from a hop
// it follows.
func (rp *resolvedRedirect) check(req *http.Request, via []*http.Request) error {
	if err := rp.judge(req, via); err != nil {
		return err
	}
	if rp.next != nil {
		if err := rp.next(req, via); err != nil {
			return err
		}
		if err := rp.judge(req, via); err != nil {
			return err
		}
	}
	dropReferer(req)
	return nil
}

// judge caps hops, refuses a scheme WithSchemes did not list, refuses a
// target that is neither allowlisted nor (with sameHost or sameOrigin) the
// original request's host or origin, refuses a scheme downgrade, and (with
// preserveMethod) refuses a method-changing hop.
func (rp *resolvedRedirect) judge(req *http.Request, via []*http.Request) error {
	// net/http calls CheckRedirect with every request sent so far in via, so
	// len(via) is the number of the hop being judged.
	if len(via) > rp.maxHops {
		return refuseHop(req, RedirectTooMany)
	}
	if rp.schemes != nil && (req.URL == nil || !slices.Contains(rp.schemes, asciiLower(req.URL.Scheme))) {
		return refuseHop(req, RedirectScheme)
	}
	// via[0] is the original request; net/http always populates its URL, but
	// guard against a nil URL so the policy degrades gracefully rather than
	// panicking if invoked with a hand-built via chain.
	var origURL *url.URL
	if len(via) > 0 {
		origURL = via[0].URL
	}
	if !rp.targetAllowed(req.URL, origURL) {
		return refuseHop(req, RedirectOtherOrigin)
	}
	if origURL != nil && isSchemeDowngrade(origURL.Scheme, req.URL.Scheme) {
		return refuseHop(req, RedirectDowngrade)
	}
	// Ordered last on purpose: the refusals above are the stronger security
	// decisions and must keep precedence, because they fail the request with a
	// hard error while this one returns ErrUseLastResponse (a nil-error 3xx the
	// caller must classify). A hop that both leaves the allowlist and changes
	// the method is refused as the allowlist violation it is.
	if rp.preserveMethod && methodChanged(req, via) {
		return http.ErrUseLastResponse
	}
	return nil
}

// methodChanged reports whether req's method differs from the ORIGINAL
// request's (via[0]) — the comparison that also catches a chain whose method
// survives an early 307 and is downgraded by a later 302. An empty Method is
// normalized to GET, which is how net/http itself reads it (redirectBehavior
// rewrites a "" method to "GET" on a 301/302/303 hop), so a hand-built
// zero-value origin request is not a spurious mismatch. An empty via chain has
// no original method to compare against and reports true: the caller of this
// helper fails closed rather than vouching for a hop it cannot verify.
func methodChanged(req *http.Request, via []*http.Request) bool {
	if len(via) == 0 {
		return true
	}
	return effectiveMethod(req.Method) != effectiveMethod(via[0].Method)
}

// effectiveMethod returns the method net/http would use for a request carrying
// method: an empty Request.Method means GET.
func effectiveMethod(method string) string {
	if method == "" {
		return http.MethodGet
	}
	return method
}

// targetAllowed reports whether target is an allowed redirect target: under
// sameOrigin the original request's origin decides a hop to its host;
// otherwise an exact or suffix allowlist match, or (with sameHost) the
// original request's own host.
func (rp *resolvedRedirect) targetAllowed(target, origURL *url.URL) bool {
	to, ok := originKeyOf(target)
	if !ok {
		return false
	}
	from, fromOK := originKeyOf(origURL)
	onOrigHost := fromOK && to.host == from.host
	if rp.sameOrigin && onOrigHost {
		return to == from
	}
	if redirectAllowed(to.host, rp.allowedHosts, rp.suffixes) {
		return true
	}
	return rp.sameHost && onOrigHost
}

// dropReferer deletes the Referer header net/http set on req, a hop it is
// about to send, before CheckRedirect ran (net/http/client.go, Client.do).
func dropReferer(req *http.Request) {
	req.Header.Del("Referer")
}

// isSchemeDowngrade reports whether redirecting from scheme `from` to scheme
// `to` drops transport security (https -> http), folding ASCII case only. A
// same-scheme redirect and an http->https upgrade are not downgrades.
func isSchemeDowngrade(from, to string) bool {
	return asciiLower(from) == schemeHTTPS && asciiLower(to) == schemeHTTP
}

// normalizeSuffixes dot-anchors and lowercases each allowed redirect suffix so a
// bare "docker.com" cannot be bypassed by a substring match like "evildocker.com".
func normalizeSuffixes(suffixes []string) []string {
	out := make([]string, 0, len(suffixes))
	for _, s := range suffixes {
		s = strings.TrimSpace(s)
		if !strings.HasPrefix(s, ".") {
			s = "." + s
		}
		// A label-less suffix would dot-anchor to a bare ".", which matches
		// every trailing-dot FQDN ("evil.com."): an allowlist bypass.
		if len(s) <= 1 {
			continue
		}
		out = append(out, asciiLower(s))
	}
	return out
}

// schemesOf lowercases the listed schemes, dropping empty entries; a set
// option always yields a non-nil slice, so listing none refuses every hop.
func schemesOf(schemes []string, set bool) []string {
	if !set {
		return nil
	}
	out := make([]string, 0, len(schemes))
	for _, s := range schemes {
		if s != "" {
			out = append(out, asciiLower(s))
		}
	}
	return out
}

func hostKeysOf(hosts []string) []hostKey {
	out := make([]hostKey, 0, len(hosts))
	for _, h := range hosts {
		if k, ok := hostKeyOf(h); ok {
			out = append(out, k)
		}
	}
	return out
}

func redirectAllowed(host hostKey, allowedHosts []hostKey, normalizedSuffixes []string) bool {
	return slices.Contains(allowedHosts, host) ||
		slices.ContainsFunc(normalizedSuffixes, host.matchesSuffix)
}

// defaultRedirectPolicy is the compiled same-host policy DefaultRedirectPolicy
// delegates to, so the same-host + downgrade logic lives in exactly one place
// (resolvedRedirect.check) and cannot drift from
// RedirectPolicy(WithSameHost(true)).
var defaultRedirectPolicy = RedirectPolicy(WithSameHost(true))

// DefaultRedirectPolicy is the default redirect policy: it allows a redirect
// only to the same host as the original request, and refuses a same-host
// https->http scheme downgrade (which would forward a custom auth header onto a
// cleartext hop). A cross-host redirect is refused (Go forwards a custom header
// across a redirect, so it would leak) and an http->https upgrade is allowed.
// It is RedirectPolicy(WithSameHost(true)), except that an empty via chain,
// which net/http never produces, is allowed. No followed hop carries a Referer.
// Use RedirectPolicy for a custom allowlist or a higher hop cap (WithMaxHops).
func DefaultRedirectPolicy(req *http.Request, via []*http.Request) error {
	if len(via) == 0 {
		dropReferer(req)
		return nil
	}
	return defaultRedirectPolicy(req, via)
}

// RefuseAllRedirects is a CheckRedirect policy that follows no redirect: the
// client returns the 3xx response itself with a nil error. Use it for a
// token-bearing client of an API that never redirects, because net/http
// forwards custom headers (X-Plex-Token, X-Api-Key) across a redirect and a
// hostile 302 would leak them. [CheckStatus] reports the surfaced 3xx as
// an error.
func RefuseAllRedirects(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// --- Client helpers ---

// CheckRedirect is the http.Client.CheckRedirect function shape. It is a type
// alias, so values are assignable in both directions; every shipped policy
// (DefaultRedirectPolicy, RefuseAllRedirects and anything built with
// RedirectPolicy) is a CheckRedirect.
type CheckRedirect = func(req *http.Request, via []*http.Request) error

// baseTransport is the transport every constructor starts from through
// [Transport]: net/http's documented DefaultTransport values, with no proxy.
// It never reads http.DefaultTransport, so another package's replacement,
// wrapper or change of that global does not reach it.
func baseTransport() *http.Transport {
	return &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

// sharedDirect is the transport a RetryRoundTripper with no base sends
// through; one value, so those round trippers share its pool.
var sharedDirect = Transport()

// New returns an *http.Client with the given timeout, DefaultRedirectPolicy
// and a [Transport] of its own built with opts.
func New(timeout time.Duration, opts ...TransportOption) *http.Client {
	return &http.Client{
		Transport:     Transport(opts...),
		Timeout:       timeout,
		CheckRedirect: DefaultRedirectPolicy,
	}
}

// --- Secret redaction ---

// Secret is a credential value being redacted: the needle the redaction
// helpers scan FOR, never the text they scan. It is a distinct type so the
// value-to-hide and the text-to-scan cannot be transposed at a call site — a
// reversed call turns the redactor into a leak, scanning the credential for
// occurrences of the log text and returning the credential untouched. With
// the positions typed apart, a plain string variable in the secret position
// is a compile error; the caller converts exactly the value that is the
// credential (httpclient.Secret(token)) and nothing else fits there.
//
// Convert at the call boundary, never store one: Secret carries no logging
// protection of its own — formatting a Secret with %v/%s or logging it via
// slog prints the credential verbatim. The zero value ("") disables
// redaction: every helper returns its input unredacted when the secret is
// empty, because there is nothing to scan for. Callers redacting a
// possibly-absent credential must treat empty as "no redaction happened",
// not as "redaction succeeded".
type Secret string

// RedactTransportError returns [LogSafeError] of err behind prefix, with the
// secret redacted from the prefix. Returns nil for nil input. The reduced
// error's text is built from types alone, so only the prefix can hold the
// secret, and the chain is kept: errors.Is, errors.As, [IsTransient] and
// [CauseOf] answer on the result as on LogSafeError's. An empty prefix adds
// nothing, and an empty secret redacts nothing.
func RedactTransportError(err error, prefix string, secret Secret) error {
	if err == nil {
		return nil
	}
	reduced := project(err)
	if prefix == "" {
		return reduced
	}
	return fmt.Errorf("%s: %w", RedactSecretString(prefix, secret), reduced)
}

// RedactSecret is RedactTransportError(err, "", Secret(secret)): with no
// prefix there is nothing the secret can be in, so it returns
// [LogSafeError] of err.
func RedactSecret(err error, secret string) error {
	return RedactTransportError(err, "", Secret(secret))
}

// RedactSecretString replaces every occurrence of secret in s with "REDACTED"
// and returns the result. It is the string-level building block behind
// RedactSecret and RedactTransportError, exposed for callers that must redact a
// secret from a plain string — a captured HTTP response body destined for an
// error field or a log line — rather than from an error value. An empty secret
// is a no-op (s is returned unchanged), matching the error-shaped variants.
//
// The replacement is literal and byte-exact, which puts three obligations on the
// caller:
//
//  1. Hold the needle in the SAME representation the haystack carries. A decoded
//     token does not match a JSON-escaped or percent-encoded haystack, and the
//     mismatch is silent: nothing is replaced and no error is reported.
//  2. Call this on BOTH sides of any normalizing transform (textsafe
//     Sanitize/SanitizeSingleLine, unicode/norm NFC/NFKC, strconv.Unquote,
//     JSON/URL/HTML unescape, case folding, whitespace collapse), passing the
//     needle in the representation each side carries. A call placed only before
//     the transform misses a secret the transform CONSTRUCTS out of text the
//     needle never matched; a call placed only after it misses a secret the
//     transform REWRITES, leaving a near-complete fragment of the value.
//  3. Put any byte cap (ReadLimitedBody, a bounded sanitizer preset, a plain
//     truncation) LAST. A cut that splits the value leaves a surviving prefix
//     this function can no longer match.
//
// Composed, that order is: redact, normalize, redact, cap.
//
// httpclient itself renders a request URL as its scheme and host alone, so
// a credential elsewhere in a URL passed to it needs no redaction.
func RedactSecretString(s string, secret Secret) string {
	if secret == "" {
		return s
	}
	return strings.ReplaceAll(s, string(secret), "REDACTED")
}

// LogSafeError returns err rebuilt so that its text comes from types alone,
// which httpclient applies to the errors [GetBytes] returns and every
// observer receives. This package's errors and marks keep their words over a
// reduced cause, a *url.Error becomes its cause, a failed tunnel its
// *[ProxyConnectError], and the standard sentinels and an errno stay as they
// are. Any other error renders a class its type names, its reduced causes,
// or "transport failure". errors.Is, errors.As, [IsTransient] and [CauseOf]
// answer on the result (docs/security-model.md says what each reaches).
func LogSafeError(err error) error { return project(err) }

// projectBudget bounds one reduction: the errors it visits, each *url.Error
// included. A cycle, a deep chain or a wide join ends in one classTransport
// node where the budget runs out.
const projectBudget = 32

func project(err error) error {
	p := projector{left: projectBudget}
	return p.node(err)
}

type projector struct{ left int }

// errRequestFailed is the placeholder for a reduction with nothing left to
// report: a *url.Error or a mark with no cause, or one of this package's
// errors as a nil pointer. It is deliberately contentless.
var errRequestFailed = errors.New("request failed")

// classTransport is the class of an error whose type names none and that
// has no cause to report.
const classTransport = "transport failure"

// diagError stands for an error the reduction does not keep. It renders a
// fixed class, and errors.Is, errors.As and [CauseOf] reach the value it
// stands for, its recorded answers and its reduced children, without calling
// a method of that value again. The value is boxed, so no %#v renders it.
type diagError struct {
	own          *valueBox[error]
	hint         *valueBox[time.Duration]
	class        string
	children     []error
	trusted      bool // own's methods read only reduced values
	netErr       bool // own answered as a net.Error, directly or through its As
	netTimeout   bool
	timedOut     bool // isTimeout's verdict for this node alone
	hasTransient bool
	transient    bool
	deadline     bool // own's Is matched context.DeadlineExceeded
	canceled     bool
}

func (p *projector) node(err error) error {
	if err == nil {
		return nil
	}
	if p.left == 0 {
		return &diagError{class: classTransport}
	}
	p.left--
	if kept(err) {
		return err
	}
	if ok, reduced := p.owned(err); ok {
		return reduced
	}
	if u, ok := err.(*url.Error); ok {
		if u == nil || u.Err == nil {
			return errRequestFailed
		}
		return p.node(nameHangUp(u.Err))
	}
	if ok, reduced := p.network(err); ok {
		return reduced
	}
	return p.foreign(err)
}

// kept reports an error whose value renders fixed words and which callers
// match by identity: an errno, a standard sentinel, or one of this package's.
func kept(err error) bool {
	if _, ok := err.(syscall.Errno); ok {
		return true
	}
	return slices.Contains(keptErrors, err)
}

var keptErrors = []error{
	io.EOF, io.ErrUnexpectedEOF, io.ErrClosedPipe, io.ErrNoProgress,
	http.ErrSchemeMismatch, http.ErrBodyReadAfterClose, context.Canceled, context.DeadlineExceeded,
	os.ErrDeadlineExceeded, net.ErrClosed,
	ErrUnauthorized, ErrForbidden, ErrRateLimited, ErrServerError, ErrMaxElapsed,
	ErrUnknownCause, ErrNoCertsInPEM, errRequestFailed, errServerClosed,
}

// network rebuilds the standard network errors as copies that hold no
// address or name, a failed tunnel as its *ProxyConnectError, and reports
// false for any other error.
func (p *projector) network(err error) (bool, error) {
	switch e := err.(type) {
	case *net.OpError:
		if e == nil {
			return true, &diagError{class: classTransport}
		}
		op := p.opCopy(e)
		if reason, ok := proxyReason(op.Op, op.Err, e.Err); ok {
			return true, &ProxyConnectError{cause: boxValue[error](op), reason: reason}
		}
		return true, copied(op, op.Err, false)
	case *net.DNSError:
		if e == nil {
			return true, &diagError{class: classTransport}
		}
		dns := &net.DNSError{IsTimeout: e.IsTimeout, IsTemporary: e.IsTemporary, IsNotFound: e.IsNotFound, UnwrapErr: p.node(e.UnwrapErr)}
		return true, copied(dns, dns.UnwrapErr, dns.IsTimeout)
	case *os.SyscallError:
		if e == nil {
			return true, &diagError{class: classTransport}
		}
		sys := &os.SyscallError{Syscall: e.Syscall, Err: p.under(e.Err)}
		return true, copied(sys, sys.Err, false)
	}
	return false, nil
}

// owned rebuilds this package's errors over reduced causes, and reports
// false for any other error. A nil one reduces to errRequestFailed.
func (p *projector) owned(err error) (bool, error) {
	switch err.(type) {
	case *StatusError, *ResponseTooLargeError, *ProxyError, *caFileError, *diagError,
		*RedirectRefusedError, *ProxyConnectError, *permanentError, *transientError,
		*attemptTimeoutError, *stageError, *elapsedError, *retryAfterError:
	default:
		return false, nil
	}
	if reflect.ValueOf(err).IsNil() {
		return true, errRequestFailed
	}
	switch e := err.(type) {
	case *RedirectRefusedError:
		// Origin is the peer's Location, so the value stays behind a box.
		return true, &diagError{class: e.Error(), own: boxValue[error](e)}
	case *ProxyConnectError:
		cause := unbox(e.cause)
		if op, ok := cause.(*net.OpError); ok && op != nil {
			cause = p.opCopy(op)
		} else {
			cause = p.node(cause)
		}
		return true, &ProxyConnectError{cause: boxValue(cause), reason: e.reason}
	case *permanentError:
		return true, &permanentError{Err: p.under(e.Err)}
	case *transientError:
		return true, &transientError{Err: p.under(e.Err)}
	case *attemptTimeoutError:
		return true, &attemptTimeoutError{Err: p.under(e.Err)}
	case *stageError:
		return true, newStageError(e.stage, p.under(e.Unwrap()))
	case *elapsedError:
		return true, newElapsedError(p.under(e.cause()))
	case *retryAfterError:
		return true, &retryAfterError{err: p.under(e.err), hint: e.hint}
	}
	return true, err
}

// under reduces a mark's cause; a mark never wraps nil.
func (p *projector) under(cause error) error {
	if r := p.node(cause); r != nil {
		return r
	}
	return errRequestFailed
}

// opCopy is op with its addresses dropped and its cause reduced; a copy
// never holds a nil cause, whose Error would panic.
func (p *projector) opCopy(op *net.OpError) *net.OpError {
	return &net.OpError{Op: op.Op, Net: op.Net, Err: p.under(op.Err)}
}

// copied stands for a standard error rebuilt from safe fields: errors.As
// reaches the copy, whose own methods read only reduced values. timedOut
// is its own verdict; the forwarding ones leave it to the cause.
func copied(v, cause error, timedOut bool) *diagError {
	d := &diagError{own: boxValue(v), trusted: true, timedOut: timedOut}
	if cause != nil {
		d.children = []error{cause}
	}
	d.class = d.render("")
	return d
}

// foreign stands for an error from outside this package: its value behind a
// box for errors.Is by identity and errors.As by concrete type, the answers
// its methods gave once, and its reduced children.
func (p *projector) foreign(err error) *diagError {
	d := &diagError{own: boxValue(err)}
	if _, path := err.(*fs.PathError); path {
		d.own = nil
	}
	d.probe(err)
	for _, child := range unwrapOnce(err) {
		if child == nil {
			continue
		}
		if p.left == 0 {
			d.children = append(d.children, &diagError{class: classTransport})
			break
		}
		d.children = append(d.children, p.node(child))
	}
	d.class = d.render(labelOf(err))
	return d
}

// unwrapOnce returns err's children, nil ones included, and none when Unwrap
// panics.
func unwrapOnce(err error) (children []error) {
	defer func() {
		if recover() != nil {
			children = nil
		}
	}()
	switch u := err.(type) {
	case interface{ Unwrap() error }:
		if c := u.Unwrap(); c != nil {
			return []error{c}
		}
	case interface{ Unwrap() []error }:
		return u.Unwrap()
	}
	return nil
}

// asked runs one method of a foreign error once; ok is false when it
// panicked, which counts as no answer.
func asked(method func() bool) (answer, ok bool) {
	defer func() {
		if recover() != nil {
			answer, ok = false, false
		}
	}()
	return method(), true
}

// probe records what err's methods answer, as isTimeout's per-node rule,
// [IsTransient], the retry wait and isCallerContextError ask them.
func (e *diagError) probe(err error) {
	switch v := err.(type) {
	case *fs.PathError:
	case net.Error:
		e.netTimeout, e.netErr = asked(v.Timeout)
		e.timedOut = e.netTimeout
	default:
		if t, ok := err.(interface{ Timeout() bool }); ok {
			e.timedOut, _ = asked(t.Timeout)
		}
		if a, ok := err.(interface{ As(target any) bool }); ok && !e.timedOut {
			var behind net.Error
			if found, _ := asked(func() bool { return a.As(&behind) }); found && behind != nil {
				e.netTimeout, e.netErr = asked(behind.Timeout)
				e.timedOut = e.netTimeout
			}
		}
	}
	if t, ok := err.(Transient); ok {
		e.transient, e.hasTransient = asked(t.IsTransient)
	}
	if h, ok := err.(RetryAfterHint); ok {
		var wait time.Duration
		if _, ok := asked(func() bool { wait = h.RetryAfterHint(); return true }); ok {
			e.hint = boxValue(wait)
		}
	}
	if i, ok := err.(interface{ Is(target error) bool }); ok {
		e.deadline, _ = asked(func() bool { return i.Is(context.DeadlineExceeded) })
		e.canceled, _ = asked(func() bool { return i.Is(context.Canceled) })
	}
}

func (e *diagError) Error() string { return e.class }

// Unwrap returns a copy, so a caller cannot change the children the next
// errors.Is or [CauseOf] reads.
func (e *diagError) Unwrap() []error { return slices.Clone(e.children) }

// Timeout reports whether this error or a reduced child timed out.
func (e *diagError) Timeout() bool { return isTimeout(e) }

// Is matches the value it stands for by identity, and the context errors
// by the answer that value's own Is gave.
func (e *diagError) Is(target error) bool {
	switch target {
	case context.DeadlineExceeded:
		return e.deadline
	case context.Canceled:
		return e.canceled
	}
	return sameValue(unbox(e.own), target)
}

// sameValue is own == target, false where the compare would panic: a value of
// a comparable type can still hold an uncomparable one in an interface field.
func sameValue(own, target error) (same bool) {
	defer func() {
		if recover() != nil {
			same = false
		}
	}()
	return own != nil && reflect.TypeOf(target).Comparable() && own == target
}

// As assigns the value it stands for to a concrete target it fits, and to an
// interface target only when that value is a safe copy. net.Error,
// [Transient] and [RetryAfterHint] targets get the recorded answer.
func (e *diagError) As(target any) bool {
	dst := reflect.ValueOf(target).Elem()
	t := dst.Type()
	var v any
	own := unbox(e.own)
	switch {
	case own != nil && (e.trusted || t.Kind() != reflect.Interface) && reflect.TypeOf(own).AssignableTo(t):
		v = own
	case t == netErrorType && e.netErr:
		v = timeoutAnswerError{e}
	case t == transientType && e.hasTransient:
		v = transientAnswerError{e}
	case t == hintType && e.hint != nil:
		v = hintAnswerError{e}
	default:
		return false
	}
	dst.Set(reflect.ValueOf(v))
	return true
}

var (
	netErrorType  = reflect.TypeFor[net.Error]()
	transientType = reflect.TypeFor[Transient]()
	hintType      = reflect.TypeFor[RetryAfterHint]()
)

// render is the class: the label of the error's type, else its reduced
// children's words, else classTransport.
func (e *diagError) render(label string) string {
	switch {
	case label != "":
		return label
	case len(e.children) == 0:
		return classTransport
	case len(e.children) == 1:
		return e.children[0].Error()
	}
	return errors.Join(e.children...).Error()
}

// timeoutAnswerError, transientAnswerError and hintAnswerError give
// errors.As an interface target the answer a diagError recorded, so the
// value's own method does not run again.
type timeoutAnswerError struct{ d *diagError }

func (a timeoutAnswerError) Error() string { return a.d.class }
func (a timeoutAnswerError) Timeout() bool { return a.d.netTimeout }
func (timeoutAnswerError) Temporary() bool { return false }

type transientAnswerError struct{ d *diagError }

func (a transientAnswerError) Error() string     { return a.d.class }
func (a transientAnswerError) IsTransient() bool { return a.d.transient }

type hintAnswerError struct{ d *diagError }

func (a hintAnswerError) Error() string                 { return a.d.class }
func (a hintAnswerError) RetryAfterHint() time.Duration { return unbox(a.d.hint) }

// labelOf names the class of an error whose own rendering carries an
// operand, by its type alone, and is "" for any other type.
func labelOf(err error) string {
	switch err.(type) {
	case textproto.ProtocolError:
		return "malformed response header"
	case url.EscapeError, url.InvalidHostError:
		return "bad request url"
	case x509.HostnameError:
		return "tls: certificate is not valid for the host"
	case x509.UnknownAuthorityError:
		return "tls: certificate signed by unknown authority"
	case x509.CertificateInvalidError:
		return "tls: certificate is not valid"
	case *fs.PathError:
		return "file operation failed"
	}
	t := reflect.TypeOf(err)
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch {
	case t.PkgPath() == "net/http" && t.Name() == "unsupportedTEError":
		return "unsupported transfer encoding"
	case t.PkgPath() != http2Pkg:
		return ""
	case t.Name() == "GoAwayError":
		return "http2: server sent GOAWAY and closed the connection"
	case t.Name() == "StreamError":
		return "http2: stream error"
	case slices.Contains(http2HeaderErrors, t.Name()):
		return "http2: malformed response header"
	}
	return ""
}

// http2Pkg is the import path of net/http's bundled HTTP/2 implementation,
// whose error types are unexported, so only their package and name identify
// them.
const http2Pkg = "net/http/internal/http2"

// http2HeaderErrors are the HTTP/2 error types that quote a header field the
// peer sent (net/http/internal/http2, errors.go).
var http2HeaderErrors = []string{"pseudoHeaderError", "duplicatePseudoHeaderError", "headerFieldNameError", "headerFieldValueError"}

// errorStringType is the type of errors.New's result.
var errorStringType = reflect.TypeOf(errors.New(""))
