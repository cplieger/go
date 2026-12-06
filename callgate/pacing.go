package callgate

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

// maxInFlight is each service's call slots, both classes together.
const maxInFlight = 2

// slots is a service's in-flight bound, handing a freed slot to the oldest
// waiter in Person order before any Background one.
type slots struct {
	stop  <-chan struct{} // the gate's: closing it ends every wait with errLeft
	first []chan struct{} // Person, and Background WithPriority
	rest  []chan struct{}
	free  int
	mu    sync.Mutex
}

// errLeft ends a slot, spacing or trial wait when its gate leaves its Set;
// Gate.stopped turns it into the gate_removed refusal.
var errLeft = errors.New("callgate: the gate left its set")

func (s *slots) acquire(ctx context.Context, first bool) error {
	s.mu.Lock()
	if s.free > 0 && len(s.first) == 0 && (first || len(s.rest) == 0) {
		s.free--
		s.mu.Unlock()
		return nil
	}
	ready := make(chan struct{})
	queue := &s.rest
	if first {
		queue = &s.first
	}
	*queue = append(*queue, ready)
	s.mu.Unlock()
	var err error
	select {
	case <-ready:
		return nil
	case <-ctx.Done():
		err = ctx.Err()
	case <-s.stop:
		err = errLeft
	}
	s.mu.Lock()
	i := slices.Index(*queue, ready)
	if i >= 0 {
		*queue = slices.Delete(*queue, i, i+1)
	}
	s.mu.Unlock()
	if i < 0 {
		// The slot was handed over as the wait ended: pass it on.
		s.release()
	}
	return err
}

func (s *slots) release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, queue := range [...]*[]chan struct{}{&s.first, &s.rest} {
		if len(*queue) > 0 {
			close((*queue)[0])
			*queue = slices.Delete(*queue, 0, 1)
			return
		}
	}
	s.free++
}

// start is a Background call's place in the spacing: at is the start it
// took, prev the one before it, and the zero start is no place.
type start struct{ at, prev time.Time }

// pace waits for the next Background start, Spacing after the last one, and
// returns the start it took. A caller that leaves gives its start back.
func (g *Gate) pace(ctx context.Context) (start, error) {
	g.mu.Lock()
	now := time.Now()
	s := start{at: now, prev: g.lastStart}
	if next := s.prev.Add(g.cfg.Spacing); !s.prev.IsZero() && next.After(now) {
		s.at = next
	}
	g.lastStart = s.at
	g.mu.Unlock()
	d := s.at.Sub(now)
	if d <= 0 {
		return s, nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	var err error
	select {
	case <-t.C:
		return s, nil
	case <-ctx.Done():
		err = ctx.Err()
	case <-g.stop:
		err = errLeft
	}
	g.giveBack(s)
	return start{}, err
}

// begin moves s to now once its call holds a slot, so the next start is
// Spacing after the call's real start, when no later start was taken.
func (g *Gate) begin(s *start) {
	if s.at.IsZero() {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if now := time.Now(); g.lastStart.Equal(s.at) && now.After(s.at) {
		g.lastStart, s.at = now, now
	}
}

// giveBack returns s, taken by a call that never started, when no later
// start was taken.
func (g *Gate) giveBack(s start) {
	if s.at.IsZero() {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.lastStart.Equal(s.at) {
		g.lastStart = s.prev
	}
}
