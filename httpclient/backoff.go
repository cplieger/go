package httpclient

import (
	"cmp"
	"time"
)

// Backoff is a wait that grows while something keeps failing: its step doubles from
// Floor to Cap. The zero value goes from a second to a minute. Keep one for each loop;
// it is not safe for concurrent use.
type Backoff struct {
	// Spread turns the step into the wait. Nil is [JitteredBackoff], so that callers
	// which failed together do not come back together. A test can set one that returns
	// the step.
	Spread func(step time.Duration) time.Duration
	// Floor is the first step. Zero or below means a second.
	Floor time.Duration
	// Cap is the longest step. Zero or below means a minute, and one below Floor
	// means Floor.
	Cap time.Duration

	step time.Duration
}

// Next returns the wait before the next try, for [SleepCtx], and doubles the step.
func (b *Backoff) Next() time.Duration {
	floor := cmp.Or(max(b.Floor, 0), time.Second)
	longest := max(cmp.Or(max(b.Cap, 0), time.Minute), floor)
	b.step = min(max(SafeDouble(b.step), floor), longest)
	if b.Spread != nil {
		return b.Spread(b.step)
	}
	return JitteredBackoff(b.step)
}

// Reset starts over at Floor. Call it after a success.
func (b *Backoff) Reset() { b.step = 0 }
