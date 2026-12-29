package httpserver_test

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
)

// knellLimits are the numbers knell v4 passes.
var knellLimits = httpserver.FailureLimits{
	PerKey: 10, PerKeyWindow: 15 * time.Minute,
	Global: 60, GlobalWindow: 15 * time.Minute,
	MaxKeys: 10000, TrustPerGroup: 16, TrustWindow: time.Hour,
}

// fakeClock is a settable clock for a limiter.
type fakeClock struct{ now time.Time }

func (c *fakeClock) read() time.Time         { return c.now }
func (c *fakeClock) advance(d time.Duration) { c.now = c.now.Add(d) }

func newLimiter(t *testing.T, l httpserver.FailureLimits) (*httpserver.FailureLimiter, *fakeClock) {
	t.Helper()
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	l.Now = clock.read
	f, err := httpserver.NewFailureLimiter(l)
	if err != nil {
		t.Fatal(err)
	}
	return f, clock
}

func addr(s string) netip.Addr { return netip.MustParseAddr(s) }

// v4 is the n-th address of 198.51.100.0/24's neighbourhood, one key each.
func v4(n int) netip.Addr { return netip.AddrFrom4([4]byte{198, 51, byte(n / 256), byte(n % 256)}) }

func fail(t *testing.T, f *httpserver.FailureLimiter, a netip.Addr, n int) {
	t.Helper()
	for i := range n {
		if throttled, _ := f.Decide(a, true); throttled {
			t.Fatalf("failure %d of %d from %v was throttled", i+1, n, a)
		}
	}
}

func TestNewFailureLimiter_refuses(t *testing.T) {
	cases := []struct {
		name string
		edit func(*httpserver.FailureLimits)
		want string
	}{
		{"no per-key limit", func(l *httpserver.FailureLimits) { l.PerKey = 0 }, "PerKey"},
		{"no per-key window", func(l *httpserver.FailureLimits) { l.PerKeyWindow = 0 }, "PerKey"},
		{"a global limit with no window", func(l *httpserver.FailureLimits) { l.GlobalWindow = 0 }, "Global"},
		{"a global window with no limit", func(l *httpserver.FailureLimits) { l.Global = 0 }, "Global"},
		{"a negative global limit", func(l *httpserver.FailureLimits) { l.Global = -1 }, "Global"},
		{"no held keys", func(l *httpserver.FailureLimits) { l.MaxKeys = 0 }, "MaxKeys"},
		{"no trust slots", func(l *httpserver.FailureLimits) { l.TrustPerGroup = 0 }, "Trust"},
		{"no trust window", func(l *httpserver.FailureLimits) { l.TrustWindow = 0 }, "Trust"},
		{"an IPv6 prefix past 128", func(l *httpserver.FailureLimits) { l.IPv6Prefix = 129 }, "IPv6Prefix"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := knellLimits
			tc.edit(&l)
			if _, err := httpserver.NewFailureLimiter(l); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("NewFailureLimiter error = %v, want one naming %s", err, tc.want)
			}
		})
	}
	t.Run("the global window off", func(t *testing.T) {
		l := knellLimits
		l.Global, l.GlobalWindow = 0, 0
		if _, err := httpserver.NewFailureLimiter(l); err != nil {
			t.Errorf("Global and GlobalWindow both zero: %v", err)
		}
	})
}

