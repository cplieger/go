package toasttest

import (
	"time"

	"github.com/cplieger/go/toast/internal/clock"
)

// Clock is the injected time a Harness and its store share.
type Clock struct{ m *clock.Manual }

// NewClock answers a Clock reading start.
func NewClock(start time.Time) *Clock { return &Clock{m: clock.NewManual(start)} }

// Now answers the clock's reading.
func (c *Clock) Now() time.Time { return c.m.Now() }

// Advance moves the time and runs nothing, for a test's gap with no Harness
// running, such as a restart.
func (c *Clock) Advance(d time.Duration) { c.m.Advance(d) }
