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

// Add counts n pushes for person in the hour ending at hourEnd (from
// HourEnd). It refuses nothing: the caller asks Left before it decides.
func (c *Cap) Add(person string, hourEnd time.Time, n int) {
	if c.hours == nil {
		c.hours = map[string]capHour{}
	}
	h := c.hours[person]
	if !h.end.Equal(hourEnd) {
		h = capHour{end: hourEnd}
	}
	h.count += n
	c.hours[person] = h
}

// Left answers how many pushes person may still take in the hour ending at
// hourEnd, counting nothing.
func (c *Cap) Left(person string, hourEnd time.Time) int {
	if h, ok := c.hours[person]; ok && h.end.Equal(hourEnd) {
		return CapPerHour - h.count
	}
	return CapPerHour
}
