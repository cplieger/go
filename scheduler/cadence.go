package scheduler

import "time"

// Cadence is how a loop is timed: Scheduled on an interval, or Daily at a
// wall-clock time. The zero value has no run. Two cadences built from the same
// calls are equal (==); a Daily one compares its location by pointer.
type Cadence struct {
	loc    *time.Location // nil unless Daily
	every  time.Duration
	minute int // Daily's minute of the day in loc, 0 to 1439
}

// Scheduled is a job every interval, an interval under 1 second raised to it.
// RunLoop spreads it by LoopOptions.Jitter.
func Scheduled(every time.Duration) Cadence {
	return Cadence{every: max(every, time.Second)}
}

// Daily is a job each day at hour:minute on the wall clock in loc (nil is
// UTC), never jittered: a run that waited or ran long does not move the next.
// A time in a spring daylight-saving gap runs at the first instant after it,
// and one in an autumn repeat runs once, at the first. An hour or minute out
// of range normalises as time.Date does. == compares loc by pointer, and
// time.LoadLocation answers a new pointer on each call, except for "", "UTC"
// and "Local".
func Daily(hour, minute int, loc *time.Location) Cadence {
	if loc == nil {
		loc = time.UTC
	}
	m := (hour%24*60 + minute%(24*60)) % (24 * 60)
	if m < 0 {
		m += 24 * 60
	}
	return Cadence{loc: loc, every: 24 * time.Hour, minute: m}
}

// Every reports the interval, and false for the zero Cadence. For Daily it answers
// 24 hours, the nominal period: Daily's instants are the wall-clock time, not
// that interval from the end.
func (c Cadence) Every() (time.Duration, bool) {
	return c.every, c.every > 0
}

// next is the instant of the next run after from: on an interval from plus the interval,
// spread by JitteredDelay's fraction jitter, and on Daily the first due instant strictly
// after from, never jittered.
func (c Cadence) next(from time.Time, jitter float64) time.Time {
	if c.loc == nil {
		return from.Add(JitteredDelay(c.every, jitter))
	}
	return c.dueAfter(from)
}

// dueAfter is Daily's first due instant strictly after at.
func (c Cadence) dueAfter(at time.Time) time.Time {
	day := at.In(c.loc)
	due := c.dueOn(day.Year(), day.Month(), day.Day())
	for i := 1; !due.After(at); i++ {
		due = c.dueOn(day.Year(), day.Month(), day.Day()+i)
	}
	return due
}

// dueOn is Daily's due instant on day y-mo-d in loc (d may be out of range, as
// time.Date allows). time.Date answers a time "correct in one of the two zones
// involved in the transition" without saying which, so a gap answers the
// transition instant and a repeat the first of its two instants here.
func (c Cadence) dueOn(y int, mo time.Month, d int) time.Time {
	want := time.Date(y, mo, d, c.minute/60, c.minute%60, 0, 0, time.UTC)
	t := time.Date(y, mo, d, c.minute/60, c.minute%60, 0, 0, c.loc)
	start, end := t.ZoneBounds()
	if got := wall(t, c.loc); !got.Equal(want) {
		if got.After(want) {
			return start
		}
		return end
	}
	if start.IsZero() {
		return t
	}
	_, off := t.Zone()
	_, before := start.Add(-time.Nanosecond).Zone()
	if before > off {
		first := t.Add(-time.Duration(before-off) * time.Second)
		if first.Before(start) && wall(first, c.loc).Equal(want) {
			return first
		}
	}
	return t
}

// wall is t's wall clock in loc, written as a UTC time so two readings compare.
func wall(t time.Time, loc *time.Location) time.Time {
	l := t.In(loc)
	return time.Date(l.Year(), l.Month(), l.Day(), l.Hour(), l.Minute(), l.Second(), l.Nanosecond(), time.UTC)
}
