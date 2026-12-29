package ratelimit

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func addr6(hi, lo uint64) netip.Addr {
	var b [16]byte
	binary.BigEndian.PutUint64(b[:8], hi)
	binary.BigEndian.PutUint64(b[8:], lo)
	return netip.AddrFrom16(b)
}

func FuzzIPKey(f *testing.F) {
	f.Add(uint64(0x20010db800000000), uint64(1), uint64(0xffffffffffffffff), uint64(0x20010db800000001), uint32(0xc0000201))
	f.Add(uint64(0), uint64(0x0000ffffc0000201), uint64(2), uint64(1), uint32(0))
	f.Add(uint64(0xfe80000000000000), uint64(0), uint64(0), uint64(0xfe80000000000000), uint32(0xffffffff))
	f.Fuzz(func(t *testing.T, hi, lo, lo2, hi2 uint64, v4 uint32) {
		a, b := addr6(hi, lo), addr6(hi, lo2)
		// ::ffff:0:0/96 lies inside ::/64 but keys as IPv4.
		if !a.Is4In6() && !b.Is4In6() && IPKey(a).bucket(64) != IPKey(b).bucket(64) {
			t.Errorf("%v and %v share a /64 but key apart", a, b)
		}
		if c := addr6(hi2, lo); hi != hi2 && IPKey(a).bucket(64) == IPKey(c).bucket(64) {
			t.Errorf("%v and %v are in distinct /64s but share a key", a, c)
		}
		var four [4]byte
		binary.BigEndian.PutUint32(four[:], v4)
		plain := netip.AddrFrom4(four)
		mapped := netip.AddrFrom16(plain.As16())
		if IPKey(mapped) != IPKey(plain) || IPKey(mapped).bucket(64) != plain {
			t.Errorf("4in6 %v keys apart from %v", mapped, plain)
		}
	})
}

// FuzzAccountKeys checks the key kinds' rules on any text and user ID: a raw
// key covers only its first 256 bytes, no two kinds share a key, an
// identity's key is its issuer and subject pair, never their concatenation,
// and two user IDs share a key only when they are one.
func FuzzAccountKeys(f *testing.F) {
	for _, s := range []string{"admin", "ＡｄＭｉＮ", "a b", "", "\x00", "日本語", strings.Repeat("é", 300), strings.Repeat("a", 257) + " ", strings.Repeat("a", 255) + "é"} {
		f.Add(s, s, int64(len(s)), int64(1))
	}
	f.Add("https://a.example", "bc", int64(0), int64(-1))
	f.Fuzz(func(t *testing.T, a, b string, u, v int64) {
		if (u == v) != (UserKey(u) == UserKey(v)) {
			t.Fatalf("UserKey(%d) == UserKey(%d) is %v", u, v, u != v)
		}
		if k := UserKey(u); k == NameKey(a) || k == RawNameKey(a) || k == IdentityKey(a, b) || k.isZero() {
			t.Fatalf("UserKey(%d) shares a key with another kind for %q, %q, or is the zero Account", u, a, b)
		}
		if RawNameKey(a) != RawNameKey(a[:min(len(a), 256)]) {
			t.Fatalf("RawNameKey(%q) depends on bytes past 256", a)
		}
		if NameKey(a) == RawNameKey(b) || NameKey(a+b) == IdentityKey(a, b) || RawNameKey(a+b) == IdentityKey(a, b) {
			t.Fatalf("two kinds of key share a key for %q, %q", a, b)
		}
		if (a == b) != (NameKey(a) == NameKey(b)) {
			t.Fatalf("NameKey(%q) == NameKey(%q) is %v", a, b, a != b)
		}
		if len(a) > 0 && IdentityKey(a, b) == IdentityKey(a[:len(a)-1], a[len(a)-1:]+b) {
			t.Fatalf("IdentityKey(%q, %q) equals the key of another split of the same bytes", a, b)
		}
	})
}

// FuzzWindowModel checks Attempt against a model of the sliding window:
// admitted while fewer than Limit uncancelled entries are younger than
// Window, refused with RetryAfter until the oldest of them ages out. The
// script's first two bytes pick the limit and the window; each later pair is
// one step's gap and whether it first cancels the oldest live reservation.
func FuzzWindowModel(f *testing.F) {
	for _, seed := range [][]byte{
		{0, 0, 0, 0, 0, 0},
		{2, 9, 3, 0, 3, 0, 3, 1, 25, 0, 0, 0, 0, 1},
		{4, 59, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 120, 1, 7, 0, 60, 1, 1, 0},
		{1, 99, 200, 1, 150, 0, 0, 1, 0, 0, 10, 1, 199, 0},
		// A 3-slot 10 s window filled at 0, 2 and 4 s; at 10 s the first
		// ages out and the second is cancelled; refilled, the next refusal
		// waits 4 s for the one at 4 s.
		{2, 9, 0, 0, 2, 0, 2, 0, 6, 1, 0, 0, 0, 0},
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, script []byte) {
		if len(script) < 2 {
			return
		}
		limit := 1 + int(script[0])%5
		win := time.Duration(1+int(script[1])%100) * time.Second
		cfg := DefaultConfig()
		cfg.IP = Rate{Limit: limit, Window: win}
		l, clk := newTest(t, cfg)
		type held struct {
			r  *Reservation
			at time.Time
		}
		var live []held
		a := Attempt{IP: ipOf("192.0.2.1")}
		for i := 2; i+1 < len(script); i += 2 {
			clk.advance(time.Duration(int(script[i])%(2*int(win/time.Second)+1)) * time.Second)
			now := clk.now()
			kept := live[:0]
			for _, h := range live {
				if now.Before(h.at.Add(win)) {
					kept = append(kept, h)
				}
			}
			live = kept
			if len(live) > 0 && script[i+1]&1 == 1 {
				live[0].r.Cancel()
				live = live[1:]
			}
			r, err := l.Attempt(a)
			if len(live) < limit {
				if err != nil {
					t.Fatalf("step %d: refused with %d of %d live: %v", i/2, len(live), limit, err)
				}
				live = append(live, held{r, now})
				continue
			}
			ref, ok := errors.AsType[*RefusedError](err)
			if !ok {
				t.Fatalf("step %d: admitted with %d of %d live", i/2, len(live), limit)
			}
			if want := live[0].at.Add(win).Sub(now); ref.RetryAfter != want {
				t.Fatalf("step %d: RetryAfter %v, want %v", i/2, ref.RetryAfter, want)
			}
		}
	})
}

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
