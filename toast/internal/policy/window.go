package policy

import "time"

const day = 24 * time.Hour

// FoldWindow answers the window a fold opens at now. An unaligned window
// runs window from now. An aligned one starts at the latest wall-clock
// multiple of window after local midnight in loc and ends at the next: a
// start a daylight-saving change skips is absent, so the window before it
// runs on, and a start in a repeated hour counts once, at its first
// occurrence. window must divide 24 hours when align is set.
func FoldWindow(now time.Time, loc *time.Location, window time.Duration, align bool) (start, end time.Time) {
	if !align {
		return now, now.Add(window)
	}
	date := localDate(now, loc)
	starts := alignedStarts(date.AddDate(0, 0, -1), loc, window)
	starts = append(starts, alignedStarts(date, loc, window)...)
	starts = append(starts, alignedStarts(date.AddDate(0, 0, 1), loc, window)...)
	for i, s := range starts {
		if s.After(now) {
			if i == 0 {
				return now, s
			}
			return starts[i-1], s
		}
	}
	return now, now.Add(window)
}

// HourEnd answers the end of the clock hour, in loc, that holds now, by
// the aligned-window rules, so a capped row's hour is the one a person's
// clock shows.
func HourEnd(now time.Time, loc *time.Location) time.Time {
	_, end := FoldWindow(now, loc, time.Hour, true)
	return end
}

// alignedStarts answers date's present aligned starts in loc, earliest
// first; date is a local date held as midnight UTC.
func alignedStarts(date time.Time, loc *time.Location, window time.Duration) []time.Time {
	starts := make([]time.Time, 0, int(day/window))
	for off := time.Duration(0); off < day; off += window {
		if t, ok := firstAt(date.Add(off), loc); ok {
			starts = append(starts, t)
		}
	}
	return starts
}

// firstAt answers the first instant whose wall clock in loc reads wall,
// held as UTC; false when a daylight-saving change skips it.
// time.Date leaves the choice in a gap or a repeat unspecified, so each
// offset in force within a day of wall is tried.
func firstAt(wall time.Time, loc *time.Location) (time.Time, bool) {
	var first time.Time
	found := false
	for _, probe := range [...]time.Time{wall.Add(-day), wall, wall.Add(day)} {
		_, off := probe.In(loc).Zone()
		t := wall.Add(-time.Duration(off) * time.Second)
		if sameWall(t.In(loc), wall) && (!found || t.Before(first)) {
			first, found = t, true
		}
	}
	return first, found
}

func sameWall(local, wall time.Time) bool {
	y, m, d := local.Date()
	wy, wm, wd := wall.Date()
	return y == wy && m == wm && d == wd && local.Hour() == wall.Hour() &&
		local.Minute() == wall.Minute() && local.Second() == wall.Second()
}

// localDate answers t's date in loc as midnight UTC.
func localDate(t time.Time, loc *time.Location) time.Time {
	y, m, d := t.In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}
