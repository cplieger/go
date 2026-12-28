// Package policy holds toast's delivery rules as pure functions of the time
// they are given: aligned fold windows, digest triggers, the hourly cap, the
// replacement coalescing, the remaining TTL and the retry schedules. It reads
// no clock and no store, so the loops and their tests decide what now is.
package policy

import "time"

// coalesce is the least time between two pushes of one subject's
// replacements; the in-app surfaces carry every change at once.
const coalesce = 2 * time.Minute

// CoalesceAt answers when a replacement may push: now, or coalesce after
// the subject's last push when that is later.
func CoalesceAt(lastPush, now time.Time) time.Time {
	if at := lastPush.Add(coalesce); at.After(now) {
		return at
	}
	return now
}

// RemainingTTL answers the push TTL left at now for a toast that expires
// at expires, in whole seconds; false when under 1 s is left, because a
// push host takes a whole second at least.
func RemainingTTL(expires, now time.Time) (time.Duration, bool) {
	left := expires.Sub(now).Truncate(time.Second)
	return left, left >= time.Second
}

// An unlocked delivery makes at most unlockedAttempts attempts, all within
// unlockedBudget of the first.
const (
	unlockedAttempts = 3
	unlockedBudget   = 60 * time.Second
)

// The waits after each failed attempt: an unlocked delivery uses the first
// two, and a locked one goes on through the rest and then hourly.
var retryWaits = [...]time.Duration{
	2 * time.Second, 8 * time.Second, time.Minute, 5 * time.Minute, 30 * time.Minute,
}

// Retry is one failed attempt, from which NextAttempt reads the next.
type Retry struct {
	First      time.Time     // the delivery's first attempt
	Now        time.Time     // the failed attempt
	Expires    time.Time     // the toast's TTL end
	RetryAfter time.Duration // the push host's Retry-After, 0 for none
	Attempts   int           // attempts made, the failed one included
	Locked     bool
}

// NextAttempt answers when the delivery tries again: after its schedule's
// wait or the Retry-After, whichever is longer. It answers false when the
// delivery is out of attempts: an unlocked one after 3, or when the next
// would fall more than 60 s after its first; a locked one when the next
// would not come before its TTL ends.
func NextAttempt(r *Retry) (time.Time, bool) {
	wait := time.Hour
	if i := r.Attempts - 1; i >= 0 && i < len(retryWaits) {
		wait = retryWaits[i]
	}
	wait = max(wait, r.RetryAfter)
	next := r.Now.Add(wait)
	return next, InBudget(r.First, next, r.Expires, r.Locked) && (r.Locked || r.Attempts < unlockedAttempts)
}

// InBudget reports whether a delivery first tried at first may try again
// at next: a locked one before its TTL ends at expires, an unlocked one
// within 60 s of its first attempt.
func InBudget(first, next, expires time.Time, locked bool) bool {
	if locked {
		return next.Before(expires)
	}
	return !next.After(first.Add(unlockedBudget))
}
