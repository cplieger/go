package ratelimit

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

var t0 = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

type testClock struct {
	at time.Time
	mu sync.Mutex
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

func newTest(t *testing.T, cfg Config) (*Limiter, *testClock) {
	t.Helper()
	clk := &testClock{at: t0}
	l, err := newLimiter(t.Context(), &cfg, clk.now)
	if err != nil {
		t.Fatalf("newLimiter: %v", err)
	}
	t.Cleanup(func() {
		if err := l.Shutdown(context.Background()); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
	})
	return l, clk
}

func ipOf(s string) IP { return IPKey(netip.MustParseAddr(s)) }

// nthIP returns a distinct IPv4 key for each n below 2^24.
func nthIP(n int) IP {
	return IPKey(netip.AddrFrom4([4]byte{10, byte(n >> 16), byte(n >> 8), byte(n)}))
}

func admit(t *testing.T, l *Limiter, a Attempt) *Reservation {
	t.Helper()
	r, err := l.Attempt(a)
	if err != nil {
		t.Fatalf("Attempt: %v, want admitted", err)
	}
	return r
}

func refuse(t *testing.T, l *Limiter, a Attempt) *RefusedError {
	t.Helper()
	r, err := l.Attempt(a)
	var ref *RefusedError
	if !errors.As(err, &ref) || r != nil {
		t.Fatalf("Attempt = (%v, %v), want (nil, *RefusedError)", r, err)
	}
	if !errors.Is(err, ErrRefused) {
		t.Errorf("errors.Is(%v, ErrRefused) = false", err)
	}
	return ref
}

func refuseIn(t *testing.T, l *Limiter, a Attempt, dim string) {
	t.Helper()
	if ref := refuse(t, l, a); ref.Dimension != dim {
		t.Errorf("refused in %q, want %q", ref.Dimension, dim)
	}
}

func TestDefaultConfig(t *testing.T) {
	t.Parallel()
	cfg := DefaultConfig()
	want := Config{
		IP:         Rate{Limit: 10, Window: 15 * time.Minute},
		Account:    Rate{Limit: 100, Window: time.Hour},
		Known:      Rate{Limit: 10, Window: time.Minute},
		Request:    Rate{Limit: 60, Window: time.Minute},
		Lookup:     Rate{Limit: 20, Window: time.Hour},
		IPv6Prefix: 64,
		MaxEntries: 10000,
		Prune:      5 * time.Minute,
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("DefaultConfig() = %+v, want %+v", cfg, want)
	}
}

func TestNewRefusesInvalidConfig(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*Config){
		"IP.Limit":       func(c *Config) { c.IP.Limit = 0 },
		"IP.Window":      func(c *Config) { c.IP.Window = -time.Second },
		"Account.Limit":  func(c *Config) { c.Account.Limit = -1 },
		"Account.Window": func(c *Config) { c.Account.Window = 0 },
		"Known.Limit":    func(c *Config) { c.Known.Limit = 0 },
		"Known.Window":   func(c *Config) { c.Known.Window = 0 },
		"Request.Limit":  func(c *Config) { c.Request.Limit = 0 },
		"Request.Window": func(c *Config) { c.Request.Window = 0 },
		"Lookup.Limit":   func(c *Config) { c.Lookup.Limit = 0 },
		"Lookup.Window":  func(c *Config) { c.Lookup.Window = 0 },
		"IPv6Prefix":     func(c *Config) { c.IPv6Prefix = 47 },
		"MaxEntries":     func(c *Config) { c.MaxEntries = 0 },
		"Prune":          func(c *Config) { c.Prune = 0 },
	}
	for field, edit := range cases {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			cfg := DefaultConfig()
			edit(&cfg)
			_, err := New(t.Context(), cfg)
			var ce *ConfigError
			if !errors.As(err, &ce) || ce.Field != field {
				t.Errorf("New = %v, want *ConfigError{Field: %q}", err, field)
			}
		})
	}
	t.Run("IPv6Prefix 129", func(t *testing.T) {
		t.Parallel()
		cfg := DefaultConfig()
		cfg.IPv6Prefix = 129
		if _, err := New(t.Context(), cfg); !errors.Is(err, ErrConfigInvalid) {
			t.Errorf("New = %v, want ErrConfigInvalid", err)
		}
	})
	for _, bits := range []int{48, 128} {
		t.Run(fmt.Sprintf("IPv6Prefix %d accepted", bits), func(t *testing.T) {
			t.Parallel()
			cfg := DefaultConfig()
			cfg.IPv6Prefix = bits
			l, err := New(t.Context(), cfg)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			if err := l.Shutdown(t.Context()); err != nil {
				t.Errorf("Shutdown: %v", err)
			}
		})
	}
}

func TestAttemptConcurrentExact(t *testing.T) {
	t.Parallel()
	const limit, n = 10, 500
	cfg := DefaultConfig()
	cfg.IP = Rate{Limit: limit, Window: time.Hour}
	cfg.Account = Rate{Limit: limit, Window: time.Hour}
	cases := map[string]func(i int) Attempt{
		"ip":      func(int) Attempt { return Attempt{IP: ipOf("192.0.2.1")} },
		"account": func(i int) Attempt { return Attempt{IP: nthIP(i), Account: UserKey(1)} },
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l, _ := newTest(t, cfg)
			attempts := make([]Attempt, n)
			for i := range attempts {
				attempts[i] = mk(i)
			}
			start := make(chan struct{})
			var admitted, refused atomic.Int64
			var wg sync.WaitGroup
			for i := range n {
				wg.Go(func() {
					<-start
					_, err := l.Attempt(attempts[i])
					var ref *RefusedError
					switch {
					case err == nil:
						admitted.Add(1)
					case errors.As(err, &ref) && ref.Dimension == name:
						refused.Add(1)
					default:
						t.Errorf("Attempt: %v", err)
					}
				})
			}
			close(start)
			wg.Wait()
			if got := admitted.Load(); got != limit {
				t.Errorf("admitted %d of %d, want exactly %d", got, n, limit)
			}
			if got := refused.Load(); got != n-limit {
				t.Errorf("refused in %q %d, want %d", name, got, n-limit)
			}
		})
	}
}

func TestAbandonedReservationCounts(t *testing.T) {
	t.Parallel()
	cfg := DefaultConfig()
	cfg.IP = Rate{Limit: 3, Window: time.Hour}
	settles := map[string]func(*Reservation){
		"never settled": func(*Reservation) {},
		"failed":        (*Reservation).Fail,
	}
	for name, settle := range settles {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l, _ := newTest(t, cfg)
			a := Attempt{IP: ipOf("192.0.2.1"), Account: UserKey(1)}
			for range 3 {
				settle(admit(t, l, a))
			}
			refuseIn(t, l, a, "ip")
		})
	}
}

