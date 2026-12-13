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
	default:
		// Every other callgate code is answered on the wire.
	}
	w := &httpwire.Error{Code: re.Code}
	if d := re.Until.Sub(now); d > 0 {
		w.RetryAfter = d
	}
	if re.Service != "" {
		w.Upstream = &httpwire.Upstream{Service: re.Service}
	}
	return w, true
}

// codeOutcomeUnknown is httpwire's own code for a write that may have run.
const codeOutcomeUnknown errcode.Code = "outcome_unknown"

// codeSpecs holds the codes the gate's refusals answer.
// CodeStoreUnavailable is the server's own code, and Refusal leaves
// CodeWriteUnclassified, CodeBindingReleased and CodeGateRemoved to the
// handler's error, so none is declared here.
var codeSpecs = map[errcode.Code]httpwire.Spec{
	callgate.CodeHeld:               {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "Wait for the Retry-After delay: the upstream asked for a pause."},
	callgate.CodeCooling:            {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "Wait for the Retry-After delay: the upstream has been failing to answer."},
	callgate.CodeCredentialWait:     {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "Wait for the Retry-After delay, or fix the credential and test the connection."},
	callgate.CodeCredentialDisabled: {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "Test the connection, or enter a new credential."},
	callgate.CodeReserve:            {Status: http.StatusTooManyRequests, NoEffect: true, Remediation: "Retry later: the upstream's request budget is at its reserve. If Retry-After is present, wait that long."},
	callgate.CodePaced:              {Status: http.StatusTooManyRequests, NoEffect: true, Remediation: "Wait for the Retry-After delay: the upstream's response-time allowance is spent."},
	callgate.CodeWriteCapReached:    {Status: http.StatusTooManyRequests, NoEffect: true, Remediation: "Retry later: the write cap is reached. If Retry-After is present, wait that long."},
	callgate.CodeCooldownActive:     {Status: http.StatusTooManyRequests, NoEffect: true, Remediation: "Wait for the Retry-After delay before running this action on this item again."},
	callgate.CodeWriteRedirect:      {Status: http.StatusBadGateway, Remediation: "Read the item back before you send the write again: it may have run, and its redirect with a method change is never followed."},
	callgate.CodeDestinationRefused: {Status: http.StatusBadGateway, NoEffect: true, Remediation: "Fix the upstream's address or its approved destination: a request or redirect outside the destination is never sent."},
}

// CodeSpecs returns the codes the gate's refusals answer, as one of
// httpwire.NewCatalog's sets. The map is the caller's own copy.
func CodeSpecs() map[errcode.Code]httpwire.Spec {
	return maps.Clone(codeSpecs)
}
