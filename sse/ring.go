package sse

import "time"

// entry is one published event with its offset, publish time and encoded size.
type entry struct {
	at     time.Time
	event  Event
	offset uint64
	size   int
}

// ring is a replay buffer bounded by count, age and bytes, which grows to its
// capacity as it fills, so an audience costs one entry per frame it holds.
// Not concurrency-safe on its own; the Hub guards it with its mutex.
type ring struct {
	buf      []entry
	capacity int
	head     int // next write position
	n        int // occupied count
	bytes    int // sum of the occupied entries' sizes
}

func newRing(capacity int) *ring {
	return &ring{capacity: capacity}
}

// append stores e, dropping the oldest entry when the ring is full.
func (r *ring) append(e *entry) {
	if r.capacity == 0 {
		return
	}
	if r.n == len(r.buf) {
		if len(r.buf) == r.capacity {
			r.dropOldest()
		} else {
			r.grow()
		}
	}
	r.buf[r.head] = *e
	r.head = (r.head + 1) % len(r.buf)
	r.n++
	r.bytes += e.size
}

// evict drops entries older than ttl (when ttl > 0), then the oldest entries
// while the byte sum exceeds maxBytes.
func (r *ring) evict(now time.Time, ttl time.Duration, maxBytes int) {
	for r.n > 0 && ttl > 0 && now.Sub(r.buf[r.oldest()].at) > ttl {
		r.dropOldest()
	}
	for r.n > 0 && r.bytes > maxBytes {
		r.dropOldest()
	}
}

// grow doubles the buffer, up to capacity, laying the entries out oldest
// first so head follows the last of them.
func (r *ring) grow() {
	buf := make([]entry, min(max(2*len(r.buf), 8), r.capacity))
	if r.n > 0 {
		start := r.oldest()
		for i := range r.n {
			buf[i] = r.buf[(start+i)%len(r.buf)]
		}
	}
	r.buf, r.head = buf, r.n
}

func (r *ring) dropOldest() {
	i := r.oldest()
	r.bytes -= r.buf[i].size
	r.buf[i] = entry{}
	r.n--
}

func (r *ring) oldest() int {
	return (r.head - r.n + len(r.buf)) % len(r.buf)
}

// floor returns the oldest surviving offset, or 0 when empty.
func (r *ring) floor() uint64 {
	if r.n == 0 {
		return 0
	}
	return r.buf[r.oldest()].offset
}

func (r *ring) len() int {
	return r.n
}

// since returns a copy of the entries with an offset above since that a client
// in scope would receive, oldest first and at most limit of them.
func (r *ring) since(since uint64, scope Scope, limit int) []entry {
	var out []entry
	if r.n == 0 {
		return out
	}
	start := r.oldest()
	for i := range r.n {
		if len(out) == limit {
			break
		}
		e := r.buf[(start+i)%len(r.buf)]
		if e.offset > since && scope.matches(e.event.Topic) {
			out = append(out, e)
		}
	}
	return out
}
