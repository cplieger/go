package scheduler

import "time"

// Cadence is how one scheduled scope is timed: Scheduled on an interval, Daily
// at a wall-clock time, or TriggerOnly, whose jobs come only from requests.
// The zero value is TriggerOnly. Two cadences built from the same calls are
// equal (==); a Daily one compares its location by pointer.
type Cadence struct {
	loc    *time.Location // nil unless Daily
	every  time.Duration
	retry  time.Duration
	minute int // Daily's minute of the day in loc, 0 to 1439
}

// Scheduled is a job every interval, an interval under 1 second raised to it.
// The executor jitters each wake ±10 %, and RunLoop by LoopOptions.Jitter.
func Scheduled(every time.Duration) Cadence {
	return Cadence{every: max(every, time.Second)}
}

// Daily is a job each day at hour:minute on the wall clock in loc (nil is
// UTC), never jittered: a run that waited or ran long does not move the next.
// A time in a spring daylight-saving gap runs at the first instant after it,
// and one in an autumn repeat runs once, at the first. An hour or minute out
// of range normalises as time.Date does. == compares loc by pointer, so reuse
// one *time.Location per zone: Schedule with a separately loaded copy counts
// as a cadence change. time.LoadLocation answers a new pointer on each call,
// except for "", "UTC" and "Local".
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

// Retry sets how long after a moving end whose work was not done (failed or
// skipped) the next wake comes, instead of the interval. d is raised to 1
// second and capped at the interval (24 hours for Daily); the last call wins.
// A TriggerOnly cadence ignores it. Retry moves only the next wake, never the
// scope's deadline, and a Daily retry never comes after the next due instant.
func (c Cadence) Retry(d time.Duration) Cadence {
	if c.every == 0 {
		return c
	}
	c.retry = min(max(d, time.Second), c.every)
	return c
}

// TriggerOnly is the cadence with no timer and no deadline.
func TriggerOnly() Cadence {
	return Cadence{}
}

// Every reports the interval, and false for TriggerOnly. For Daily it answers
// 24 hours, the nominal period: Daily's instants are the wall-clock time, not
// that interval from the end.
func (c Cadence) Every() (time.Duration, bool) {
	return c.every, c.every > 0
}

// wait is how long after an end the next wake comes on an interval cadence:
// Retry's d when the work was not done and Retry is set, else the interval; 0
// for TriggerOnly.
func (c Cadence) wait(done bool) time.Duration {
	if !done && c.retry > 0 {
		return c.retry
	}
	return c.every
}

// Next is the instant of the next wake after from, an end or a base. done
// reports whether the end's work was done; pass true for a base. On an
// interval it is from plus the wait, Retry's after a not-done end where set,
// else the interval, spread by JitteredDelay's fraction jitter. On Daily it
// is the first due instant strictly after from, or from plus Retry when that
// comes first after a not-done end, never jittered. A TriggerOnly cadence has
// no wake and answers from, so check Every first.
func (c Cadence) Next(from time.Time, done bool, jitter float64) time.Time {
	if c.loc == nil {
		return from.Add(JitteredDelay(c.wait(done), jitter))
	}
	due := c.dueAfter(from)
	if !done && c.retry > 0 {
		if r := from.Add(c.retry); r.Before(due) {
			return r
		}
	}
	return due
}

// Anchor is the instant a deadline counts from for an end or base at at: at
// itself, or for Daily the most recent due instant at or before it. Retry
// never moves it.
func (c Cadence) Anchor(at time.Time) time.Time {
	if c.loc == nil {
		return at
	}
	// The search starts two days ahead: real zone offsets differ by well
	// under 48 hours, so a clock that rolls back across midnight leaves at's
	// local date at most two days behind a date whose instant is due.
	day := at.In(c.loc)
	due := c.dueOn(day.Year(), day.Month(), day.Day()+2)
	for i := 1; due.After(at); i++ {
		due = c.dueOn(day.Year(), day.Month(), day.Day()+2-i)
	}
	return due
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
