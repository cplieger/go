package callgate

import (
	"errors"
	"time"

	"github.com/cplieger/go/errcode"
)

// The codes a RefusedError carries; the callwire module's CodeSpecs declares
// every one an app's handler answers.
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
	// CodeWriteUnreserved is a write sent under no live reservation of this
	// gate: a fault in the app's code, never an answer for its client.
	CodeWriteUnreserved errcode.Code = "write_unreserved"
	// CodeWriteUnclassified is an attempt inside Act whose method is not
	// safe and whose write fact Config.WriteOf does not know: a fault in the
	// app's code, never an answer for its client.
	CodeWriteUnclassified errcode.Code = "write_unclassified"
)

// RefusedError is the gate refusing a call or an attempt; nothing was sent.
type RefusedError struct {
	// Until is when the refusal's cause ends, zero when it names none.
	Until time.Time
	// Err is the cause behind the refusal: the client's own error for
	// upstream_reserve, the store's for store_unavailable.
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
	// ErrReleased answers a call on a released binding.
	ErrReleased = errors.New("callgate: the binding was released")
	// ErrActionClass answers Act with Held.
	ErrActionClass = errors.New("callgate: Held is no action class")
	// ErrWriteUnclassified is what a write_unclassified refusal wraps.
	ErrWriteUnclassified = errors.New("callgate: Config.WriteOf does not know whether an attempt inside Act with a method that is not safe writes")

	errClass = errors.New("callgate: the class is not Person, Background or Held")
)
