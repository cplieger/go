package callgate

import (
	"io"
	"slices"
	"sync"
	"time"
)

// attemptTime is one attempt's response time, counted when it ended.
type attemptTime struct {
	end  time.Time
	pool string
	took time.Duration
}

// count adds an attempt on pool that started at start and ends now; g.mu is
// not held.
func (g *Gate) count(pool string, start time.Time) {
	g.mu.Lock()
	defer g.unlock()
	if g.cfg.TimeCap == nil {
		return
	}
	now := time.Now()
	g.drop(now, g.cfg.TimeCap.Window)
	g.spent = append(g.spent, attemptTime{end: now, pool: pool, took: now.Sub(start)})
	g.publish(now)
}

// paced reports whether the service's window sums Cap or more, and when
// enough of it leaves for the sum to drop below; g.mu is held.
func (g *Gate) paced(now time.Time) (time.Time, bool) {
	t := g.cfg.TimeCap
	if t == nil || t.Cap <= 0 {
		return time.Time{}, false
	}
	return g.atCap(now, t.Window, t.Cap, func(attemptTime) bool { return true })
}

// poolPaced is paced for pool's own PoolCap; g.mu is held.
func (g *Gate) poolPaced(now time.Time, pool string) (time.Time, bool) {
	t := g.cfg.TimeCap
	if t == nil {
		return time.Time{}, false
	}
	limit, ok := t.PoolCap[pool]
	if !ok {
		return time.Time{}, false
	}
	return g.atCap(now, t.Window, limit, func(a attemptTime) bool { return a.pool == pool })
}

// atCap sums the attempts in's window holds, dropping those that left it,
// and when the sum is at limit returns the moment it drops below: an
// attempt leaves the window Window after it ended.
func (g *Gate) atCap(now time.Time, window, limit time.Duration, in func(attemptTime) bool) (time.Time, bool) {
	g.drop(now, window)
	var sum time.Duration
	for _, a := range g.spent {
		if in(a) {
			sum += a.took
		}
	}
	if sum < limit {
		return time.Time{}, false
	}
	for _, a := range g.spent {
		if !in(a) {
			continue
		}
		if sum -= a.took; sum < limit {
			return a.end.Add(window), true
		}
	}
	return time.Time{}, false
}

// drop removes the attempts that left the window by now; count calls it too,
// since a pool with no PoolCap and no service Cap is never queried. g.mu is
// held.
func (g *Gate) drop(now time.Time, window time.Duration) {
	g.spent = slices.DeleteFunc(g.spent, func(a attemptTime) bool { return !a.end.Add(window).After(now) })
}

// countedBody counts its attempt when the body is read to its end or
// closed, whichever comes first.
type countedBody struct {
	io.ReadCloser
	done func()
	once sync.Once
}

func (b *countedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.once.Do(b.done)
	}
	return n, err
}

func (b *countedBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.done)
	return err
}