func TestFailureLimiter_perKeyWindow(t *testing.T) {
	f, clock := newLimiter(t, knellLimits)
	a := addr("203.0.113.7")
	for range 10 {
		fail(t, f, a, 1)
		clock.advance(time.Minute)
	}
	// Ten failures a minute apart, the first 10m ago: the window is full
	// until the first is 15m old.
	throttled, wait := f.Decide(a, true)
	if !throttled || wait != 5*time.Minute {
		t.Fatalf("the 11th failure = (%v, %v), want throttled for 5m", throttled, wait)
	}
	if throttled, _ := f.Decide(a, false); !throttled {
		t.Error("a success from a full key was not throttled")
	}
	if throttled, _ := f.Decide(addr("203.0.113.8"), true); throttled {
		t.Error("another key was throttled by one key's window")
	}
	clock.advance(5 * time.Minute)
	if throttled, _ := f.Decide(a, true); throttled {
		t.Error("the key was still throttled once its oldest failure left the window")
	}
	if throttled, wait := f.Decide(a, true); !throttled || wait != time.Minute {
		t.Errorf("after one slot freed and was used = (%v, %v), want throttled for 1m", throttled, wait)
	}
}

func TestFailureLimiter_globalWindow(t *testing.T) {
	f, clock := newLimiter(t, knellLimits)
	for k := range 6 {
		fail(t, f, v4(k), 10)
	}
	throttled, wait := f.Decide(v4(100), true)
	if !throttled || wait != 15*time.Minute {
		t.Fatalf("a fresh key past a full global window = (%v, %v), want throttled for 15m", throttled, wait)
	}
	if throttled, _ := f.Decide(v4(101), false); !throttled {
		t.Error("a success from a key that is not exempt passed a full global window")
	}
	clock.advance(15 * time.Minute)
	if throttled, _ := f.Decide(v4(100), true); throttled {
		t.Error("the global window still throttled once its failures expired")
	}
}

func TestFailureLimiter_waitIsTheLonger(t *testing.T) {
	f, clock := newLimiter(t, httpserver.FailureLimits{
		PerKey: 2, PerKeyWindow: time.Minute, Global: 2, GlobalWindow: 10 * time.Minute,
		MaxKeys: 10, TrustPerGroup: 1, TrustWindow: time.Hour,
	})
	a := addr("192.0.2.1")
	fail(t, f, a, 2)
	clock.advance(30 * time.Second)
	if _, wait := f.Decide(a, true); wait != 10*time.Minute-30*time.Second {
		t.Errorf("wait = %v, want the global window's 9m30s, the longer of the two", wait)
	}
}

func TestFailureLimiter_waitIsThePerKeyWhenLonger(t *testing.T) {
	f, clock := newLimiter(t, httpserver.FailureLimits{
		PerKey: 2, PerKeyWindow: 10 * time.Minute, Global: 2, GlobalWindow: time.Minute,
		MaxKeys: 10, TrustPerGroup: 1, TrustWindow: time.Hour,
	})
	a := addr("192.0.2.1")
	fail(t, f, a, 2)
	clock.advance(30 * time.Second)
	if _, wait := f.Decide(a, true); wait != 10*time.Minute-30*time.Second {
		t.Errorf("wait = %v, want the key's 9m30s, the longer of the two", wait)
	}
}

func TestFailureLimiter_chargeRefreshesTheKey(t *testing.T) {
	l := knellLimits
	l.PerKey, l.MaxKeys = 2, 2
	f, _ := newLimiter(t, l)
	a, b, c := addr("192.0.2.1"), addr("192.0.2.2"), addr("192.0.2.3")
	fail(t, f, a, 1)
	fail(t, f, b, 1)
	fail(t, f, a, 1) // a is now the most recently charged
	fail(t, f, c, 1) // evicts b, the least recently charged
	if throttled, _ := f.Decide(a, true); !throttled {
		t.Error("a recharged key was evicted in place of the least recently charged one")
	}
	if throttled, _ := f.Decide(b, true); throttled {
		t.Error("the least recently charged key kept its failures")
	}
}

func TestFailureLimiter_holdsMaxKeys(t *testing.T) {
	l := knellLimits
	l.PerKey, l.MaxKeys = 1, 2
	f, _ := newLimiter(t, l)
	a, b, c := addr("192.0.2.1"), addr("192.0.2.2"), addr("192.0.2.3")
	fail(t, f, a, 1)
	fail(t, f, b, 1)
	fail(t, f, c, 1) // a third key evicts a
	for _, k := range []netip.Addr{b, c} {
		if throttled, _ := f.Decide(k, false); !throttled {
			t.Errorf("%v lost its failure with only MaxKeys keys held", k)
		}
	}
	if throttled, _ := f.Decide(a, false); throttled {
		t.Error("MaxKeys+1 keys were held")
	}
}

