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
	"reflect"
	"slices"
	"strconv"
	"strings"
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
// envelope). [Permanent], a *[StatusError] for 401, 403 or 429 and a caller
// context error still win; for a per-attempt deadline use [AttemptTimeout].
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
func (e *attemptTimeoutError) Timeout() bool { return isTimeout(e.Err) }

// IsTransient implements Transient: a bound that governed a single attempt
// expired, which is a retryable failure by construction.
func (*attemptTimeoutError) IsTransient() bool { return true }

// AttemptTimeout wraps err to declare that the timeout it reports bounded ONE
// ATTEMPT rather than the caller's total budget, making it retryable:
// [IsTransient] reports true for it (checked ahead of the context-error
// rejection), and the retry doors retry it. Returns nil for nil input. It is
// the mirror of [Permanent], which forces the opposite verdict.
//
// It exists because a context deadline alone cannot express the difference. A
// caller's expired deadline means "the budget is gone, stop"; the expiry of a
// per-attempt bound means "this attempt failed, try another" — opposite
// instructions from the same [context.DeadlineExceeded]. Only the code that
// installed the bound knows which one it is, so httpclient cannot infer it and
// defaults to the safe reading (terminal). This mark is how the installer says
// otherwise, and the wrapper deliberately keeps the deadline visible to
// errors.Is instead of hiding it, which was the only way to opt in before.
//
// Reach for it when the per-attempt bound is NOT the retry door's own and
// httpclient cannot see whose bound it was:
//
//   - a [context.WithTimeout] a caller derives itself inside a [Do] callback.
//     Its expiry carries the deadline sentinel, indistinguishable from the
//     caller's own. [WithAttemptTimeout] does this for you, mark included;
//     hand-roll it only when the bound must cover something other than one
//     whole attempt.
//   - a net-level bound such as a [net.Dialer] Timeout. The net package maps
//     every expired context onto one shared "i/o timeout" value, so a
//     *net.OpError or *net.DNSError reporting a deadline cannot say whose it
//     was and stays terminal (see IsTransient).
//
// An [http.Client.Timeout] and a [net/http.Transport] ResponseHeaderTimeout do
// NOT need the mark: net/http reports those through its own timeout error,
// which never carries the sentinel, so [IsTransient] already reads them as
// per-attempt and retries them — including under the [RetryRoundTripper]'s
// default policy. Use [Permanent] (or a [TransportConfig].CheckRetry) if you
// want one of them to stop the loop instead.
//
// The caller owns the judgment: mark ONLY a bound you installed over a single
// attempt. Marking a deadline that came from your own caller makes an
// exhausted budget look retryable, which is the failure mode the default
// classification prevents. [WithAttemptTimeout] avoids the judgment entirely by
// deciding from the two contexts it owns.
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

// CheckStatus returns nil for a 2xx and otherwise a *[StatusError] carrying no
// URL, so its text carries no URL into a log. A 3xx reaches it only from
// a client that does not follow redirects (see [RefuseAllRedirects]) and is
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

// IsTransient reports whether err is worth another attempt: a [Transient]
// that says so, an [AttemptTimeout] mark, a proxy's 5xx CONNECT answer, a
// SOCKS5 proxy's reply 01 or 03 to 06, or an error whose [CauseOf] is DNS,
// refused, reset or timeout. A [Permanent] mark, a *[StatusError] for 401, 403
// or 429, any other CONNECT answer, a refused SOCKS5 login or target and the
// caller's own expired or canceled context are never transient. The caller's
// deadline is the sentinel itself in the chain, so an [http.Client.Timeout] or
// a ResponseHeaderTimeout, which only match it, are per-attempt bounds and
// retried (see isCallerContextError).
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