func TestSettleOnce(t *testing.T) {
	t.Parallel()
	cfg := DefaultConfig()
	cfg.IP = Rate{Limit: 2, Window: time.Hour}
	cfg.Account = Rate{Limit: 2, Window: time.Hour}
	alice := func(ip string) Attempt { return Attempt{IP: ipOf(ip), Account: UserKey(1)} }

	t.Run("Succeed after Fail does nothing", func(t *testing.T) {
		t.Parallel()
		l, _ := newTest(t, cfg)
		r := admit(t, l, alice("192.0.2.1"))
		r.Fail()
		r.Succeed()
		admit(t, l, alice("192.0.2.1"))
		refuseIn(t, l, alice("192.0.2.1"), "ip")
	})
	t.Run("a second Succeed clears nothing", func(t *testing.T) {
		t.Parallel()
		l, _ := newTest(t, cfg)
		r := admit(t, l, alice("192.0.2.1"))
		r.Succeed()
		admit(t, l, alice("192.0.2.2")).Fail()
		admit(t, l, alice("192.0.2.3")).Fail()
		r.Succeed()
		refuseIn(t, l, alice("192.0.2.4"), "account")
	})
	t.Run("Succeed after Cancel clears nothing", func(t *testing.T) {
		t.Parallel()
		l, _ := newTest(t, cfg)
		admit(t, l, alice("192.0.2.1")).Fail()
		r := admit(t, l, alice("192.0.2.2"))
		r.Cancel()
		r.Succeed()
		admit(t, l, alice("192.0.2.3"))
		refuseIn(t, l, alice("192.0.2.4"), "account")
	})
	t.Run("Fail after Cancel keeps the slot free", func(t *testing.T) {
		t.Parallel()
		l, _ := newTest(t, cfg)
		r := admit(t, l, alice("192.0.2.1"))
		r.Cancel()
		r.Fail()
		admit(t, l, alice("192.0.2.1"))
		admit(t, l, alice("192.0.2.1"))
		refuseIn(t, l, alice("192.0.2.1"), "ip")
	})
}

func TestCancelDoesNotCount(t *testing.T) {
	t.Parallel()
	cfg := DefaultConfig()
	cfg.IP = Rate{Limit: 1, Window: time.Hour}
	cfg.Account = Rate{Limit: 1, Window: time.Hour}

	t.Run("ip", func(t *testing.T) {
		t.Parallel()
		l, _ := newTest(t, cfg)
		a := Attempt{IP: ipOf("192.0.2.1")}
		admit(t, l, a).Cancel()
		admit(t, l, a)
		refuseIn(t, l, a, "ip")
	})
	t.Run("account", func(t *testing.T) {
		t.Parallel()
		l, _ := newTest(t, cfg)
		admit(t, l, Attempt{IP: ipOf("192.0.2.1"), Account: UserKey(1)}).Cancel()
		admit(t, l, Attempt{IP: ipOf("192.0.2.2"), Account: UserKey(1)})
		refuseIn(t, l, Attempt{IP: ipOf("192.0.2.3"), Account: UserKey(1)}, "account")
	})
	t.Run("keeps other failures", func(t *testing.T) {
		t.Parallel()
		c := cfg
		c.Account = Rate{Limit: 2, Window: time.Hour}
		l, _ := newTest(t, c)
		alice := func(ip string) Attempt { return Attempt{IP: ipOf(ip), Account: UserKey(1)} }
		admit(t, l, alice("192.0.2.1")).Fail()
		admit(t, l, alice("192.0.2.2")).Cancel()
		admit(t, l, alice("192.0.2.3"))
		refuseIn(t, l, alice("192.0.2.4"), "account")
	})
}

func TestSucceedKeepsOtherAccounts(t *testing.T) {
	t.Parallel()
	cfg := DefaultConfig()
	cfg.IP = Rate{Limit: 10, Window: time.Hour}
	cfg.Account = Rate{Limit: 3, Window: time.Hour}
	shared := ipOf("192.0.2.1")
	// setup leaves bob's bucket full and two of alice's failures in the
	// shared IP's window, then succeeds as alice from that IP.
	setup := func(t *testing.T) *Limiter {
		t.Helper()
		l, _ := newTest(t, cfg)
		for range 3 {
			admit(t, l, Attempt{IP: shared, Account: UserKey(2)}).Fail()
		}
		admit(t, l, Attempt{IP: shared, Account: UserKey(1)}).Fail()
		admit(t, l, Attempt{IP: ipOf("192.0.2.2"), Account: UserKey(1)}).Fail()
		admit(t, l, Attempt{IP: shared, Account: UserKey(1)}).Succeed()
		return l
	}

	t.Run("other accounts' IP failures stay", func(t *testing.T) {
		t.Parallel()
		l := setup(t)
		for range 6 { // 10, less bob's 3 and alice's one earlier failure there
			admit(t, l, Attempt{IP: shared})
		}
		refuseIn(t, l, Attempt{IP: shared}, "ip")
	})
	t.Run("this account's window clears", func(t *testing.T) {
		t.Parallel()
		l := setup(t)
		for i := range 3 {
			admit(t, l, Attempt{IP: nthIP(i), Account: UserKey(1)})
		}
		refuseIn(t, l, Attempt{IP: nthIP(3), Account: UserKey(1)}, "account")
	})
	t.Run("other accounts' buckets stay", func(t *testing.T) {
		t.Parallel()
		l := setup(t)
		refuseIn(t, l, Attempt{IP: nthIP(0), Account: UserKey(2)}, "account")
	})
}

// TestSucceedKeepsPendingAttempts: a reservation counts as a failure until
// it is settled, so a sign-in that succeeds meanwhile forgives only the
// failures already settled.
func TestSucceedKeepsPendingAttempts(t *testing.T) {
	t.Parallel()
	cfg := DefaultConfig()
	cfg.Account = Rate{Limit: 3, Window: time.Hour}
	l, _ := newTest(t, cfg)
	attempt := func(ip string) Attempt { return Attempt{IP: ipOf(ip), Account: UserKey(1)} }
	admit(t, l, attempt("192.0.2.1")).Fail()
	pending := admit(t, l, attempt("192.0.2.2"))
	admit(t, l, attempt("192.0.2.3")).Succeed()
	// Left: pending alone, so two more fit and the next is refused.
	admit(t, l, attempt("192.0.2.4")).Fail()
	admit(t, l, attempt("192.0.2.5")).Fail()
	refuseIn(t, l, attempt("192.0.2.6"), "account")
	pending.Fail()
	refuseIn(t, l, attempt("192.0.2.7"), "account")
}

func TestIPv6Slash64(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		a, b   IP
		prefix int
		shared bool
	}{
		{"one /64", ipOf("2001:db8::1"), ipOf("2001:db8::ffff:ffff:ffff:ffff"), 64, true},
		{"next /64", ipOf("2001:db8::1"), ipOf("2001:db8:0:1::1"), 64, false},
		{"4in6", ipOf("::ffff:192.0.2.1"), ipOf("192.0.2.1"), 64, true},
		{"IPv4 /32", ipOf("192.0.2.1"), ipOf("192.0.2.2"), 64, false},
		{"zones", ipOf("fe80::1%eth0"), ipOf("fe80::2%eth1"), 64, true},
		{"unknown", IPKey(netip.Addr{}), IP{}, 64, true},
		{"unknown apart from ::", IPKey(netip.Addr{}), ipOf("::"), 64, false},
		{"one /48", ipOf("2001:db8::1"), ipOf("2001:db8:0:ffff::1"), 48, true},
		{"next /48", ipOf("2001:db8::1"), ipOf("2001:db8:1::1"), 48, false},
		{"/128", ipOf("2001:db8::1"), ipOf("2001:db8::2"), 128, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := DefaultConfig()
			cfg.IP = Rate{Limit: 1, Window: time.Hour}
			cfg.Request = Rate{Limit: 1, Window: time.Hour}
			cfg.IPv6Prefix = tc.prefix
			l, _ := newTest(t, cfg)
			admit(t, l, Attempt{IP: tc.a})
			if err := l.Request(tc.a); err != nil {
				t.Fatalf("Request: %v", err)
			}
			_, attemptErr := l.Attempt(Attempt{IP: tc.b})
			requestErr := l.Request(tc.b)
			if got := attemptErr != nil; got != tc.shared {
				t.Errorf("Attempt from b refused = %v, want %v (%v)", got, tc.shared, attemptErr)
			}
			if got := requestErr != nil; got != tc.shared {
				t.Errorf("Request from b refused = %v, want %v (%v)", got, tc.shared, requestErr)
			}
		})
	}
}

