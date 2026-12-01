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

// errLeft ends a slot wait when its gate leaves its Set; the gate answers it
// as its own ErrRemoved or ErrClosed.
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

// pace waits for the next Background start, Spacing after the last one. A
// caller that leaves gives its start back when no later start was taken.
func (g *Gate) pace(ctx context.Context) error {
	g.mu.Lock()
	now := time.Now()
	at, prev := now, g.lastStart
	if next := prev.Add(g.cfg.Spacing); !prev.IsZero() && next.After(at) {
		at = next
	}
	g.lastStart = at
	g.mu.Unlock()
	d := at.Sub(now)
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	var err error
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		err = ctx.Err()
	case <-g.stop:
		err = g.stopErr
	}
	g.mu.Lock()
	if g.lastStart.Equal(at) {
		g.lastStart = prev
	}
	g.mu.Unlock()
	return err
}
