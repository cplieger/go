package callgate

import (
	"time"
)

// Cooldowns is the per (action, item) cooldown.
type Cooldowns struct{}

// NewCooldowns builds the cooldowns, d naming each action's duration.
func NewCooldowns(d map[string]time.Duration) *Cooldowns {
	return &Cooldowns{}
}

// Check reports whether (action, item) may run now, else until when not.
func (c *Cooldowns) Check(action, item string) (until time.Time, ok bool) {
	return time.Time{}, false
}

// Start starts (action, item)'s cooldown for outcome o.
func (c *Cooldowns) Start(action, item string, o Outcome) {}
