// Package callwire maps the gate's answers onto the httpwire API: a refusal's
// error envelope, the codes the refusals answer, and an open check's answer
// for one source. It sits apart from callgate so a program that calls an
// upstream and serves no API links neither httpwire nor httpserver.
package callwire

import (
	"context"
	"maps"
	"net/http"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
)

// Refusal is re's envelope as of now, for the app's handler: its RetryAfter
// is Until − now rounded up to the whole millisecond, so a client never
// retries early, and never below zero; Upstream names Service, and is nil
// when Service is empty.
func Refusal(re *callgate.RefusedError, now time.Time) *httpwire.Error {
	w := &httpwire.Error{Code: wire(re.Code)}
	if d := re.Until.Sub(now); d > 0 {
		w.RetryAfter = (d + time.Millisecond - 1).Truncate(time.Millisecond)
	}
	if re.Service != "" {
		w.Upstream = &httpwire.Upstream{Service: re.Service}
	}
	return w
}

// codeSpecs holds the codes the gate's refusals answer.
// CodeStoreUnavailable is the server's own code and CodeWriteUnreserved never
// reaches the wire, so neither is declared here.
var codeSpecs = map[httpserver.ErrorCode]httpserver.CodeSpec{
	wire(callgate.CodeHeld):               {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "Wait for the Retry-After delay: the upstream asked for a pause."},
	wire(callgate.CodeCooling):            {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "Wait for the Retry-After delay: the upstream has been failing to answer."},
	wire(callgate.CodeCredentialWait):     {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "Wait for the Retry-After delay, or fix the credential and test the connection."},
	wire(callgate.CodeCredentialDisabled): {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "Test the connection, or enter a new credential."},
	wire(callgate.CodeReserve):            {Status: http.StatusTooManyRequests, NoEffect: true, Remediation: "Wait for the Retry-After delay: the upstream's request budget is at its reserve."},
	wire(callgate.CodePaced):              {Status: http.StatusTooManyRequests, NoEffect: true, Remediation: "Wait for the Retry-After delay: the upstream's response-time allowance is spent."},
	wire(callgate.CodeWriteCapReached):    {Status: http.StatusTooManyRequests, NoEffect: true, Remediation: "Wait for the Retry-After delay: the write cap is reached."},
	wire(callgate.CodeCooldownActive):     {Status: http.StatusTooManyRequests, NoEffect: true, Remediation: "Wait for the Retry-After delay before running this action on this item again."},
}

// wire is a gate code as httpwire's catalog takes it today. It goes once
// httpwire's Catalog keys on errcode.Code, before callgate's first tag.
func wire(c errcode.Code) httpserver.ErrorCode { return httpserver.ErrorCode(c) }

// CodeSpecs returns the codes the gate's refusals answer, for
// Catalog.AddOwned. The map is the caller's own copy.
func CodeSpecs() map[httpserver.ErrorCode]httpserver.CodeSpec {
	return maps.Clone(codeSpecs)
}

// ReadSource is callgate.ReadSource with its answer as the open check's: a
// found item answers CheckUpdated with its row, which the app's comparison
// turns into CheckSame when nothing changed; not found answers CheckGone; a
// failed read or a gate refusal answers CheckError with the error. When ctx
// ended, or deadline is not above 0, it answers no CheckAnswer and the error.
func ReadSource[T any](ctx context.Context, deadline time.Duration, b *callgate.Binding, read func(context.Context) (T, bool, error)) (T, httpwire.CheckAnswer, error) {
	row, found, err := callgate.ReadSource(ctx, deadline, b, read)
	switch {
	case ctx.Err() != nil, err != nil && deadline <= 0:
		return row, "", err
	case err != nil:
		return row, httpwire.CheckError, err
	case !found:
		return row, httpwire.CheckGone, nil
	}
	return row, httpwire.CheckUpdated, nil
}
