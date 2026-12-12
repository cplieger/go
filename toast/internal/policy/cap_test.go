package policy

import (
	"testing"
	"time"
)

func TestCap(t *testing.T) {
	hour := utc(time.March, 10, 10, 0)
	t.Run("Left counts down to none within the hour", func(t *testing.T) {
		var c Cap
		if got := c.Left("ada", hour); got != CapPerHour {
			t.Errorf("Left of a new person = %d, want %d", got, CapPerHour)
		}
		c.Add("ada", hour, 3)
		if got := c.Left("ada", hour); got != CapPerHour-3 {
			t.Errorf("Left after 3 = %d, want %d", got, CapPerHour-3)
		}
		if got := c.Left("ada", hour); got != CapPerHour-3 {
			t.Errorf("a second Left = %d, want it to count nothing", got)
		}
		c.Add("ada", hour, CapPerHour-3)
		if got := c.Left("ada", hour); got != 0 {
			t.Errorf("Left after %d = %d, want 0", CapPerHour, got)
		}
	})
	t.Run("the next hour starts again", func(t *testing.T) {
		var c Cap
		c.Add("ada", hour, CapPerHour)
		if got := c.Left("ada", hour.Add(time.Hour)); got != CapPerHour {
			t.Errorf("Left in the next hour = %d, want %d", got, CapPerHour)
		}
		c.Add("ada", hour.Add(time.Hour), 1)
		if got := c.Left("ada", hour.Add(time.Hour)); got != CapPerHour-1 {
			t.Errorf("Left after 1 in the next hour = %d, want %d", got, CapPerHour-1)
		}
	})
	t.Run("each person has their own", func(t *testing.T) {
		var c Cap
		c.Add("ada", hour, CapPerHour)
		if got := c.Left("bob", hour); got != CapPerHour {
			t.Errorf("Left(bob) = %d after ada's cap, want %d", got, CapPerHour)
		}
	})
	t.Run("an hour end in another zone's form", func(t *testing.T) {
		var c Cap
		c.Add("ada", hour, CapPerHour)
		if got := c.Left("ada", hour.In(zone(t, "Europe/Paris"))); got != 0 {
			t.Errorf("Left = %d for the same instant in another location, want 0", got)
		}
	})
}