func TestAccountKeys(t *testing.T) {
	t.Parallel()
	t.Run("one canonical name, one key", func(t *testing.T) {
		t.Parallel()
		if once, again := NameKey("admin"), NameKey("admin"); once != again {
			t.Error("one canonical name keyed twice apart")
		}
		if NameKey("admin") == NameKey("Admin") {
			t.Error("two canonical names share a key: NameKey must not normalize on its own")
		}
	})
	t.Run("a raw name keys as its first 256 bytes", func(t *testing.T) {
		t.Parallel()
		long := strings.Repeat("a", 300)
		if RawNameKey(long+" x") != RawNameKey(long[:256]) {
			t.Error("a raw name longer than 256 bytes keyed apart from its first 256 bytes")
		}
		if RawNameKey(strings.Repeat("a", 255)) == RawNameKey(strings.Repeat("a", 256)) {
			t.Error("two raw names under the cap share a key")
		}
	})
	t.Run("a raw name never equals a canonical one", func(t *testing.T) {
		t.Parallel()
		for _, name := range []string{"", "alice", strings.Repeat("a", 256)} {
			if RawNameKey(name) == NameKey(name) {
				t.Errorf("RawNameKey(%q) equals NameKey(%q)", name, name)
			}
		}
	})
	t.Run("a canonical name is not capped", func(t *testing.T) {
		t.Parallel()
		if NameKey(strings.Repeat("a", 300)) == NameKey(strings.Repeat("a", 301)) {
			t.Error("two canonical names longer than 256 bytes share a key")
		}
	})
	t.Run("a user ID never equals a name's key", func(t *testing.T) {
		t.Parallel()
		for _, id := range []int64{0, 1, -1, 1 << 40} {
			bytes := string(binary.BigEndian.AppendUint64(nil, uint64(id)))
			if k := UserKey(id).digest; k == NameKey(bytes).digest || k == RawNameKey(bytes).digest {
				t.Errorf("UserKey(%d) has the digest of the name key of its own bytes", id)
			}
		}
		// Issuer "" frames as one zero byte, so this identity's payload is user 1's eight bytes.
		identity := IdentityKey("", string(binary.BigEndian.AppendUint64(nil, 1)[1:]))
		if UserKey(1).digest == identity.digest {
			t.Error("a user ID has the digest of an identity key with the same payload")
		}
		if UserKey(1) == UserKey(2) || UserKey(1) == UserKey(1+1<<32) {
			t.Error("two user IDs share a key")
		}
	})
	t.Run("empty is an account, not IP-only", func(t *testing.T) {
		t.Parallel()
		if NameKey("").isZero() || RawNameKey("").isZero() || IdentityKey("", "").isZero() || UserKey(0).isZero() {
			t.Error("a key of empty text or user ID 0 is the zero Account")
		}
	})
	t.Run("a raw name counts on an account of its own", func(t *testing.T) {
		t.Parallel()
		cfg := DefaultConfig()
		cfg.Account = Rate{Limit: 1, Window: time.Hour}
		l, _ := newTest(t, cfg)
		admit(t, l, Attempt{IP: ipOf("192.0.2.1"), Account: RawNameKey("alice ")}).Fail()
		admit(t, l, Attempt{IP: ipOf("192.0.2.2"), Account: NameKey("alice ")})
		refuseIn(t, l, Attempt{IP: ipOf("192.0.2.3"), Account: RawNameKey("alice ")}, "account")
	})
}

// TestIdentityKey: OpenID Connect Core 1.0 §5.7 makes iss and sub together
// the only stable identifier, so the key is the pair's and nothing else's.
func TestIdentityKey(t *testing.T) {
	t.Parallel()
	t.Run("one identity, one key", func(t *testing.T) {
		t.Parallel()
		once, again := IdentityKey("https://idp.example.com", "alice"), IdentityKey("https://idp.example.com", "alice")
		if once != again {
			t.Error("one identity keyed twice apart")
		}
		if IdentityKey("https://idp.example.com", "alice").isZero() {
			t.Error("an identity keyed as the zero Account, an IP-only attempt")
		}
	})
	t.Run("the pair, never its concatenation", func(t *testing.T) {
		t.Parallel()
		if IdentityKey("https://a.example/b", "c") == IdentityKey("https://a.example/", "bc") {
			t.Error("two identities whose issuer and subject concatenate alike share a key")
		}
		if IdentityKey("https://idp.example.com", "alice") == IdentityKey("https://other.example.com", "alice") {
			t.Error("one subject at two issuers shares a key")
		}
		framed := string(binary.AppendUvarint(nil, uint64(len("https://idp.example.com")))) + "https://idp.example.com" + "alice"
		if k := IdentityKey("https://idp.example.com", "alice"); NameKey(framed) == k || RawNameKey(framed) == k {
			t.Error("an account key of the identity's framed bytes equals the identity's key")
		}
	})
	t.Run("never a username's key", func(t *testing.T) {
		t.Parallel()
		k := IdentityKey("https://idp.example.com", "alice")
		for _, name := range []string{"alice", "https://idp.example.com", "https://idp.example.comalice", "https://idp.example.com alice"} {
			if NameKey(name) == k || RawNameKey(name) == k {
				t.Errorf("an account key of %q equals the identity's key", name)
			}
		}
	})
	t.Run("counted apart from the username", func(t *testing.T) {
		t.Parallel()
		cfg := DefaultConfig()
		cfg.Account = Rate{Limit: 1, Window: time.Hour}
		l, _ := newTest(t, cfg)
		admit(t, l, Attempt{IP: ipOf("192.0.2.1"), Account: IdentityKey("https://idp.example.com", "alice")}).Fail()
		admit(t, l, Attempt{IP: ipOf("192.0.2.2"), Account: NameKey("alice")})
		refuseIn(t, l, Attempt{IP: ipOf("192.0.2.3"), Account: IdentityKey("https://idp.example.com", "alice")}, "account")
	})
}

