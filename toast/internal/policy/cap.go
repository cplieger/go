package policy

import "time"

// CapPerHour is how many pushes a person gets in one clock hour; the
// locked kinds and Critical toasts are exempt and never count.
const CapPerHour = 20

// Cap counts each person's pushes in their current clock hour. The zero
// value is ready; it is not safe for concurrent use.
type Cap struct {
	hours map[string]capHour
}

type capHour struct {
	end   time.Time
	count int
}

// Take counts one push for person in the hour ending at hourEnd (from
// HourEnd) and answers true, or answers false and counts nothing when the
// person already had CapPerHour pushes in that hour.
func (c *Cap) Take(person string, hourEnd time.Time) bool {
	if c.hours == nil {
		c.hours = map[string]capHour{}
	}
	h := c.hours[person]
	if !h.end.Equal(hourEnd) {
		h = capHour{end: hourEnd}
	}
	if h.count >= CapPerHour {
		return false
	}
	h.count++
	c.hours[person] = h
	return true
}

// Left answers how many pushes person may still take in the hour ending at
// hourEnd, counting nothing.
func (c *Cap) Left(person string, hourEnd time.Time) int {
	if h, ok := c.hours[person]; ok && h.end.Equal(hourEnd) {
		return CapPerHour - h.count
	}
	return CapPerHour
}
