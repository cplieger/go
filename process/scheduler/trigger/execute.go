package trigger

import (
	"context"
)

// CancelledReason is the Result.Reason Execute delivers for a job it
// cancels instead of running because the context was already done. Like
// ErrClosed and ErrFull, the string travels the wire verbatim to the waiting
// client, so it is part of the trigger contract.
const CancelledReason = "cancelled: scheduler shutting down"

// PanickedReason is the Result.Reason Execute delivers for a job whose
// callback panicked. Like CancelledReason, the string travels the wire
// verbatim to the waiting client, so it is part of the trigger contract. It
// renders no part of the recovered value, which can hold a payload the client
// supplied.
const PanickedReason = "job panicked"

// PanicError is the value Execute re-panics with after a callback panicked.
// Its message is fixed, so the runtime's crash output renders no part of the
// recovered value, which can hold a payload the client supplied. A caller
// that recovers reads that value with Value.
type PanicError struct {
	value *any // behind Value(), so no rendering of this struct carries it
}

// Value returns the value recover observed for the callback's panic: a
// *runtime.PanicNilError for a panic(nil) under the default setting, nil for
// one under GODEBUG=panicnil=1. The value is the caller's own data and must
// not be logged.
func (e *PanicError) Value() any {
	if e.value == nil {
		return nil
	}
	return *e.value
}

// panicError is the *PanicError for a callback that panicked with v.
func panicError(v any) *PanicError { return &PanicError{value: &v} }

func (*PanicError) Error() string { return "trigger: job panicked" }

// Execute is the executor loop for the common daemon shape: it receives jobs
// from q strictly in order and runs each through run, owning the Start/Finish
// lifecycle so the exactly-one-result contract is structural rather than
// conventional. Mutual exclusion is this loop, the queue's single receiver.
// ctx governs ADMISSION, not the in-flight run, which sees cancellation only
// through the ctx passed to run: CancelledReason covers a job received after
// ctx is done, PanickedReason and PanicError a run that panics with any value.
// Execute blocks until Close drains the queue, so its return IS that drain.
func Execute[P any](ctx context.Context, q *Queue[P], run func(ctx context.Context, trigger string, payload P) Result) {
	for j := range q.Jobs() {
		if ctx.Err() != nil {
			j.Finish(Result{OK: false, Reason: CancelledReason})
			continue
		}
		executeOne(ctx, j, run)
	}
}

// executeOne runs a single job under the exactly-one-Finish guarantee: the
// normal path delivers the callback's outcome, and the panic path delivers a
// failure outcome before panicking with a *PanicError. Whether run returned
// chooses the path, never the recovered value, which is nil for a callback's
// panic(nil) under GODEBUG=panicnil=1. The recovery completes in runRecovered
// first, so the runtime's crash output lists only the *PanicError and never the
// original value.
func executeOne[P any](ctx context.Context, j *Job[P], run func(ctx context.Context, trigger string, payload P) Result) {
	j.Start()
	res, returned, v := runRecovered(ctx, j, run)
	if !returned {
		j.Finish(Result{OK: false, Reason: PanickedReason})
		panic(panicError(v))
	}
	j.Finish(res)
}

// runRecovered calls run and answers its result with returned true, or, when
// run panicked, returned false and the value it panicked with.
func runRecovered[P any](ctx context.Context, j *Job[P], run func(ctx context.Context, trigger string, payload P) Result) (res Result, returned bool, panicked any) {
	defer func() { panicked = recover() }()
	res = run(ctx, j.Trigger, j.Payload)
	return res, true, nil
}