// TestLongNameCostsOneFixedEntry is not parallel: it reads the heap, which
// a concurrent test's allocations would move.
func TestLongNameCostsOneFixedEntry(t *testing.T) {
	cfg := DefaultConfig()
	l, _ := newTest(t, cfg)
	const names, nameLen = 16, 1 << 20
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for i := range names {
		name := string(rune('a'+i)) + strings.Repeat("a", nameLen)
		admit(t, l, Attempt{IP: nthIP(i), Account: NameKey(name)}).Fail()
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	if kept := int64(after.HeapAlloc) - int64(before.HeapAlloc); kept > nameLen/4 {
		t.Errorf("%d accounts of 1 MiB names keep %d heap bytes, want under %d", names, kept, nameLen/4)
	}
	l.mu.Lock()
	tracked := len(l.account.windows)
	l.mu.Unlock()
	if tracked != names {
		t.Errorf("tracking %d accounts, want %d", tracked, names)
	}
}

func TestEvictionKeepsTarget(t *testing.T) {
	t.Parallel()
	cfg := DefaultConfig()
	cfg.IP = Rate{Limit: 1 << 20, Window: time.Hour}
	cfg.Account = Rate{Limit: 100, Window: time.Hour}
	cfg.MaxEntries = 50
	target := Attempt{IP: ipOf("203.0.113.9"), Account: NameKey("admin")}
	junk := func(i int) Attempt {
		return Attempt{IP: target.IP, Account: NameKey(fmt.Sprintf("junk%d", i))}
	}

	t.Run("a 99-count target outlasts MaxEntries-1 new keys", func(t *testing.T) {
		t.Parallel()
		l, _ := newTest(t, cfg)
		for i := range cfg.MaxEntries {
			admit(t, l, junk(i)).Fail() // a full map, so every later new key evicts
		}
		for range 99 {
			admit(t, l, target).Fail()
		}
		for i := range cfg.MaxEntries - 1 {
			admit(t, l, junk(cfg.MaxEntries+i)).Fail()
		}
		admit(t, l, target).Fail()
		refuseIn(t, l, target, "account")
	})
	t.Run("a target that keeps trying keeps its count through any flood", func(t *testing.T) {
		t.Parallel()
		l, _ := newTest(t, cfg)
		for range 100 {
			admit(t, l, target).Fail()
		}
		for i := range 500 {
			if i%(cfg.MaxEntries-1) == 0 {
				refuseIn(t, l, target, "account")
			}
			admit(t, l, junk(i)).Fail()
		}
		refuseIn(t, l, target, "account")
	})
}

// TestEvictionForgetsLeastRecent pins the documented cost of a bounded
// map: a key evicted by newer keys starts over, and each Prune tick reports
// the at-limit evictions since the last in one Eviction per dimension.
func TestEvictionForgetsLeastRecent(t *testing.T) {
	t.Parallel()
	src := ipOf("203.0.113.9")
	target := Attempt{IP: src, Account: NameKey("target")}
	filler := Attempt{IP: src, Account: NameKey("filler")}

	t.Run("alternating keys pass the limit of a full map", func(t *testing.T) {
		t.Parallel()
		rec := &evictions{}
		cfg := evictionConfig(rec.record)
		cfg.Account = Rate{Limit: 2, Window: time.Hour}
		l, _ := newTest(t, cfg)
		for range 3 {
			admit(t, l, target).Fail()
			admit(t, l, filler).Fail()
		}
		l.tick()
		if got := rec.all(); len(got) != 0 {
			t.Errorf("evictions below the limit reported: %+v, want none", got)
		}
	})
	t.Run("at-limit evictions report once per tick with their count", func(t *testing.T) {
		t.Parallel()
		rec := &evictions{}
		l, _ := newTest(t, evictionConfig(rec.record))
		admit(t, l, target).Fail()
		for range 2 {
			admit(t, l, filler).Fail()
			admit(t, l, target).Fail()
		}
		l.tick()
		admit(t, l, filler).Fail()
		l.tick()
		l.tick()
		want := []Eviction{{Dimension: "account", Keys: 4}, {Dimension: "account", Keys: 1}}
		if got := rec.all(); !slices.Equal(got, want) {
			t.Errorf("evictions over three ticks = %+v, want %+v", got, want)
		}
	})
}

func TestNewKeyNeverRefusedAtCapacity(t *testing.T) {
	t.Parallel()
	cfg := DefaultConfig()
	cfg.IP = Rate{Limit: 1, Window: time.Hour}
	cfg.Account = Rate{Limit: 1, Window: time.Hour}
	cfg.Request = Rate{Limit: 1, Window: time.Hour}
	cfg.MaxEntries = 3

	t.Run("account", func(t *testing.T) {
		t.Parallel()
		c := cfg
		c.IP = Rate{Limit: 1 << 20, Window: time.Hour}
		l, _ := newTest(t, c)
		src := ipOf("203.0.113.9")
		for i := range c.MaxEntries + 5 {
			admit(t, l, Attempt{IP: src, Account: NameKey(fmt.Sprintf("a%d", i))}).Fail()
		}
		checkAccounts(t, l, "a5", "a6", "a7")
	})
	t.Run("ip", func(t *testing.T) {
		t.Parallel()
		l, _ := newTest(t, cfg)
		for i := range cfg.MaxEntries + 5 {
			admit(t, l, Attempt{IP: nthIP(i)}).Fail()
		}
		refuseIn(t, l, Attempt{IP: nthIP(cfg.MaxEntries + 4)}, "ip")
	})
	t.Run("request", func(t *testing.T) {
		t.Parallel()
		l, _ := newTest(t, cfg)
		for i := range cfg.MaxEntries + 5 {
			if err := l.Request(nthIP(i)); err != nil {
				t.Errorf("Request from new IP %d at capacity: %v", i, err)
			}
		}
	})
}

func TestTouchRefreshesRecency(t *testing.T) {
	t.Parallel()
	cfg := DefaultConfig()
	cfg.IP = Rate{Limit: 1 << 20, Window: time.Hour}
	cfg.Account = Rate{Limit: 2, Window: time.Hour}
	cfg.MaxEntries = 2
	src := ipOf("203.0.113.9")
	acct := func(name string) Attempt { return Attempt{IP: src, Account: NameKey(name)} }

	t.Run("an admitted attempt", func(t *testing.T) {
		t.Parallel()
		l, _ := newTest(t, cfg)
		admit(t, l, acct("a")).Fail()
		admit(t, l, acct("b")).Fail()
		admit(t, l, acct("a")).Fail()
		admit(t, l, acct("c")).Fail()
		checkAccounts(t, l, "a", "c")
	})
	t.Run("a refused attempt keeps a busy at-limit key", func(t *testing.T) {
		t.Parallel()
		l, _ := newTest(t, cfg)
		admit(t, l, acct("a")).Fail()
		admit(t, l, acct("a")).Fail()
		admit(t, l, acct("b")).Fail()
		refuseIn(t, l, acct("a"), "account")
		admit(t, l, acct("c")).Fail()
		checkAccounts(t, l, "a", "c")
		refuseIn(t, l, acct("a"), "account")
	})
	t.Run("a request", func(t *testing.T) {
		t.Parallel()
		c := cfg
		c.Request = Rate{Limit: 1, Window: time.Hour}
		l, _ := newTest(t, c)
		for _, i := range []int{0, 1} {
			if err := l.Request(nthIP(i)); err != nil {
				t.Fatalf("Request %d: %v", i, err)
			}
		}
		if err := l.Request(nthIP(0)); !errors.Is(err, ErrRefused) {
			t.Fatalf("second Request from IP 0 = %v, want refused", err)
		}
		if err := l.Request(nthIP(2)); err != nil {
			t.Fatalf("Request 2: %v", err)
		}
		if err := l.Request(nthIP(0)); !errors.Is(err, ErrRefused) {
			t.Errorf("IP 0 after a new key = %v, want still refused: the refusal kept it recent", err)
		}
	})
}

func checkAccounts(t *testing.T, l *Limiter, names ...string) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.account.windows) != len(names) {
		t.Errorf("tracking %d accounts, want %d", len(l.account.windows), len(names))
	}
	for _, n := range names {
		if _, ok := l.account.windows[NameKey(n)]; !ok {
			t.Errorf("account %q was evicted", n)
		}
	}
}

type dimState[K comparable] struct {
	entries map[K][]entry
	order   []K
}

