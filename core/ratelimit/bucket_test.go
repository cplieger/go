package ratelimit

import (
	"math"
	"testing"
	"time"
)

var t0 = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func TestBucket(t *testing.T) {
	t.Parallel()
	const every, burst = time.Second, 3
	takes := func(b *Bucket, at time.Time, n int) int {
		got := 0
		for range n {
			if b.Take(at) {
				got++
			}
		}
		return got
	}
	t.Run("full at start", func(t *testing.T) {
		t.Parallel()
		if got := takes(NewBucket(every, burst), t0, burst+1); got != burst {
			t.Errorf("%d of %d takes at one instant, want %d", got, burst+1, burst)
		}
	})
	t.Run("one token per every", func(t *testing.T) {
		t.Parallel()
		b := NewBucket(every, burst)
		takes(b, t0, burst)
		if b.Take(t0.Add(every / 2)) {
			t.Error("a token after half an every, want none")
		}
		if got := takes(b, t0.Add(every), 2); got != 1 {
			t.Errorf("%d takes after one every, want 1", got)
		}
	})
	t.Run("capped at burst after an idle spell", func(t *testing.T) {
		t.Parallel()
		b := NewBucket(every, burst)
		takes(b, t0, burst)
		if got := takes(b, t0.Add(100*every), burst+1); got != burst {
			t.Errorf("%d takes after 100 everys idle, want %d", got, burst)
		}
	})
	t.Run("the largest span refuses a second take", func(t *testing.T) {
		t.Parallel()
		b := NewBucket(time.Duration(math.MaxInt64), 1)
		if !b.Take(t0) || b.Take(t0) {
			t.Error("a one-token bucket of the largest every did not give exactly one take")
		}
	})
	t.Run("a clock before the zero Time starts full", func(t *testing.T) {
		t.Parallel()
		if !NewBucket(every, burst).Take(time.Time{}.Add(-time.Hour)) {
			t.Error("the first take before the zero Time was refused")
		}
	})
	t.Run("a refused take spends nothing", func(t *testing.T) {
		t.Parallel()
		b := NewBucket(every, 1)
		b.Take(t0)
		for range 10 {
			b.Take(t0)
		}
		if !b.Take(t0.Add(every)) {
			t.Error("refused takes delayed the next token")
		}
	})
}

func TestNewBucketPanics(t *testing.T) {
	t.Parallel()
	for name, args := range map[string]struct {
		every time.Duration
		burst int
	}{
		"zero every":     {0, 1},
		"negative every": {-time.Second, 1},
		"zero burst":     {time.Second, 0},
		"negative burst": {time.Second, -1},
		"overflow":       {time.Duration(math.MaxInt64 / 2), 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Errorf("NewBucket(%v, %d) did not panic", args.every, args.burst)
				}
			}()
			NewBucket(args.every, args.burst)
		})
	}
}
