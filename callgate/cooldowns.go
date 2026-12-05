package callgate

import (
	"maps"
	"sync"
	"time"
)

// Cooldowns is the cooldown per (action, item): a key's deadline starts when
// its write was accepted or may have run, and Check refuses the key until
// then or until Clear. Two actions on one item keep separate keys. The app calls Check and
// Start under the item's lock, so a second request cannot pass Check before
// the first sets its deadline. State is in memory and a restart forgets it.
type Cooldowns struct {
	d     map[string]time.Duration
	until map[cooldownKey]time.Time
	mu    sync.Mutex
}

type cooldownKey struct{ action, item string }

// NewCooldowns builds the cooldowns, d naming each action's duration; an
// action d does not name, or names with no duration above 0, has none.
func NewCooldowns(d map[string]time.Duration) *Cooldowns {
	return &Cooldowns{d: maps.Clone(d), until: map[cooldownKey]time.Time{}}
}

// Check answers nil when (action, item) may run now, else a
// *RefusedError{Code: CodeCooldownActive} whose Until is the key's deadline.
func (c *Cooldowns) Check(action, item string) error {
	k := cooldownKey{action, item}
	c.mu.Lock()
	defer c.mu.Unlock()
	until, ok := c.until[k]
	if !ok {
		return nil
	}
	if !time.Now().Before(until) {
		delete(c.until, k)
		return nil
	}
	return &RefusedError{Code: CodeCooldownActive, Until: until}
}

// Start starts (action, item)'s cooldown when o is OutcomeOK or
// OutcomeUnknown, never on OutcomeRefused, so a refused write can be fixed
// and sent again at once.
func (c *Cooldowns) Start(action, item string, o Outcome) {
	if o != OutcomeOK && o != OutcomeUnknown {
		return
	}
	d := c.d[action]
	if d <= 0 {
		return
	}
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	// A key no Check asks again would stay for the process otherwise.
	maps.DeleteFunc(c.until, func(_ cooldownKey, until time.Time) bool { return !now.Before(until) })
	c.until[cooldownKey{action, item}] = now.Add(d)
}

// Clear ends (action, item)'s cooldown, so the next Check passes and the next
// Start starts a new one.
func (c *Cooldowns) Clear(action, item string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.until, cooldownKey{action, item})
}

// ClearAll is Clear of every key.
func (c *Cooldowns) ClearAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.until)
}
