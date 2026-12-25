package httpclient

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/go/outbound/internal/proxyrule"
)

// Transient is an error that says itself whether another try may help.
// [IsTransient] asks the outermost one.
type Transient interface {
	error
	IsTransient() bool
}

// RetryAfterHint is an error that says how long to wait before another try. The
// retry loop waits that long, at most [RetryAfterCap], in place of its own delay.
type RetryAfterHint interface {
	error
	RetryAfterHint() time.Duration
}

// What a *[StatusError] matches with errors.Is.
var (
	ErrUnauthorized = errors.New("unauthorized") // a 401
	ErrForbidden    = errors.New("forbidden")    // a 403
	ErrRateLimited  = errors.New("rate limited") // a 429
)

// StatusError is an answer with a status other than 2xx.
type StatusError struct {
	retryAfter time.Duration
	Code       int
}

// NewStatusError returns the error for a status and the wait its answer asked
// for, 0 for none.
func NewStatusError(code int, retryAfter time.Duration) *StatusError {
	return &StatusError{Code: code, retryAfter: retryAfter}
}

func (e *StatusError) Error() string {
	return strings.TrimSpace("HTTP " + strconv.Itoa(e.Code) + " " + http.StatusText(e.Code)) // Go's words, not the server's
}

// RetryAfter returns the wait the server asked for, as it stands, 0 for none.
// The server chose it: put a limit on it before you wait.
func (e *StatusError) RetryAfter() time.Duration { return e.retryAfter }

// RetryAfterHint is RetryAfter, at most [RetryAfterCap].
func (e *StatusError) RetryAfterHint() time.Duration { return min(e.retryAfter, RetryAfterCap) }

// Is matches [ErrUnauthorized], [ErrForbidden] and [ErrRateLimited] by the code.
func (e *StatusError) Is(target error) bool {
	switch target {
	case ErrUnauthorized:
		return e.Code == http.StatusUnauthorized
	case ErrForbidden:
		return e.Code == http.StatusForbidden
	case ErrRateLimited:
		return e.Code == http.StatusTooManyRequests
	}
	return false
}

// IsTransient is [IsRetryableStatus] of the code, but false for a 429: whether to
// wait for a rate limit is the app's choice.
func (e *StatusError) IsTransient() bool {
	return e.Code != http.StatusTooManyRequests && IsRetryableStatus(e.Code)
}

// IsRetryableStatus reports a status that another try may change: 408, 429 and
// the 5xx codes, less 501, 505, 506, 508, 510 and 511, which name a fault in the
// request or in the server's set-up.
func IsRetryableStatus(code int) bool {
	return code == http.StatusRequestTimeout || code == http.StatusTooManyRequests || proxyrule.RetryableStatus(code)
}

// CheckStatus returns nil for a 2xx and a *[StatusError] for every other status.
// A redirect that was not followed is one of those: the request was not done.
func CheckStatus(resp *http.Response) error {
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	return NewStatusError(resp.StatusCode, ParseRetryAfterResponse(resp))
}

// ResponseTooLargeError is a body over its limit. No part of it is returned: a
// cut body looks like a whole one.
type ResponseTooLargeError struct{ limit int64 }

// NewResponseTooLargeError returns the error for a body over limit.
func NewResponseTooLargeError(limit int64) *ResponseTooLargeError {
	return &ResponseTooLargeError{limit: limit}
}

func (*ResponseTooLargeError) Error() string { return tooLarge }

const tooLarge = "response body exceeds its limit"

// Limit returns the limit the body went over.
func (e *ResponseTooLargeError) Limit() int64 { return e.limit }

type permanentError struct{ error }

func (e *permanentError) Unwrap() error { return e.error }

// Permanent marks err as not worth another try, whatever else it holds. It
// returns nil for nil.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return &permanentError{err}
}

// IsPermanent reports whether err holds the mark of [Permanent].
func IsPermanent(err error) bool { return has[*permanentError](err) }

type transientError struct{ error }

func (e *transientError) Unwrap() error   { return e.error }
func (*transientError) IsTransient() bool { return true }

// MarkTransient marks err as worth another try, for a failure only the app
// recognizes, such as a server's error inside a 200. It does not reach over
// [Permanent], a status or a proxy that refuses, or the end of the caller's
// context. It returns nil for nil.
func MarkTransient(err error) error {
	if err == nil {
		return nil
	}
	return &transientError{err}
}

type attemptTimeoutError struct{ error }

func (e *attemptTimeoutError) Error() string   { return "attempt timeout: " + e.error.Error() }
func (e *attemptTimeoutError) Unwrap() error   { return e.error }
func (*attemptTimeoutError) Timeout() bool     { return true }
func (*attemptTimeoutError) IsTransient() bool { return true }

// AttemptTimeout marks err as the end of a bound over one attempt, so that it is
// repeated: context.DeadlineExceeded by itself reads as the end of the caller's
// budget. [WithAttemptTimeout] marks by itself. It returns nil for nil.
func AttemptTimeout(err error) error {
	if err == nil {
		return nil
	}
	return &attemptTimeoutError{err}
}

// IsAttemptTimeout reports whether err holds the mark of [AttemptTimeout].
func IsAttemptTimeout(err error) bool { return has[*attemptTimeoutError](err) }

// settingError is a refused setting of the app: a proxy URL or a CA file. Its
// text names the setting and a fixed reason, never the value, which can hold a
// password or a path.
type settingError struct {
	cause error
	text  string
}

func (e *settingError) Error() string { return e.text }
func (e *settingError) Unwrap() error { return e.cause }
