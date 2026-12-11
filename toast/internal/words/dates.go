package words

import (
	"strconv"
	"time"
	"unicode/utf8"
)

// DateForms render a time in one language: names in time.Weekday and
// time.Month order, and three patterns with {time}, {weekday}, {day},
// {month} and {year}.
type DateForms struct {
	Week     string
	Date     string
	Year     string
	Weekdays [7]string
	Months   [12]string
}

// Date renders t in loc against the reader's now: {time} alone on the same
// local date, Week within 6 local dates of it, Date further off in the same
// year, and Year in another year. The days compare as local dates.
func Date(t, now time.Time, loc *time.Location, f *DateForms) string {
	t, now = t.In(loc), now.In(loc)
	clock := twoDigits(t.Hour()) + ":" + twoDigits(t.Minute())
	days := localDay(t) - localDay(now)
	switch {
	case days == 0:
		return clock
	case days >= -6 && days <= 6:
		return Render(f.Week, map[string]string{"weekday": f.Weekdays[t.Weekday()], "time": clock})
	case t.Year() == now.Year():
		return Render(f.Date, map[string]string{"day": strconv.Itoa(t.Day()), "month": f.Months[t.Month()-1]})
	default:
		return Render(f.Year, map[string]string{
			"day": strconv.Itoa(t.Day()), "month": f.Months[t.Month()-1], "year": strconv.Itoa(t.Year()),
		})
	}
}

// localDay numbers t's local date, so two dates' difference counts days
// whatever the hours and a daylight-saving change between them.
func localDay(t time.Time) int64 {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix() / 86400
}

func twoDigits(n int) string {
	if n < 10 {
		return "0" + strconv.Itoa(n)
	}
	return strconv.Itoa(n)
}

// Widest answers the widest of t's four renderings in runes, in UTC: the
// width a budget must allow for a time whatever the reader's now.
func Widest(t time.Time, f *DateForms) string {
	t = t.UTC()
	sameYear := time.Date(t.Year(), time.December, 31, 12, 0, 0, 0, time.UTC)
	if t.Month() > time.June {
		sameYear = time.Date(t.Year(), time.January, 1, 12, 0, 0, 0, time.UTC)
	}
	var widest string
	for _, now := range []time.Time{t, t.AddDate(0, 0, 3), sameYear, t.AddDate(2, 0, 0)} {
		if s := Date(t, now, time.UTC, f); utf8.RuneCountInString(s) > utf8.RuneCountInString(widest) {
			widest = s
		}
	}
	return widest
}