func TestFailureLimiter_throttledChangesNothing(t *testing.T) {
	l := knellLimits
	l.MaxKeys = 2
	f, _ := newLimiter(t, l)
	trustedKey := addr("192.0.2.10")
	f.MarkGood("job", trustedKey)
	fail(t, f, trustedKey, 1)
	fail(t, f, v4(1), 10)
	// v4(1) is full: a throttled flood from it must neither charge the
	// global window nor take an LRU slot, so trustedKey's failure stays held.
	for range 1000 {
		if throttled, _ := f.Decide(v4(1), true); !throttled {
			t.Fatal("a full key was not throttled")
		}
	}
	for k := 2; k <= 6; k++ {
		fail(t, f, v4(k), 9)
	}
	// 1 + 10 + 45 = 56 charged: a throttled flood that charged would be past 60.
	if throttled, _ := f.Decide(v4(50), true); throttled {
		t.Error("throttled requests were charged to the global window")
	}
}

func TestFailureLimiter_throttledSprayCannotEvictTrustedFailure(t *testing.T) {
	l := knellLimits
	l.MaxKeys = 3
	l.Global, l.GlobalWindow = 5, 15*time.Minute
	f, _ := newLimiter(t, l)
	trustedKey := addr("192.0.2.10")
	f.MarkGood("job", trustedKey)
	fail(t, f, trustedKey, 1)
	fail(t, f, v4(1), 4)
	// The global window is full; trustedKey's failure removes its exemption.
	for k := 2; k < 500; k++ {
		if throttled, _ := f.Decide(v4(k), true); !throttled {
			t.Fatalf("spray key %d passed a full global window", k)
		}
	}
	if throttled, _ := f.Decide(trustedKey, false); !throttled {
		t.Error("a throttled spray evicted the trusted key's failure and restored its exemption")
	}
}

