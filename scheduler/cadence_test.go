package scheduler

import (
	"encoding/binary"
	"testing"
	"time"
	// Europe/Paris must load on a host with no zoneinfo.
	_ "time/tzdata"
)

func TestCadenceBounds(t *testing.T) {
	t.Run("the zero value is trigger-only", func(t *testing.T) {
		var zero Cadence
		if zero != TriggerOnly() {
			t.Errorf("Cadence{} = %+v, want TriggerOnly() %+v", zero, TriggerOnly())
		}
		if every, ok := zero.Every(); ok || every != 0 {
			t.Errorf("Cadence{}.Every() = %v, %v; want 0, false", every, ok)
		}
		if got := zero.wait(false); got != 0 {
			t.Errorf("Cadence{}.wait(false) = %v, want 0 (no timer)", got)
		}
	})

	t.Run("scheduled is at least one second", func(t *testing.T) {
		for name, tc := range map[string]struct {
			every, want time.Duration
		}{
			"zero":         {0, time.Second},
			"negative":     {-time.Hour, time.Second},
			"sub-second":   {500 * time.Millisecond, time.Second},
			"one second":   {time.Second, time.Second},
			"fifteen min":  {15 * time.Minute, 15 * time.Minute},
			"one day kept": {24 * time.Hour, 24 * time.Hour},
		} {
			every, ok := Scheduled(tc.every).Every()
			if !ok || every != tc.want {
				t.Errorf("%s: Scheduled(%v).Every() = %v, %v; want %v, true", name, tc.every, every, ok, tc.want)
			}
		}
	})

	t.Run("an end waits the interval without retry", func(t *testing.T) {
		c := Scheduled(24 * time.Hour)
		for _, done := range []bool{true, false} {
			if got := c.wait(done); got != 24*time.Hour {
				t.Errorf("Scheduled(24h).wait(done=%v) = %v, want 24h", done, got)
			}
		}
	})

	t.Run("retry is raised to one second and capped at the interval", func(t *testing.T) {
		for name, tc := range map[string]struct {
			retry, want time.Duration
		}{
			"zero":        {0, time.Second},
			"sub-second":  {10 * time.Millisecond, time.Second},
			"in range":    {15 * time.Minute, 15 * time.Minute},
			"at interval": {time.Hour, time.Hour},
			"over":        {2 * time.Hour, time.Hour},
		} {
			c := Scheduled(time.Hour).Retry(tc.retry)
			if got := c.wait(false); got != tc.want {
				t.Errorf("%s: Scheduled(1h).Retry(%v).wait(false) = %v, want %v", name, tc.retry, got, tc.want)
			}
			if got := c.wait(true); got != time.Hour {
				t.Errorf("%s: Scheduled(1h).Retry(%v).wait(true) = %v, want the interval 1h", name, tc.retry, got)
			}
			if every, ok := c.Every(); !ok || every != time.Hour {
				t.Errorf("%s: Retry changed Every() to %v, %v; want 1h, true", name, every, ok)
			}
		}
	})

	t.Run("the last retry wins", func(t *testing.T) {
		c := Scheduled(time.Hour).Retry(5 * time.Minute).Retry(10 * time.Minute)
		if got := c.wait(false); got != 10*time.Minute {
			t.Errorf("Retry(5m).Retry(10m).wait(false) = %v, want 10m", got)
		}
		if c != Scheduled(time.Hour).Retry(10*time.Minute) {
			t.Errorf("Retry(5m).Retry(10m) = %+v, want it equal to Retry(10m) alone", c)
		}
	})

	t.Run("trigger-only ignores retry", func(t *testing.T) {
		c := TriggerOnly().Retry(15 * time.Minute)
		if c != TriggerOnly() {
			t.Errorf("TriggerOnly().Retry(15m) = %+v, want TriggerOnly()", c)
		}
		if every, ok := c.Every(); ok || every != 0 {
			t.Errorf("TriggerOnly().Retry(15m).Every() = %v, %v; want 0, false", every, ok)
		}
		if got := c.wait(false); got != 0 {
			t.Errorf("TriggerOnly().Retry(15m).wait(false) = %v, want 0", got)
		}
	})
}

