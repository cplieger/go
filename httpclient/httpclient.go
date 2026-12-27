package httpclient

import (
	"cmp"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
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
	"unicode/utf16"
	"unicode/utf8"

	"github.com/cplieger/go/proxyrule"
	"github.com/cplieger/go/urlform"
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
// nested pointer as one, and encoding/json skips an unexported field. The value
// stands behind two, since fmt follows one for %s on a copy. An accessor is the
// one way to read it.
type valueBox[T any] struct{ v *T }

func boxValue[T any](v T) *valueBox[T] { return &valueBox[T]{v: &v} }

// unbox reads b's value, the zero value for a nil box, so an error a caller
// built as a literal still answers its accessors.
func unbox[T any](b *valueBox[T]) T {
	if b == nil {
		var zero T
		return zero
	}
	return *b.v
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

// Error renders the code, and a nil receiver "httpclient: HTTP status error".
func (e *StatusError) Error() string {
	if e == nil {
		return "httpclient: HTTP status error"
	}
	return "HTTP " + strconv.Itoa(e.Code)
}

// RetryAfter returns the response's Retry-After, raw and uncapped, zero when
// absent or malformed and on a nil receiver. The server controls it (CWE-400):
// bound it before sleeping on it, as Do's rate-limit options do. It is a
// method because a field would put a peer-chosen number in a JSON log record
// of the error.
func (e *StatusError) RetryAfter() time.Duration {
	if e == nil {
		return 0
	}
	return unbox(e.retryAfter)
}

// RequestOrigin returns the scheme and host of the URL [GetBytes] was given,
// as [RedirectRefusedError].Origin is spelled, "[url withheld]" for one that
// may hide a password in what reads as its path, and empty for a [CheckStatus]
// answer, an error built by [NewStatusError] or a nil receiver. It is a
// method because a field would put the caller's own host in a JSON log
// record of the error.
func (e *StatusError) RequestOrigin() string {
	if e == nil {
		return ""
	}
	return unbox(e.origin)
}

// Is matches the sentinel for e's Code, and a nil receiver none.
func (e *StatusError) Is(target error) bool {
	if e == nil {
		return false
	}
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
// less 429, which only a rate-limit option retries. A nil receiver is false.
func (e *StatusError) IsTransient() bool {
	return e != nil && e.Code != http.StatusTooManyRequests && IsRetryableStatus(e.Code)
}

// newStatusError builds the *StatusError for resp, a non-2xx response to a
// request for reqURL, whose origin the error keeps for an explicit read.
func newStatusError(resp *http.Response, reqURL string) *StatusError {
	return statusErrorFor(resp.StatusCode, ParseRetryAfterResponse(resp), reqURL)
}

// statusErrorFor builds the *StatusError for a response with status code and
// the raw Retry-After retryAfter its door parsed once, to a request for
// reqURL.
func statusErrorFor(code int, retryAfter time.Duration, reqURL string) *StatusError {
	se := NewStatusError(code, retryAfter)
	if reqURL != "" {
		se.origin = boxValue(urlform.LogOrigin(reqURL))
	}
	return se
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

// Limit returns the cap that was exceeded, 0 on a nil receiver. It is a
// method because a field would put the caller's configured limit in a JSON
// log record of the error.
func (e *ResponseTooLargeError) Limit() int64 {
	if e == nil {
		return 0
	}
	return unbox(e.limit)
}

// --- Permanent marking ---

// permanentError wraps an error to declare it never retryable. It is
// unexported, like the transient and attempt-timeout marks, because the mark
// is read through [IsPermanent] and [IsTransient] rather than by type; errors.Is
// and errors.As still reach the wrapped error through Unwrap.
type permanentError struct {
	Err error
	src *source // the place a view rebuilt it for
}

func (e *permanentError) Error() string    { return e.Err.Error() }
func (e *permanentError) placeOf() *source { return e.src }
func (e *permanentError) Unwrap() error    { return e.Err }
func (e *permanentError) Timeout() bool    { return isTimeout(e.Err) }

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
func IsPermanent(err error) bool { return factsOf(err).found&foundPermanent != 0 }

// --- Transient marking ---

// transientError wraps an error to declare it retryable. It is unexported
// because the mark is read through the [Transient] interface (and so through
// [IsTransient]) rather than by type: a consumer asking "is this retryable"
// must get the same answer for a marked error and for its own Transient
// implementation.
type transientError struct {
	Err error
	src *source // the place a view rebuilt it for
}

var _ Transient = (*transientError)(nil)

func (e *transientError) Error() string    { return e.Err.Error() }
func (e *transientError) placeOf() *source { return e.src }
func (e *transientError) Unwrap() error    { return e.Err }
func (e *transientError) Timeout() bool    { return isTimeout(e.Err) }

// IsTransient implements Transient: the caller marked this error retryable.
func (*transientError) IsTransient() bool { return true }

// MarkTransient wraps err so [IsTransient] reports true, overriding a
// non-transient verdict already on it, for a failure your operation knows
// self-heals where the status rule cannot see it (a server fault inside a 200
// envelope). [Permanent], a *[StatusError] whose code [IsRetryableStatus]
// rejects or a 429, a caller context error and a proxy's CONNECT refusal
// still win; for a per-attempt deadline use [AttemptTimeout].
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
type attemptTimeoutError struct {
	Err error
	src *source // the place a view rebuilt it for, or a door's read it marks
}

func (e *attemptTimeoutError) Error() string { return "attempt timeout: " + e.Err.Error() }

func (e *attemptTimeoutError) Unwrap() error { return e.Err }

func (e *attemptTimeoutError) placeOf() *source { return e.src }

// Timeout reports true: the mark declares that the attempt's bound expired,
// whatever the error under it says.
func (*attemptTimeoutError) Timeout() bool { return true }

// IsTransient implements Transient: a bound that governed a single attempt
// expired, which is a retryable failure by construction.
func (*attemptTimeoutError) IsTransient() bool { return true }

// AttemptTimeout wraps err to declare that the timeout it reports bounded ONE
// attempt rather than the caller's total budget, so the retry doors retry it:
// [IsTransient] reports true for it after [Permanent], a *[StatusError] that
// refuses the retry and a proxy's refusal, ahead of the caller-context rule,
// and [CauseOf] reads CauseTimeout where no earlier cause names it. Mark only
// a bound you installed over one attempt; [WithAttemptTimeout] does it for
// you, and docs/timeouts.md says when. Returns nil for nil input. It is the
// mirror of [Permanent], which forces the opposite verdict.
func AttemptTimeout(err error) error {
	if err == nil {
		return nil
	}
	return &attemptTimeoutError{Err: err}
}

// IsAttemptTimeout reports whether err (or any wrapped error) was marked by
// [AttemptTimeout] as a per-attempt timeout.
func IsAttemptTimeout(err error) bool { return factsOf(err).found&foundAttempt != 0 }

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

// drainTime caps the wait for a body nobody needs. A connection whose server does
// not send the rest of an error's text in that time is not worth keeping.
const drainTime = time.Second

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
// 408, 429 and the 5xx codes [proxyrule.RetryableConnectStatus] accepts (500 to
// 599 less the codes whose answer repeats), false for every other status. A
// code of 600 or more is a server error ([ErrServerError]) but not a valid
// status, so it is not retried. [GetBytes] and the [RetryRoundTripper]'s
// default policy call it on each response, and [StatusError.IsTransient]
// reports it less 429.
func IsRetryableStatus(code int) bool {
	if code == http.StatusRequestTimeout || code == http.StatusTooManyRequests {
		return true
	}
	return proxyrule.RetryableConnectStatus(code)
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

// SleepCtx sleeps for d, or less when ctx ends first, and returns ctx.Err():
// a context that has ended by then is reported, even one that ended before
// the call or as the timer fired. A d of zero or less is not slept.
func SleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	// select picks at random between ready cases, so the answer is read after.
	select {
	case <-ctx.Done():
		t.Stop()
	case <-t.C:
	}
	return ctx.Err()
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

// IsTransient reports whether err is worth another attempt, by rules read over
// its whole tree in any join order, the first that applies deciding: never for
// a [Permanent] mark, a *[StatusError] [IsRetryableStatus] rejects, a 429 or a
// proxy's refusal anywhere; never for a [Transient] whose verdict is false,
// the outermost on a path, beside anything else; always for an
// [AttemptTimeout] mark; never for the caller's ended context; always for a
// proxy failing on its side; else a true verdict; else true when [CauseOf] is
// DNS, refused, reset or timeout. A tree too large to read whole, or one that
// holds a cycle, is never retried.
func IsTransient(err error) bool { return factsOf(err).transient() }

// --- Body helpers ---

// Drain reads and discards up to 64 KB of a response body so its connection
// can be reused, on HTTP/2 too, where net/http does not drain on Close. A
// failed drain forfeits only that reuse: it logs one bare Debug line on
// slog.Default(), or on [GetBytes]'s [WithLogger] for the bodies it drains,
// and never the read error, whose text the far end writes
// (docs/security-model.md, "Why drain errors are not logged").
//
// It waits for a second at most and then closes body, on HTTP/1.1 its connection
// with it. So body's Close has to end a Read that waits, as net/http's does.
func Drain(body io.ReadCloser) { drain(body, slog.Default()) }

// drain reports whether it closed body because its time was over.
func drain(body io.ReadCloser, log *slog.Logger) (closed bool) {
	timer := time.AfterFunc(drainTime, func() { _ = body.Close() })
	if _, err := io.CopyN(io.Discard, body, drainLimit); err != nil && !errors.Is(err, io.EOF) {
		log.Debug("failed to drain response body")
	}
	return !timer.Stop()
}

// DrainClose reads remaining bytes (up to drainLimit) from rc before closing it.
// [Drain]'s time limit holds, and so does its logging contract: a failed drain logs a
// bare Debug line carrying no remote-authored text.
func DrainClose(rc io.ReadCloser) { drainClose(rc, slog.Default()) }

func drainClose(rc io.ReadCloser, log *slog.Logger) {
	if !drain(rc, log) {
		rc.Close()
	}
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
// may rewrite req, and a refusal then is the same [*RedirectRefusedError] the
// first check gives. A next that changes the URL or the Host of the original
// request (via[0]) gets [RedirectOtherOrigin]. A first-check refusal skips
// next, and next's own error is returned as it is, but proves nothing to
// [Unsent], since a server has answered by then. Referer is deleted before
// next and after it. It grants no target. A nil next means no hook; the last
// call wins.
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
// A hop that would send another Host than the original request is refused too,
// as under [WithSameHost].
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
	// WithSameHost or WithSameOrigin, the original request's host or origin, or
	// the hop would send another Host there, or a hook changed the original
	// request.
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
// Origin, and a nil receiver empty.
func (e *RedirectRefusedError) ResolvedOrigin() string {
	if e == nil {
		return ""
	}
	if e.resolved == nil {
		return e.Origin
	}
	return unbox(e.resolved)
}

// Error renders the refusal from Reason alone, and a nil receiver
// "httpclient: redirect refused".
func (e *RedirectRefusedError) Error() string {
	if e == nil {
		return "httpclient: redirect refused"
	}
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
// judges the hop, runs next and judges again. The start is read before next
// runs, and next may not change it: the hop after this one reads it anew.
func (rp *resolvedRedirect) check(req *http.Request, via []*http.Request) error {
	start := startOf(via)
	if err := rp.judge(req, via, start); err != nil {
		return err
	}
	dropReferer(req)
	if rp.next == nil {
		return nil
	}
	err := rp.next(req, via)
	dropReferer(req)
	if err != nil {
		return afterSends(err, true)
	}
	if startOf(via) != start {
		return refuseHop(req, RedirectOtherOrigin)
	}
	return rp.judge(req, via, start)
}

// redirectStart is the original request's URL and Host field, zero for a hop
// with no original request.
type redirectStart struct {
	host string
	url  url.URL
}

func startOf(via []*http.Request) redirectStart {
	if len(via) == 0 || via[0].URL == nil {
		return redirectStart{}
	}
	return redirectStart{url: *via[0].URL, host: via[0].Host}
}

// destination is the origin a request goes to, and the one its Host header names
// there: the Host field where it is set, else the URL's. One address can serve
// several names.
type destination struct{ to, named originKey }

// destinationOf answers false with the first half set where only the Host
// cannot be read.
func destinationOf(u *url.URL, host string) (destination, bool) {
	to, ok := originKeyOf(u)
	if !ok {
		return destination{}, false
	}
	named, ok := originKeyOf(&url.URL{Scheme: u.Scheme, Host: cmp.Or(host, u.Host)})
	return destination{to: to, named: named}, ok
}

// judge caps hops, refuses a scheme WithSchemes did not list, refuses a
// target that is neither allowlisted nor (with sameHost or sameOrigin) the
// original request's host or origin, refuses a scheme downgrade, and (with
// preserveMethod) refuses a method-changing hop.
func (rp *resolvedRedirect) judge(req *http.Request, via []*http.Request, start redirectStart) error {
	// net/http calls CheckRedirect with every request sent so far in via, so
	// len(via) is the number of the hop being judged.
	if len(via) > rp.maxHops {
		return refuseHop(req, RedirectTooMany)
	}
	if rp.schemes != nil && (req.URL == nil || !slices.Contains(rp.schemes, asciiLower(req.URL.Scheme))) {
		return refuseHop(req, RedirectScheme)
	}
	if !rp.targetAllowed(req, start) {
		return refuseHop(req, RedirectOtherOrigin)
	}
	// Every hop so far counts: http -> https -> http is a downgrade too.
	if slices.ContainsFunc(via, func(sent *http.Request) bool {
		return sent.URL != nil && isSchemeDowngrade(sent.URL.Scheme, req.URL.Scheme)
	}) {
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

// targetAllowed reports whether req goes to an allowed redirect target: under
// sameOrigin the start decides a hop to its host; otherwise an exact or suffix
// allowlist match, or (with sameHost) the start's own host. What the start
// allows, it allows under the name it asked for.
func (rp *resolvedRedirect) targetAllowed(req *http.Request, start redirectStart) bool {
	hop, ok := destinationOf(req.URL, req.Host)
	if !ok || req.URL.Opaque != "" { // net/http sends Opaque in place of the host and path
		return false
	}
	from, known := destinationOf(&start.url, start.host)
	onStartHost := hop.to.host == from.to.host
	if rp.sameOrigin && onStartHost {
		return known && hop == from
	}
	if redirectAllowed(hop.to.host, rp.allowedHosts, rp.suffixes) {
		return true
	}
	return rp.sameHost && known && onStartHost && hop.named.host == from.named.host
}

// dropReferer deletes Referer from req, a hop net/http is about to send, in
// every spelling a hook can write into the map. net/http set it before
// CheckRedirect ran (net/http/client.go, Client.do).
func dropReferer(req *http.Request) {
	maps.DeleteFunc(req.Header, func(name string, _ []string) bool { return strings.EqualFold(name, "Referer") })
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
	reduced := LogSafeError(err)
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

// RedactSecretString replaces every occurrence of secret in s with "REDACTED",
// each of its characters as it is, as JSON escapes it or as a URL encodes it, and
// returns the result. It is the string-level building block behind RedactSecret
// and RedactTransportError, exposed for callers that must redact a secret from a
// plain string — a captured HTTP response body destined for an error field or a
// log line — rather than from an error value. An empty secret is a no-op (s is
// returned unchanged), matching the error-shaped variants.
//
// The match is byte-exact otherwise, which puts three obligations on the
// caller:
//
//  1. Pass the secret decoded. A haystack in another representation, such as
//     base64 or HTML, is not matched, and the mismatch is silent: nothing is
//     replaced and no error is reported.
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
	if !strings.ContainsAny(s, `\%+`) {
		return strings.ReplaceAll(s, string(secret), "REDACTED")
	}
	var out strings.Builder
	copied := 0
	for i := 0; i < len(s); {
		n := 0
		if s[i] == secret[0] || strings.IndexByte(`\%+`, s[i]) >= 0 {
			n = spelledLen(s[i:], string(secret))
		}
		if n == 0 {
			i++
			continue
		}
		out.WriteString(s[copied:i])
		out.WriteString("REDACTED")
		i += n
		copied = i
	}
	out.WriteString(s[copied:])
	return out.String()
}

// spelledLen is the length of the longest start of s that spells secret, each
// character in any of its forms, since writers differ in what they escape. It is
// 0 for none. ends holds every place the characters so far can end at: a
// backslash stands for itself or begins an escape.
func spelledLen(s, secret string) int {
	ends := []int{0}
	for secret != "" {
		_, size := utf8.DecodeRuneInString(secret)
		var next []int
		for _, end := range ends {
			for _, n := range charLens(s[end:], secret[:size]) {
				if n > 0 && !slices.Contains(next, end+n) {
					next = append(next, end+n)
				}
			}
		}
		if len(next) == 0 {
			return 0
		}
		ends, secret = next, secret[size:]
	}
	return slices.Max(ends)
}

// shortEscapes are JSON's two-character escapes and a query's plus for a space.
var shortEscapes = map[string]string{
	`"`: `\"`, `\`: `\\`, "/": `\/`, "\b": `\b`, "\f": `\f`, "\n": `\n`, "\r": `\r`, "\t": `\t`, " ": "+",
}

// charLens are the lengths of the forms of char that s begins with, 0 for a form
// it does not begin with: as it is, short, in JSON's \u escapes, percent-encoded.
func charLens(s, char string) (lens [4]int) {
	if strings.HasPrefix(s, char) {
		lens[0] = len(char)
	}
	if short := shortEscapes[char]; short != "" && strings.HasPrefix(s, short) {
		lens[1] = len(short)
	}
	r, _ := utf8.DecodeRuneInString(char)
	lens[2] = hexLen(s, `\u`, 4, utf16.AppendRune(nil, r))
	lens[3] = hexLen(s, "%", 2, []byte(char))
	return lens
}

// hexLen is the length of units at the start of s, each as lead and its hex
// digits, 0 where s does not begin with them.
func hexLen[T byte | uint16](s, lead string, digits int, units []T) int {
	n := 0
	for _, unit := range units {
		text, ok := strings.CutPrefix(s[n:], lead)
		if !ok || len(text) < digits {
			return 0
		}
		if v, err := strconv.ParseUint(text[:digits], 16, 16); err != nil || v != uint64(unit) {
			return 0
		}
		n += len(lead) + digits
	}
	return n
}

// projectBudget bounds one reduction: the places it renders, a nil slot of a
// join, a stripped *url.Error and each occurrence of a shared value included.
// A deep chain or a wide join ends in one classTransport stand-in where the
// budget runs out.
const projectBudget = 32

// errRequestFailed is the placeholder for a reduction with nothing left to
// report: a *url.Error or a mark with no cause, or one of this package's
// errors as a nil pointer. It is deliberately contentless.
var errRequestFailed = errors.New("request failed")

// errNoCause is the cause of a network copy whose original had none, so the
// copy renders; a read of the copy takes it for no cause.
var errNoCause = errors.New("request failed")

// classTransport is the class of an error whose type names none and that
// has no cause to report.
const classTransport = "transport failure"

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
	ErrUnknownCause, ErrNoCertsInPEM, errRequestFailed, errServerClosed, errNoCause,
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

// labelOf names, by its type alone, the class of an error whose own
// rendering carries an operand.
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
