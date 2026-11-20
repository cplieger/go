package callgate

import (
	"context"
)

// Outcome is whether an action's write ran.
type Outcome uint8

// The outcomes.
const (
	OutcomeOK      Outcome = iota + 1 // the write was accepted
	OutcomeRefused                    // the write did not run
	OutcomeUnknown                    // the write may have run
)

// Result is an action's outcome with what decided it.
type Result struct {
	Err     error
	Answer  Answer
	Outcome Outcome
}

// OutcomeOf decides whether a write that answered err, classified a, ran.
func OutcomeOf(err error, a Answer) Outcome {
	return 0
}

// Act runs fn, one write, once as a call of class c.
func (b *Binding) Act(ctx context.Context, c Class, fn func(context.Context) error) Result {
	return Result{}
}

// Settle runs reread when r is OutcomeUnknown.
func Settle(ctx context.Context, r Result, reread func(context.Context) (done bool, err error)) Result {
	return Result{}
}
