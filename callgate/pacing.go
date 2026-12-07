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

// takeSlot waits for one of the service's slots and, for a Background call,
// for its start, which it returns. A Background call without priority waits
// for the turn first and holds it until it returns.
func (g *Gate) takeSlot(ctx context.Context, c Class, first bool) (start, error) {
	if c != Background {
		return start{}, g.slots.acquire(ctx, first)
	}
	if !first {
		if err := g.turn.acquire(ctx, false); err != nil {
			return start{}, err
		}
		defer g.turn.release()
	}
	for {
		if err := g.pace(ctx); err != nil {
			return start{}, err
		}
		if err := g.slots.acquire(ctx, first); err != nil {
			return start{}, err
		}
		if s, ok := g.begin(); ok {
			return s, nil
		}
		// Another Background call started, or Spacing rose, during the slot wait.
		g.slots.release()
	}
}

// pace waits until Spacing has passed since the last Background start,
// reading both again when its timer fires or Reconfigure runs.
func (g *Gate) pace(ctx context.Context) error {
	for {
		g.mu.Lock()
		d, respaced := g.untilStart(), g.respaced
		g.mu.Unlock()
		if d <= 0 {
			return nil
		}
		t := time.NewTimer(d)
		var err error
		select {
		case <-t.C:
		case <-respaced:
		case <-ctx.Done():
			err = ctx.Err()
		case <-g.stop:
			err = errLeft
		}
		t.Stop()
		if err != nil {
			return err
		}
	}
}

// untilStart is how long the next Background start waits; g.mu is held.
func (g *Gate) untilStart() time.Duration {
	if g.lastStart.IsZero() {
		return 0
	}
	return time.Until(g.lastStart.Add(g.cfg.Spacing))
}

// begin takes a Background call's start now, once it holds its slot, or is
// false when the Spacing current now has not passed since the last start.
func (g *Gate) begin() (start, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.untilStart() > 0 {
		return start{}, false
	}
	s := start{at: time.Now(), prev: g.lastStart}
	g.lastStart = s.at
	return s, true
}

// giveBack returns s, taken by a call whose fn never ran, when no later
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
