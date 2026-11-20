package callgate

import (
	"errors"
	"maps"
	"net/http"
	"time"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
)

// RefusedError is the gate refusing a call or an attempt; nothing was sent.
type RefusedError struct {
	// Until is when the refusal's cause ends, zero when it names none.
	Until time.Time
	// Err is the cause behind the refusal: the client's own error for
	// upstream_reserve, the store's for store_unavailable.
	Err     error
	Code    httpserver.ErrorCode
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

// Wire is the refusal's envelope as of now, for the app's handler: its
// RetryAfter is Until − now rounded up to the whole millisecond, so a client
// never retries early, and never below zero; Upstream names Service, and is
// nil when Service is empty.
func (e *RefusedError) Wire(now time.Time) *httpwire.Error {
	w := &httpwire.Error{Code: e.Code}
	if d := e.Until.Sub(now); d > 0 {
		w.RetryAfter = (d + time.Millisecond - 1).Truncate(time.Millisecond)
	}
	if e.Service != "" {
		w.Upstream = &httpwire.Upstream{Service: e.Service}
	}
	return w
}

var (
	// ErrReleased answers a call on a released binding.
	ErrReleased = errors.New("callgate: the binding was released")
	// ErrActionClass answers Act with Held.
	ErrActionClass = errors.New("callgate: Held is no action class")

	errClass = errors.New("callgate: the class is not Person, Background or Held")
)

// codeSpecs holds the codes the gate's refusals answer. store_unavailable is
// the server's own code and write_unreserved never reaches the wire, so
// neither is declared here.
var codeSpecs = map[httpserver.ErrorCode]httpserver.CodeSpec{
	"upstream_held":                {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "Wait for the Retry-After delay: the upstream asked for a pause."},
	"upstream_cooling":             {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "Wait for the Retry-After delay: the upstream has been failing to answer."},
	"upstream_credential_wait":     {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "Wait for the Retry-After delay, or fix the credential and test the connection."},
	"upstream_credential_disabled": {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "Test the connection, or enter a new credential."},
	"upstream_reserve":             {Status: http.StatusTooManyRequests, NoEffect: true, Remediation: "Wait for the Retry-After delay: the upstream's request budget is at its reserve."},
	"upstream_paced":               {Status: http.StatusTooManyRequests, NoEffect: true, Remediation: "Wait for the Retry-After delay: the upstream's response-time allowance is spent."},
	"write_cap_reached":            {Status: http.StatusTooManyRequests, NoEffect: true, Remediation: "Wait for the Retry-After delay: the write cap is reached."},
	"cooldown_active":              {Status: http.StatusTooManyRequests, NoEffect: true, Remediation: "Wait for the Retry-After delay before running this action on this item again."},
}

// CodeSpecs returns the codes the gate's refusals answer, for
// Catalog.AddOwned. The map is the caller's own copy.
func CodeSpecs() map[httpserver.ErrorCode]httpserver.CodeSpec {
	return maps.Clone(codeSpecs)
}
