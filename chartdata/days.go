package chartdata

import (
	"slices"
	"time"
)

// LastDays returns the first instant of each of the last n calendar days of
// zone at now, today among them, and then of tomorrow: n+1 instants, each
// later than the one before. A day lasts from its instant to the next one,
// which is 23 or 25 hours where the clocks change. It begins at its first
// instant also where that is not midnight, or where midnight comes twice: an
// hour the clocks repeat across midnight is the later day's. A date that zone
// left out is no day of it.
//
// The first instant is a start [NewCalendarFrame] takes, and each pair is a
// bin for [NewBinsFrame]. A caller bounds an n that comes from outside.
func LastDays(now time.Time, zone *time.Location, n int) []time.Time {
	y, m, d := now.In(zone).Date()
	days := make([]time.Time, 0, max(n, 0)+1)
	for next := d + 1; len(days) == 0; next++ {
		days = appendDay(days, y, m, next, zone)
	}
	for ; len(days) < cap(days); d-- {
		days = appendDay(days, y, m, d, zone)
	}
	slices.Reverse(days)
	return days
}

// appendDay adds the first instant of a day, unless zone left the date out.
func appendDay(days []time.Time, y int, m time.Month, d int, zone *time.Location) []time.Time {
	noon := time.Date(y, m, d, 12, 0, 0, 0, zone)
	if noon.Day() != time.Date(y, m, d, 12, 0, 0, 0, time.UTC).Day() {
		return days
	}
	// Between two changes of the clocks the date holds from its midnight, or
	// from the change, so the earliest such stretch has its first instant.
	first := noon
	for at := noon; ; {
		since, until := at.ZoneBounds()
		_, offset := at.Zone()
		start := time.Date(y, m, d, 0, 0, -offset, 0, time.UTC).In(zone)
		if !since.IsZero() && since.After(start) {
			start = since
		}
		if start.Day() == noon.Day() && (until.IsZero() || start.Before(until)) {
			first = start
		}
		// A bound that lies after its own instant would go on for ever.
		if since.IsZero() || since.After(at) || noon.Sub(since) > 36*time.Hour {
			return append(days, first)
		}
		at = since.Add(-1)
	}
}
