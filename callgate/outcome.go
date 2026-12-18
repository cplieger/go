package callgate

import (
	"context"
	"errors"
	"fmt"

	"github.com/cplieger/go/callgate/internal/errtree"
	"github.com/cplieger/go/httpclient/v2"
)

// Outcome is whether an action's write ran.
type Outcome uint8

// The outcomes.
const (
	OutcomeOK      Outcome = iota + 1 // the write was accepted, by the caller's reading of its answer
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

// Error is r's error for a handler to return: nil for OutcomeOK; for
// OutcomeUnknown, r.Err wrapped with ErrOutcomeUnknown, or the write_redirect
// refusal alone when r.Err holds one, so it keeps its own code past a refused
// re-read Settle joined; for any other outcome, r.Err. A write handler
// returns Settle(ctx, r, reread).Error().
func (r Result) Error() error { //nolint:gocritic // hugeParam: r is the Result Act returned, and a value receiver lets Settle(...).Error() chain
	switch r.Outcome {
	case OutcomeOK:
		return nil
	case OutcomeUnknown:
		if re, ok := errtree.Find(r.Err, isRedirect); ok {
			return re
		}
		if r.Err == nil {
			return ErrOutcomeUnknown
		}
		return fmt.Errorf("%w: %w", ErrOutcomeUnknown, r.Err)
	}
	return r.Err
}

// OutcomeOf decides whether a write that answered err, classified a, ran:
// nil is OutcomeOK, a write_redirect refusal anywhere in err, which follows
// a write that may have run, OutcomeUnknown, any other gate refusal
// OutcomeRefused, then an Unsure answer OutcomeUnknown, an answer that
// refused OutcomeRefused, and a Transient answer by its attribution or
// cause. It needs no Binding, so a write that crosses no gate builds its
// own Answer. An answer of no Kind is OutcomeUnknown.
func OutcomeOf(err error, a Answer) Outcome {
	if err == nil {
		return OutcomeOK
	}
	if errors.Is(err, ErrWriteRedirect) {
		return OutcomeUnknown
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
		if unsent(a.Cause) {
			return OutcomeRefused
		}
	}
	return OutcomeUnknown
}

func isRedirect(re *RefusedError) bool { return re != nil && re.Code == CodeWriteRedirect }

// unsent reports a cause that fails before a request byte is written.
func unsent(c httpclient.Cause) bool {
	switch c {
	case httpclient.CauseDNS, httpclient.CauseRefused, httpclient.CauseTLS:
		return true
	default:
		return false
	}
}

// Act runs fn, one write, once as a call of class c (Person for a press,
// Background for the app's own loop) and answers whether it ran (docs/actions.md);
// Call's admission, slots and learning apply. A ctx cancelled before the send
// sends nothing; fn then runs on ctx's values and deadline without its cancel.
// Act sees only the attempts fn sends through this gate's Wrap or Admit, and
// tells a write by Config.WriteOf or the Attempt's fact, which must be known
// for every attempt that may write. Like Call's, fn must not call its own
// gate. Held answers OutcomeRefused with ErrActionClass.
func (b *Binding) Act(ctx context.Context, c Class, fn func(context.Context) error) Result {
	if c == Held {
		return Result{Outcome: OutcomeRefused, Err: ErrActionClass}
	}
	end, err := b.run(ctx, c, true, fn)
	b.g.observeCall(c, end.result, end.took)
	var o Outcome
	switch tr := end.trail; {
	case err == nil:
		return Result{Outcome: OutcomeOK}
	case !end.ran:
		return Result{Outcome: OutcomeRefused, Err: err}
	case tr.write.ok:
		o = tr.followed
		w := tr.write
		if tr.afterWrite || !w.answered {
			o = lessSure(o, w.outcome)
		}
		if !tr.afterWrite {
			// fn's error is the last write's own answer, read with its
			// attribution.
			o = lessSure(o, OutcomeOf(err, end.answer))
		}
		if _, gated := errors.AsType[*RefusedError](err); end.answer.Unsure && !gated {
			o = OutcomeUnknown
		}
	case tr.last.ok:
		o = OutcomeRefused
	default:
		o = OutcomeOf(err, end.answer)
	}
	return Result{Outcome: o, Answer: end.answer, Err: err}
}

// lessSure is the outcome of two failed writes' outcomes: OutcomeUnknown
// when either may have run, else OutcomeRefused.
func lessSure(a, b Outcome) Outcome {
	if a == OutcomeUnknown || b == OutcomeUnknown {
		return OutcomeUnknown
	}
	return OutcomeRefused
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
