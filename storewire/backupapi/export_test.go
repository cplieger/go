package backupapi

import (
	"sync/atomic"
	"time"

	"github.com/cplieger/go/sqlitestore/backup"
)

// RefusedOf is what the list says of a backup that the store judges so.
func RefusedOf(f backup.Fit) Refused { return refusedOf(f) }

// ActAlone makes c busy with a call that acts until end is called.
func ActAlone(c *Calls) (end func()) { c.acting.Lock(); return c.acting.Unlock }

// MakeHangs is an attempt to make a backup that does not get as far as the first file.
func MakeHangs(c *Calls) {
	c.attempts = append(c.attempts, Attempt{Attempt: "hangs", Began: time.Now()})
}

// Hang makes c wait for a folder that does not answer until answer is called.
func Hang(c *Calls) (answer func()) {
	wait := make(chan struct{})
	for _, n := range []*atomic.Int32{&c.hung, &c.looking} {
		_, _ = soon(n, time.Millisecond, func() (struct{}, error) { <-wait; return struct{}{}, nil })
	}
	return func() { close(wait) }
}
