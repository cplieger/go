package job

import "time"

// Cadence is when a kind starts by itself, counted from the end of its last
// run; one that never ran starts at once. The zero value never does.
type Cadence struct {
	loc    *time.Location // of Daily, else nil
	every  time.Duration
	retry  time.Duration
	minute int // of the day, for Daily
}

// Every starts d after the last end, a second at least.
func Every(d time.Duration) Cadence { return Cadence{every: max(d, time.Second)} }

// Daily starts each day at hour:minute on the clock in loc, nil for UTC. On
// the day a clock skips that time it starts right after the gap, and on the
// day it comes twice, at the first one.
func Daily(hour, minute int, loc *time.Location) Cadence {
	if loc == nil {
		loc = time.UTC
	}
	const day = 24 * 60
	return Cadence{loc: loc, every: 24 * time.Hour, minute: ((hour*60+minute)%day + day) % day}
}

// Retry starts d after a run that failed or was cancelled or interrupted, if
// that is sooner.
func (c Cadence) Retry(d time.Duration) Cadence {
	c.retry = max(d, time.Second)
	return c
}

func (c Cadence) timed() bool { return c.every > 0 }

// next is the next start after a run that ended at end.
func (c Cadence) next(end time.Time, done bool) time.Time {
	at := end.Add(c.every)
	if c.loc != nil {
		day := end.In(c.loc)
		at = c.on(day.Year(), day.Month(), day.Day())
		for i := 1; !at.After(end); i++ {
			at = c.on(day.Year(), day.Month(), day.Day()+i)
		}
	}
	if again := end.Add(c.retry); !done && c.retry > 0 && again.Before(at) {
		return again
	}
	return at
}

// on is when Daily starts on that day. time.Date does not say which it takes
// when the clock shows a time twice or never, so the change of the clock
// nearby is looked at.
func (c Cadence) on(y int, m time.Month, d int) time.Time {
	at := time.Date(y, m, d, 0, c.minute, 0, 0, c.loc)
	shows := at.Hour()*60 + at.Minute()
	start, end := at.ZoneBounds()
	switch {
	case shows > c.minute: // skipped, and at lies after the gap
		return start
	case shows < c.minute: // skipped, and at lies before it
		return end
	case start.IsZero():
		return at
	}
	_, now := at.Zone()
	_, before := start.Add(-time.Second).Zone()
	if first := at.Add(time.Duration(now-before) * time.Second); first.Before(start) && now < before {
		return first
	}
	return at
}
