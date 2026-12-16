package ratelimit

import (
	"math"
	"testing"
	"time"

	"pgregory.net/rapid"
)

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

// TestBucketModel checks Take against the token-count statement of a
// bucket: the tokens grow by elapsed/every since the last take, capped at
// burst, and a take needs one whole token. The model counts in nanoseconds
// of credit, every nanoseconds to a token, so it is exact.
func TestBucketModel(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		every := time.Duration(rapid.Int64Range(1, 1000).Draw(rt, "every"))
		burst := rapid.IntRange(1, 8).Draw(rt, "burst")
		b := NewBucket(every, burst)
		credit, ceiling := time.Duration(burst)*every, time.Duration(burst)*every
		now := t0
		for i := range rapid.IntRange(1, 100).Draw(rt, "steps") {
			gap := time.Duration(rapid.Int64Range(0, 3*int64(every)).Draw(rt, "gap"))
			now = now.Add(gap)
			credit = min(credit+gap, ceiling)
			want := credit >= every
			if want {
				credit -= every
			}
			if got := b.Take(now); got != want {
				rt.Fatalf("step %d: Take = %v, want %v (credit %v of %v)", i, got, want, credit, ceiling)
			}
		}
	})
}
