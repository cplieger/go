package callgate

import (
	"errors"
	"maps"
	"slices"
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
	// CodeDestinationRefused is an attempt outside Config.Destinations, a
	// first send or a redirect net/http would follow: it is sent nowhere,
	// so the credential never reaches a place it was not approved for.
	CodeDestinationRefused errcode.Code = "destination_refused"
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
	// upstream_reserve, the store's for store_unavailable, and ErrRemoved or
	// ErrClosed for gate_removed. errors.Is matches every other code through
	// Is, which knows its sentinel. A cause holding a callgate refusal hides
	// it from errors.Is, so the refusal answers its own code.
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

// Is reports whether target is the sentinel of e's Code, so
// errors.Is(err, ErrHeld) holds for an upstream_held refusal.
func (e *RefusedError) Is(target error) bool {
	s, ok := codeSentinel[e.Code]
	return ok && target == s
}

// cause is err as a refusal carries it: wrapped in hidden when it holds a
// callgate refusal or sentinel, else err itself.
func cause(err error) error {
	if _, ok := errors.AsType[*RefusedError](err); ok {
		return hidden{err}
	}
	for _, s := range refusalSentinels() {
		if errors.Is(err, s) {
			return hidden{err}
		}
	}
	return err
}

// hidden is a cause whose callgate refusal errors.Is must not reach: the
// first Owner entry a handler's error matches answers, so an inner sentinel
// earlier in Owner's order would answer in place of the outer code. Its
// text and every other error it wraps stay reachable.
type hidden struct{ err error }

func (h hidden) Error() string { return h.err.Error() }

func (h hidden) Is(target error) bool {
	return !slices.Contains(refusalSentinels(), target) && errors.Is(h.err, target)
}

func (h hidden) As(target any) bool { return errors.As(h.err, target) }

// refusalSentinels is every callgate sentinel a refusal can match.
func refusalSentinels() []error {
	return append(slices.Collect(maps.Values(codeSentinel)), ErrRemoved, ErrClosed, ErrOutcomeUnknown, ErrActionClass)
}

// codeSentinel names the one sentinel of each code; gate_removed has two,
// ErrRemoved and ErrClosed, which its Err carries.
var codeSentinel = map[errcode.Code]error{
	CodeHeld:               ErrHeld,
	CodeCooling:            ErrCooling,
	CodeCredentialWait:     ErrCredentialWait,
	CodeCredentialDisabled: ErrCredentialDisabled,
	CodeReserve:            ErrReserve,
	CodePaced:              ErrPaced,
	CodeWriteCapReached:    ErrWriteCapReached,
	CodeCooldownActive:     ErrCooldownActive,
	CodeStoreUnavailable:   ErrStoreUnavailable,
	CodeWriteUnclassified:  ErrWriteUnclassified,
	CodeWriteRedirect:      ErrWriteRedirect,
	CodeDestinationRefused: ErrDestinationRefused,
	CodeBindingReleased:    ErrReleased,
}

var (
	// ErrHeld is what an upstream_held refusal matches.
	ErrHeld = errors.New("callgate: the upstream asked for a pause")
	// ErrCooling is what an upstream_cooling refusal matches.
	ErrCooling = errors.New("callgate: the upstream is cooling down after failures")
	// ErrCredentialWait is what an upstream_credential_wait refusal matches.
	ErrCredentialWait = errors.New("callgate: the refused credential waits before its next try")
	// ErrCredentialDisabled is what an upstream_credential_disabled refusal
	// matches.
	ErrCredentialDisabled = errors.New("callgate: the credential is disabled")
	// ErrReserve is what an upstream_reserve refusal matches.
	ErrReserve = errors.New("callgate: the client held the call at its budget reserve")
	// ErrPaced is what an upstream_paced refusal matches.
	ErrPaced = errors.New("callgate: the response-time allowance is spent")
	// ErrWriteCapReached is what a write_cap_reached refusal matches.
	ErrWriteCapReached = errors.New("callgate: the write cap is reached")
	// ErrCooldownActive is what a cooldown_active refusal matches.
	ErrCooldownActive = errors.New("callgate: the item is inside its cooldown")
	// ErrStoreUnavailable is what a store_unavailable refusal matches.
	ErrStoreUnavailable = errors.New("callgate: the write cap's store failed")
	// ErrOutcomeUnknown is what Result.Error wraps for a write that may have
	// run.
	ErrOutcomeUnknown = errors.New("callgate: the write may have run")
	// ErrReleased is what a binding_released refusal wraps.
	ErrReleased = errors.New("callgate: the binding was released")
	// ErrActionClass answers Act with Held.
	ErrActionClass = errors.New("callgate: Held is no action class")
	// ErrWriteRedirect is what a write_redirect refusal wraps.
	ErrWriteRedirect = errors.New("callgate: a write the server redirected with a method change was not followed; it may have run")
	// ErrDestinationRefused is what a destination_refused refusal wraps.
	ErrDestinationRefused = errors.New("callgate: an attempt outside Config.Destinations was not sent")
	// ErrWriteUnclassified is what a write_unclassified refusal wraps.
	ErrWriteUnclassified = errors.New("callgate: Config.WriteOf does not know whether an attempt inside Act with a method that is not safe writes")

	errClass = errors.New("callgate: the class is not Person, Background or Held")
)
