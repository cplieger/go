package callgate

import (
	"errors"
	"time"
)

// Code is a refusal's code, in the wire code grammar; callwire.CodeSpecs
// declares every one an app's handler answers.
type Code string

// The codes a RefusedError carries.
const (
	CodeHeld               Code = "upstream_held"
	CodeCooling            Code = "upstream_cooling"
	CodeCredentialWait     Code = "upstream_credential_wait"     //nolint:gosec // G101: a wire code naming no secret
	CodeCredentialDisabled Code = "upstream_credential_disabled" //nolint:gosec // G101: a wire code naming no secret
	CodeReserve            Code = "upstream_reserve"
	CodePaced              Code = "upstream_paced"
	CodeWriteCapReached    Code = "write_cap_reached"
	CodeCooldownActive     Code = "cooldown_active"
	// CodeStoreUnavailable is the write cap's store failing; the app's
	// catalog already declares it as the server's own code.
	CodeStoreUnavailable Code = "store_unavailable"
	// CodeWriteUnreserved is a write sent under no live reservation of this
	// gate: a fault in the app's code, never an answer for its client.
	CodeWriteUnreserved Code = "write_unreserved"
)

// RefusedError is the gate refusing a call or an attempt; nothing was sent.
type RefusedError struct {
	// Until is when the refusal's cause ends, zero when it names none.
	Until time.Time
	// Err is the cause behind the refusal: the client's own error for
	// upstream_reserve, the store's for store_unavailable.
	Err     error
	Code    Code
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
	// ErrReleased answers a call on a released binding.
	ErrReleased = errors.New("callgate: the binding was released")
	// ErrActionClass answers Act with Held.
	ErrActionClass = errors.New("callgate: Held is no action class")

	errClass = errors.New("callgate: the class is not Person, Background or Held")
)
