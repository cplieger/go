package callwire

import (
	"maps"
	"net/http"
	"reflect"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/callgate/internal/errtree"
	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

// Adapter is callgate's adapter, built fresh on each call: the ten codes a
// refusal answers and Owner. List it on each table whose rows call an
// upstream as httpwire.AdapterUse{Adapter: callwire.Adapter()}.
func Adapter() *httpwire.Adapter {
	return &httpwire.Adapter{Name: "callgate", Specs: maps.Clone(codeSpecs), Owners: []*httpwire.Owner{Owner()}}
}

// Owner is callgate's errors as httpwire owner entries, built fresh on each
// call. Add it to the Owners of each row whose handler calls an upstream,
// which then lists no refusal code itself; the handler returns Call's error,
// or Settle(ctx, r, reread).Error() after Act. A write that may have run
// answers outcome_unknown, or write_redirect when it was redirected; a
// refusal answers its code with RetryAfter until its Until and Upstream
// naming its Service; binding_released, gate_removed, write_unclassified and
// ErrActionClass answer internal_error.
func Owner() *httpwire.Owner {
	return &httpwire.Owner{
		Name: "callgate",
		Sentinels: map[string]error{
			"ErrHeld":               callgate.ErrHeld,
			"ErrCooling":            callgate.ErrCooling,
			"ErrCredentialWait":     callgate.ErrCredentialWait,
			"ErrCredentialDisabled": callgate.ErrCredentialDisabled,
			"ErrReserve":            callgate.ErrReserve,
			"ErrPaced":              callgate.ErrPaced,
			"ErrWriteCapReached":    callgate.ErrWriteCapReached,
			"ErrCooldownActive":     callgate.ErrCooldownActive,
			"ErrStoreUnavailable":   callgate.ErrStoreUnavailable,
			"ErrOutcomeUnknown":     callgate.ErrOutcomeUnknown,
			"ErrReleased":           callgate.ErrReleased,
			"ErrActionClass":        callgate.ErrActionClass,
			"ErrWriteRedirect":      callgate.ErrWriteRedirect,
			"ErrDestinationRefused": callgate.ErrDestinationRefused,
			"ErrWriteUnclassified":  callgate.ErrWriteUnclassified,
			"ErrRemoved":            callgate.ErrRemoved,
			"ErrClosed":             callgate.ErrClosed,
		},
		// The first match answers, so outcome_unknown leads: Result.Error
		// wraps a refusal that followed a write with ErrOutcomeUnknown.
		Codes: []httpwire.OwnerCode{
			{Err: callgate.ErrOutcomeUnknown, Code: codeOutcomeUnknown, Answer: outcomeUnknown},
			{Err: callgate.ErrHeld, Code: callgate.CodeHeld, Answer: refused(callgate.CodeHeld)},
			{Err: callgate.ErrCooling, Code: callgate.CodeCooling, Answer: refused(callgate.CodeCooling)},
			{Err: callgate.ErrCredentialWait, Code: callgate.CodeCredentialWait, Answer: refused(callgate.CodeCredentialWait)},
			{Err: callgate.ErrCredentialDisabled, Code: callgate.CodeCredentialDisabled, Answer: refused(callgate.CodeCredentialDisabled)},
			{Err: callgate.ErrReserve, Code: callgate.CodeReserve, Answer: refused(callgate.CodeReserve)},
			{Err: callgate.ErrPaced, Code: callgate.CodePaced, Answer: refused(callgate.CodePaced)},
			{Err: callgate.ErrWriteCapReached, Code: callgate.CodeWriteCapReached, Answer: refused(callgate.CodeWriteCapReached)},
			{Err: callgate.ErrCooldownActive, Code: callgate.CodeCooldownActive, Answer: refused(callgate.CodeCooldownActive)},
			{Err: callgate.ErrWriteRedirect, Code: callgate.CodeWriteRedirect, Answer: refused(callgate.CodeWriteRedirect)},
			{Err: callgate.ErrDestinationRefused, Code: callgate.CodeDestinationRefused, Answer: refused(callgate.CodeDestinationRefused)},
			{Err: callgate.ErrStoreUnavailable, Code: callgate.CodeStoreUnavailable, Answer: refused(callgate.CodeStoreUnavailable)},
		},
		Types: map[string]reflect.Type{"RefusedError": reflect.TypeFor[*callgate.RefusedError]()},
		Through: map[string]string{
			"RefusedError": "its code is its Code's sentinel, which a RefusedError unwraps to, so it answers through those Err entries",
		},
		Outside: map[string]string{
			"ErrReleased":          appFault,
			"ErrRemoved":           appFault,
			"ErrClosed":            appFault,
			"ErrWriteUnclassified": appFault,
			"ErrActionClass":       "Act's answer to the Held class, a fault in the app's code",
		},
	}
}

const appFault = "a fault in the app's code: the handler returns it, and httpwire logs it and answers internal_error"

// outcomeUnknown answers the bare code, since a nil Answer would send
// ErrOutcomeUnknown's text as the message.
func outcomeUnknown(error, time.Time) *httpwire.Error {
	return &httpwire.Error{Code: codeOutcomeUnknown}
}

// refused answers code with the wait until the Until and the Service of
// the refusal in err whose Code is code, the bare code for a bare sentinel.
// It sets no Message, since a wrapped client or store error may name paths
// or operands.
func refused(code errcode.Code) func(error, time.Time) *httpwire.Error {
	return func(err error, now time.Time) *httpwire.Error {
		w := &httpwire.Error{Code: code}
		re, ok := errtree.Find(err, func(re *callgate.RefusedError) bool { return re.Code == code })
		if !ok {
			return w
		}
		if d := re.Until.Sub(now); d > 0 {
			w.RetryAfter = d
		}
		if re.Service != "" {
			w.Upstream = &httpwire.Upstream{Service: re.Service}
		}
		return w
	}
}

// codeOutcomeUnknown is httpwire's own code for a write that may have run.
const codeOutcomeUnknown errcode.Code = "outcome_unknown"

// codeSpecs holds the codes the gate's refusals answer. A 429's RetryAfter
// is the wait it answers when its refusal has no Until ahead: one second,
// the shortest httpwire takes.
// CodeStoreUnavailable is the server's own code, and Owner leaves
// CodeWriteUnclassified, CodeBindingReleased and CodeGateRemoved to
// internal_error, so none is declared here.
var codeSpecs = map[errcode.Code]httpwire.Spec{
	callgate.CodeHeld:               {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "Wait for the Retry-After delay: the upstream asked for a pause."},
	callgate.CodeCooling:            {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "Wait for the Retry-After delay: the upstream has been failing to answer."},
	callgate.CodeCredentialWait:     {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "Wait for the Retry-After delay, or fix the credential and test the connection."},
	callgate.CodeCredentialDisabled: {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "Test the connection, or enter a new credential."},
	callgate.CodeReserve:            {Status: http.StatusTooManyRequests, NoEffect: true, RetryAfter: time.Second, Remediation: "Wait for the Retry-After delay: the upstream's request budget is at its reserve."},
	callgate.CodePaced:              {Status: http.StatusTooManyRequests, NoEffect: true, RetryAfter: time.Second, Remediation: "Wait for the Retry-After delay: the upstream's response-time allowance is spent."},
	callgate.CodeWriteCapReached:    {Status: http.StatusTooManyRequests, NoEffect: true, RetryAfter: time.Second, Remediation: "Wait for the Retry-After delay: the write cap is reached."},
	callgate.CodeCooldownActive:     {Status: http.StatusTooManyRequests, NoEffect: true, RetryAfter: time.Second, Remediation: "Wait for the Retry-After delay before running this action on this item again."},
	callgate.CodeWriteRedirect:      {Status: http.StatusBadGateway, Remediation: "Read the item back before you send the write again: it may have run, and its redirect with a method change is never followed."},
	callgate.CodeDestinationRefused: {Status: http.StatusBadGateway, NoEffect: true, Remediation: "Fix the upstream's address or its approved destination: a request or redirect outside the destination is never sent."},
}
