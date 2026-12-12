// Package policy holds toast's delivery rules as pure functions of the
// time they are given: looking or away, the away hold, aligned fold
// windows, digest triggers, the hourly cap, the replacement coalescing,
// the remaining TTL and the retry schedules. It reads no clock and no
// store, so the loops and their tests decide what now is.
package policy

import "time"

// LookWindow is how long a looking report counts, and so the away hold
// after the last one.
const LookWindow = 30 * time.Second

// Client is one page's presence: its latest report and its latest report
// that was visible and focused.
type Client struct {
	At          time.Time // the latest report
	LastLooking time.Time // the latest visible and focused report; zero for none
	Looking     bool      // the latest report was visible and focused
}

// Looking answers whether a person is looking at now: one of their pages
// last reported itself visible and focused less than LookWindow before
// now.
func Looking(clients []Client, now time.Time) bool {
	for i := range clients {
		c := &clients[i]
		if c.Looking && now.Before(c.At.Add(LookWindow)) {
			return true
		}
	}
	return false
}

// LastLooking answers the person's latest looking report across their
// pages, zero for none.
func LastLooking(clients []Client) time.Time {
	var last time.Time
	for i := range clients {
		if clients[i].LastLooking.After(last) {
			last = clients[i].LastLooking
		}
	}
	return last
}

// HoldEnd answers when an away person's push may go: LookWindow after
// their last looking report, and no earlier than LookWindow after start,
// the process start, because a restart forgets every report.
func HoldEnd(lastLooking, start time.Time) time.Time {
	return HeldUntil(lastLooking.Add(LookWindow), start)
}

// HeldUntil answers when a stored hold ends in a process that started at
// start: its own end, or LookWindow after start when that is later.
func HeldUntil(hold, start time.Time) time.Time {
	if floor := start.Add(LookWindow); floor.After(hold) {
		return floor
	}
	return hold
}
