package policy

import "time"

// LocalTime is a wall-clock time of day.
type LocalTime struct{ Hour, Minute int }

// DigestDue answers whether a digest that triggers at at in loc is due at
// now, when its group last delivered at last (zero for never): the local
// clock has reached at today, and last is not on today's local date. A
// time a daylight-saving change skips is due at the first minute after
// it, and one in a repeated hour once.
func DigestDue(now time.Time, loc *time.Location, at LocalTime, last time.Time) bool {
	local := now.In(loc)
	if local.Hour()*60+local.Minute() < at.Hour*60+at.Minute {
		return false
	}
	return last.IsZero() || !SameDate(last, now, loc)
}

// SameDate answers whether a and b fall on one local date in loc.
func SameDate(a, b time.Time, loc *time.Location) bool {
	return localDate(a, loc).Equal(localDate(b, loc))
}
