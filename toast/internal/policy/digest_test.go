package policy

import (
	"testing"
	"time"
)

func TestDigestDue(t *testing.T) {
	paris := zone(t, "Europe/Paris")
	nine := LocalTime{Hour: 9}
	halfTwo := LocalTime{Hour: 2, Minute: 30}
	cases := []struct {
		name      string
		now, last time.Time
		at        LocalTime
		want      bool
	}{
		// 08:59 CET is 07:59 UTC.
		{name: "before its time", now: utc(time.March, 10, 7, 59), at: nine, want: false},
		{name: "at its time", now: utc(time.March, 10, 8, 0), at: nine, want: true},
		{name: "later the same date", now: utc(time.March, 10, 17, 0), at: nine, want: true},
		{name: "delivered today", now: utc(time.March, 10, 17, 0), last: utc(time.March, 10, 8, 0), at: nine, want: false},
		{name: "delivered yesterday", now: utc(time.March, 10, 8, 0), last: utc(time.March, 9, 8, 0), at: nine, want: true},
		{
			// 23:30 UTC on 9 Mar is 00:30 CET on 10 Mar: today, locally.
			name: "delivered today in the zone, yesterday in UTC", now: utc(time.March, 10, 8, 0),
			last: utc(time.March, 9, 23, 30), at: nine, want: false,
		},
		// 29 Mar 2026: 02:30 CET never shows; 01:59 CET is 00:59 UTC and
		// 03:00 CEST is 01:00 UTC.
		{name: "a skipped time, the minute before the gap", now: utc(time.March, 29, 0, 59), at: halfTwo, want: false},
		{name: "a skipped time, the first minute after", now: utc(time.March, 29, 1, 0), at: halfTwo, want: true},
		// 25 Oct 2026: 02:30 shows at 00:30 UTC (CEST) and 01:30 UTC (CET).
		{name: "a repeated time, its first occurrence", now: utc(time.October, 25, 0, 30), at: halfTwo, want: true},
		{
			name: "a repeated time, its second occurrence", now: utc(time.October, 25, 1, 30),
			last: utc(time.October, 25, 0, 30), at: halfTwo, want: false,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := DigestDue(c.now, paris, c.at, c.last); got != c.want {
				t.Errorf("DigestDue(%v, %v, last %v) = %v, want %v", c.now, c.at, c.last, got, c.want)
			}
		})
	}
}
