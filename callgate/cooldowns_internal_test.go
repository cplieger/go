package callgate

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestCooldownEntryGoneAfterDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := NewCooldowns(map[string]time.Duration{"rescan": 2 * time.Minute})
		c.Start("rescan", "item-1", OutcomeOK)
		if len(c.until) != 1 {
			t.Fatalf("entries after Start = %d, want 1", len(c.until))
		}
		time.Sleep(2 * time.Minute)
		_ = c.Check("rescan", "item-1")
		if len(c.until) != 0 {
			t.Errorf("entries after the deadline's Check = %d, want 0", len(c.until))
		}
	})
}