func TestFailureLimiter_trust(t *testing.T) {
	t.Run("a trusted key with no failure passes a full global window", func(t *testing.T) {
		f, _ := newLimiter(t, knellLimits)
		job := addr("192.0.2.10")
		f.MarkGood("entry-1", job)
		for k := range 6 {
			fail(t, f, v4(k), 10)
		}
		if throttled, _ := f.Decide(job, false); throttled {
			t.Error("a trusted key was throttled by the global window")
		}
	})
	t.Run("the first failure ends the exemption", func(t *testing.T) {
		f, _ := newLimiter(t, knellLimits)
		job := addr("192.0.2.10")
		f.MarkGood("entry-1", job)
		for k := range 6 {
			fail(t, f, v4(k), 10)
		}
		if throttled, _ := f.Decide(job, true); throttled {
			t.Fatal("the trusted key's first failure was throttled")
		}
		if throttled, _ := f.Decide(job, false); !throttled {
			t.Error("a trusted key with a failure in its window stayed exempt")
		}
	})
	t.Run("a mark lasts the trust window", func(t *testing.T) {
		f, clock := newLimiter(t, knellLimits)
		job := addr("192.0.2.10")
		f.MarkGood("entry-1", job)
		clock.advance(time.Hour)
		for k := range 6 {
			fail(t, f, v4(k), 10)
		}
		if throttled, _ := f.Decide(job, false); !throttled {
			t.Error("a mark older than the trust window still exempted its key")
		}
	})
	t.Run("a repeat mark refreshes without taking a slot", func(t *testing.T) {
		l := knellLimits
		l.TrustPerGroup = 2
		f, clock := newLimiter(t, l)
		a, b, c := addr("192.0.2.1"), addr("192.0.2.2"), addr("192.0.2.3")
		f.MarkGood("entry-1", a)
		clock.advance(time.Minute)
		f.MarkGood("entry-1", b)
		clock.advance(time.Minute)
		f.MarkGood("entry-1", a)
		clock.advance(time.Minute)
		f.MarkGood("entry-1", c) // replaces b, now the oldest
		for k := range 6 {
			fail(t, f, v4(k), 10)
		}
		if throttled, _ := f.Decide(a, false); throttled {
			t.Error("a refreshed key was replaced")
		}
		if throttled, _ := f.Decide(c, false); throttled {
			t.Error("the new key was not trusted")
		}
		if throttled, _ := f.Decide(b, false); !throttled {
			t.Error("the group's oldest key was not the one replaced")
		}
	})
	t.Run("a group replaces only its own keys", func(t *testing.T) {
		l := knellLimits
		l.TrustPerGroup = 1
		f, _ := newLimiter(t, l)
		other, mine, next := addr("192.0.2.1"), addr("192.0.2.2"), addr("192.0.2.3")
		f.MarkGood("entry-2", other)
		f.MarkGood("entry-1", mine)
		f.MarkGood("entry-1", next)
		for k := range 6 {
			fail(t, f, v4(k), 10)
		}
		if throttled, _ := f.Decide(other, false); throttled {
			t.Error("entry-1's marks replaced entry-2's key")
		}
		if throttled, _ := f.Decide(mine, false); !throttled {
			t.Error("entry-1 kept more keys than TrustPerGroup")
		}
	})
	t.Run("an LRU eviction keeps trust", func(t *testing.T) {
		l := knellLimits
		l.MaxKeys = 1
		f, _ := newLimiter(t, l)
		job := addr("192.0.2.10")
		f.MarkGood("entry-1", job)
		for k := range 6 {
			fail(t, f, v4(k), 10)
		}
		if throttled, _ := f.Decide(job, false); throttled {
			t.Error("evicting failure records dropped a key's trust")
		}
	})
}

func TestFailureLimiter_keys(t *testing.T) {
	cases := []struct {
		name     string
		first    string
		second   string
		sameKey  bool
		v6Prefix int
	}{
		{"one IPv6 /64", "2001:db8:1:2::1", "2001:db8:1:2:ffff::9", true, 0},
		{"two IPv6 /64s", "2001:db8:1:2::1", "2001:db8:1:3::1", false, 0},
		{"one IPv6 /48 at a /48 prefix", "2001:db8:1:2::1", "2001:db8:1:3::1", true, 48},
		{"two containers in one private /64", "fd00:1::4", "fd00:1::5", false, 0},
		{"two private addresses at a /48 prefix", "fd00:1::5", "fd00:1:0:1::5", false, 48},
		{"one private address", "fd00:1::5", "fd00:1::5", true, 0},
		{"two link-local addresses", "fe80::2", "fe80::3", false, 0},
		{"two addresses in fc00::/8", "fc00::2", "fc00::3", false, 0},
		{"two IPv4 addresses behind NAT64", "64:ff9b::192.0.2.1", "64:ff9b::192.0.2.2", false, 0},
		{"an IPv4-mapped address and its IPv4", "::ffff:192.0.2.1", "192.0.2.1", true, 0},
		{"a zone dropped", "fe80::1%eth0", "fe80::1", true, 0},
		{"two IPv4 addresses", "192.0.2.1", "192.0.2.2", false, 0},
		{"two invalid addresses share one key", "", "", true, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := knellLimits
			l.PerKey, l.IPv6Prefix = 1, tc.v6Prefix
			f, _ := newLimiter(t, l)
			parse := func(s string) netip.Addr {
				if s == "" {
					return netip.Addr{}
				}
				return addr(s)
			}
			fail(t, f, parse(tc.first), 1)
			throttled, _ := f.Decide(parse(tc.second), true)
			if throttled != tc.sameKey {
				t.Errorf("second address throttled = %v, want %v (same key)", throttled, tc.sameKey)
			}
		})
	}
}

