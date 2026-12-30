package callgate

import (
	"context"
	"errors"
	"fmt"
	"net/http"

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
	// Answer is what the call learned of fn's error: the classifier's
	// reading, or for a gate refusal the lesson of the attempt before it,
	// zero when that teaches nothing. When the gate sees ctx ended after fn
	// failed, unless a refusal or Transient lesson was already applied, Err
	// is ctx's and Answer is Transient with its cause, keeping the
	// classifier's Unsure. Zero for OutcomeOK and for an action refused
	// before fn ran.
	Answer  Answer
	Outcome Outcome
}

// Error is r's error for a handler to return: nil for OutcomeOK; for
// OutcomeUnknown, r.Err wrapped with ErrOutcomeUnknown, or the write_redirect
// refusal alone, with ErrWriteRedirect as its Err, when r.Err shows one, so
// it keeps its own code past a refused re-read Settle joined; for any other
// outcome, r.Err. A write handler returns Settle(ctx, r, reread).Error().
func (r Result) Error() error {
	switch r.Outcome {
	case OutcomeOK:
		return nil
	case OutcomeUnknown:
		if re := redirectIn(r.Err); re != nil {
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
// nil is OutcomeOK, a write_redirect refusal or its sentinel anywhere in
// err, which follows a write that may have run, OutcomeUnknown, any other gate refusal
// OutcomeRefused, then an Unsure answer and a 301, 302 or 303
// OutcomeUnknown, an answer that refused OutcomeRefused, and a Transient answer
// by its attribution or, without a status, by [httpclient.Unsent]. err must come
// from one send: a write sent more than once has an outcome for each. It needs no
// Binding, so a write that crosses no gate builds its own Answer. An answer of no
// Kind is OutcomeUnknown.
func OutcomeOf(err error, a Answer) Outcome {
	if err == nil {
		return OutcomeOK
	}
	if redirectIn(err) != nil {
		return OutcomeUnknown
	}
	if _, ok := refusalIn(err); ok {
		return OutcomeRefused
	}
	if a.Unsure {
		return OutcomeUnknown
	}
	if redirectsWrite(a.Status) {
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
		if httpclient.Unsent(err) {
			return OutcomeRefused
		}
	}
	return OutcomeUnknown
}

// redirectsWrite reports a status that is the usual answer to a write that ran, whose
// result stands at another address.
func redirectsWrite(status int) bool {
	return status == http.StatusMovedPermanently || status == http.StatusFound || status == http.StatusSeeOther
}

// Act runs fn, one write, once as a call of class c (Person for a press,
// Background for the app's own loop) and answers whether it ran (docs/actions.md);
// Call's admission, slots and learning apply. A ctx that ends before fn is
// called runs nothing; fn runs on ctx's values and deadline without its cancel.
// Act sees only the attempts fn sends through this gate's Wrap or Admit, and
// tells a write by Config.WriteOf or the Attempt's fact, which must be known
// for every attempt that may write. Like Call's, fn must not call its own
// gate. An attempt it makes after it returned is refused. Held answers
// OutcomeRefused with ErrActionClass.
func (b *Binding) Act(ctx context.Context, c Class, fn func(context.Context) error) Result {
	if c == Held {
		return Result{Outcome: OutcomeRefused, Err: ErrActionClass}
	}
	end, err := b.run(ctx, c, true, fn)
	b.g.observeCall(c, end.result, end.took)
	var o Outcome
	own := &end.own
	switch tr := end.trail; {
	case err == nil:
		return Result{Outcome: OutcomeOK}
	case !end.ran:
		return Result{Outcome: OutcomeRefused, Err: err}
	case tr.write.ok:
		o = tr.followed
		w := tr.write
		// fn's error speaks for the last write only as its answer, read with
		// its attribution: no attempt followed the write or was under way
		// beside it, and the error carries the write's own status. Any other
		// can be another call's, a fault after the answer or a gate's refusal.
		// Then what the write met decides, and only the classifier's doubt of
		// fn's error moves it, but for a deferred follow-up, never sent.
		deferred := own.answer.Kind == Deferred
		_, refusal := refusalIn(own.err)
		switch {
		case !tr.afterWrite && !tr.beside && !deferred && !refusal && w.answered && own.answer.Status == w.status:
			o = lessSure(o, OutcomeOf(own.err, own.answer))
		case !deferred && doubted(own.err, own.answer):
			o = OutcomeUnknown
		default:
			o = lessSure(o, w.outcome)
		}
	case tr.last.ok, tr.heldBack(): // no write was let through
		o = OutcomeRefused
	default:
		o = OutcomeOf(own.err, own.answer)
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
// failed reread keeps r with the reread's error joined to r.Err, and so
// does a ctx already ended, which runs no reread; a nil reread keeps r. Only
// an answer shows a write did not run, so Settle never turns an unknown
// outcome into OutcomeRefused. It needs no Binding; an upstream reread
// passes its own gate at the action's class.
func Settle(ctx context.Context, r Result, reread func(context.Context) (done bool, err error)) Result {
	if r.Outcome != OutcomeUnknown || reread == nil {
		return r
	}
	if err := ctx.Err(); err != nil {
		r.Err = errors.Join(r.Err, err)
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
