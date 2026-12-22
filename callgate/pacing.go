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
	// Under s.mu, so a caller whose ctx ended while it waited for the lock
	// takes no slot and joins no queue.
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return err
	}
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
	err := waitFor(ctx, ready, s.stop)
	if err == nil {
		return nil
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

// waitFor waits for ready, ctx's end or stop, which may be nil.
func waitFor(ctx context.Context, ready, stop <-chan struct{}) error {
	select {
	case <-ready:
	case <-ctx.Done():
	case <-stop:
	}
	return waitEnd(ctx, stop)
}

// waitEnd is a wait's answer once its select returned. A select with several
// cases ready picks one at random, so the answer is read after it: an ended
// ctx first, then stop, as errLeft.
func waitEnd(ctx context.Context, stop <-chan struct{}) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-stop:
		return errLeft
	default:
		return nil
	}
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

// starter is a Background call waiting for its start in g.starts; at is
// the start it took and prev the one before it, both zero until it starts.
type starter struct {
	at, prev time.Time
	first    bool // WithPriority: queued ahead of every call without it
}

// queueStart puts a Background call in the start queue, behind every call
// with priority and, without first, behind every call; an ended ctx joins
// no queue.
func (g *Gate) queueStart(ctx context.Context, first bool) (*starter, error) {
	s := &starter{first: first}
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	i := len(g.starts)
	if first {
		i = slices.IndexFunc(g.starts, func(o *starter) bool { return !o.first })
		if i < 0 {
			i = len(g.starts)
		}
	}
	g.starts = slices.Insert(g.starts, i, s)
	if i == 0 {
		g.repace()
	}
	return s, nil
}

// leaveStart takes s out of the start queue when it is still there.
func (g *Gate) leaveStart(s *starter) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.dropStart(s)
}

// dropStart takes s out of the start queue, waking the calls paced behind it
// when it was first; g.mu is held.
func (g *Gate) dropStart(s *starter) {
	i := slices.Index(g.starts, s)
	if i < 0 {
		return
	}
	g.starts = slices.Delete(g.starts, i, i+1)
	if i == 0 {
		g.repace()
	}
}

// repace wakes every paced wait to read its start again; g.mu is held.
func (g *Gate) repace() {
	close(g.respaced)
	g.respaced = make(chan struct{})
}

// takeSlot waits for one of the service's slots, a Background call first
// for its paced turn: s first in the start queue with Spacing passed.
func (g *Gate) takeSlot(ctx context.Context, c Class, s *starter) error {
	if s == nil {
		return g.slots.acquire(ctx, c == Person)
	}
	if err := g.pace(ctx, s); err != nil {
		return err
	}
	return g.slots.acquire(ctx, s.first)
}

// pace waits until s is first in the start queue and Spacing has passed
// since the last Background start, reading all three again when its timer
// fires or repace runs; ctx and the gate's stop are read after each wake
// and after each reading.
func (g *Gate) pace(ctx context.Context, s *starter) error {
	for {
		g.mu.Lock()
		d, first, respaced := g.untilStart(), len(g.starts) > 0 && g.starts[0] == s, g.respaced
		g.mu.Unlock()
		if err := waitEnd(ctx, g.stop); err != nil {
			return err
		}
		if first && d <= 0 {
			return nil
		}
		var t *time.Timer
		var fired <-chan time.Time
		if first {
			t = time.NewTimer(d)
			fired = t.C
		}
		select {
		case <-fired:
		case <-respaced:
		case <-ctx.Done():
		case <-g.stop:
		}
		if t != nil {
			t.Stop()
		}
		if err := waitEnd(ctx, g.stop); err != nil {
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

// startDue reports s first in the start queue with the Spacing current now
// passed; g.mu is held.
func (g *Gate) startDue(s *starter) bool {
	return len(g.starts) > 0 && g.starts[0] == s && g.untilStart() <= 0
}

// begin takes s's start now and hands the queue on; g.mu is held.
func (g *Gate) begin(s *starter, now time.Time) {
	s.at, s.prev = now, g.lastStart
	g.lastStart = now
	g.dropStart(s)
}

// giveBack returns the start s took for a call whose fn never ran, when no
// later start was taken.
func (g *Gate) giveBack(s *starter) {
	if s == nil || s.at.IsZero() {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.lastStart.Equal(s.at) {
		g.lastStart = s.prev
		g.repace()
	}
}
