package ratelimit

import (
	"fmt"
	"math"
	"time"
)

// Bucket is a token bucket that holds burst tokens and gains one every
// every, full at start. It holds no lock: one goroutine owns it, such as
// the read loop of the connection it throttles. Build it with NewBucket.
type Bucket struct {
	// full is when the bucket next holds burst tokens; a time before now
	// means it is full. Each Take moves it one every later, so the bucket
	// holds burst - ceil((full-now)/every) tokens.
	full   time.Time
	every  time.Duration
	span   time.Duration // burst * every, the most full may lead now by
	primed bool          // full holds a time: false until the first Take
}

// NewBucket returns a full Bucket of burst tokens that gains one token
// every every. It panics if every or burst is not positive, or if burst
// times every overflows a time.Duration.
func NewBucket(every time.Duration, burst int) *Bucket {
	if every <= 0 || burst <= 0 || int64(burst) > math.MaxInt64/int64(every) {
		panic(fmt.Sprintf("ratelimit: invalid Bucket (every %s, burst %d)", every, burst))
	}
	return &Bucket{every: every, span: time.Duration(burst) * every}
}

// Take spends one token at now and reports whether there was one. A refused
// Take spends nothing. now comes from the owner's clock, time.Now in use.
func (b *Bucket) Take(now time.Time) bool {
	if !b.primed || b.full.Before(now) {
		b.full, b.primed = now, true
	}
	if b.full.Sub(now) > b.span-b.every {
		return false
	}
	b.full = b.full.Add(b.every)
	return true
}
