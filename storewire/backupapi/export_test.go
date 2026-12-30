package backupapi

import "time"

// Act makes c busy with a call that acts until end is called.
func Act(c *Calls) (end func()) { c.acting.Lock(); return c.acting.Unlock }

// Hang makes c wait for a folder that does not answer until answer is called.
func Hang(c *Calls) (answer func()) {
	wait := make(chan struct{})
	_, _ = soon(&c.hung, time.Millisecond, func() (struct{}, error) { <-wait; return struct{}{}, nil })
	return func() { close(wait) }
}