func stateOf[K comparable](d *dimension[K]) dimState[K] {
	s := dimState[K]{entries: make(map[K][]entry, len(d.windows))}
	for k, w := range d.windows {
		s.entries[k] = slices.Clone(w.entries)
	}
	for w := d.head; w != nil; w = w.next {
		s.order = append(s.order, w.key)
	}
	return s
}

type attemptState struct {
	ip      dimState[netip.Addr]
	account dimState[Account]
}

func stateOfAttempts(l *Limiter) attemptState {
	l.mu.Lock()
	defer l.mu.Unlock()
	return attemptState{ip: stateOf(l.ip), account: stateOf(l.account)}
}

func checkKept[K comparable](t *testing.T, dim string, before, after dimState[K], order ...K) {
	t.Helper()
	if !maps.EqualFunc(after.entries, before.entries, slices.Equal[[]entry]) {
		t.Errorf("%s windows = %v, want unchanged %v", dim, after.entries, before.entries)
	}
	if !slices.Equal(after.order, order) {
		t.Errorf("%s recency = %v, want %v", dim, after.order, order)
	}
}

func TestRefusedAttemptAddsNothing(t *testing.T) {
	t.Parallel()
	cfg := DefaultConfig()
	cfg.IP = Rate{Limit: 1 << 20, Window: time.Hour}
	cfg.Account = Rate{Limit: 1 << 20, Window: time.Hour}
	cfg.MaxEntries = 2
	ipA, ipB, ipC := ipOf("192.0.2.1"), ipOf("192.0.2.2"), ipOf("192.0.2.3")
	keyA, keyB := ipA.bucket(64), ipB.bucket(64)
	alice, bob := UserKey(1), UserKey(2)

	t.Run("refused in account from an untracked IP", func(t *testing.T) {
		t.Parallel()
		c := cfg
		c.Account.Limit = 2
		l, _ := newTest(t, c)
		admit(t, l, Attempt{IP: ipA, Account: alice}).Fail()
		admit(t, l, Attempt{IP: ipB, Account: alice}).Fail()
		admit(t, l, Attempt{IP: ipA, Account: bob}).Fail()
		before := stateOfAttempts(l)
		refuseIn(t, l, Attempt{IP: ipC, Account: alice}, "account")
		after := stateOfAttempts(l)
		checkKept(t, "ip", before.ip, after.ip, keyA, keyB)
		checkKept(t, "account", before.account, after.account, alice, bob)
	})
	t.Run("refused in ip for an untracked account and a known browser", func(t *testing.T) {
		t.Parallel()
		c := cfg
		c.IP.Limit = 2
		l, _ := newTest(t, c)
		admit(t, l, Attempt{IP: ipA, Account: alice}).Fail()
		admit(t, l, Attempt{IP: ipA, Account: bob}).Fail()
		before := stateOfAttempts(l)
		refuseIn(t, l, Attempt{IP: ipA, Account: alice}, "ip")
		refuseIn(t, l, Attempt{IP: ipA, Account: UserKey(3)}, "ip")
		dave := UserKey(4)
		refuseIn(t, l, Attempt{IP: ipA, Account: dave, Browser: "b1"}, "ip")
		after := stateOfAttempts(l)
		checkKept(t, "ip", before.ip, after.ip, keyA)
		checkKept(t, "account", before.account, after.account, alice, bob)
	})
}

func TestRetryAfterExact(t *testing.T) {
	t.Parallel()
	t.Run("the oldest live failure sets RetryAfter", func(t *testing.T) {
		t.Parallel()
		cfg := DefaultConfig()
		cfg.IP = Rate{Limit: 3, Window: 15 * time.Minute}
		l, clk := newTest(t, cfg)
		a := Attempt{IP: ipOf("192.0.2.1")}
		for range 3 {
			admit(t, l, a)
			clk.advance(time.Minute)
		}
		clk.advance(2 * time.Minute) // t0+5m
		if got := refuse(t, l, a).RetryAfter; got != 10*time.Minute {
			t.Errorf("RetryAfter at t0+5m = %v, want 10m", got)
		}
		clk.advance(10*time.Minute - time.Nanosecond)
		if got := refuse(t, l, a).RetryAfter; got != time.Nanosecond {
			t.Errorf("RetryAfter at t0+15m-1ns = %v, want 1ns", got)
		}
		clk.advance(time.Nanosecond)
		admit(t, l, a)
		if got := refuse(t, l, a).RetryAfter; got != time.Minute {
			t.Errorf("RetryAfter at t0+15m = %v, want 1m", got)
		}
		l.mu.Lock()
		n := len(l.ip.windows[a.IP.bucket(64)].entries)
		l.mu.Unlock()
		if n != 3 {
			t.Errorf("window holds %d entries, want the limit, 3", n)
		}
	})
	t.Run("the longest wait names the dimension", func(t *testing.T) {
		t.Parallel()
		cfg := DefaultConfig()
		cfg.IP = Rate{Limit: 1, Window: 10 * time.Minute}
		cfg.Account = Rate{Limit: 1, Window: 50 * time.Minute}
		l, _ := newTest(t, cfg)
		a := Attempt{IP: ipOf("192.0.2.1"), Account: UserKey(1)}
		admit(t, l, a)
		ref := refuse(t, l, a)
		if ref.Dimension != "account" || ref.RetryAfter != 50*time.Minute {
			t.Errorf("refused %+v, want account after 50m", *ref)
		}
		cfg.IP.Window = 2 * time.Hour
		l2, _ := newTest(t, cfg)
		admit(t, l2, a)
		if ref := refuse(t, l2, a); ref.Dimension != "ip" || ref.RetryAfter != 2*time.Hour {
			t.Errorf("refused %+v, want ip after 2h", *ref)
		}
	})
}

func TestRequest(t *testing.T) {
	t.Parallel()
	cfg := DefaultConfig()
	cfg.Request = Rate{Limit: 2, Window: time.Minute}
	cfg.IP = Rate{Limit: 2, Window: time.Minute}
	l, clk := newTest(t, cfg)
	ip := ipOf("192.0.2.1")
	for range 2 {
		if err := l.Request(ip); err != nil {
			t.Fatalf("Request: %v", err)
		}
	}
	clk.advance(10 * time.Second)
	err := l.Request(ip)
	var ref *RefusedError
	if !errors.As(err, &ref) || !errors.Is(err, ErrRefused) {
		t.Fatalf("third Request = %v, want *RefusedError", err)
	}
	if ref.Dimension != "request" || ref.RetryAfter != 50*time.Second {
		t.Errorf("refused %+v, want request after 50s", *ref)
	}
	t.Run("a refused request is not counted", func(t *testing.T) {
		clk.advance(50 * time.Second) // the two admitted requests age out
		for i := range 2 {
			if err := l.Request(ip); err != nil {
				t.Errorf("Request %d once the window passed: %v", i, err)
			}
		}
	})
	t.Run("requests and attempts count apart", func(t *testing.T) {
		apart, _ := newTest(t, cfg)
		admit(t, apart, Attempt{IP: ip})
		admit(t, apart, Attempt{IP: ip})
		refuseIn(t, apart, Attempt{IP: ip}, "ip")
		if err := apart.Request(ip); err != nil {
			t.Errorf("Request after attempts filled the ip window: %v", err)
		}
	})
	t.Run("Request never waits on the attempt lock", func(t *testing.T) {
		l.mu.Lock()
		defer l.mu.Unlock()
		done := make(chan error, 1)
		go func() { done <- l.Request(ipOf("192.0.2.2")) }()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Request: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("Request blocked while the attempt lock was held")
		}
	})
}

