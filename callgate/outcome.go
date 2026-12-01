package callgate

import (
	"context"
	"errors"
	"fmt"

	"github.com/cplieger/go/httpclient"
)

// Outcome is whether an action's write ran.
type Outcome uint8

// The outcomes.
const (
	OutcomeOK      Outcome = iota + 1 // the write was accepted
	OutcomeRefused                    // the write did not run: nothing was sent, or the upstream itself refused it
	OutcomeUnknown                    // the write may have run
)

// Result is an action's outcome with what decided it.
type Result struct {
	// Err is the action's error, nil for OutcomeOK.
	Err error
	// Answer is the classifier's reading of Err, zero for OutcomeOK and
	// for a refusal made before anything was sent.
	Answer  Answer
	Outcome Outcome
}

// OutcomeOf decides whether a write that answered err, classified a, ran:
// nil is OutcomeOK, a gate refusal anywhere in err OutcomeRefused (Act
// answers OutcomeUnknown instead when Wrap sent an attempt of the action
// before refusing its retry), then an
// Unsure answer OutcomeUnknown, an answer that refused OutcomeRefused, and
// a Transient answer by its attribution or cause. It needs no Binding, so a
// write that crosses no gate builds its own Answer. An answer of no Kind is
// OutcomeUnknown.
func OutcomeOf(err error, a Answer) Outcome {
	if err == nil {
		return OutcomeOK
	}
	if _, ok := errors.AsType[*RefusedError](err); ok {
		return OutcomeRefused
	}
	if a.Unsure {
		return OutcomeUnknown
	}
	switch a.Kind {
	case OK, Refused, Limited, Deferred:
		return OutcomeRefused
	case Transient:
		// A proxy's 502 or 504 can follow a forwarded request.
		if a.Status != 0 {
			if a.Attributed {
				return OutcomeRefused
			}
			return OutcomeUnknown
		}
		// These fail before a request byte is written.
		switch a.Cause {
		case httpclient.CauseDNS, httpclient.CauseRefused, httpclient.CauseTLS:
			return OutcomeRefused
		}
	}
	return OutcomeUnknown
}

// Act runs fn, one write, once as a call of class c (Person for a press,
// Background for the app's own loop) and answers whether it ran. Admission,
// the slots and learning are Call's. A ctx cancelled before the send sends
// nothing (OutcomeRefused with ctx's error); fn runs on ctx's values and
// deadline without its cancel, so a caller who leaves after the send never
// makes it unknown, and a fn cut by the deadline is OutcomeUnknown. fn must
// send at most one attempt: the gate cannot see a retry inside it. Held
// answers OutcomeRefused with ErrActionClass and runs nothing.
func (b *Binding) Act(ctx context.Context, c Class, fn func(context.Context) error) Result {
	if c == Held {
		return Result{Outcome: OutcomeRefused, Err: ErrActionClass}
	}
	end, err := b.run(ctx, c, true, fn)
	b.g.observeCall(c, end.result, end.took)
	switch {
	case err == nil:
		return Result{Outcome: OutcomeOK}
	case !end.ran:
		return Result{Outcome: OutcomeRefused, Err: err}
	case end.sent && end.answer.Unsure:
		// A retry refused after a sent attempt: that attempt may have run.
		return Result{Outcome: OutcomeUnknown, Answer: end.answer, Err: err}
	}
	return Result{Outcome: OutcomeOf(err, end.answer), Answer: end.answer, Err: err}
}

// sendContext is ctx's values and deadline without its cancel.
func sendContext(ctx context.Context) (context.Context, context.CancelFunc) {
	sctx := context.WithoutCancel(ctx)
	if deadline, ok := ctx.Deadline(); ok {
		return context.WithDeadline(sctx, deadline)
	}
	return sctx, func() {}
}

// Settle runs reread when r is OutcomeUnknown and answers what it shows,
// any other r coming back as it is: done is OutcomeOK, with no error and no
// answer; not done keeps r, since an accepted write can still land later; a
// failed reread keeps r with the reread's error joined to r.Err; a nil
// reread, for an action with no re-read, keeps r. It never
// turns an unknown outcome into OutcomeRefused: only an answer shows a write
// did not run. It needs no Binding; an upstream reread passes its own gate
// at the action's class.
func Settle(ctx context.Context, r Result, reread func(context.Context) (done bool, err error)) Result { //nolint:gocritic // hugeParam: Settle answers a Result from the one Act returned, and a value leaves the caller's unchanged
	if r.Outcome != OutcomeUnknown || reread == nil {
		return r
	}
	done, err := reread(ctx)
	switch {
	case err != nil:
		r.Err = errors.Join(r.Err, fmt.Errorf("callgate: the re-read failed: %w", err))
		return r
	case done:
		return Result{Outcome: OutcomeOK}
	}
	return r
}
