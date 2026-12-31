package ratelimit

import (
	"encoding/binary"
	"testing"
	"time"
)

// FuzzBucketModel checks Take against the token-count statement of a
// bucket: the tokens grow by elapsed/every since the last take, capped at
// burst, and a take needs one whole token. The model counts in nanoseconds
// of credit, every nanoseconds to a token, so it is exact. The script's
// first two bytes pick every (1 to 1000 ns) and the third burst; each later
// pair of bytes is one step's gap (0 to 3 every).
func FuzzBucketModel(f *testing.F) {
	for _, seed := range [][]byte{
		{0, 0, 0, 0, 0},
		{0, 9, 2, 0, 0, 0, 0, 0, 10, 0, 5, 0, 5, 0, 30},
		{3, 231, 7, 0, 0, 0, 0, 0, 0, 0, 0, 11, 184, 0, 0, 1, 44},
		{1, 44, 0, 1, 45, 1, 44, 0, 255, 0, 0, 1, 2},
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, script []byte) {
		if len(script) < 3 {
			return
		}
		every := time.Duration(1 + int(binary.BigEndian.Uint16(script))%1000)
		burst := 1 + int(script[2])%8
		b := NewBucket(every, burst)
		ceiling := time.Duration(burst) * every
		credit := ceiling
		now := t0
		for i := 3; i+1 < len(script); i += 2 {
			gap := time.Duration(int(binary.BigEndian.Uint16(script[i:])) % int(3*every+1))
			now = now.Add(gap)
			credit = min(credit+gap, ceiling)
			want := credit >= every
			if want {
				credit -= every
			}
			if got := b.Take(now); got != want {
				t.Fatalf("step %d: Take = %v, want %v (credit %v of %v)", (i-3)/2, got, want, credit, ceiling)
			}
		}
	})
}