// isCallerContextError reports whether err says the CALLER's context expired
// or was canceled, which is terminal: the budget that authorized the work is
// gone, so another attempt has nothing to spend.
//
// The deadline test is Unwrap-chain IDENTITY, not [errors.Is], because
// errors.Is is unsound for this question. An error can declare
// Is(context.DeadlineExceeded) == true without the sentinel ever appearing in
// its chain, and net/http's own timeout error does exactly that
// (net/http.timeoutError.Is compares the target to context.DeadlineExceeded
// and returns true; the value it reports is built from a message string and
// unwraps to nothing). errors.Is therefore folded the two bounds net/http
// installs ITSELF — an [http.Client.Timeout] and a [net/http.Transport]
// ResponseHeaderTimeout, each of which governs ONE attempt — in with caller
// budget expiry and classified them terminal, so neither was ever retried
// despite being the per-attempt bound this package tells callers to use.
// Identity separates them: a real context expiry carries the sentinel VALUE,
// net/http's timeout only claims to match it.
//
// Two carriers keep the old errors.Is verdict deliberately:
//
//   - Cancellation. [context.Canceled] is tested with errors.Is because the one
//     stdlib type that matches it without being it (net.canceledError, "operation
//     was canceled") is produced ONLY by mapping a genuinely canceled context, so
//     the match is faithful and identity would lose it.
//   - A net-package error reporting a deadline. The net package maps EVERY
//     expired context onto one shared value ("i/o timeout") that likewise
//     matches the deadline without carrying it, so a *net.OpError or
//     *net.DNSError reporting a deadline cannot say whose deadline it was: the
//     caller's, or a net.Dialer.Timeout the transport installed. Unknowable
//     stays terminal — mark it with [AttemptTimeout] to opt a bound you own
//     back in. (Through an *http.Client this case does not arise for a caller
//     deadline: net/http prefers the request context's own error over the dial
//     error whenever that context is done, so the sentinel is present.)
//
// The final line stays on [errors.As] rather than [errors.AsType]: it asks one
// question about two types, and AsType cannot be an expression, so the rewrite
// would split that single boolean fact into two statements and an early return.
// Neither binding is read, so nothing is gained by paying for it.
func isCallerContextError(err error) bool {
	if errors.Is(err, context.Canceled) {
		return true
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if unwrapsTo(err, context.DeadlineExceeded) {
		return true
	}
	var opErr *net.OpError
	var dnsErr *net.DNSError
	return errors.As(err, &opErr) || errors.As(err, &dnsErr)
}

// unwrapsTo reports whether target appears in err's unwrap tree BY IDENTITY,
// consulting no Is method. It is the "is this actually that value" test
// [errors.Is] cannot express once any error in the chain answers Is for a
// value it does not hold (see isCallerContextError).
func unwrapsTo(err, target error) bool {
	for err != nil {
		if err == target { //nolint:errorlint // identity is the whole point: errors.Is would consult Is methods.
			return true
		}
		switch x := err.(type) {
		case *diagError:
			// A class of this package's own keeps its cause out of the
			// printable chain, so the identity walk reads the box.
			err = unbox(x.cause)
		case interface{ Unwrap() error }:
			err = x.Unwrap()
		case interface{ Unwrap() []error }:
			return slices.ContainsFunc(x.Unwrap(), func(e error) bool { return unwrapsTo(e, target) })
		default:
			return false
		}
	}
	return false
}

// --- Body helpers ---

// Drain reads and discards up to 64 KB of a response body to enable
// HTTP connection reuse. A failed drain forfeits only that reuse, and is
// reported as a bare Debug line on slog.Default(). The read error itself is
// deliberately NOT logged.
//
// Go 1.27 made HTTP/1 Response.Body drain itself on Close, which raises the
// question of whether this still earns its place. It does, on two measured
// grounds. The stdlib drain is HTTP/1 only — net/http/internal/http2 has no
// equivalent — so on an HTTP/2 response, which every transport this package
// builds negotiates (baseTransport sets ForceAttemptHTTP2), this is the only
// drain there is. And Drain takes an io.ReadCloser, not an *http.Response,
// so it also covers a body the stdlib never wraps. Where both apply they
// compose rather than collide: this drain runs first and, for a body inside the
// 64 KB budget, reaches EOF, which short-circuits the stdlib's drain entirely.
//
// The two limits differ deliberately and do not need reconciling. 64 KB is how
// much effort this function spends; net/http's own budget is 256 KiB with a
// 50 ms deadline, and it applies only when unread content remains AND
// resp.ContentLength <= 256 KiB. That gate is why an over-limit body refused by
// [ReadLimitedBody] reads nothing extra: a response declaring more than 256 KiB
// is excluded outright. Measured on go1.27.0 against go1.26.7, a declared 10 MB
// body read to a 1 MB cap pulls an identical 1,114,112 bytes on both. A CHUNKED
// over-limit body has ContentLength == -1, which passes the gate, so its worst
// case is the cap plus at most 256 KiB more. Either way the caller pays no
// latency for it: the drain runs on net/http's read-loop goroutine, and
// Close() measured 24-44 microseconds against a deliberately stalled chunked
// body that provably passes the gate.
//
// That omission is a CWE-532 fix, not an oversight. A body-read error's text is
// written by the FAR END: net/http renders a malformed chunked trailer as
//
//	malformed MIME header: missing colon: "<remote bytes>"
//
// and for a consumer whose request URL carries its credential in the PATH (a
// webhook token is the canonical shape) an edge that echoes the request URI
// puts that credential in those bytes. Logging it needs only the consumer to be
// running at Debug — the level an operator raises precisely while diagnosing
// failing deliveries. Three properties make the site uncloseable from anywhere
// else, which is why the value is dropped HERE rather than by the caller:
//
//   - Nobody can route it. Drain takes no logger (it is called from defer at
//     consumer call sites and from four sites inside this package, one of them
//     a RoundTripper that has no logger at all), and the retry doors'
//     [WithLogger] governs their own loop lines, not slog.Default().
//   - [LogSafeError] does not reduce it. That boundary is TYPE-based: it strips
//     the *url.Error envelope this package's own machinery adds. A body-read
//     error is not a *url.Error — a malformed trailer surfaces as
//     textproto.ProtocolError, whose entire value IS the message — so the
//     reduction returns it byte-identically.
//   - Redaction needs a secret to redact, and Drain is handed none.
//
// No diagnosis a caller can act on is lost. Drain runs only where the body is
// being thrown away, so the response's own outcome is already reported by the
// path that discarded it (CheckStatus's error, the retry lines,
// ReadLimitedBody's error); a drain error is never the only signal of a
// failure, and no caller can repair a drain. This is the same call the package
// makes in urlErrorCause, which substitutes a contentless stand-in rather than
// log the one field it holds.
func Drain(body io.ReadCloser) {
	if _, err := io.CopyN(io.Discard, body, drainLimit); err != nil && !errors.Is(err, io.EOF) {
		slog.Debug("failed to drain response body")
	}
}

// DrainClose reads remaining bytes (up to drainLimit) from rc before closing it.
// It inherits [Drain]'s logging contract: a failed drain logs a bare Debug line
// carrying no remote-authored text.
func DrainClose(rc io.ReadCloser) {
	Drain(rc)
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

// RedactTransportError reduces err as [LogSafeError] does, prefixes it, and
// redacts the secret from its message. Returns nil for nil input, and never
// nil for a non-nil one. When the message holds the secret, the result is a
// new error carrying only the redacted text, because every error in the chain
// still renders the secret: errors.Is, errors.As, [IsTransient] and [CauseOf]
// stop there, so classify err before you redact it. When the message does not
// hold the secret, the reduced and prefixed chain is returned whole.
// The replacement runs through RedactSecretString, whose doc comment carries the
// ordering and representation rules for composing redaction with a normalizing
// transform or a byte cap. An empty secret disables redaction: the (possibly
// prefixed) error is returned with its message untouched, since there is
// nothing to scan for.
func RedactTransportError(err error, prefix string, secret Secret) error {
	if err == nil {
		return nil
	}
	err = reduceURLErrors(err)
	var wrapped error
	if prefix == "" {
		wrapped = err
	} else {
		wrapped = fmt.Errorf("%s: %w", prefix, err)
	}
	if secret == "" {
		return wrapped
	}
	msg := wrapped.Error()
	if !strings.Contains(msg, string(secret)) {
		return wrapped
	}
	return errors.New(RedactSecretString(msg, secret))
}

// RedactSecret replaces occurrences of secret in err's message with "REDACTED",
// as RedactTransportError(err, "", Secret(secret)) does: a message that held
// the secret comes back as a new error with no chain, so classify err first.
// It funnels into RedactSecretString, whose doc comment carries the ordering and
// representation rules the caller owns.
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

// LogSafeError is RedactTransportError(err, "", ""), which httpclient applies
// before it logs: each *url.Error, which renders the raw request URL, becomes
// its cause. It keeps [Permanent], [MarkTransient], [AttemptTimeout], the retry
// steps, [ErrMaxElapsed] and each join branch (rejoined with errors.Join), and
// drops any other wrapper above a *url.Error: reduce before you wrap. An error
// quoting the remote end becomes a fixed class errors.Is and errors.As see
// through, a failed proxy tunnel its *[ProxyConnectError], and any other error,
// nil too, stays as is; a chain over eight *url.Error deep is "request failed".
func LogSafeError(err error) error {
	if err == nil {
		return nil
	}
	return reduceURLErrors(err)
}

// maxURLErrorDepth bounds reduceURLErrors: net/http builds one *url.Error per
// call, and more come only from a RoundTripper or CheckRedirect that returns
// its own; a *url.Error whose Err is itself never reaches a fixpoint.
const maxURLErrorDepth = 8

// reduceURLErrors is LogSafeError's reduction. A chain still holding a
// *url.Error after maxURLErrorDepth replacements reduces to errRequestFailed
// rather than render a URL, and text the remote end wrote renders as its class.
func reduceURLErrors(err error) error {
	reduced := reduceURL(err, maxURLErrorDepth)
	if reduced == errURLDepth {
		return errRequestFailed
	}
	_, classified := classify(reduced, chainClass)
	return classified
}

// errURLDepth is reduceURL's internal verdict that a *url.Error remained when
// the budget ran out; reduceURLErrors turns it into errRequestFailed, so it
// never leaves the package.
var errURLDepth = errors.New("url error depth exceeded")

// reduceURL rebuilds err with each *url.Error replaced by its cause, keeping
// this package's marks, the transport's stageError steps and elapsedError
// stop, and every branch of an Unwrap() []error (rejoined with errors.Join),
// and dropping any other wrapper above a *url.Error. budget counts the replacements left; the result
// is errURLDepth once a *url.Error remains when it runs out.
func reduceURL(err error, budget int) error {
	if _, has := errors.AsType[*url.Error](err); !has {
		return err
	}
	switch e := err.(type) {
	case *url.Error:
		if budget == 0 {
			return errURLDepth
		}
		return reduceURL(urlErrorCause(e), budget-1)
	case *permanentError:
		return rewrap(reduceURL(e.Err, budget), func(inner error) error { return &permanentError{Err: inner} })
	case *transientError:
		return rewrap(reduceURL(e.Err, budget), func(inner error) error { return &transientError{Err: inner} })
	case *attemptTimeoutError:
		return rewrap(reduceURL(e.Err, budget), func(inner error) error { return &attemptTimeoutError{Err: inner} })
	case *stageError:
		return rewrap(reduceURL(e.Unwrap(), budget), func(inner error) error { return newStageError(e.stage, inner) })
	case *elapsedError:
		return rewrap(reduceURL(e.cause(), budget), func(inner error) error { return newElapsedError(inner) })
	case interface{ Unwrap() []error }:
		branches := e.Unwrap()
		kept := make([]error, 0, len(branches))
		for _, b := range branches {
			r := reduceURL(b, budget)
			if r == errURLDepth {
				return errURLDepth
			}
			kept = append(kept, r)
		}
		// A join whose branches all reduce to nothing keeps the placeholder, so
		// no mark wraps nil and a non-nil error never reduces to nil.
		if joined := errors.Join(kept...); joined != nil {
			return joined
		}
		return errRequestFailed
	default:
		inner := errors.Unwrap(err)
		if inner == nil {
			// An As method surfaced the *url.Error with no chain to descend.
			return errRequestFailed
		}
		return reduceURL(inner, budget)
	}
}

// rewrap puts a reduced inner error back under its mark, passing errURLDepth
// through unmarked.
func rewrap(inner error, mark func(error) error) error {
	if inner == errURLDepth {
		return errURLDepth
	}
	return mark(inner)
}

// errRequestFailed is the placeholder for a reduction with nothing left to
// report: a *url.Error with no cause, one an As method surfaced with no chain,
// an Unwrap() []error whose branches rejoin to nothing, or a chain past
// maxURLErrorDepth. It is deliberately contentless: the one field such an
// error carries is the URL this package exists to keep out of logs.
var errRequestFailed = errors.New("request failed")

// urlErrorCause returns the cause a *url.Error reduces to: urlErr.Err through
// nameHangUp. A nil *url.Error or a nil Err reduces to errRequestFailed,
// because nil would report the failure as a success and the *url.Error itself
// renders the raw URL (CWE-532).
func urlErrorCause(urlErr *url.Error) error {
	if urlErr == nil || urlErr.Err == nil {
		return errRequestFailed
	}
	return transportCause(nameHangUp(urlErr.Err))
}

// diagError renders a fixed diagnostic class in place of an error whose own
// text carries an operand: text copied out of the request URL, a peer's
// reason phrase, a header field name, a certificate's names, a file path, or
// any other text a round trip built that no class names. The operand is kept
// out of every rendering, a wrapper's %v, a slog handler's encoding and a
// %#v of the diagnostic itself included, because the cause is boxed and not
// in the printable chain: errors.Is, errors.As and [CauseOf] reach it
// through Is and As instead.
type diagError struct {
	cause *valueBox[error]
	class string
}

func newDiag(class string, cause error) *diagError {
	return &diagError{cause: boxValue(cause), class: class}
}

func (e *diagError) Error() string { return e.class }

// Is forwards to the cause, so a sentinel that matched before the class
// replaced the rendering still matches.
func (e *diagError) Is(target error) bool { return errors.Is(unbox(e.cause), target) }

// As forwards to the cause, so a caller inspecting a typed error's fields
// deliberately still reaches it.
func (e *diagError) As(target any) bool { return errors.As(unbox(e.cause), target) }

// Timeout reports whether the cause timed out, which [url.Error.Timeout]
// asks of the error it holds without walking the chain.
func (e *diagError) Timeout() bool { return isTimeout(unbox(e.cause)) }

// transportCause classifies an error that entered this package from outside
// it: a round trip's answer, a response body's reader, a caller's retry
// callback. The renderings it keeps are the ones this package can vouch for;
// any other text is opaque, whatever type the error has, and the value
// behind an allowlisted rendering is this package's own, so no Format,
// LogValue, GoString or marshaler of a foreign type renders what its Error
// does not.
func transportCause(cause error) error {
	_, classified := classify(cause, foreignClass)
	return classified
}

// foreignClass names what an error from outside this package renders as, and
// "" for one to keep as it is: a *url.Error, which reduceURL descends first
// because rendering one renders the URL and a self-referencing one recurses
// until the stack ends, and this package's own fixed renderings.
func foreignClass(err error) string {
	if _, nested := errors.AsType[*url.Error](err); nested {
		return ""
	}
	if ownRendering(err) {
		return ""
	}
	if renderedFixed(err) {
		if vouchedRendering(err) {
			return ""
		}
		return err.Error()
	}
	if class := chainClass(err); class != "" {
		return class
	}
	return classTransport
}

// ownRendering reports whether cause renders one of this package's own error
// types, whose text is fixed at the site that builds it: a hop refusal's
// reason, a status, the body cap, a class already assigned, a call's step or
// the elapsed stop. A mark is not one of them, because it renders the error
// it carries; classify descends those instead of trusting them.
func ownRendering(cause error) bool {
	switch cause.(type) {
	case *RedirectRefusedError, *StatusError, *ResponseTooLargeError, *diagError,
		*stageError, *elapsedError:
		return true
	}
	return false
}

// classTransport is the opaque fallback transportCause renders over text no
// class names: a proxy's reason phrase for a refused CONNECT, a TLS parser's
// quote of a malformed name in a certificate, a [http.Client.CheckRedirect]
// refusal a caller wrote with the request's path in it.
const classTransport = "transport failure"

// fixedTransportTexts are the renderings a round trip produces that hold no
// operand, so transportCause keeps them rather than render the opaque class.
// Each is matched by its whole text, not by a link's identity: a wrapper that
// adds words to a sentinel renders those words too, and they are what this
// reduction cannot vouch for. The literals are net/http's own verdicts whose
// values are unexported (transport.go, errServerClosedIdle,
// errRequestCanceledConn and errTimeout; internal/common.go,
// ErrRequestCanceled).
var fixedTransportTexts = []string{
	io.EOF.Error(),
	io.ErrUnexpectedEOF.Error(),
	io.ErrClosedPipe.Error(),
	io.ErrNoProgress.Error(),
	http.ErrSchemeMismatch.Error(),
	http.ErrBodyReadAfterClose.Error(),
	errServerClosed.Error(),
	errRequestFailed.Error(),
	"http: server closed idle connection",
	"net/http: request canceled while waiting for connection",
	"net/http: timeout awaiting response headers",
	"net/http: request canceled",
	context.DeadlineExceeded.Error(),
	context.Canceled.Error(),
	// Client.Timeout adds its words to whatever the send returned
	// (client.go, Client.do and cancelTimerBody.Read), so a cause with an
	// operand in it renders that operand beside them: only the
	// combinations over a context's own error hold none.
	"context deadline exceeded (Client.Timeout exceeded while awaiting headers)",
	"context canceled (Client.Timeout exceeded while awaiting headers)",
	"context deadline exceeded (Client.Timeout or context cancellation while reading body)",
	"context canceled (Client.Timeout or context cancellation while reading body)",
}

// renderedFixed reports whether err renders exactly one of
// fixedTransportTexts.
func renderedFixed(err error) bool {
	return slices.Contains(fixedTransportTexts, err.Error())
}

// vouchedRendering reports whether err can render nothing beyond the words
// its Error returns, which makes an allowlisted text the whole of what it
// discloses: errors.New's and fmt.Errorf's results, whose state is that text
// and a nested pointer, and context's deadline value, which has no state at
// all. Any other type can disclose what Error does not, through a Format,
// GoString, LogValue or marshal method, or an exported field under %#v, so
// foreignClass gives its words a value of this package's own instead.
func vouchedRendering(err error) bool {
	if err == context.DeadlineExceeded { //nolint:errorlint // the value itself, not an error claiming to match it
		return true
	}
	t := reflect.TypeOf(err)
	return t == errorStringType || t == wrapErrorType
}

// wrapErrorType is the type fmt.Errorf returns when it wraps one error, whose
// own state is the message it rendered and the wrapped error.
var wrapErrorType = reflect.TypeOf(fmt.Errorf("%w", errRequestFailed))

// classify rebuilds err with every rendering that carries an operand
// replaced by its class, descending this package's marks, the call's steps
// and every join branch, so each is judged by what it renders. A failed proxy
// tunnel becomes its *ProxyConnectError. leaf names the class of an error
// that is none of those wrappers, or "" to keep that error and its identity.
// It reports whether anything changed rather than leaving the caller to
// compare two errors, because == on two values of one uncomparable type
// (go/scanner.ErrorList is a slice) panics.
func classify(err error, leaf func(error) string) (changed bool, classified error) {
	if err == nil {
		return false, nil
	}
	switch e := err.(type) {
	case *permanentError:
		return remark(err, e.Err, leaf, func(inner error) error { return &permanentError{Err: inner} })
	case *transientError:
		return remark(err, e.Err, leaf, func(inner error) error { return &transientError{Err: inner} })
	case *attemptTimeoutError:
		return remark(err, e.Err, leaf, func(inner error) error { return &attemptTimeoutError{Err: inner} })
	case *stageError:
		return remark(err, e.Unwrap(), leaf, func(inner error) error { return newStageError(e.stage, inner) })
	case *elapsedError:
		return remark(err, e.cause(), leaf, func(inner error) error { return newElapsedError(inner) })
	case interface{ Unwrap() []error }:
		return classifyBranches(err, e.Unwrap(), leaf)
	}
	if pce, ok := proxyConnectLeaf(err); ok {
		_, typed := err.(*ProxyConnectError)
		return !typed, pce
	}
	if class := leaf(err); class != "" {
		return true, newDiag(class, err)
	}
	return false, err
}

// proxyConnectLeaf is [ProxyConnectErrorOf] for an err holding no
// *url.Error, which reduceURL descends first: a *url.Error can be its own
// cause, and errors.As never returns on that chain.
func proxyConnectLeaf(err error) (*ProxyConnectError, bool) {
	if _, nested := errors.AsType[*url.Error](err); nested {
		return nil, false
	}
	return ProxyConnectErrorOf(err)
}

// remark rebuilds err's wrapper over a classified inner error, and returns
// err untouched when the inner one needed no class.
func remark(err, inner error, leaf func(error) string, mark func(error) error) (bool, error) {
	changed, classified := classify(inner, leaf)
	if !changed {
		return false, err
	}
	return true, mark(classified)
}

// classifyBranches classifies each branch of a join on its own, since a
// branch a fixed step hides renders nothing while its sibling renders in
// full. An untouched join is returned whole.
func classifyBranches(err error, branches []error, leaf func(error) string) (bool, error) {
	kept := make([]error, 0, len(branches))
	changed := false
	for _, b := range branches {
		if b == nil {
			continue
		}
		branchChanged, classified := classify(b, leaf)
		changed = changed || branchChanged
		kept = append(kept, classified)
	}
	if !changed {
		return false, err
	}
	if joined := errors.Join(kept...); joined != nil {
		return true, joined
	}
	return false, err
}

// chainClass names the class of the first error in err's tree whose own
// rendering reaches err's rendering. A link a wrapper hides, such as the
// cause under a retry step, renders nothing and is skipped rather than
// ending the walk. err is rendered only once a link has a class, so a
// reduction that classifies nothing costs no allocation.
func chainClass(err error) string {
	rendered := ""
	return descendantClass(err, err, &rendered, maxChainDepth)
}

// maxChainDepth bounds descendantClass, so an error whose Unwrap returns
// itself cannot run the stack out.
const maxChainDepth = 32

// descendantClass names the class of link, or of its first descendant
// through EITHER unwrap signature whose rendering appears in root's: a join
// renders every branch through the wrapper above it, so a walk that followed
// Unwrap() error alone stopped at the join and missed them.
func descendantClass(root, link error, rendered *string, budget int) string {
	if link == nil || budget == 0 {
		return ""
	}
	if class := operandClass(link); class != "" {
		if *rendered == "" {
			*rendered = root.Error()
		}
		if strings.Contains(*rendered, link.Error()) {
			return class
		}
	}
	switch u := link.(type) {
	case interface{ Unwrap() error }:
		return descendantClass(root, u.Unwrap(), rendered, budget-1)
	case interface{ Unwrap() []error }:
		for _, branch := range u.Unwrap() {
			if class := descendantClass(root, branch, rendered, budget-1); class != "" {
				return class
			}
		}
	}
	return ""
}

// errorStringType is the type of errors.New's result, which fmt.Errorf also
// returns when it wraps nothing, so the words it rendered are all that names
// it.
var errorStringType = reflect.TypeOf(errors.New(""))

// operandClass names the class of err itself when its rendering carries an
// operand: bytes the remote end wrote, text copied out of the request URL, a
// header field name a caller set, or a file path a reader reported. The
// net/http errors are plain text or unexported types (client.go, Client.do;
// transport.go, Transport.roundTrip; response.go, ReadResponse; transfer.go),
// so their own words are what names them.
func operandClass(err error) string {
	if class := stdlibOperandClass(err); class != "" {
		return class
	}
	if copiedTimeout(err) {
		return classTimeout
	}
	t := reflect.TypeOf(err)
	if t == errorStringType {
		return plainOperandClass(err.Error())
	}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch {
	case t.PkgPath() == "net/http" && t.Name() == "unsupportedTEError":
		return "unsupported transfer encoding"
	case t.PkgPath() == http2Pkg && t.Name() == "GoAwayError":
		return "http2: server sent GOAWAY and closed the connection"
	case t.PkgPath() == http2Pkg && t.Name() == "StreamError":
		// StreamError renders Cause, which carries a malformed header
		// field's name, and Unwrap does not expose it (errors.go,
		// StreamError).
		return "http2: stream error"
	case t.PkgPath() == http2Pkg && slices.Contains(http2HeaderErrors, t.Name()):
		return "http2: malformed response header"
	}
	return ""
}

// stdlibOperandClass names the class of an exported standard-library error
// type whose rendering carries an operand, and is empty otherwise.
func stdlibOperandClass(err error) string {
	switch err.(type) {
	case textproto.ProtocolError:
		return "malformed response header"
	case url.EscapeError, url.InvalidHostError:
		// Both quote the fragment of the request URL they refused
		// (net/url, url.go).
		return classBadRequestURL
	case x509.HostnameError:
		return "tls: certificate is not valid for the host"
	case x509.UnknownAuthorityError:
		return "tls: certificate signed by unknown authority"
	case x509.CertificateInvalidError:
		return "tls: certificate is not valid"
	case *fs.PathError:
		// A body reader or a retried callback reports the path it was
		// reading (io/fs, PathError).
		return "file operation failed"
	}
	return ""
}

// copiedTimeout reports whether err is a [net.Error] timeout that unwraps to
// nothing and renders none of fixedTransportTexts. net/http's timeout error is
// one: when Client.Timeout fires before a body read's own error comes back, it
// copies that error's text, a peer's malformed trailer line included, and
// hides the error. Its type is unexported, so its behaviour names it. None of
// this package's own types is a net.Error.
func copiedTimeout(err error) bool {
	switch err.(type) {
	case interface{ Unwrap() error }, interface{ Unwrap() []error }:
		return false
	}
	netErr, ok := err.(net.Error)
	return ok && netErr.Timeout() && !renderedFixed(err)
}

const classTimeout = "request timed out"

// classBadRequestURL is the class of a refusal that quotes the request URL
// back: net/url's escape and host errors, and net/http's parse text.
const classBadRequestURL = "bad request url"

// plainOperandClass names the class of the plain-text errors net/http, net/url
// and crypto/tls build with an operand in them, by the words they write before
// it.
func plainOperandClass(msg string) string {
	switch {
	case strings.HasPrefix(msg, "failed to parse Location header "):
		return "bad redirect location"
	case strings.HasPrefix(msg, "unsupported protocol scheme "):
		return "unsupported protocol scheme"
	case strings.HasPrefix(msg, "parse "),
		strings.HasPrefix(msg, "net/url: "),
		strings.HasPrefix(msg, "net/http: invalid method "):
		return classBadRequestURL
	case strings.HasPrefix(msg, "net/http: invalid header "),
		strings.HasPrefix(msg, "net/http: invalid trailer "):
		return "bad outgoing header"
	case strings.HasPrefix(msg, "tls: failed to parse certificate from server: "):
		return "tls: certificate is not parseable"
	case strings.HasPrefix(msg, "malformed HTTP "),
		strings.HasPrefix(msg, "bad Content-Length "),
		strings.HasPrefix(msg, "invalid empty Content-Length "),
		strings.HasPrefix(msg, "bad trailer key "),
		strings.HasPrefix(msg, "http: message cannot contain multiple Content-Length headers"):
		return "malformed HTTP response"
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
