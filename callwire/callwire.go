// Package callwire maps the gate's refusals onto the httpwire API: a
// refusal's error envelope and the codes the refusals answer. It is a module
// of its own, so a program that calls an upstream and serves no API requires
// neither httpwire nor httpserver.
package callwire

import (
	"errors"
	"maps"
	"net/http"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
)

// Refusal is r's answer as of now, and false when r is OutcomeOK, its error
// holds no gate refusal, or the refusal is binding_released, gate_removed or
// write_unclassified: a fault in the app's code, which the handler returns so
// httpwire logs it and answers internal_error. An OutcomeUnknown write answers
// outcome_unknown first, except write_redirect. Any other refusal is its code
// with RetryAfter Until − now, clamped to zero and the maximum Duration, and
// Upstream naming Service. Pass a Call's error as Result{Err: err}, and run
// Settle first when the action has a re-read.
func Refusal(r callgate.Result, now time.Time) (*httpwire.Error, bool) { //nolint:gocritic // hugeParam: r is the Result Act returned, passed whole so its outcome is never left behind
	re, refused := errors.AsType[*callgate.RefusedError](r.Err)
	if r.Outcome == callgate.OutcomeUnknown && (!refused || re.Code != callgate.CodeWriteRedirect) {
		return &httpwire.Error{Code: codeOutcomeUnknown}, true
	}
	if !refused {
		return nil, false
	}
	switch re.Code {
	case callgate.CodeBindingReleased, callgate.CodeGateRemoved, callgate.CodeWriteUnclassified:
		return nil, false
	}
	w := &httpwire.Error{Code: wire(re.Code)}
	if d := re.Until.Sub(now); d > 0 {
		w.RetryAfter = d
	}
	if re.Service != "" {
		w.Upstream = &httpwire.Upstream{Service: re.Service}
	}
	return w, true
}

// codeOutcomeUnknown is httpwire's own code for a write that may have run.
const codeOutcomeUnknown httpserver.ErrorCode = "outcome_unknown"

// codeSpecs holds the codes the gate's refusals answer.
// CodeStoreUnavailable is the server's own code, and Refusal leaves
// CodeWriteUnclassified, CodeBindingReleased and CodeGateRemoved to the
// handler's error, so none is declared here.
var codeSpecs = map[httpserver.ErrorCode]httpserver.CodeSpec{
	wire(callgate.CodeHeld):               {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "Wait for the Retry-After delay: the upstream asked for a pause."},
	wire(callgate.CodeCooling):            {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "Wait for the Retry-After delay: the upstream has been failing to answer."},
	wire(callgate.CodeCredentialWait):     {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "Wait for the Retry-After delay, or fix the credential and test the connection."},
	wire(callgate.CodeCredentialDisabled): {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "Test the connection, or enter a new credential."},
	wire(callgate.CodeReserve):            {Status: http.StatusTooManyRequests, NoEffect: true, Remediation: "Retry later: the upstream's request budget is at its reserve. If Retry-After is present, wait that long."},
	wire(callgate.CodePaced):              {Status: http.StatusTooManyRequests, NoEffect: true, Remediation: "Wait for the Retry-After delay: the upstream's response-time allowance is spent."},
	wire(callgate.CodeWriteCapReached):    {Status: http.StatusTooManyRequests, NoEffect: true, Remediation: "Retry later: the write cap is reached. If Retry-After is present, wait that long."},
	wire(callgate.CodeCooldownActive):     {Status: http.StatusTooManyRequests, NoEffect: true, Remediation: "Wait for the Retry-After delay before running this action on this item again."},
	wire(callgate.CodeWriteRedirect):      {Status: http.StatusBadGateway, Remediation: "Read the item back before you send the write again: it may have run, and its redirect with a method change is never followed."},
	wire(callgate.CodeDestinationRefused): {Status: http.StatusBadGateway, NoEffect: true, Remediation: "Fix the upstream's address or its approved destination: a request or redirect outside the destination is never sent."},
}

// wire converts a gate code to the code type httpwire's catalog keys on.
func wire(c errcode.Code) httpserver.ErrorCode { return httpserver.ErrorCode(c) }

// CodeSpecs returns the codes the gate's refusals answer, for
// Catalog.AddOwned. The map is the caller's own copy.
func CodeSpecs() map[httpserver.ErrorCode]httpserver.CodeSpec {
	return maps.Clone(codeSpecs)
}
