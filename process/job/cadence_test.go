package job

import (
	"testing"
	"time"
	_ "time/tzdata" // the test needs Paris on every machine
)

func TestCadence(t *testing.T) {
	paris, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		t.Fatal(err)
	}
	// Paris: one hour before UTC in winter, two in summer; in 2000 the clock
	// changed on 26 March and on 29 October at 01:00 UTC.
	at := func(m time.Month, d, h, minute int) time.Time {
		return time.Date(2000, m, d, h, minute, 0, 0, time.UTC)
	}
	night := Daily(2, 30, paris)
	for _, tt := range []struct {
		name string
		c    Cadence
		end  time.Time
		done bool
		want time.Time
	}{
		{"every hour", Every(time.Hour), at(3, 1, 12, 0), true, at(3, 1, 13, 0)},
		{"every hour, failed", Every(time.Hour), at(3, 1, 12, 0), false, at(3, 1, 13, 0)},
		{"too often", Every(0), at(3, 1, 12, 0), true, at(3, 1, 12, 0).Add(time.Second)},
		{"failed, again sooner", Every(time.Hour).Retry(5 * time.Minute), at(3, 1, 12, 0), false, at(3, 1, 12, 5)},
		{"done, not sooner", Every(time.Hour).Retry(5 * time.Minute), at(3, 1, 12, 0), true, at(3, 1, 13, 0)},
		{"failed, again never later", Every(time.Hour).Retry(5 * time.Hour), at(3, 1, 12, 0), false, at(3, 1, 13, 0)},
		{"daily, in UTC", Daily(2, 30, nil), at(3, 10, 12, 0), true, at(3, 11, 2, 30)},
		{"daily, an hour before midnight", Daily(-1, 0, nil), at(3, 10, 12, 0), true, at(3, 10, 23, 0)},
		{"daily, 26 o'clock", Daily(26, 30, nil), at(3, 10, 12, 0), true, at(3, 11, 2, 30)},
		{"daily, later today", Daily(23, 0, nil), at(3, 10, 12, 0), true, at(3, 10, 23, 0)},
		{"daily, ended at that minute", Daily(12, 0, nil), at(3, 10, 12, 0), true, at(3, 11, 12, 0)},
		{"daily, a day early in UTC", Daily(0, 30, paris), at(3, 10, 12, 0), true, at(3, 10, 23, 30)},
		{"daily, failed", night.Retry(15 * time.Minute), at(3, 10, 1, 40), false, at(3, 10, 1, 55)},
		{"daily, failed just before", Daily(2, 0, nil).Retry(30 * time.Minute), at(3, 10, 1, 40), false, at(3, 10, 2, 0)},
		{"winter", night, at(3, 24, 12, 0), true, at(3, 25, 1, 30)},
		{"summer", night, at(3, 26, 12, 0), true, at(3, 27, 0, 30)},
		{"the night the clock skips it", night, at(3, 25, 12, 0), true, at(3, 26, 1, 0)},
		{"the night it comes twice", night, at(10, 28, 12, 0), true, at(10, 29, 0, 30)},
		{"not at the second one", night, at(10, 29, 0, 30), true, at(10, 30, 1, 30)},
		{"nor after it", night, at(10, 29, 1, 40), true, at(10, 30, 1, 30)},
	} {
		if got := tt.c.next(tt.end, tt.done); !got.Equal(tt.want) {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
	if (Cadence{}).timed() || (Cadence{}).Retry(time.Minute).timed() || !night.timed() {
		t.Error("only Every and Daily start by themselves")
	}
}

// Whatever the zone and the hour, Daily starts exactly once on each day of
// the clock there.
func TestDailyEverywhere(t *testing.T) {
	for _, zone := range []string{"Europe/Paris", "America/New_York", "America/St_Johns", "Australia/Lord_Howe", "Africa/Cairo", "America/Santiago", "Asia/Tehran", "Pacific/Apia", "Antarctica/Troll"} {
		t.Run(zone, func(t *testing.T) {
			t.Parallel()
			loc, err := time.LoadLocation(zone)
			if err != nil {
				t.Fatal(err)
			}
			for minute := 0; minute < 24*60; minute += 15 {
				c := Daily(minute/60, minute%60, loc)
				end := time.Date(2009, 1, 1, 0, 0, 0, 0, time.UTC)
				last := ""
				for end.Year() < 2013 {
					next := c.next(end, true)
					gap := next.Sub(end)
					day := next.In(loc).Format(time.DateOnly)
					if day == last || last != "" && (gap < 19*time.Hour || gap > 49*time.Hour) {
						t.Fatalf("%s %02d:%02d: after %v comes %v", zone, minute/60, minute%60, end.In(loc), next.In(loc))
					}
					end, last = next, day
				}
			}
		})
	}
}