func TestDaily(t *testing.T) {
	paris, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		t.Fatal(err)
	}
	at := func(mo time.Month, d, h, m int) time.Time {
		return time.Date(2000, mo, d, h, m, 0, 0, time.UTC)
	}
	c := Daily(2, 30, paris)

	// The EU rule moves the clock on the last Sunday of March and of October at
	// 01:00 UTC: 2000-03-26 (CET +1 to CEST +2) and 2000-10-29 (back).
	t.Run("due instants follow the wall clock", func(t *testing.T) {
		if got, want := c.dueAfter(at(time.March, 24, 12, 0)), at(time.March, 25, 1, 30); !got.Equal(want) {
			t.Errorf("dueAfter(24 Mar 12:00Z) = %v, want %v (02:30 CET)", got, want)
		}
		if got, want := c.dueAfter(at(time.March, 26, 12, 0)), at(time.March, 27, 0, 30); !got.Equal(want) {
			t.Errorf("dueAfter(26 Mar 12:00Z) = %v, want %v (02:30 CEST)", got, want)
		}
	})

	t.Run("the spring gap runs at the first instant after it", func(t *testing.T) {
		if got, want := c.dueAfter(at(time.March, 25, 12, 0)), at(time.March, 26, 1, 0); !got.Equal(want) {
			t.Errorf("dueAfter(25 Mar 12:00Z) = %v, want %v (03:00 CEST)", got, want)
		}
	})

	t.Run("the autumn repeat runs once, at the first", func(t *testing.T) {
		if got, want := c.dueAfter(at(time.October, 28, 12, 0)), at(time.October, 29, 0, 30); !got.Equal(want) {
			t.Errorf("dueAfter(28 Oct 12:00Z) = %v, want %v (the first 02:30, CEST)", got, want)
		}
		if got, want := c.dueAfter(at(time.October, 29, 0, 30)), at(time.October, 30, 1, 30); !got.Equal(want) {
			t.Errorf("dueAfter(29 Oct 00:30Z) = %v, want %v (not the second 02:30)", got, want)
		}
	})

	t.Run("an out-of-range hour or minute normalises as time.Date does", func(t *testing.T) {
		if Daily(26, 30, paris) != c {
			t.Errorf("Daily(26, 30) = %+v, want Daily(2, 30) %+v", Daily(26, 30, paris), c)
		}
		if Daily(3, -30, paris) != c {
			t.Errorf("Daily(3, -30) = %+v, want Daily(2, 30) %+v", Daily(3, -30, paris), c)
		}
		if Daily(-1, 0, paris) != Daily(23, 0, paris) {
			t.Errorf("Daily(-1, 0) = %+v, want Daily(23, 0) %+v", Daily(-1, 0, paris), Daily(23, 0, paris))
		}
		if Daily(0, 150, paris) != c {
			t.Errorf("Daily(0, 150) = %+v, want Daily(2, 30) %+v", Daily(0, 150, paris), c)
		}
	})

	t.Run("a nil location is UTC", func(t *testing.T) {
		if Daily(2, 30, nil) != Daily(2, 30, time.UTC) {
			t.Errorf("Daily(2, 30, nil) = %+v, want Daily(2, 30, time.UTC)", Daily(2, 30, nil))
		}
		if got, want := Daily(2, 30, nil).dueAfter(at(time.March, 10, 12, 0)), at(time.March, 11, 2, 30); !got.Equal(want) {
			t.Errorf("Daily(2, 30, nil).dueAfter(10 Mar 12:00Z) = %v, want %v", got, want)
		}
	})

	t.Run("Every answers 24 hours, true", func(t *testing.T) {
		if every, ok := c.Every(); !ok || every != 24*time.Hour {
			t.Errorf("Daily(2, 30).Every() = %v, %v; want 24h, true", every, ok)
		}
	})

	t.Run("equal cadences compare the location pointer", func(t *testing.T) {
		if Daily(2, 30, paris) != c {
			t.Error("Daily(2, 30, paris) != Daily(2, 30, paris) on one location pointer")
		}
		other, err := time.LoadLocation("Europe/Paris")
		if err != nil {
			t.Fatal(err)
		}
		if Daily(2, 30, other) == c {
			t.Error("Daily on a separately loaded Europe/Paris == Daily on the first copy, want unequal")
		}
		if c == Scheduled(24*time.Hour) {
			t.Error("Daily(2, 30) == Scheduled(24h), want unequal")
		}
	})

	t.Run("no jitter", func(t *testing.T) {
		for range 20 {
			if got, want := c.Next(at(time.March, 10, 12, 0), true, 0.5), at(time.March, 11, 1, 30); !got.Equal(want) {
				t.Fatalf("Next(10 Mar 12:00Z, done, jitter 0.5) = %v, want exactly %v", got, want)
			}
		}
	})

	t.Run("Retry never moves the anchor", func(t *testing.T) {
		end := at(time.March, 10, 1, 40)
		if got, want := c.Retry(15*time.Minute).Next(end, false, 0), at(time.March, 10, 1, 55); !got.Equal(want) {
			t.Errorf("Retry(15m).Next(failed end 01:40Z) = %v, want %v", got, want)
		}
		if got, want := c.Retry(24*time.Hour).Next(end, false, 0), at(time.March, 11, 1, 30); !got.Equal(want) {
			t.Errorf("Retry(24h).Next(failed end 01:40Z) = %v, want the next due instant %v", got, want)
		}
		if got, want := c.Retry(15*time.Minute).Next(end, true, 0), at(time.March, 11, 1, 30); !got.Equal(want) {
			t.Errorf("Retry(15m).Next(done end 01:40Z) = %v, want %v", got, want)
		}
	})

	t.Run("the anchor is the most recent due instant at or before", func(t *testing.T) {
		for name, tc := range map[string]struct{ at, want time.Time }{
			"after the day's instant":  {at(time.March, 10, 1, 40), at(time.March, 10, 1, 30)},
			"at the day's instant":     {at(time.March, 10, 1, 30), at(time.March, 10, 1, 30)},
			"before the day's instant": {at(time.March, 10, 1, 0), at(time.March, 9, 1, 30)},
			"after the spring gap":     {at(time.March, 26, 1, 10), at(time.March, 26, 1, 0)},
		} {
			if got := c.Anchor(tc.at); !got.Equal(tc.want) {
				t.Errorf("%s: Anchor(%v) = %v, want %v", name, tc.at, got, tc.want)
			}
		}
		stJohns, err := time.LoadLocation("America/St_Johns")
		if err != nil {
			t.Fatalf("LoadLocation(America/St_Johns) = %v", err)
		}
		// 2009-11-01: midnight passed at 02:30Z, then at 00:01 local the
		// clock went back to 23:01 on 31 October.
		rolled := time.Date(2009, time.November, 1, 3, 0, 0, 0, time.UTC)
		if got, want := Daily(0, 0, stJohns).Anchor(rolled), time.Date(2009, time.November, 1, 2, 30, 0, 0, time.UTC); !got.Equal(want) {
			t.Errorf("Anchor(%v) after a rollback across midnight = %v, want %v", rolled, got, want)
		}
		// A rollback from +14:00 to -12:00 at 11:00Z on 2 November 2030 takes
		// the clock from 3 November 01:00 back to 1 November 23:00, after 3
		// November's midnight came at 10:00Z.
		wide := Daily(0, 0, oneTransition(t, time.Date(2030, time.November, 2, 11, 0, 0, 0, time.UTC), 14*3600, -12*3600))
		late := time.Date(2030, time.November, 2, 11, 30, 0, 0, time.UTC)
		if got, want := wide.Anchor(late), time.Date(2030, time.November, 2, 10, 0, 0, 0, time.UTC); !got.Equal(want) {
			t.Errorf("Anchor(%v) after a 26-hour rollback = %v, want %v", late, got, want)
		}
		if got := wide.Next(wide.Anchor(late), true, 0); !got.After(late) {
			t.Errorf("Next(Anchor(%v)) = %v, want after it", late, got)
		}
		x := at(time.March, 10, 1, 40)
		if got := Scheduled(time.Hour).Anchor(x); !got.Equal(x) {
			t.Errorf("Scheduled(1h).Anchor(%v) = %v, want it unchanged", x, got)
		}
	})
}