func TestFailureLimiter_ConcurrentFailuresNeverPassAFullWindow(t *testing.T) {
	f, err := httpserver.NewFailureLimiter(knellLimits)
	if err != nil {
		t.Fatal(err)
	}
	a := addr("203.0.113.7")
	var admitted atomic.Int32
	var wg sync.WaitGroup
	for range 1000 {
		wg.Go(func() {
			if throttled, _ := f.Decide(a, true); !throttled {
				admitted.Add(1)
			}
		})
	}
	wg.Wait()
	if n := admitted.Load(); n != 10 {
		t.Errorf("concurrent failures admitted %d, want exactly the per-key limit 10", n)
	}
}

// gate is a FailureLimiter.Middleware in front of a handler that answers 401
// to everything but the key "right", as an app with one static key does.
func gate(t *testing.T, f *httpserver.FailureLimiter, errs httpserver.ErrorResponder) func(from, key string) *httptest.ResponseRecorder {
	t.Helper()
	client := func(r *http.Request) netip.Addr { return netip.MustParseAddrPort(r.RemoteAddr).Addr() }
	credential := func(r *http.Request) (presented, valid bool) {
		key := r.Header.Get("X-Key")
		return key != "", key == "right"
	}
	h := f.Middleware(client, credential, errs)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, valid := credential(r); !valid {
			w.WriteHeader(http.StatusUnauthorized)
		}
		_, _ = w.Write([]byte("handler"))
	}))
	return func(from, key string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
		r.RemoteAddr = from + ":40000"
		if key != "" {
			r.Header.Set("X-Key", key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
}

func TestFailureLimiterMiddleware_refusesTheValidCredentialToo(t *testing.T) {
	limits := knellLimits
	limits.Global, limits.GlobalWindow = 0, 0
	f, clock := newLimiter(t, limits)
	ask := gate(t, f, nil)

	codes := map[int]int{}
	for i := range 1000 {
		codes[ask("198.51.100.1", "guess "+strconv.Itoa(i)).Code]++
	}
	if codes[401] != 10 || codes[429] != 990 {
		t.Errorf("1000 wrong keys got %v, want 10 times 401 and 990 times 429", codes)
	}
	if got := ask("198.51.100.1", "right").Code; got != 429 {
		t.Errorf("the right key after them got %d, want 429: another answer tells the guesser that it is right", got)
	}
	if got := ask("198.51.100.2", "right").Code; got != 200 {
		t.Errorf("another client with the right key got %d, want 200", got)
	}
	clock.advance(limits.PerKeyWindow)
	if got := ask("198.51.100.1", "right").Code; got != 200 {
		t.Errorf("the right key after the window got %d, want 200", got)
	}
}

func TestFailureLimiterMiddleware_passesRequestsWithoutACredential(t *testing.T) {
	f, _ := newLimiter(t, knellLimits)
	ask := gate(t, f, nil)
	for i := range 50 {
		if got := ask("198.51.100.1", "").Code; got != 401 {
			t.Fatalf("request %d without a key got %d, want the handler's 401", i+1, got)
		}
	}
	if got := ask("198.51.100.1", "right").Code; got != 200 {
		t.Errorf("the right key after 50 requests without one got %d, want 200", got)
	}
	for range knellLimits.PerKey {
		ask("198.51.100.1", "wrong")
	}
	if got := ask("198.51.100.1", "").Code; got != 401 {
		t.Errorf("a request without a key from a throttled client got %d, want the handler's 401", got)
	}
}

func TestFailureLimiterMiddleware_refusal(t *testing.T) {
	f, clock := newLimiter(t, knellLimits)
	ask := gate(t, f, nil)
	for range knellLimits.PerKey {
		ask("198.51.100.1", "wrong")
	}
	clock.advance(knellLimits.PerKeyWindow - 1500*time.Millisecond)
	w := ask("198.51.100.1", "right")
	if got := w.Header().Get("Retry-After"); got != "2" {
		t.Errorf("Retry-After = %q with 1.5 s left, want 2", got)
	}
	if body := w.Body.String(); !strings.Contains(body, `"too_many_auth_failures"`) || !strings.Contains(body, `"too many failed authentication attempts"`) {
		t.Errorf("body = %s, want the code too_many_auth_failures and its message", body)
	}
	again := ask("198.51.100.1", "wrong")
	right, wrong := strictEnvelope(t, w), strictEnvelope(t, again)
	right.RequestID, wrong.RequestID = "", ""
	if again.Code != w.Code || again.Header().Get("Retry-After") != "2" || !reflect.DeepEqual(right, wrong) {
		t.Errorf("a wrong key got %d %q %+v, the right one %d %q %+v: want the same", again.Code, again.Header().Get("Retry-After"), wrong, w.Code, w.Header().Get("Retry-After"), right)
	}

	own := gate(t, f, func(w http.ResponseWriter, _ *http.Request, status int, code errcode.Code, msg string) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte("own " + string(code) + ", " + msg))
	})
	if got := own("198.51.100.1", "right").Body.String(); got != "own too_many_auth_failures, too many failed authentication attempts" {
		t.Errorf("body through the app's own responder = %q", got)
	}
}

