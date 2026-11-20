package callgate

import (
	"errors"
	"time"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
)

// RefusedError is the gate refusing a call or an attempt; nothing was sent.
type RefusedError struct {
	// Until is when the refusal's cause ends, zero when it names none.
	Until time.Time
	// Err is the client's own error behind an upstream_reserve refusal.
	Err     error
	Code    httpserver.ErrorCode
	Service string
}

func (e *RefusedError) Error() string { return "callgate: not built" }

func (e *RefusedError) Unwrap() error { return e.Err }

// Wire is the refusal's envelope as of now, for the app's handler.
func (e *RefusedError) Wire(now time.Time) *httpwire.Error { return &httpwire.Error{} }

var (
	// ErrReleased answers a call on a released binding.
	ErrReleased = errors.New("callgate: the binding was released")
	// ErrActionClass answers Act with Held.
	ErrActionClass = errors.New("callgate: Held is no action class")
)

// CodeSpecs returns the codes the gate's refusals answer, for
// Catalog.AddOwned. The map is the caller's own copy.
func CodeSpecs() map[httpserver.ErrorCode]httpserver.CodeSpec {
	return map[httpserver.ErrorCode]httpserver.CodeSpec{}
}