func TestRequestConcurrentExact(t *testing.T) {
	t.Parallel()
	const limit, n, keys = 10, 500, 8
	cfg := DefaultConfig()
	cfg.Request = Rate{Limit: limit, Window: time.Hour}
	l, _ := newTest(t, cfg)
	// One race on one key interleaves too rarely to catch a lock split
	// between check and add every run, so each of several keys gets its own.
	for k := range keys {
		ip := nthIP(k)
		start := make(chan struct{})
		var admitted, refused atomic.Int64
		var wg sync.WaitGroup
		for range n {
			wg.Go(func() {
				<-start
				err := l.Request(ip)
				var ref *RefusedError
				switch {
				case err == nil:
					admitted.Add(1)
				case errors.As(err, &ref) && ref.Dimension == "request":
					refused.Add(1)
				default:
					t.Errorf("Request: %v", err)
				}
			})
		}
		close(start)
		wg.Wait()
		if got := admitted.Load(); got != limit {
			t.Errorf("key %d admitted %d of %d, want exactly %d", k, got, n, limit)
		}
		if got := refused.Load(); got != n-limit {
			t.Errorf("key %d refused in \"request\" %d, want %d", k, got, n-limit)
		}
	}
}

// TestLookup: an account's lookups count up to its window and the next is
// refused until the oldest ages out; a refused lookup is not counted, and
// accounts and the attempt windows count apart.
func TestLookup(t *testing.T) {
	t.Parallel()
	cfg := DefaultConfig()
	cfg.Lookup = Rate{Limit: 2, Window: time.Minute}
	l, clk := newTest(t, cfg)
	alice, bob := UserKey(1), UserKey(2)
	for range 2 {
		if err := l.Lookup(alice); err != nil {
			t.Fatalf("Lookup: %v", err)
		}
	}
	if err := l.Lookup(Account{}); err == nil || errors.Is(err, ErrRefused) {
		t.Errorf("Lookup of no account = %v, want an error that is no refusal", err)
	}
	clk.advance(10 * time.Second)
	err := l.Lookup(alice)
	var ref *RefusedError
	if !errors.As(err, &ref) || !errors.Is(err, ErrRefused) {
		t.Fatalf("third Lookup = %v, want *RefusedError", err)
	}
	if ref.Dimension != "lookup" || ref.RetryAfter != 50*time.Second {
		t.Errorf("refused %+v, want lookup after 50s", *ref)
	}
	if err := l.Lookup(bob); err != nil {
		t.Errorf("another account's Lookup = %v, want it counted", err)
	}
	admit(t, l, Attempt{IP: ipOf("192.0.2.1"), Account: alice})
	clk.advance(50 * time.Second) // the two counted lookups age out
	for i := range 2 {
		if err := l.Lookup(alice); err != nil {
			t.Errorf("Lookup %d once the window passed: %v", i, err)
		}
	}
	clk.advance(time.Minute)
	l.pruneAll()
	l.mu.Lock()
	n := len(l.lookup.windows)
	l.mu.Unlock()
	if n != 0 {
		t.Errorf("lookup windows after every lookup aged out and a prune = %d, want 0", n)
	}
}

func TestPrune(t *testing.T) {
	t.Parallel()
	cfg := DefaultConfig()
	l, clk := newTest(t, cfg)
	stale := Attempt{IP: ipOf("192.0.2.1"), Account: UserKey(6)}
	admit(t, l, stale).Fail()
	if err := l.Request(stale.IP); err != nil {
		t.Fatal(err)
	}
	known := func(id string) {
		if !l.Known(id) {
			t.Fatalf("Known(%s) = false", id)
		}
	}
	known("b6")
	clk.advance(time.Hour)
	fresh := Attempt{IP: ipOf("192.0.2.2"), Account: UserKey(7)}
	admit(t, l, fresh).Fail()
	known("b7")
	l.pruneAll()
	l.requestMu.Lock()
	if len(l.request.windows) != 0 {
		t.Errorf("tracking %d request windows, want 0", len(l.request.windows))
	}
	l.requestMu.Unlock()
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.ip.windows[stale.IP.bucket(64)]; ok {
		t.Error("the stale IP window survived prune")
	}
	if _, ok := l.ip.windows[fresh.IP.bucket(64)]; !ok {
		t.Error("prune dropped a live IP window")
	}
	if _, ok := l.account.windows[stale.Account]; ok {
		t.Error("the stale account window survived prune")
	}
	if len(l.account.windows) != 1 {
		t.Errorf("tracking %d accounts, want 1", len(l.account.windows))
	}
	if _, ok := l.known.windows["b7"]; !ok || len(l.known.windows) != 1 {
		t.Errorf("tracking %d Known windows, want user 7's alone", len(l.known.windows))
	}
}

func TestPruneLoop(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.IP = Rate{Limit: 10, Window: 30 * time.Second}
		cfg.Prune = time.Minute
		l, err := New(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		admit(t, l, Attempt{IP: ipOf("192.0.2.1")})
		time.Sleep(time.Minute + time.Second) // past one prune tick
		synctest.Wait()
		l.mu.Lock()
		n := len(l.ip.windows)
		l.mu.Unlock()
		if n != 0 {
			t.Errorf("tracking %d IP windows after the prune tick, want 0", n)
		}
		if err := l.Shutdown(t.Context()); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
	})
}

func TestShutdown(t *testing.T) {
	t.Parallel()
	t.Run("waits and repeats", func(t *testing.T) {
		t.Parallel()
		l, err := New(t.Context(), DefaultConfig())
		if err != nil {
			t.Fatal(err)
		}
		for i := range 2 {
			if err := l.Shutdown(t.Context()); err != nil {
				t.Errorf("Shutdown %d: %v", i, err)
			}
		}
		ended, cancel := context.WithCancel(t.Context())
		cancel()
		if err := l.Shutdown(ended); err != nil {
			t.Errorf("Shutdown with an ended ctx after exit = %v, want nil", err)
		}
	})
	t.Run("the New context stops the goroutine", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		l, err := New(ctx, DefaultConfig())
		if err != nil {
			t.Fatal(err)
		}
		cancel()
		<-l.done
	})
	t.Run("an ended ctx before exit returns its error", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			// Only pruneAll reads the clock here, so the first tick parks
			// the goroutine inside it until release.
			now := func() time.Time {
				once.Do(func() { close(entered) })
				<-release
				return time.Now()
			}
			cfg := DefaultConfig()
			l, err := newLimiter(t.Context(), &cfg, now)
			if err != nil {
				t.Fatal(err)
			}
			time.Sleep(cfg.Prune)
			<-entered
			ended, cancel := context.WithCancel(t.Context())
			cancel()
			if err := l.Shutdown(ended); !errors.Is(err, context.Canceled) {
				t.Errorf("Shutdown = %v, want context.Canceled", err)
			}
			close(release)
			if err := l.Shutdown(t.Context()); err != nil {
				t.Errorf("second Shutdown: %v", err)
			}
		})
	})
}

// evictions records every Eviction a Limiter hands its Config.Evicted.
type evictions struct {
	got []Eviction
	mu  sync.Mutex
}

func (e *evictions) record(ev Eviction) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.got = append(e.got, ev)
}

func (e *evictions) all() []Eviction {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.got)
}