// TestCadenceNextOnAnInterval pins Next and Anchor on an interval cadence, a
// Daily retry that its due instant beats, and TriggerOnly.
func TestCadenceNextOnAnInterval(t *testing.T) {
	t.Parallel()
	x := time.Date(2026, time.March, 10, 1, 40, 0, 0, time.UTC)
	c := Scheduled(time.Hour)
	if got, want := c.Next(x, true, 0), x.Add(time.Hour); !got.Equal(want) {
		t.Errorf("Scheduled(1h).Next(x, done, 0) = %v, want %v", got, want)
	}
	if got, want := c.Retry(10*time.Minute).Next(x, false, 0), x.Add(10*time.Minute); !got.Equal(want) {
		t.Errorf("Retry(10m).Next(x, not done, 0) = %v, want %v", got, want)
	}
	daily := Daily(2, 0, time.UTC).Retry(30 * time.Minute)
	if got, want := daily.Next(x, false, 0.5), x.Add(20*time.Minute); !got.Equal(want) {
		t.Errorf("Daily(2:00).Retry(30m).Next(01:40, not done, 0.5) = %v, want the due instant %v, unjittered", got, want)
	}
	if got := TriggerOnly().Next(x, true, 0.5); !got.Equal(x) {
		t.Errorf("TriggerOnly().Next(x) = %v, want x, since it has no wake", got)
	}
	if got := TriggerOnly().Anchor(x); !got.Equal(x) {
		t.Errorf("TriggerOnly().Anchor(x) = %v, want x", got)
	}
}

// oneTransition is a zone that changes once, at at, from offset before to
// offset after (seconds east of UTC), built as version-1 TZif data.
func oneTransition(t *testing.T, at time.Time, before, after int32) *time.Location {
	t.Helper()
	data := []byte("TZif")
	data = append(data, make([]byte, 16)...)
	for _, n := range []uint32{0, 0, 0, 1, 2, 4} { // isut, isstd, leap, times, types, chars
		data = binary.BigEndian.AppendUint32(data, n)
	}
	data = binary.BigEndian.AppendUint32(data, uint32(int32(at.Unix())))
	data = append(data, 1)
	data = binary.BigEndian.AppendUint32(data, uint32(before))
	data = append(data, 0, 0)
	data = binary.BigEndian.AppendUint32(data, uint32(after))
	data = append(data, 0, 2)
	data = append(data, "A\x00B\x00"...)
	loc, err := time.LoadLocationFromTZData("Test/OneTransition", data)
	if err != nil {
		t.Fatalf("LoadLocationFromTZData = %v", err)
	}
	return loc
}
