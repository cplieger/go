package policy

import (
	"testing"
	"time"
	_ "time/tzdata"
)

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatalf("LoadLocation(%s) = %v", name, err)
	}
	return loc
}

func utc(month time.Month, day, hour, minute int) time.Time {
	return time.Date(2026, month, day, hour, minute, 0, 0, time.UTC)
}

func TestFoldWindow(t *testing.T) {
	paris := zone(t, "Europe/Paris")
	cases := []struct {
		name            string
		now, start, end time.Time
		window          time.Duration
		align           bool
	}{
		{
			name: "unaligned runs its window from now", now: utc(time.March, 10, 9, 17), window: 10 * time.Minute,
			start: utc(time.March, 10, 9, 17), end: utc(time.March, 10, 9, 27),
		},
		{
			// 10:20 CET is 09:20 UTC; the window is 10:00 to 11:00 CET.
			name: "aligned to the local hour", now: utc(time.March, 10, 9, 20), window: time.Hour, align: true,
			start: utc(time.March, 10, 9, 0), end: utc(time.March, 10, 10, 0),
		},
		{
			// 23:30 CET is 22:30 UTC; the window ends at the next local midnight.
			name: "aligned across midnight", now: utc(time.March, 10, 22, 30), window: time.Hour, align: true,
			start: utc(time.March, 10, 22, 0), end: utc(time.March, 10, 23, 0),
		},
		{
			name: "aligned to the local day", now: utc(time.March, 10, 15, 0), window: 24 * time.Hour, align: true,
			start: utc(time.March, 9, 23, 0), end: utc(time.March, 10, 23, 0),
		},
		{
			// 29 Mar 2026: 02:00 CET is skipped, so 01:00 CET (00:00 UTC) runs
			// to 03:00 CEST (01:00 UTC), one hour of elapsed time.
			name: "the window before a skipped start runs on", now: utc(time.March, 29, 0, 30), window: time.Hour, align: true,
			start: utc(time.March, 29, 0, 0), end: utc(time.March, 29, 1, 0),
		},
		{
			name: "the first window after the change", now: utc(time.March, 29, 1, 10), window: time.Hour, align: true,
			start: utc(time.March, 29, 1, 0), end: utc(time.March, 29, 2, 0),
		},
		{
			// 25 Oct 2026: 02:00 CEST (00:00 UTC) runs to 03:00 CET (02:00 UTC),
			// two hours, the repeated 02:00 counting once.
			name: "a start in the repeated hour, first pass", now: utc(time.October, 25, 0, 30), window: time.Hour, align: true,
			start: utc(time.October, 25, 0, 0), end: utc(time.October, 25, 2, 0),
		},
		{
			name: "a start in the repeated hour, second pass", now: utc(time.October, 25, 1, 30), window: time.Hour, align: true,
			start: utc(time.October, 25, 0, 0), end: utc(time.October, 25, 2, 0),
		},
		{
			// 02:10 CET (01:10 UTC) is after 02:30 CEST (00:30 UTC), the latest
			// start's first occurrence.
			name: "a half-hour window in the second pass", now: utc(time.October, 25, 1, 10), window: 30 * time.Minute, align: true,
			start: utc(time.October, 25, 0, 30), end: utc(time.October, 25, 2, 0),
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			start, end := FoldWindow(c.now, paris, c.window, c.align)
			if !start.Equal(c.start) || !end.Equal(c.end) {
				t.Errorf("FoldWindow(%v) = %v to %v, want %v to %v", c.now, start.UTC(), end.UTC(), c.start, c.end)
			}
		})
	}
}

func TestHourEnd(t *testing.T) {
	cases := []struct {
		name, zone string
		now, want  time.Time
	}{
		{name: "a whole-hour zone", zone: "Europe/Paris", now: utc(time.March, 10, 9, 20), want: utc(time.March, 10, 10, 0)},
		// 15:50 IST is 10:20 UTC; 16:00 IST is 10:30 UTC.
		{name: "a half-hour zone", zone: "Asia/Kolkata", now: utc(time.March, 10, 10, 20), want: utc(time.March, 10, 10, 30)},
		{name: "the hour before a skipped one", zone: "Europe/Paris", now: utc(time.March, 29, 0, 15), want: utc(time.March, 29, 1, 0)},
		{name: "the repeated hour", zone: "Europe/Paris", now: utc(time.October, 25, 0, 15), want: utc(time.October, 25, 2, 0)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := HourEnd(c.now, zone(t, c.zone)); !got.Equal(c.want) {
				t.Errorf("HourEnd(%v) = %v, want %v", c.now, got.UTC(), c.want)
			}
		})
	}
}
