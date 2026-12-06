package callgate

import (
	"errors"
	"time"

	"github.com/cplieger/go/errcode"
)

// The codes a RefusedError carries.
const (
	CodeHeld               errcode.Code = "upstream_held"
	CodeCooling            errcode.Code = "upstream_cooling"
	CodeCredentialWait     errcode.Code = "upstream_credential_wait"     //nolint:gosec // G101: a wire code naming no secret
	CodeCredentialDisabled errcode.Code = "upstream_credential_disabled" //nolint:gosec // G101: a wire code naming no secret
	CodeReserve            errcode.Code = "upstream_reserve"
	CodePaced              errcode.Code = "upstream_paced"
	CodeWriteCapReached    errcode.Code = "write_cap_reached"
	CodeCooldownActive     errcode.Code = "cooldown_active"
	// CodeStoreUnavailable is the write cap's store failing; the app's
	// catalog already declares it as the server's own code.
	CodeStoreUnavailable errcode.Code = "store_unavailable"
	// CodeWriteUnclassified is an attempt inside Act whose method is not
	// safe and whose write fact Config.WriteOf does not know: a fault in the
	// app's code, never an answer for its client.
	CodeWriteUnclassified errcode.Code = "write_unclassified"
	// CodeWriteRedirect is a write, or an attempt Config.WriteOf does not
	// know, that the server redirected with a method change, a 301, 302 or
	// 303 net/http would follow as a GET: it is not followed, and the write
	// may have run.
	CodeWriteRedirect errcode.Code = "write_redirect"
	// CodeCrossOriginRedirect is an attempt net/http would follow to an
	// origin (scheme, host and port) other than the one of the request it
	// follows, which would send that request's headers, a key among them,
	// to that origin.
	CodeCrossOriginRedirect errcode.Code = "cross_origin_redirect"
	// CodeBindingReleased and CodeGateRemoved are a call or attempt on a
	// released binding or on a gate that left its Set: faults in the app's
	// code, never answers for its client.
	CodeBindingReleased errcode.Code = "binding_released"
	CodeGateRemoved     errcode.Code = "gate_removed"
)

// RefusedError is the gate refusing a call or an attempt, which sent
// nothing; an earlier attempt of the same call may have been sent.
type RefusedError struct {
	// Until is when the refusal's cause ends, zero when it names none.
	Until time.Time
	// Err is the cause behind the refusal: the client's own error for
	// upstream_reserve, the store's for store_unavailable, and the sentinel
	// for binding_released (ErrReleased), gate_removed (ErrRemoved or
	// ErrClosed), write_redirect, cross_origin_redirect and
	// write_unclassified.
	Err     error
	Code    errcode.Code
	Service string
}

func (e *RefusedError) Error() string {
	s := "callgate: "
	if e.Service != "" {
		s += e.Service + " "
	}
	s += "refused the call: " + string(e.Code)
	if !e.Until.IsZero() {
		s += " until " + e.Until.UTC().Format(time.RFC3339)
	}
	if e.Err != nil {
		s += ": " + e.Err.Error()
	}
	return s
}

func (e *RefusedError) Unwrap() error { return e.Err }

var (
	// ErrReleased is what a binding_released refusal wraps.
	ErrReleased = errors.New("callgate: the binding was released")
	// ErrActionClass answers Act with Held.
	ErrActionClass = errors.New("callgate: Held is no action class")
	// ErrWriteRedirect is what a write_redirect refusal wraps.
	ErrWriteRedirect = errors.New("callgate: a write the server redirected with a method change was not followed; it may have run")
	// ErrCrossOriginRedirect is what a cross_origin_redirect refusal wraps.
	ErrCrossOriginRedirect = errors.New("callgate: a redirect led to another origin, which would send the request's headers there")
	// ErrWriteUnclassified is what a write_unclassified refusal wraps.
	ErrWriteUnclassified = errors.New("callgate: Config.WriteOf does not know whether an attempt inside Act with a method that is not safe writes")

	errClass = errors.New("callgate: the class is not Person, Background or Held")
)
