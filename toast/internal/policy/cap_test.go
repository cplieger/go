package policy

import (
	"testing"
	"time"
)

func TestCap(t *testing.T) {
	hour := utc(time.March, 10, 10, 0)
	t.Run("Left counts down to none within the hour", func(t *testing.T) {
		var c Cap
		if got := c.Left("ada", hour); got != capPerHour {
			t.Errorf("Left of a new person = %d, want %d", got, capPerHour)
		}
		c.Add("ada", hour, 3)
		if got := c.Left("ada", hour); got != capPerHour-3 {
			t.Errorf("Left after 3 = %d, want %d", got, capPerHour-3)
		}
		if got := c.Left("ada", hour); got != capPerHour-3 {
			t.Errorf("a second Left = %d, want it to count nothing", got)
		}
		c.Add("ada", hour, capPerHour-3)
		if got := c.Left("ada", hour); got != 0 {
			t.Errorf("Left after %d = %d, want 0", capPerHour, got)
		}
	})
	t.Run("the next hour starts again", func(t *testing.T) {
		var c Cap
		c.Add("ada", hour, capPerHour)
		if got := c.Left("ada", hour.Add(time.Hour)); got != capPerHour {
			t.Errorf("Left in the next hour = %d, want %d", got, capPerHour)
		}
		c.Add("ada", hour.Add(time.Hour), 1)
		if got := c.Left("ada", hour.Add(time.Hour)); got != capPerHour-1 {
			t.Errorf("Left after 1 in the next hour = %d, want %d", got, capPerHour-1)
		}
	})
	t.Run("each person has their own", func(t *testing.T) {
		var c Cap
		c.Add("ada", hour, capPerHour)
		if got := c.Left("bob", hour); got != capPerHour {
			t.Errorf("Left(bob) = %d after ada's cap, want %d", got, capPerHour)
		}
	})
	t.Run("an hour end in another zone's form", func(t *testing.T) {
		var c Cap
		c.Add("ada", hour, capPerHour)
		if got := c.Left("ada", hour.In(zone(t, "Europe/Paris"))); got != 0 {
			t.Errorf("Left = %d for the same instant in another location, want 0", got)
		}
	})
}