// An app with one key needs neither the global window nor what is exempt from it.
func TestFailureLimiter_withoutTheGlobalWindow(t *testing.T) {
	f, err := httpserver.NewFailureLimiter(httpserver.FailureLimits{PerKey: 2, PerKeyWindow: time.Minute, MaxKeys: 10})
	if err != nil {
		t.Fatal(err)
	}
	client := netip.MustParseAddr("198.51.100.1")
	for want := range 3 {
		f.MarkGood("app", client)
		if throttled, _ := f.Decide(client, true); throttled != (want == 2) {
			t.Errorf("failure %d: throttled = %v", want+1, throttled)
		}
	}
}

func TestFailureLimiterMiddleware_countsOnlyWrongCredentials(t *testing.T) {
	f, _ := newLimiter(t, knellLimits)
	ask := gate(t, f, nil)
	for range 50 {
		ask("198.51.100.1", "right")
	}
	for i := range knellLimits.PerKey {
		if got := ask("198.51.100.1", "wrong").Code; got != 401 {
			t.Fatalf("wrong key %d after 50 right ones got %d, want 401", i+1, got)
		}
	}
	if got := ask("198.51.100.1", "right").Code; got != 429 {
		t.Errorf("the right key after %d wrong ones got %d, want 429", knellLimits.PerKey, got)
	}
}

func TestFailureLimiterMiddleware_ConcurrentWrongCredentials(t *testing.T) {
	f, _ := newLimiter(t, knellLimits)
	ask := gate(t, f, nil)
	var reached atomic.Int64
	var wg sync.WaitGroup
	for range 200 {
		wg.Go(func() {
			if ask("198.51.100.1", "wrong").Code == 401 {
				reached.Add(1)
			}
		})
	}
	wg.Wait()
	if got := reached.Load(); got != int64(knellLimits.PerKey) {
		t.Errorf("%d of 200 wrong keys at once reached the handler, want %d", got, knellLimits.PerKey)
	}
}

func TestFailureLimiterMiddleware_nilFuncPanics(t *testing.T) {
	f, _ := newLimiter(t, knellLimits)
	client := func(*http.Request) netip.Addr { return netip.Addr{} }
	credential := func(*http.Request) (presented, valid bool) { return false, false }
	for name, build := range map[string]func(){
		"client":     func() { f.Middleware(nil, credential, nil) },
		"credential": func() { f.Middleware(client, nil, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("built without a panic")
				}
			}()
			build()
		})
	}
}