// evictAtLimit makes l's account dimension, at MaxEntries 1 and an Account
// limit of 1, evict one window at its limit.
func evictAtLimit(t *testing.T, l *Limiter) {
	t.Helper()
	admit(t, l, Attempt{IP: ipOf("192.0.2.1"), Account: NameKey("a")}).Fail()
	admit(t, l, Attempt{IP: ipOf("192.0.2.1"), Account: NameKey("b")}).Fail()
}

func evictionConfig(evicted func(Eviction)) Config {
	cfg := DefaultConfig()
	cfg.Evicted = evicted
	cfg.MaxEntries = 1
	cfg.Account = Rate{Limit: 1, Window: time.Hour}
	return cfg
}

func TestEvicted(t *testing.T) {
	t.Parallel()
	t.Run("each Prune tick reports, before Shutdown", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			rec := &evictions{}
			cfg := evictionConfig(rec.record)
			cfg.Prune = time.Minute
			l, err := New(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			// The second tick reports two: b, left at its limit by the
			// first round, is evicted by a's return, then a by b's.
			wants := [][]Eviction{
				{{Dimension: "account", Keys: 1}},
				{{Dimension: "account", Keys: 1}, {Dimension: "account", Keys: 2}},
			}
			for tick, want := range wants {
				evictAtLimit(t, l)
				time.Sleep(time.Minute)
				synctest.Wait()
				if got := rec.all(); !slices.Equal(got, want) {
					t.Fatalf("reports after %d Prune ticks = %+v, want %+v", tick+1, got, want)
				}
			}
			if err := l.Shutdown(t.Context()); err != nil {
				t.Errorf("Shutdown: %v", err)
			}
		})
	})
	t.Run("Shutdown reports what the last tick did not", func(t *testing.T) {
		t.Parallel()
		rec := &evictions{}
		l, err := New(t.Context(), evictionConfig(rec.record))
		if err != nil {
			t.Fatal(err)
		}
		evictAtLimit(t, l)
		if err := l.Shutdown(t.Context()); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}
		if got, want := rec.all(), []Eviction{{Dimension: "account", Keys: 1}}; !slices.Equal(got, want) {
			t.Errorf("evictions after Shutdown = %+v, want %+v", got, want)
		}
	})
}

func TestEvictionPerDimension(t *testing.T) {
	t.Parallel()
	rec := &evictions{}
	cfg := evictionConfig(rec.record)
	cfg.IP = Rate{Limit: 1, Window: time.Hour}
	cfg.Known = Rate{Limit: 1, Window: time.Hour}
	cfg.Lookup = Rate{Limit: 1, Window: time.Hour}
	cfg.Request = Rate{Limit: 1, Window: time.Hour}
	l, _ := newTest(t, cfg)
	// Every attempt below uses a new IP, so each after the first evicts the
	// previous IP at its limit: one ip eviction, as of each other kind.
	admit(t, l, Attempt{IP: nthIP(1), Account: NameKey("a")}).Fail()
	admit(t, l, Attempt{IP: nthIP(2), Account: NameKey("b")}).Fail()
	for _, id := range []string{"b1", "b2"} {
		if !l.Known(id) {
			t.Fatalf("Known(%s) = false", id)
		}
	}
	for _, id := range []int64{1, 2} {
		if err := l.Lookup(UserKey(id)); err != nil {
			t.Fatalf("Lookup of user %d: %v", id, err)
		}
	}
	for i := range 2 {
		if err := l.Request(nthIP(1 + i)); err != nil {
			t.Fatalf("Request %d: %v", i, err)
		}
	}
	l.tick()
	want := []Eviction{{"ip", 1}, {"account", 1}, {"known", 1}, {"lookup", 1}, {"request", 1}}
	if got := rec.all(); !slices.Equal(got, want) {
		t.Errorf("evictions = %+v, want %+v", got, want)
	}
}

func TestEvictedDoesNotBlockAdmission(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	l, _ := newTest(t, evictionConfig(func(Eviction) {
		once.Do(func() { close(entered) })
		<-release
	}))
	evictAtLimit(t, l)
	ticked := make(chan struct{})
	go func() {
		l.tick()
		close(ticked)
	}()
	<-entered
	for name, try := range map[string]func() error{
		"attempt": func() error {
			_, err := l.Attempt(Attempt{IP: ipOf("192.0.2.2"), Account: NameKey("c")})
			return err
		},
		"request": func() error { return l.Request(ipOf("192.0.2.2")) },
	} {
		t.Run(name, func(t *testing.T) {
			done := make(chan error, 1)
			go func() { done <- try() }()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("admission while Evicted runs: %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Error("an admission blocked on Evicted")
			}
		})
	}
	close(release)
	<-ticked
}

func BenchmarkAttempt(b *testing.B) {
	cfg := DefaultConfig()
	cfg.IP = Rate{Limit: 1 << 30, Window: time.Hour}
	l, err := New(b.Context(), cfg)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := l.Shutdown(context.Background()); err != nil {
			b.Error(err)
		}
	})
	var next atomic.Int64
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		a := Attempt{IP: nthIP(int(next.Add(1))), Account: UserKey(1)}
		for pb.Next() {
			r, err := l.Attempt(a)
			if err != nil {
				b.Error(err)
				return
			}
			r.Succeed()
		}
	})
}

func TestAttemptOmitIP(t *testing.T) {
	t.Parallel()
	cfg := DefaultConfig()
	cfg.IP = Rate{Limit: 1, Window: time.Hour}
	cfg.Account = Rate{Limit: 1, Window: time.Hour}
	ip := ipOf("192.0.2.1")
	omitted := func(id int64, browser string) Attempt {
		return Attempt{IP: ip, Account: UserKey(id), Browser: browser, OmitIP: true}
	}

	t.Run("spent IP window not checked", func(t *testing.T) {
		t.Parallel()
		l, _ := newTest(t, cfg)
		admit(t, l, Attempt{IP: ip}).Fail()
		refuseIn(t, l, Attempt{IP: ip}, "ip")
		admit(t, l, omitted(1, "")).Fail()
	})
	t.Run("IP not charged", func(t *testing.T) {
		t.Parallel()
		l, _ := newTest(t, cfg)
		admit(t, l, omitted(1, "")).Fail()
		admit(t, l, omitted(2, "")).Cancel()
		admit(t, l, omitted(3, "")).Succeed()
		admit(t, l, Attempt{IP: ip})
		refuseIn(t, l, Attempt{IP: ip}, "ip")
	})
	t.Run("zero IP is still the unknown key", func(t *testing.T) {
		t.Parallel()
		l, _ := newTest(t, cfg)
		admit(t, l, Attempt{Account: UserKey(1)}).Fail()
		refuseIn(t, l, Attempt{Account: UserKey(2)}, "ip")
		admit(t, l, Attempt{Account: UserKey(3), OmitIP: true})
	})
	t.Run("account window still refuses", func(t *testing.T) {
		t.Parallel()
		l, _ := newTest(t, cfg)
		admit(t, l, omitted(1, "")).Fail()
		refuseIn(t, l, omitted(1, ""), "account")
	})
	t.Run("a known browser is counted nowhere here", func(t *testing.T) {
		t.Parallel()
		l, _ := newTest(t, cfg)
		for range 3 {
			r := admit(t, l, omitted(1, "b1"))
			if !r.Known() {
				t.Fatal("the browser is not known")
			}
			r.Fail()
		}
	})
	t.Run("no account", func(t *testing.T) {
		t.Parallel()
		l, _ := newTest(t, cfg)
		r, err := l.Attempt(Attempt{IP: ip, OmitIP: true})
		if _, refused := errors.AsType[*RefusedError](err); err == nil || refused || r != nil {
			t.Errorf("OmitIP with no Account = (%v, %v), want (nil, an error that is not a refusal)", r, err)
		}
		admit(t, l, Attempt{IP: ip})
	})
}

