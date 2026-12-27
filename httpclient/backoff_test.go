package httpclient_test

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/go/httpclient/v2"
)

func TestBackoff(t *testing.T) {
	t.Parallel()
	same := func(d time.Duration) time.Duration { return d }
	for name, c := range map[string]struct {
		b    httpclient.Backoff
		want []time.Duration
	}{
		"the zero value":  {want: []time.Duration{1e9, 2e9, 4e9, 8e9, 16e9, 32e9, 60e9, 60e9}},
		"floor and cap":   {b: httpclient.Backoff{Floor: 30 * time.Second, Cap: 3 * time.Minute}, want: []time.Duration{30e9, 60e9, 120e9, 180e9, 180e9}},
		"cap below floor": {b: httpclient.Backoff{Floor: 2 * time.Minute, Cap: time.Second}, want: []time.Duration{120e9, 120e9}},
		"below zero":      {b: httpclient.Backoff{Floor: -1, Cap: -1}, want: []time.Duration{1e9, 2e9}},
		"no overflow":     {b: httpclient.Backoff{Floor: math.MaxInt64 - 1, Cap: math.MaxInt64}, want: []time.Duration{math.MaxInt64 - 1, math.MaxInt64, math.MaxInt64}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c.b.Spread = same
			for range 2 {
				var got []time.Duration
				for range c.want {
					got = append(got, c.b.Next())
				}
				if !slices.Equal(got, c.want) {
					t.Errorf("waits = %v, want %v", got, c.want)
				}
				c.b.Reset()
			}
		})
	}
}

func TestBackoff_spread(t *testing.T) {
	t.Parallel()
	seen := map[time.Duration]bool{}
	for range 200 {
		var b httpclient.Backoff
		_ = b.Next()
		wait := b.Next()
		if wait < time.Second || wait > 2*time.Second {
			t.Fatalf("the second wait = %v, want between half and all of 2s", wait)
		}
		seen[wait] = true
	}
	if len(seen) < 100 {
		t.Errorf("200 loops waited %d different times, want them spread", len(seen))
	}
}
