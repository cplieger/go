package toast

import (
	"errors"
	"strconv"
	"time"
)

// The errors toast's calls return. The library returns these and never an
// HTTP status; a refused field is an errcode.Field inside an
// errcode.FieldErrors instead.
var (
	// ErrConfig is New's and OnChange's refusal of a configuration.
	ErrConfig = errors.New("toast: invalid config")
	// ErrStarting answers before Ready, while the key is not open, and for a
	// rebind more than 10 s behind the security-log reader. When a failed
	// read, or a failed reopen of the key pair, caused it, it wraps that
	// error.
	ErrStarting = errors.New("toast: not ready")
	// ErrNotFound answers a row that is not the caller's, was pruned, is not
	// readable now, or belongs to an ended grant, without saying which.
	ErrNotFound = errors.New("toast: not found")
	// ErrStale answers SavePreferences against another revision.
	ErrStale = errors.New("toast: stale revision")
	// ErrKindLocked wraps a SavePreferences refusal whose
	// errcode.FieldErrors holds a kind_locked field on custom[<kind>] for
	// each locked kind the document turns off.
	ErrKindLocked = errors.New("toast: kind is locked")
	// ErrLimit answers an account's 21st subscription.
	ErrLimit = errors.New("toast: subscription limit")
	// ErrPushHost answers an endpoint whose host is off the push-host list.
	ErrPushHost = errors.New("toast: push host not listed")
	// ErrProofShape answers an installation proof that is not in its shape;
	// it never carries the value.
	ErrProofShape = errors.New("toast: malformed installation proof")
	// ErrBound is a Store's PutToast refusal of a new unlocked row for a
	// receiver at its bound.
	ErrBound = errors.New("toast: receiver at its bound")
	// ErrNoToast is a Store's PutPush refusal of an id with no row.
	ErrNoToast = errors.New("toast: no toast row")
)

// RateLimitError is a presence or subscribe refusal with its wait.
type RateLimitError struct{ RetryAfter time.Duration }

// Error names the refusal and its wait in whole seconds.
func (e *RateLimitError) Error() string {
	return "toast: rate limited; retry after " + strconv.FormatInt(int64(e.RetryAfter.Round(time.Second)/time.Second), 10) + " s"
}