// An anonymous sign-in opts in to MaskAccountLimit, so its answer never
// tells that others failed on the account: one Attempt decides it under the lock,
// a full window admitting a reservation that charges the IP alone.
func TestMaskAccountLimit(t *testing.T) {
	t.Parallel()
	cfg := DefaultConfig()
	cfg.IP = Rate{Limit: 2, Window: 15 * time.Minute}
	cfg.Account = Rate{Limit: 1, Window: time.Hour}
	ip, other := ipOf("192.0.2.1"), ipOf("192.0.2.2")
	masked := func(ip IP, id int64, browser string) Attempt {
		return Attempt{IP: ip, Account: UserKey(id), Browser: browser, MaskAccountLimit: true}
	}
	ipEntries := func(l *Limiter, ip IP) int {
		l.mu.Lock()
		defer l.mu.Unlock()
		if w := l.ip.windows[ip.bucket(64)]; w != nil {
			return len(w.entries)
		}
		return 0
	}

	t.Run("an open window admits as usual", func(t *testing.T) {
		t.Parallel()
		l, _ := newTest(t, cfg)
		if r := admit(t, l, masked(ip, 1, "")); r.Masked() {
			t.Error("Masked() = true for an account with room")
		}
		refuseIn(t, l, Attempt{IP: other, Account: UserKey(1)}, "account")
	})
	t.Run("a full window admits a masked attempt on the IP alone", func(t *testing.T) {
		t.Parallel()
		l, _ := newTest(t, cfg)
		admit(t, l, Attempt{IP: other, Account: UserKey(1)}).Fail()
		r := admit(t, l, masked(ip, 1, ""))
		if !r.Masked() || r.Known() {
			t.Fatalf("Masked() = %t, Known() = %t; want a masked reservation of a new browser", r.Masked(), r.Known())
		}
		if n := ipEntries(l, ip); n != 1 {
			t.Errorf("IP window holds %d entries, want the masked attempt's one", n)
		}
		l.mu.Lock()
		n := len(l.account.windows[UserKey(1)].entries)
		l.mu.Unlock()
		if n != 1 {
			t.Errorf("account window holds %d entries, want the one failure before: a masked attempt adds none", n)
		}
	})
	t.Run("Fail and Succeed keep the IP charge, Cancel removes it", func(t *testing.T) {
		t.Parallel()
		l, _ := newTest(t, cfg)
		admit(t, l, Attempt{IP: other, Account: UserKey(1)}).Fail()
		admit(t, l, masked(ip, 1, "")).Cancel()
		if n := ipEntries(l, ip); n != 0 {
			t.Errorf("IP entries after Cancel = %d, want 0", n)
		}
		succeeded := admit(t, l, masked(ip, 1, ""))
		succeeded.Succeed()
		succeeded.Cancel() // too late: Succeed has settled it as a failure
		admit(t, l, masked(ip, 1, "")).Fail()
		if n := ipEntries(l, ip); n != 2 {
			t.Errorf("IP entries after Succeed and Fail = %d, want 2: both settle as a failure", n)
		}
		refuseIn(t, l, Attempt{IP: ip}, "ip")
		refuseIn(t, l, Attempt{IP: ipOf("192.0.2.3"), Account: UserKey(1)}, "account")
	})
	t.Run("a masked reservation settles once, the first settlement winning", func(t *testing.T) {
		t.Parallel()
		l, _ := newTest(t, cfg)
		admit(t, l, Attempt{IP: other, Account: UserKey(1)}).Fail()
		failed := admit(t, l, masked(ip, 1, ""))
		failed.Fail()
		failed.Cancel()
		failed.Succeed()
		cancelled := admit(t, l, masked(ip, 1, ""))
		cancelled.Cancel()
		cancelled.Fail()
		cancelled.Cancel()
		if n := ipEntries(l, ip); n != 1 {
			t.Errorf("IP entries after Fail then Cancel, and Cancel then Fail = %d, want 1: each keeps its first settlement", n)
		}
	})
	t.Run("a full IP answers its own wait, whatever the account's", func(t *testing.T) {
		t.Parallel()
		for _, acct := range []time.Duration{5 * time.Minute, 50 * time.Minute} {
			c := cfg
			c.IP = Rate{Limit: 1, Window: 10 * time.Minute}
			c.Account = Rate{Limit: 1, Window: acct}
			l, _ := newTest(t, c)
			admit(t, l, Attempt{IP: ip, Account: UserKey(1)}).Fail()
			if ref := refuse(t, l, masked(ip, 1, "")); ref.Dimension != "ip" || ref.RetryAfter != 10*time.Minute {
				t.Errorf("account window %v: refused %+v, want ip after 10m", acct, *ref)
			}
			if ref := refuse(t, l, masked(ip, 2, "")); ref.Dimension != "ip" || ref.RetryAfter != 10*time.Minute {
				t.Errorf("account window %v, a fresh account: refused %+v, want ip after 10m", acct, *ref)
			}
		}
	})
	t.Run("a known browser is never masked", func(t *testing.T) {
		t.Parallel()
		l, _ := newTest(t, cfg)
		admit(t, l, Attempt{IP: other, Account: UserKey(1)}).Fail()
		if r := admit(t, l, masked(ip, 1, "b1")); r.Masked() || !r.Known() {
			t.Errorf("Masked() = %t, Known() = %t beside a full window of new browsers", r.Masked(), r.Known())
		}
	})
	t.Run("masking needs an Account and the IP dimension", func(t *testing.T) {
		t.Parallel()
		l, _ := newTest(t, cfg)
		for _, a := range []Attempt{
			{IP: ip, MaskAccountLimit: true},
			{IP: ip, Account: UserKey(1), OmitIP: true, MaskAccountLimit: true},
		} {
			r, err := l.Attempt(a)
			if _, refused := errors.AsType[*RefusedError](err); err == nil || refused || r != nil {
				t.Errorf("Attempt(%+v) = (%v, %v), want (nil, an error that is not a refusal)", a, r, err)
			}
		}
		if n := ipEntries(l, ip); n != 0 {
			t.Errorf("IP entries after the refused calls = %d, want 0", n)
		}
	})
}

// TestUnknownIPSharesOneKey pins IPKey's documented zero-address rule:
// every client the caller resolved no address for shares one window, in
// both the IP and the request dimension.
func TestUnknownIPSharesOneKey(t *testing.T) {
	t.Parallel()
	unknown := IPKey(netip.Addr{})
	if unknown != (IP{}) {
		t.Errorf("IPKey(zero Addr) = %+v, want the zero IP", unknown)
	}
	cfg := DefaultConfig()
	cfg.IP = Rate{Limit: 1, Window: time.Hour}
	cfg.Request = Rate{Limit: 1, Window: time.Hour}
	l, _ := newTest(t, cfg)
	admit(t, l, Attempt{IP: unknown, Account: UserKey(1)}).Fail()
	refuseIn(t, l, Attempt{IP: IP{}, Account: UserKey(2)}, "ip")
	if err := l.Request(unknown); err != nil {
		t.Fatalf("first Request: %v", err)
	}
	if err := l.Request(IP{}); !errors.Is(err, ErrRefused) {
		t.Errorf("second unknown Request = %v, want ErrRefused", err)
	}
}
