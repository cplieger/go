package scheduler

import (
	"encoding/binary"
	"testing"
	"time"
	// Europe/Paris must load on a host with no zoneinfo.
	_ "time/tzdata"
)

func TestCadenceBounds(t *testing.T) {
	t.Run("the zero value has no interval", func(t *testing.T) {
		if every, ok := (Cadence{}).Every(); ok || every != 0 {
			t.Errorf("Cadence{}.Every() = %v, %v; want 0, false", every, ok)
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
			if got, want := c.next(at(time.March, 10, 12, 0), 0.5), at(time.March, 11, 1, 30); !got.Equal(want) {
				t.Fatalf("next(10 Mar 12:00Z, jitter 0.5) = %v, want exactly %v", got, want)
			}
		}
	})

	t.Run("an interval counts from the end", func(t *testing.T) {
		x := at(time.March, 10, 1, 40)
		if got, want := Scheduled(time.Hour).next(x, 0), x.Add(time.Hour); !got.Equal(want) {
			t.Errorf("Scheduled(1h).next(x, 0) = %v, want %v", got, want)
		}
	})

	t.Run("a clock that rolls back over midnight never repeats a day's run", func(t *testing.T) {
		// A rollback from +14:00 to -12:00 at 11:00Z on 2 November 2030 takes
		// the clock from 3 November 01:00 back to 1 November 23:00, after 3
		// November's midnight came at 10:00Z.
		wide := Daily(0, 0, oneTransition(t, time.Date(2030, time.November, 2, 11, 0, 0, 0, time.UTC), 14*3600, -12*3600))
		late := time.Date(2030, time.November, 2, 11, 30, 0, 0, time.UTC)
		// 2 and 3 November have had their midnight, so the next is that of the 4th.
		if got, want := wide.next(late, 0), time.Date(2030, time.November, 4, 12, 0, 0, 0, time.UTC); !got.Equal(want) {
			t.Errorf("next(%v) = %v, want %v", late, got, want)
		}
	})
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
