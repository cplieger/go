package callgate

import (
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/cplieger/go/callgate/internal/errtree"
	"github.com/cplieger/go/core/errcode"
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
	// ErrClosed for gate_removed. A cause holding a callgate refusal hides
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

// Unwrap returns e's code sentinel and Err, joined when both are present
// and distinct, else the one present, nil when neither is or e is nil; so
// errors.Is(err, ErrHeld) holds for an upstream_held refusal.
func (e *RefusedError) Unwrap() error {
	if e == nil {
		return nil
	}
	s := codeSentinel[e.Code]
	switch {
	case e.Err == nil || e.Err == s: //nolint:errorlint // the same error, by identity
		return s
	case s == nil:
		return e.Err
	}
	return errors.Join(s, e.Err)
}

// FindRefusal returns the first refusal with code in err's tree, in errors.As's order, and
// false when err holds none. errors.AsType gives the first refusal of any code, which is
// another one where an error wraps two.
func FindRefusal(err error, code errcode.Code) (*RefusedError, bool) {
	return errtree.Find(err, func(re *RefusedError) bool { return re.Code == code })
}

func refusalIn(err error) (*RefusedError, bool) {
	return errtree.Find(err, func(*RefusedError) bool { return true })
}

// redirectIn is the first write_redirect err shows in errors.As's order, a
// refusal of that code or its sentinel, as a refusal with ErrWriteRedirect
// as its Err so none of a reduced error's cause comes back; nil when err
// shows none. One walk reads both, so it stops before a later child, such
// as a typed nil error whose Unwrap would panic.
func redirectIn(err error) *RefusedError {
	var out *RefusedError
	errtree.Walk(err, func(e error) bool {
		if re, ok := errtree.At(e, func(re *RefusedError) bool { return re.Code == CodeWriteRedirect }); ok {
			c := *re
			c.Err = ErrWriteRedirect
			out = &c
			return true
		}
		if is, ok := e.(interface{ Is(error) bool }); e == ErrWriteRedirect || (ok && is.Is(ErrWriteRedirect)) { //nolint:errorlint // one node, as errors.Is reads it
			out = &RefusedError{Code: CodeWriteRedirect, Err: ErrWriteRedirect}
			return true
		}
		return false
	})
	return out
}

// cause is err as a refusal carries it: hidden when it matches a callgate
// sentinel, else err itself.
func cause(err error) error {
	if !matchesRefusal(err) {
		return err
	}
	return &hidden{err: err, parts: unmatched(err)}
}

// hidden is a cause whose callgate sentinels errors.Is must not reach: the
// first Owner entry a handler's error matches answers, so an inner sentinel
// earlier in Owner's order would answer in place of the outer code. It
// renders the cause and unwraps to its parts that match no sentinel; the
// errors on the way down to a sentinel go with it.
type hidden struct {
	err   error
	parts []error
}

func (h *hidden) Error() string { return h.err.Error() }

func (h *hidden) Unwrap() []error { return slices.Clone(h.parts) }

// unmatched is the parts of err's tree that match no callgate sentinel:
// each child that matches none whole, and the unmatched parts of each child
// that does.
func unmatched(err error) []error {
	var parts []error
	for _, c := range children(err) {
		switch {
		case c == nil:
		case matchesRefusal(c):
			parts = append(parts, unmatched(c)...)
		default:
			parts = append(parts, c)
		}
	}
	return parts
}

func children(err error) []error {
	switch u := err.(type) { //nolint:errorlint // the tree's own links, not a match
	case interface{ Unwrap() error }:
		return []error{u.Unwrap()}
	case interface{ Unwrap() []error }:
		return u.Unwrap()
	}
	return nil
}

func matchesRefusal(err error) bool {
	return slices.ContainsFunc(refusalSentinels(), func(s error) bool { return errors.Is(err, s) })
}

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
