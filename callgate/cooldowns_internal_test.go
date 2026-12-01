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

func TestCooldownStartKeepsNothingUncounted(t *testing.T) {
	c := NewCooldowns(map[string]time.Duration{"rescan": 2 * time.Minute, "off": 0})
	c.Start("off", "item-1", OutcomeOK)
	c.Start("unknown", "item-1", OutcomeOK)
	c.Start("rescan", "item-1", Outcome(0))
	if len(c.until) != 0 {
		t.Errorf("entries after Starts with no cooldown = %v, want none", c.until)
	}
}

func TestCooldownStartDropsExpiredKeys(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := NewCooldowns(map[string]time.Duration{"rescan": 2 * time.Minute})
		c.Start("rescan", "item-1", OutcomeOK)
		time.Sleep(2 * time.Minute)
		c.Start("rescan", "item-2", OutcomeOK)
		if _, kept := c.until[cooldownKey{"rescan", "item-1"}]; kept || len(c.until) != 1 {
			t.Errorf("entries after a later Start = %v, want only item-2's", c.until)
		}
	})
}
