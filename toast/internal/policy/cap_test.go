package policy

import (
	"testing"
	"time"
)

func TestCap(t *testing.T) {
	hour := utc(time.March, 10, 10, 0)
	takeN := func(c *Cap, person string, end time.Time, n int) int {
		taken := 0
		for range n {
			if c.Take(person, end) {
				taken++
			}
		}
		return taken
	}
	t.Run("20 pushes in an hour, then none", func(t *testing.T) {
		var c Cap
		if got := takeN(&c, "ada", hour, 25); got != CapPerHour {
			t.Errorf("took %d of 25, want %d", got, CapPerHour)
		}
	})
	t.Run("the next hour starts again", func(t *testing.T) {
		var c Cap
		takeN(&c, "ada", hour, 25)
		if got := takeN(&c, "ada", hour.Add(time.Hour), 25); got != CapPerHour {
			t.Errorf("took %d in the next hour, want %d", got, CapPerHour)
		}
	})
	t.Run("each person has their own", func(t *testing.T) {
		var c Cap
		takeN(&c, "ada", hour, 25)
		if !c.Take("bob", hour) {
			t.Error("Take(bob) = false after ada's cap, want true")
		}
	})
	t.Run("an hour end in another zone's form", func(t *testing.T) {
		var c Cap
		takeN(&c, "ada", hour, CapPerHour)
		if c.Take("ada", hour.In(zone(t, "Europe/Paris"))) {
			t.Error("Take() = true for the same instant in another location, want false")
		}
	})
}
