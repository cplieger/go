// Package clock is the time seam toast's loops read: the wall clock in
// production, and a Manual clock that toasttest advances by hand.
package clock

import (
	"slices"
	"sync"
	"time"
)

// Clock answers the time and makes one-off timers.
type Clock interface {
	Now() time.Time
	NewTimer(d time.Duration) Timer
}

// Timer is the part of *time.Timer the loops use. Stop and Reset leave no
// stale value in C, as a Go 1.23 timer does.
type Timer interface {
	C() <-chan time.Time
	Stop() bool
	Reset(d time.Duration) bool
}

// Wall is the system clock.
var Wall Clock = wall{}

type wall struct{}

func (wall) Now() time.Time { return time.Now() }

func (wall) NewTimer(d time.Duration) Timer { return wallTimer{time.NewTimer(d)} }

type wallTimer struct{ t *time.Timer }

func (w wallTimer) C() <-chan time.Time        { return w.t.C }
func (w wallTimer) Stop() bool                 { return w.t.Stop() }
func (w wallTimer) Reset(d time.Duration) bool { return w.t.Reset(d) }

// Manual is a clock that moves only when Advance is called. Its zero value
// is not usable; make one with NewManual.
type Manual struct {
	now    time.Time
	timers []*manualTimer
	mu     sync.Mutex
}

// NewManual answers a Manual clock reading start.
func NewManual(start time.Time) *Manual { return &Manual{now: start} }

// Now answers the clock's current reading.
func (m *Manual) Now() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.now
}

// NewTimer answers a timer that fires once the clock reaches now+d; a d of
// zero or less fires it at once.
func (m *Manual) NewTimer(d time.Duration) Timer {
	t := &manualTimer{m: m, c: make(chan time.Time, 1)}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.timers = append(m.timers, t)
	t.arm(d)
	return t
}

// Advance moves the clock by d and fires every timer due by then, earliest
// first. A fired value waits in its timer's channel; Advance never blocks.
func (m *Manual) Advance(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.now = m.now.Add(d)
	due := make([]*manualTimer, 0, len(m.timers))
	for _, t := range m.timers {
		if t.active && !t.at.After(m.now) {
			due = append(due, t)
		}
	}
	slices.SortStableFunc(due, func(a, b *manualTimer) int { return a.at.Compare(b.at) })
	for _, t := range due {
		t.fire()
	}
}

// Armed answers how many timers wait to fire, so a test moves the clock
// only once a goroutine it drives is waiting.
func (m *Manual) Armed() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, t := range m.timers {
		if t.active {
			n++
		}
	}
	return n
}

type manualTimer struct {
	at     time.Time
	m      *Manual
	c      chan time.Time
	active bool
}

func (t *manualTimer) C() <-chan time.Time { return t.c }

func (t *manualTimer) Stop() bool {
	t.m.mu.Lock()
	defer t.m.mu.Unlock()
	was := t.active
	t.active = false
	t.drain()
	return was
}

func (t *manualTimer) Reset(d time.Duration) bool {
	t.m.mu.Lock()
	defer t.m.mu.Unlock()
	was := t.active
	t.drain()
	t.arm(d)
	return was
}

// arm runs with m.mu held.
func (t *manualTimer) arm(d time.Duration) {
	t.at = t.m.now.Add(d)
	t.active = true
	if d <= 0 {
		t.fire()
	}
}

func (t *manualTimer) fire() {
	t.active = false
	select {
	case t.c <- t.at:
	default:
	}
}

func (t *manualTimer) drain() {
	select {
	case <-t.c:
	default:
	}
}
