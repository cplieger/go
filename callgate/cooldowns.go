package callgate

import (
	"time"
)

// Cooldowns is the per (action, item) cooldown.
type Cooldowns struct {
	d     map[string]time.Duration
	until map[cooldownKey]time.Time
}

type cooldownKey struct{ action, item string }

// NewCooldowns builds the cooldowns, d naming each action's duration.
func NewCooldowns(d map[string]time.Duration) *Cooldowns {
	return &Cooldowns{d: d, until: map[cooldownKey]time.Time{}}
}

// Check answers nil when (action, item) may run now, else its
// cooldown_active refusal.
func (c *Cooldowns) Check(action, item string) error {
	return errNotBuilt
}

// Start starts (action, item)'s cooldown for outcome o.
func (c *Cooldowns) Start(action, item string, o Outcome) {}
