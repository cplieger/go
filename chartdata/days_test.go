package chartdata_test

import (
	"slices"
	"testing"
	"time"

	"github.com/cplieger/go/chartdata/v2"
	"github.com/cplieger/go/measure/v3"
)

func zoneOf(t *testing.T, name string) *time.Location {
	t.Helper()
	zone, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return zone
}

func TestLastDays(t *testing.T) {
	tests := []struct {
		name, zone, now string
		want            []string
		n               int
	}{
		{
			"the night after the clocks went back", "Europe/Paris", "2026-10-25T23:30:00Z",
			[]string{"2026-10-23T22:00:00Z", "2026-10-24T22:00:00Z", "2026-10-25T23:00:00Z", "2026-10-26T23:00:00Z"},
			3,
		},
		{
			"a day that begins at one o'clock", "America/Sao_Paulo", "2018-11-04T12:00:00Z",
			[]string{"2018-11-03T03:00:00Z", "2018-11-04T03:00:00Z", "2018-11-05T02:00:00Z"},
			2,
		},
		{
			"a day with two midnights", "America/Havana", "2024-11-03T12:00:00Z",
			[]string{"2024-11-02T04:00:00Z", "2024-11-03T04:00:00Z", "2024-11-04T05:00:00Z"},
			2,
		},
		{
			// The clocks went from 00:01 back to 23:01.
			"a day that began for a minute, and then again", "America/St_Johns", "2006-10-29T12:00:00Z",
			[]string{"2006-10-28T02:30:00Z", "2006-10-29T02:30:00Z", "2006-10-30T03:30:00Z"},
			2,
		},
		{
			// 30 December 2011 never was on Samoa.
			"a date the zone left out", "Pacific/Apia", "2011-12-31T12:00:00Z",
			[]string{"2011-12-29T10:00:00Z", "2011-12-30T10:00:00Z", "2011-12-31T10:00:00Z", "2012-01-01T10:00:00Z"},
			3,
		},
		{
			"tomorrow, where the zone leaves it out", "Pacific/Apia", "2011-12-30T09:00:00Z",
			[]string{"2011-12-29T10:00:00Z", "2011-12-30T10:00:00Z"},
			1,
		},
		{"no day", "UTC", "2026-12-30T12:00:00Z", []string{"2026-12-31T00:00:00Z"}, 0},
		{"fewer than none", "UTC", "2026-12-30T12:00:00Z", []string{"2026-12-31T00:00:00Z"}, -3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339, tt.now)
			if err != nil {
				t.Fatal(err)
			}
			got := chartdata.LastDays(now, zoneOf(t, tt.zone), tt.n)
			if len(got) != len(tt.want) {
				t.Fatalf("got %d instants, want %d: %v", len(got), len(tt.want), got)
			}
			for i, at := range got {
				if s := at.UTC().Format(time.RFC3339); s != tt.want[i] {
					t.Errorf("%d: %s, want %s", i, s, tt.want[i])
				}
			}
		})
	}
}

// The minutes of a year say themselves when each of its days begins.
func TestLastDays_everyDayOfAYear(t *testing.T) {
	for name, year := range map[string]int{
		"Africa/Cairo": 2026, "America/Havana": 2024, "America/Santiago": 2026, "America/Sao_Paulo": 2018,
		"America/St_Johns": 2006, "Asia/Amman": 2021, "Asia/Beirut": 2026, "Asia/Kathmandu": 2026,
		"Atlantic/Azores": 2026, "Australia/Lord_Howe": 2026, "Europe/Paris": 2026, "Pacific/Apia": 2011, "UTC": 2026,
	} {
		t.Run(name, func(t *testing.T) {
			zone := zoneOf(t, name)
			// The first instant of each date, in the order they come.
			var all []time.Time
			seen := map[string]bool{}
			end := time.Date(year+1, 1, 3, 0, 0, 0, 0, time.UTC)
			for at := time.Date(year-1, 12, 30, 0, 0, 0, 0, time.UTC); at.Before(end); at = at.Add(time.Minute) {
				if day := at.In(zone).Format(time.DateOnly); !seen[day] {
					seen[day] = true
					all = append(all, at)
				}
			}
			now := time.Date(year, 12, 31, 12, 0, 0, 0, zone)
			tomorrow := slices.IndexFunc(all, now.Before)
			want := all[tomorrow-360 : tomorrow+1]
			if got := chartdata.LastDays(now, zone, 360); !slices.EqualFunc(got, want, time.Time.Equal) {
				t.Errorf("got %v\nwant %v", got, want)
			}
		})
	}
}

func TestLastDays_startsACalendar(t *testing.T) {
	zone := zoneOf(t, "America/Havana")
	days := chartdata.LastDays(time.Date(2024, 11, 3, 12, 0, 0, 0, zone), zone, 1)
	if _, err := chartdata.NewCalendarFrame(measure.NewGauge("runs", "Runs.", measure.UnitCount), zone.String(), days[0], []float64{1}); err != nil {
		t.Error(err)
	}
}
