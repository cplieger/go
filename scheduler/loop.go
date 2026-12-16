package scheduler

import (
	"context"
	"math"
	"math/rand/v2"
	"time"
)

// LoopOptions configures RunLoop. Cadence must be Scheduled or Daily; Last,
// Jitter and Scheduled are optional.
type LoopOptions struct {
	// Last is when the last run that counts ended, zero for none: pass
	// Stamp.LastRun so a restart keeps the schedule, or time.Now() to count
	// the first wake from now. RunLoop does not cap a future Last.
	Last time.Time
	// Scheduled, when set, is called with the time the job will run each time
	// RunLoop arms its timer, on RunLoop's goroutine after the arm, so a
	// Scheduled still running at that time delays that run only.
	Scheduled func(next time.Time)
	// Cadence times the runs. Its Retry is unused, since a job reports no
	// result; RunLoop returns at once on TriggerOnly.
	Cadence Cadence
	// Jitter spreads each wait of an interval cadence, the first included,
	// uniformly across ±(Jitter × interval), so instances restarted together
	// do not reach a shared upstream at once; a Daily cadence never jitters.
	// 0 or less (NaN included) disables it; 1 or more uses the full band.
	Jitter float64
}

// RunLoop runs job, passing it ctx, on opts.Cadence until ctx is cancelled:
// at once when the cadence's next instant after opts.Last has passed, else at
// that instant, then each next instant after the previous run ended. It
// returns once the running job has returned, so its return is a completed
// drain. Runs never overlap in-process; guard cross-process overlap with
// TryLock inside the job. A panic in job is not recovered. It covers
// ModeBuiltin only.
func RunLoop(ctx context.Context, job func(ctx context.Context), opts LoopOptions) {
	if _, ok := opts.Cadence.Every(); !ok {
		return
	}

	last := opts.Last
	for {
		now := time.Now()
		next := opts.Cadence.Next(last, true, opts.Jitter)
		if next.Before(now) {
			next = now
		}
		timer := time.NewTimer(next.Sub(now))
		if opts.Scheduled != nil {
			opts.Scheduled(next)
		}
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			// A fired timer and a cancelled context can both be ready in the
			// same iteration (select picks a ready case at random), so re-check
			// the stop request before launching a run that would race the drain.
			if ctx.Err() != nil {
				return
			}
			job(ctx)
		}
		last = time.Now()
	}
}

// JitteredDelay returns a delay drawn uniformly from the whole nanoseconds in
// [interval−spread, interval+spread), RunLoop's jitter, where spread is
// fraction×interval truncated to a whole nanosecond. A fraction that is not
// positive (NaN included), a non-positive interval or a spread that truncates
// to zero returns interval; a fraction of 1 or more uses [0, 2×interval). A
// band that would pass the largest Duration ends there, exclusive.
func JitteredDelay(interval time.Duration, fraction float64) time.Duration {
	lo, span := jitterBand(interval, fraction)
	// #nosec G404 -- scheduling jitter, not a security-sensitive value.
	return lo + rand.N(span)
}

// jitterBand is JitteredDelay's band [lo, lo+span), span at least 1.
func jitterBand(interval time.Duration, fraction float64) (lo, span time.Duration) {
	if !(fraction > 0) || interval <= 0 {
		return interval, 1
	}
	spread := interval
	if f := fraction * float64(interval); f < float64(interval) {
		spread = time.Duration(f)
	}
	return interval - spread, max(spread+min(spread, math.MaxInt64-interval), 1)
}
