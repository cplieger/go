package httpserver

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// fakeRoutes is a route source whose gateways and error the test sets, and
// which can hold a read until released.
type fakeRoutes struct {
	err     error
	entered chan struct{}
	release chan struct{}
	gws     []netip.Addr
	mu      sync.Mutex
	calls   int
}

func (r *fakeRoutes) read() ([]netip.Addr, error) {
	r.mu.Lock()
	r.calls++
	entered, release := r.entered, r.release
	r.entered, r.release = nil, nil
	gws, err := slices.Clone(r.gws), r.err
	r.mu.Unlock()
	if entered != nil {
		close(entered)
		<-release
	}
	return gws, err
}

func (r *fakeRoutes) set(err error, gws ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.err, r.gws = err, nil
	for _, g := range gws {
		r.gws = append(r.gws, netip.MustParseAddr(g))
	}
}

// hold makes the next read wait for release once it has closed entered.
func (r *fakeRoutes) hold() (entered, release chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entered, r.release = make(chan struct{}), make(chan struct{})
	return r.entered, r.release
}

func (r *fakeRoutes) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

type readResult struct {
	err error
	msg []byte
}

// fakeConn is a route socket fed by the test. A past read deadline ends a
// blocked read, as the runtime poller does.
type fakeConn struct {
	msgs         chan readResult
	expire       chan struct{}
	slowDeadline chan struct{}
	expireOnce   sync.Once
	closes       atomic.Int32
	deadlineSet  atomic.Bool
	deadlineDone atomic.Bool
	raced        atomic.Bool
}

func newFakeConn() *fakeConn {
	return &fakeConn{msgs: make(chan readResult, 8), expire: make(chan struct{})}
}

func (c *fakeConn) Read(p []byte) (int, error) {
	select {
	case r := <-c.msgs:
		return copy(p, r.msg), r.err
	case <-c.expire:
		return 0, os.ErrDeadlineExceeded
	}
}

func (c *fakeConn) SetReadDeadline(time.Time) error {
	c.deadlineSet.Store(true)
	if c.slowDeadline != nil {
		<-c.slowDeadline
	}
	c.expireOnce.Do(func() { close(c.expire) })
	c.deadlineDone.Store(true)
	return nil
}

func (c *fakeConn) Close() error {
	c.closes.Add(1)
	if c.deadlineSet.Load() && !c.deadlineDone.Load() {
		c.raced.Store(true)
	}
	return nil
}

func (c *fakeConn) send(msg []byte) { c.msgs <- readResult{msg: msg} }
func (c *fakeConn) fail(err error)  { c.msgs <- readResult{err: err} }

// watchFixture is a TrustedProxies over fake routes and fake sockets.
type watchFixture struct {
	routes *fakeRoutes
	tp     *TrustedProxies
	logs   *lockedBuffer
	cancel context.CancelFunc
	conns  chan *fakeConn
	events map[string]int
	onHook func(string)
	opens  atomic.Int32
	mu     sync.Mutex
}

var errNoSocket = errors.New("no socket")

// newWatch starts a set over entries whose first socket is first (nil: the
// open fails) and whose reopen backoff is backoff.
func newWatch(t *testing.T, entries []string, first *fakeConn, backoff time.Duration) *watchFixture {
	t.Helper()
	f := &watchFixture{routes: &fakeRoutes{}, logs: &lockedBuffer{}, conns: make(chan *fakeConn, 4), events: map[string]int{}}
	f.routes.set(nil, "172.17.0.1")
	if first != nil {
		f.conns <- first
	}
	ctx, cancel := context.WithCancel(t.Context())
	f.cancel = cancel
	f.tp, _ = newTrustedProxies(ctx, entries, trustOptions{
		src:    f.routes.read,
		open:   f.open,
		event:  f.hook,
		logger: slog.New(slog.NewTextHandler(f.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		min:    backoff,
		max:    backoff,
	})
	t.Cleanup(func() {
		if err := f.tp.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		cancel()
	})
	return f
}

func (f *watchFixture) open() (routeConn, error) {
	f.opens.Add(1)
	select {
	case c := <-f.conns:
		return c, nil
	default:
		return nil, errNoSocket
	}
}

func (f *watchFixture) hook(name string) {
	f.mu.Lock()
	f.events[name]++
	h := f.onHook
	f.mu.Unlock()
	if h != nil {
		h(name)
	}
}

func (f *watchFixture) event(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.events[name]
}

// waitEvent waits until the watch has reported name at least n times.
func (f *watchFixture) waitEvent(t *testing.T, name string, n int) {
	t.Helper()
	waitFor(t, name, func() bool { return f.event(name) >= n })
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func watchDone(tp *TrustedProxies) bool {
	select {
	case <-tp.done:
		return true
	default:
		return false
	}
}

func watchesRunning() int {
	buf := make([]byte, 1<<20)
	n := runtime.Stack(buf, true)
	return strings.Count(string(buf[:n]), "(*TrustedProxies).run(")
}

// waitWatchesBack waits until no more watches run than before. run closes done
// as it returns, so its frame can still be on the stack just after Close, also
// that of the test before, which before may have counted.
func waitWatchesBack(t *testing.T, before int) {
	t.Helper()
	waitFor(t, "the watch goroutine to return", func() bool { return watchesRunning() <= before })
}

func prefixes(s ...string) []netip.Prefix {
	var out []netip.Prefix
	for _, p := range s {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}

func wholeUTCSecond(t time.Time) bool {
	return !t.IsZero() && t.Location() == time.UTC && t.Nanosecond() == 0
}

// trusts asks the set as a request does: is this peer a trusted proxy?
func (t *TrustedProxies) trusts(addr string) bool {
	return inTrusted(netip.MustParseAddr(addr), t.Live())
}

func TestTrustedProxiesNetworkLeavesTheRelaysOut(t *testing.T) {
	gws := []netip.Addr{netip.MustParseAddr("172.18.0.1"), netip.MustParseAddr("fd00:1::1"), netip.MustParseAddr("172.18.255.255")}
	entries := []string{"172.18.0.0/16", "fd00:1::/64", "::ffff:10.9.0.0/112", "192.0.2.7/30"}
	tp, positions := newTrustedProxies(t.Context(), entries, trustOptions{src: staticRoutes(gws)})
	if positions != nil || tp.Refused().Positions != nil {
		t.Errorf("positions = %v, Refused() = %+v; want nothing refused", positions, tp.Refused())
	}
	for addr, want := range map[string]bool{
		"172.18.0.0": true, "172.18.0.1": false, "172.18.0.2": true, "172.18.0.5": true, "172.18.128.0": true,
		"172.18.255.254": true, "172.18.255.255": false, "172.17.255.255": false, "172.19.0.0": false,
		"fd00:1::": true, "fd00:1::1": false, "fd00:1::2": true, "fd00:1::ffff:ffff:ffff:ffff": true, "fd00:1:0:1::": false,
		"10.9.255.255": true, "10.10.0.0": false,
		"192.0.2.4": true, "192.0.2.7": true, "192.0.2.3": false, "192.0.2.8": false,
	} {
		if got := tp.trusts(addr); got != want {
			t.Errorf("%s trusted = %v, want %v", addr, got, want)
		}
	}
}

// Two visitors behind a proxy with no fixed address are told apart, and one who
// comes around it, under the gateway's address, cannot name another.
func TestTrustedProxiesNetworkTellsVisitorsApart(t *testing.T) {
	tp, _ := newTrustedProxies(t.Context(), []string{"172.18.0.0/16"}, trustOptions{src: staticRoutes([]netip.Addr{netip.MustParseAddr("172.18.0.1")})})
	for _, tc := range []struct{ peer, forwarded, want string }{
		{"172.18.0.9:4000", "198.51.100.7", "198.51.100.7"},
		{"172.18.0.9:4001", "198.51.100.8", "198.51.100.8"},
		{"172.18.0.1:4002", "198.51.100.7", "172.18.0.1"},
		{"172.18.0.9:4003", "198.51.100.7, 172.18.0.1", "172.18.0.1"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
		r.RemoteAddr = tc.peer
		r.Header.Set("X-Forwarded-For", tc.forwarded)
		r.Header.Set("X-Forwarded-Proto", "https")
		res := ResolveClient(r, tp.Live()...)
		if res.IP.String() != tc.want {
			t.Errorf("a peer %s naming %q is %s, want %s", tc.peer, tc.forwarded, res.IP, tc.want)
		}
		if want := strings.HasPrefix(tc.peer, "172.18.0.9"); res.ForwardedHTTPS != want {
			t.Errorf("a peer %s saying https is believed: %v, want %v", tc.peer, res.ForwardedHTTPS, want)
		}
	}
}

func TestTrustedProxiesTellsWhatAnEntryOpens(t *testing.T) {
	const (
		network = "level=INFO msg=httpserver.proxy.network_trusted detail=\"every machine in the network can name any client\" positions="
		relay   = "level=WARN msg=httpserver.proxy.gateway_trusted detail=\"whoever reaches the app through a published port may be able to name any client\" positions="
		unread  = "level=WARN msg=httpserver.routes.read_failed detail=\"no trusted network counts until the host's routes and addresses can be read\" error=\"no route file\" positions="
	)
	logs, routes := &lockedBuffer{}, &fakeRoutes{}
	routes.set(nil, "172.18.0.1")
	tp, _ := newTrustedProxies(t.Context(), []string{"10.0.0.5", "172.18.0.1", "nope", "10.1.0.0/16", "fd00::/64"}, trustOptions{
		src: routes.read, logger: slog.New(slog.NewTextHandler(logs, nil)),
	})
	if !tp.trusts("172.18.0.1") {
		t.Error("the gateway entered by itself is not trusted")
	}
	seen := 0
	said := func(when string, want ...string) {
		t.Helper()
		got := logs.String()[seen:]
		seen += len(got)
		for _, w := range want {
			if n := strings.Count(got, w); n != 1 {
				t.Errorf("%s: %d lines %q, want 1 in %q", when, n, w, got)
			}
		}
		if n := strings.Count(got, "level="); n != len(want) {
			t.Errorf("%s: %d lines, want %d: %q", when, n, len(want), got)
		}
	}
	said("at the start", network+`"[4 5]"`, relay+"[2]")
	save := func(entries ...string) {
		t.Helper()
		if _, err := tp.Replace(entries); err != nil {
			t.Fatal(err)
		}
	}
	save("10.0.0.5")
	said("one plain address saved")
	save("10.1.0.0/16", "10.0.0.5")
	said("a network saved", network+"[1]")
	save("10.1.0.0/16", "10.0.0.5")
	said("the same saved again")
	save("10.0.0.0/8", "10.0.0.5")
	said("a wider network saved in its place", network+"[1]")
	save("10.1.0.0/16", "10.0.0.5")
	said("the first one again", network+"[1]")
	routes.set(errors.New("no route file"))
	tp.recheck()
	said("the routes unreadable", unread+"[1]")
	routes.set(nil, "10.0.0.5")
	tp.recheck()
	said("the entry became a relay", network+"[1]", relay+"[2]")
	routes.set(nil, "172.18.0.1")
	tp.recheck()
	said("the relay moved away", network+"[1]")
	routes.set(nil, "10.0.0.5")
	tp.recheck()
	said("and came back", network+"[1]", relay+"[2]")
}

// Another machine in a trusted network calls for itself. A machine entered by
// itself is a proxy and nothing else, whatever it leaves out.
func TestTrustedProxiesForwarded(t *testing.T) {
	tp, _ := newTrustedProxies(t.Context(), []string{"172.18.0.0/30", "10.0.0.5"}, trustOptions{src: staticRoutes([]netip.Addr{netip.MustParseAddr("172.18.0.1")})})
	for _, tc := range []struct {
		peer, header string
		want         bool
	}{
		{"172.18.0.0", "", false}, // a piece of the network that is one address
		{"172.18.0.2", "", false},
		{"172.18.0.2", "X-Forwarded-Proto", true},
		{"172.18.0.1", "X-Forwarded-Proto", false},
		{"10.0.0.5", "", true},
		{"10.0.0.5", "X-Forwarded-For", true},
		{"192.0.2.7", "X-Forwarded-For", false},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
		r.RemoteAddr = tc.peer + ":4000"
		if tc.header != "" {
			r.Header.Set(tc.header, "x")
		}
		s := tp.live.Load()
		if res := ResolveClient(r, s.live...); s.forwarded(&res) != tc.want {
			t.Errorf("a request of %s with %q counts as forwarded = %v, want %v", tc.peer, tc.header, !tc.want, tc.want)
		}
	}
}

func TestTrustedProxiesABadEntryCountsForNothingAlone(t *testing.T) {
	tp, positions := newTrustedProxies(t.Context(), []string{"nope", "10.0.0.5", "0.0.0.0/0", "fe80::1%eth0", "10.1.0.0/31"},
		trustOptions{src: staticRoutes(nil)})
	if want := []int{0, 2, 3}; !slices.Equal(positions, want) || !slices.Equal(tp.Refused().Positions, want) {
		t.Errorf("positions = %v, Refused() = %+v; want %v", positions, tp.Refused(), want)
	}
	if r := tp.Refused(); !wholeUTCSecond(r.RefusedSince) || r.RoutesUnreadable {
		t.Errorf("Refused() = %+v, want it since a whole UTC second with the routes readable", r)
	}
	if live, want := tp.Live(), prefixes("10.0.0.5/32", "10.1.0.0/31"); !slices.Equal(live, want) {
		t.Errorf("Live() = %v, want the good entries %v", live, want)
	}
}

func TestTrustedProxiesTrustsEveryPinnedEntry(t *testing.T) {
	tp, positions := newTrustedProxies(t.Context(), []string{"10.0.0.5", " ", "::ffff:10.0.0.6", "2001:db8::5/128"},
		trustOptions{src: staticRoutes([]netip.Addr{netip.MustParseAddr("172.17.0.1")})})
	if positions != nil {
		t.Errorf("positions = %v, want none", positions)
	}
	if live, want := tp.Live(), prefixes("10.0.0.5/32", "10.0.0.6/32", "2001:db8::5/128"); !slices.Equal(live, want) {
		t.Fatalf("Live() = %v, want %v", live, want)
	}
	if r := tp.Refused(); r.Positions != nil || !r.RefusedSince.IsZero() || r.RoutesUnreadable {
		t.Errorf("Refused() = %+v, want nothing", r)
	}
	tp.Live()[0] = netip.Prefix{}
	if tp.Live()[0] != netip.MustParsePrefix("10.0.0.5/32") {
		t.Error("Live() shares its backing array with the set")
	}
}

func TestTrustedProxiesTrustsNoNetworkOnUnreadableRoutes(t *testing.T) {
	routes := &fakeRoutes{}
	routes.set(errors.New("no route file"))
	tp, positions := newTrustedProxies(t.Context(), []string{"10.0.0.5", "10.1.0.0/31"}, trustOptions{src: routes.read})
	if positions != nil {
		t.Errorf("positions = %v, want none", positions)
	}
	if live, want := tp.Live(), prefixes("10.0.0.5/32"); !slices.Equal(live, want) {
		t.Errorf("Live() = %v, want the address alone, %v", live, want)
	}
	r := tp.Refused()
	if !r.RoutesUnreadable || !wholeUTCSecond(r.UnreadableSince) || r.Positions != nil {
		t.Errorf("Refused() = %+v, want the routes unreadable since a whole UTC second", r)
	}
	if _, readable := tp.relays(); readable {
		t.Error("relays() readable with no route file")
	}
	routes.set(nil, "172.17.0.1")
	if _, err := tp.Replace([]string{"10.0.0.5", "10.1.0.0/31"}); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if live, want := tp.Live(), prefixes("10.0.0.5/32", "10.1.0.0/31"); !slices.Equal(live, want) {
		t.Errorf("Live() after a clean read = %v, want %v", live, want)
	}
	if r := tp.Refused(); r.RoutesUnreadable || !r.UnreadableSince.IsZero() {
		t.Errorf("Refused() after a clean read = %+v, want readable", r)
	}
	if gws, readable := tp.relays(); !readable || !slices.Equal(gws, []netip.Addr{netip.MustParseAddr("172.17.0.1")}) {
		t.Errorf("relays() = %v, %v; want 172.17.0.1, true", gws, readable)
	}
}

func TestTrustedProxiesReplaceKeepsTheRefusalStart(t *testing.T) {
	routes := &fakeRoutes{}
	routes.set(nil, "172.17.0.1")
	tp, _ := newTrustedProxies(t.Context(), []string{"nope"}, trustOptions{src: routes.read})
	since := tp.Refused().RefusedSince
	positions, err := tp.Replace([]string{"10.0.0.5", "nope"})
	if err != nil || !slices.Equal(positions, []int{1}) {
		t.Fatalf("Replace = %v, %v; want [1], nil", positions, err)
	}
	if r := tp.Refused(); !r.RefusedSince.Equal(since) {
		t.Errorf("RefusedSince = %v, want the refusal's start %v", r.RefusedSince, since)
	}
	if positions, err := tp.Replace([]string{"10.0.0.5"}); err != nil || positions != nil {
		t.Fatalf("Replace = %v, %v; want none, nil", positions, err)
	}
	if r := tp.Refused(); !r.RefusedSince.IsZero() {
		t.Errorf("RefusedSince = %v after the refusal cleared, want zero", r.RefusedSince)
	}
}

// The five messages stand for one notification from each joined group; the
// watch parses none, so any datagram is a change.
var groupMessages = map[string][]byte{
	"link":         {16, 0, 0, 0, 16, 0}, // RTM_NEWLINK
	"ipv4 address": {16, 0, 0, 0, 20, 0}, // RTM_NEWADDR
	"ipv4 route":   {16, 0, 0, 0, 24, 0}, // RTM_NEWROUTE
	"ipv6 address": {16, 0, 0, 0, 21, 0}, // RTM_DELADDR
	"ipv6 route":   {16, 0, 0, 0, 25, 0}, // RTM_DELROUTE
}

func TestRouteWatchReReadsOnEveryGroup(t *testing.T) {
	for name, msg := range groupMessages {
		t.Run(name, func(t *testing.T) {
			conn := newFakeConn()
			f := newWatch(t, []string{"10.0.0.4/31"}, conn, time.Millisecond)
			reads := f.routes.count()
			f.routes.set(nil, "10.0.0.5")
			conn.send(msg)
			f.waitEvent(t, "recheck", 1)
			if got := f.routes.count(); got != reads+1 {
				t.Errorf("route reads = %d, want %d", got, reads+1)
			}
			if live, want := f.tp.Live(), prefixes("10.0.0.4/32"); !slices.Equal(live, want) {
				t.Errorf("Live() = %v after the gateway moved into the network, want %v", live, want)
			}
			f.routes.set(nil, "172.17.0.1")
			conn.send(msg)
			f.waitEvent(t, "recheck", 2)
			if live, want := f.tp.Live(), prefixes("10.0.0.4/31"); !slices.Equal(live, want) {
				t.Errorf("Live() = %v after the gateway left it, want %v", live, want)
			}
		})
	}
}

func TestRouteWatchReReadsAfterADroppedNotification(t *testing.T) {
	for _, tc := range []struct {
		err  error
		name string
	}{
		{name: "ENOBUFS", err: syscall.ENOBUFS},
		{name: "one read error", err: syscall.EIO},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := newFakeConn()
			f := newWatch(t, []string{"10.0.0.5"}, conn, time.Millisecond)
			reads := f.routes.count()
			conn.fail(tc.err)
			f.waitEvent(t, "recheck", 1)
			if got := f.routes.count(); got != reads+1 {
				t.Errorf("route reads = %d, want %d", got, reads+1)
			}
			conn.send(groupMessages["link"])
			f.waitEvent(t, "recheck", 2)
			if n := conn.closes.Load(); n != 0 || f.opens.Load() != 1 {
				t.Errorf("socket closed %d times, opened %d; want the socket kept", n, f.opens.Load())
			}
			if live, want := f.tp.Live(), prefixes("10.0.0.5/32"); !slices.Equal(live, want) {
				t.Errorf("Live() = %v, want %v", live, want)
			}
		})
	}
}

func TestRouteWatchDeadSocketTrustsNoNetworkUntilReopened(t *testing.T) {
	for _, tc := range []struct {
		name string
		errs []error
	}{
		{name: "end of file", errs: []error{io.EOF}},
		{name: "closed file", errs: []error{os.ErrClosed}},
		{name: "two read errors in a row", errs: []error{syscall.EIO, syscall.EIO}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := newFakeConn()
			f := newWatch(t, []string{"10.0.0.4/31"}, conn, time.Millisecond)
			for _, err := range tc.errs {
				conn.fail(err)
			}
			f.waitEvent(t, "retire", 1)
			if live := f.tp.Live(); len(live) != 0 {
				t.Errorf("Live() = %v with the socket dead, want empty", live)
			}
			if r := f.tp.Refused(); !r.RoutesUnreadable || !wholeUTCSecond(r.UnreadableSince) {
				t.Errorf("Refused() = %+v, want the routes unreadable", r)
			}
			waitFor(t, "failed reopens", func() bool { return f.opens.Load() >= 4 })
			f.conns <- newFakeConn()
			f.waitEvent(t, "reopened", 1)
			if live, want := f.tp.Live(), prefixes("10.0.0.4/31"); !slices.Equal(live, want) {
				t.Errorf("Live() after the reopen = %v, want %v", live, want)
			}
			if r := f.tp.Refused(); r.RoutesUnreadable || !r.UnreadableSince.IsZero() {
				t.Errorf("Refused() after the reopen = %+v, want readable", r)
			}
			if n := conn.closes.Load(); n != 1 {
				t.Errorf("dead socket closed %d times, want 1", n)
			}
			logs := f.logs.String()
			if n := strings.Count(logs, "msg=httpserver.routes.watch_lost "); n != 1 {
				t.Errorf("%d lost lines over several failed reopens, want 1: %q", n, logs)
			}
			if n := strings.Count(logs, "level=INFO msg=httpserver.routes.watch_recovered"); n != 1 {
				t.Errorf("%d reopen lines, want 1: %q", n, logs)
			}
		})
	}
}

func TestRouteWatchFirstOpenFailingTrustsNoNetwork(t *testing.T) {
	f := newWatch(t, []string{"10.0.0.4/31"}, nil, time.Millisecond)
	if r := f.tp.Refused(); !r.RoutesUnreadable || len(f.tp.Live()) != 0 {
		t.Errorf("Refused() = %+v, Live() = %v; want unreadable and empty", r, f.tp.Live())
	}
	f.conns <- newFakeConn()
	f.waitEvent(t, "reopened", 1)
	if live, want := f.tp.Live(), prefixes("10.0.0.4/31"); !slices.Equal(live, want) {
		t.Errorf("Live() after the open = %v, want %v", live, want)
	}
}

func TestReplaceWithADeadSocketReReadsAndReopens(t *testing.T) {
	conn := newFakeConn()
	f := newWatch(t, []string{"10.0.0.5"}, conn, time.Hour)
	conn.fail(io.EOF)
	f.waitEvent(t, "backoff", 1)
	f.routes.set(nil, "10.0.0.6")
	reads := f.routes.count()
	// Replace's own read is held, so the reopen it kicks reads the routes
	// set below, never the ones Replace read.
	entered, release := f.routes.hold()
	type replaced struct {
		err       error
		positions []int
	}
	done := make(chan replaced, 1)
	go func() {
		p, err := f.tp.Replace([]string{"10.0.0.6/31", "10.0.0.9", "nope"})
		done <- replaced{positions: p, err: err}
	}()
	<-entered
	if got := f.routes.count(); got != reads+1 {
		t.Errorf("route reads = %d, want %d", got, reads+1)
	}
	f.routes.set(nil, "172.17.0.1")
	f.conns <- newFakeConn()
	close(release)
	if r := <-done; r.err != nil || !slices.Equal(r.positions, []int{2}) {
		t.Fatalf("Replace = %v, %v; want [2]", r.positions, r.err)
	}
	f.waitEvent(t, "reopened", 1)
	if live, want := f.tp.Live(), prefixes("10.0.0.6/31", "10.0.0.9/32"); !slices.Equal(live, want) {
		t.Errorf("Live() after the reopen = %v, want %v", live, want)
	}
}

func TestTrustedProxiesCloseWaitsForReplaceAndSwapsNothing(t *testing.T) {
	conn := newFakeConn()
	f := newWatch(t, []string{"10.0.0.5"}, conn, time.Millisecond)
	entered, release := f.routes.hold()
	replaced := make(chan []int, 1)
	go func() {
		p, _ := f.tp.Replace([]string{"10.0.0.5", "nope"})
		replaced <- p
	}()
	<-entered
	conn.send(groupMessages["ipv4 route"])
	closed := make(chan error, 1)
	go func() { closed <- f.tp.Close() }()
	waitFor(t, "Close to start", f.tp.closed.Load)
	close(release)
	if p := <-replaced; !slices.Equal(p, []int{1}) {
		t.Errorf("Replace = %v, want [1]", p)
	}
	if err := <-closed; err != nil {
		t.Errorf("Close: %v", err)
	}
	if !watchDone(f.tp) {
		t.Error("the watch is still running after Close")
	}
	if n := f.event("recheck"); n != 0 {
		t.Errorf("the watch re-read %d times after Close began, want 0", n)
	}
	if r := f.tp.Refused(); !slices.Equal(r.Positions, []int{1}) {
		t.Errorf("Positions = %v, want Replace's [1]", r.Positions)
	}
}

func TestTrustedProxiesCloseEndsABlockedRead(t *testing.T) {
	before := watchesRunning()
	conn := newFakeConn()
	f := newWatch(t, []string{"10.0.0.5"}, conn, time.Millisecond)
	if err := f.tp.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !watchDone(f.tp) {
		t.Error("watch not done after Close")
	}
	waitWatchesBack(t, before)
	if n := conn.closes.Load(); n != 1 {
		t.Errorf("socket closed %d times, want 1", n)
	}
	if conn.raced.Load() {
		t.Error("the socket closed while its deadline was being set")
	}
}

func TestTrustedProxiesCloseEndsAReadOnAReopenedSocket(t *testing.T) {
	first, second := newFakeConn(), newFakeConn()
	f := newWatch(t, []string{"10.0.0.5"}, first, time.Millisecond)
	f.conns <- second
	first.fail(io.EOF)
	f.waitEvent(t, "reopened", 1)
	if err := f.tp.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !watchDone(f.tp) {
		t.Error("watch still running after Close")
	}
	if a, b := first.closes.Load(), second.closes.Load(); a != 1 || b != 1 {
		t.Errorf("sockets closed %d and %d times, want 1 each", a, b)
	}
}

func TestTrustedProxiesCancelDuringRetirementWaitsForTheDeadline(t *testing.T) {
	conn := newFakeConn()
	conn.slowDeadline = make(chan struct{})
	f := newWatch(t, []string{"10.0.0.5"}, conn, time.Millisecond)
	f.mu.Lock()
	f.onHook = func(name string) {
		if name != "retire" {
			return
		}
		f.cancel()
		go func() {
			time.Sleep(20 * time.Millisecond)
			close(conn.slowDeadline)
		}()
	}
	f.mu.Unlock()
	conn.fail(io.EOF)
	waitFor(t, "the watch to exit", func() bool { return watchDone(f.tp) })
	if !conn.deadlineSet.Load() {
		t.Fatal("the cancel never ran the deadline function")
	}
	if conn.raced.Load() {
		t.Error("the socket closed before its deadline function returned")
	}
	if n := conn.closes.Load(); n != 1 {
		t.Errorf("socket closed %d times, want 1", n)
	}
	if n := f.opens.Load(); n != 1 {
		t.Errorf("opened %d sockets, want no reopen after the cancel", n)
	}
}

func TestTrustedProxiesCloseDuringBackoffOpensNothing(t *testing.T) {
	conn := newFakeConn()
	f := newWatch(t, []string{"10.0.0.5"}, conn, time.Hour)
	conn.fail(io.EOF)
	f.waitEvent(t, "backoff", 1)
	if err := f.tp.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if n := f.opens.Load(); n != 1 {
		t.Errorf("opened %d sockets, want no reopen after Close", n)
	}
}

func TestTrustedProxiesCloseTwiceThenReplaceRefuses(t *testing.T) {
	f := newWatch(t, []string{"10.0.0.5"}, newFakeConn(), time.Millisecond)
	if err := f.tp.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := f.tp.Close(); err != nil {
		t.Errorf("second Close: %v, want nil", err)
	}
	reads := f.routes.count()
	if positions, err := f.tp.Replace([]string{"nope"}); !errors.Is(err, errClosed) || positions != nil {
		t.Errorf("Replace after Close = %v, %v; want nil, the closed error", positions, err)
	}
	if f.routes.count() != reads || len(f.tp.Refused().Positions) != 0 {
		t.Error("Replace after Close read the routes or changed the set")
	}
	if live, want := f.tp.Live(), prefixes("10.0.0.5/32"); !slices.Equal(live, want) {
		t.Errorf("Live() after Close = %v, want the last live set %v", live, want)
	}
}

func TestTrustedProxiesContextEndStopsTheWatch(t *testing.T) {
	conn := newFakeConn()
	f := newWatch(t, []string{"10.0.0.5"}, conn, time.Millisecond)
	f.cancel()
	waitFor(t, "the watch to exit", func() bool { return watchDone(f.tp) })
	if n := conn.closes.Load(); n != 1 || f.opens.Load() != 1 {
		t.Errorf("socket closed %d times, opened %d; want one each", n, f.opens.Load())
	}
}

func TestTrustedProxiesReplaceRacingCloseAppliesOrRefuses(t *testing.T) {
	for i := range 50 {
		f := newWatch(t, []string{"10.0.0.5"}, newFakeConn(), time.Millisecond)
		start := make(chan struct{})
		type result struct {
			err       error
			positions []int
		}
		replaced := make(chan result, 1)
		go func() {
			<-start
			p, err := f.tp.Replace([]string{"10.0.0.6", "nope"})
			replaced <- result{err: err, positions: p}
		}()
		close(start)
		if err := f.tp.Close(); err != nil {
			t.Fatalf("run %d: Close: %v", i, err)
		}
		r := <-replaced
		switch {
		case r.err == nil:
			if !slices.Equal(r.positions, []int{1}) || !slices.Equal(f.tp.Refused().Positions, []int{1}) {
				t.Errorf("run %d: applied Replace = %v, Refused %v; want [1] both", i, r.positions, f.tp.Refused().Positions)
			}
		case errors.Is(r.err, errClosed):
			if r.positions != nil || f.tp.Refused().Positions != nil {
				t.Errorf("run %d: refused Replace = %v, Refused %v; want nothing changed", i, r.positions, f.tp.Refused().Positions)
			}
		default:
			t.Errorf("run %d: Replace error %v, want nil or the closed error", i, r.err)
		}
		if p, err := f.tp.Replace([]string{"10.0.0.7"}); !errors.Is(err, errClosed) || p != nil {
			t.Errorf("run %d: Replace after Close returned = %v, %v; want nil and the closed error", i, p, err)
		}
	}
}

// A relay entered by itself is told in every spelling it can be entered in.
func TestTrustedProxiesNamesItsRelays(t *testing.T) {
	src := staticRoutes([]netip.Addr{netip.MustParseAddr("172.18.0.1"), netip.MustParseAddr("fd00::1")})
	entries := []string{"10.0.0.5", "172.18.0.1", "nope", " 172.18.0.1/32", "::ffff:172.18.0.1", "FD00:0::1", "172.18.0.0/16", "::ffff:172.18.0.1/128"}
	want := []int{1, 3, 4, 5, 7}
	tp, _ := newTrustedProxies(t.Context(), entries, trustOptions{src: src})
	got := tp.Refused()
	if !slices.Equal(got.Relays, want) || !slices.Equal(got.Positions, []int{2}) {
		t.Errorf("Refused() = %+v; want relays %v and position 2 refused", got, want)
	}
	got.Relays[0] = 99
	if again := tp.Refused().Relays; !slices.Equal(again, want) {
		t.Errorf("a caller changed the set's relays to %v", again)
	}
}

func TestTrustedProxiesCheckSaysWhetherASaveLocksOut(t *testing.T) {
	src := staticRoutes([]netip.Addr{netip.MustParseAddr("172.18.0.1")})
	today := []string{"172.18.0.0/16"}
	for name, tc := range map[string]struct {
		peer, proto string
		tls         bool
		entries     []string
		want        bool
	}{
		"through the proxy, kept":                      {peer: "172.18.0.9", proto: "https", entries: []string{"172.18.0.9"}, want: true},
		"through the proxy, taken away":                {peer: "172.18.0.9", proto: "https", entries: nil},
		"through the proxy, another in its place":      {peer: "172.18.0.9", proto: "https", entries: []string{"172.18.0.8"}},
		"through the proxy over TLS, taken away":       {peer: "172.18.0.9", proto: "https", tls: true, entries: nil, want: true},
		"straight over TLS, the proxy taken away":      {peer: "192.0.2.7", tls: true, entries: nil, want: true},
		"straight over TLS, its own network entered":   {peer: "192.0.2.7", tls: true, entries: []string{"192.0.2.0/24"}, want: true},
		"straight over TLS, its own address entered":   {peer: "192.0.2.7", tls: true, entries: []string{"192.0.2.7"}},
		"straight and plain, nothing about it changes": {peer: "192.0.2.7", entries: []string{"172.18.0.9"}, want: true},
		"straight and plain, its own address entered":  {peer: "192.0.2.7", entries: []string{"192.0.2.7"}},
	} {
		tp, _ := newTrustedProxies(t.Context(), today, trustOptions{src: src})
		r := httptest.NewRequest(http.MethodPut, "/", http.NoBody)
		r.RemoteAddr = tc.peer + ":4000"
		if tc.proto != "" {
			r.Header.Set("X-Forwarded-For", "203.0.113.4")
			r.Header.Set("X-Forwarded-Proto", tc.proto)
		}
		if tc.tls {
			r.TLS = &tls.ConnectionState{}
		}
		if _, got := tp.Check(r, tc.entries); got != tc.want {
			t.Errorf("%s: admits = %v, want %v", name, got, tc.want)
		}
	}
}

// The gate let r in as HTTPS before the routes became unreadable. With the proxy's network taken away it would be refused,
// so the save still locks out.
func TestTrustedProxiesCheckTakesTheGatesDecision(t *testing.T) {
	routes := &fakeRoutes{}
	routes.set(nil, "172.18.0.1")
	tp, _ := newTrustedProxies(t.Context(), []string{"172.18.0.0/16"}, trustOptions{src: routes.read})
	r := httptest.NewRequest(http.MethodPut, "/", http.NoBody)
	r.RemoteAddr = "172.18.0.9:4000"
	r.Header.Set("X-Forwarded-Proto", "https")
	r = r.WithContext(context.WithValue(r.Context(), gateKey{}, &gateRequest{https: true}))
	routes.set(errors.New("no route file"))
	tp.recheck()
	if refused, admits := tp.Check(r, nil); admits || !refused.RoutesUnreadable {
		t.Errorf("Check = %+v, %v; want unreadable routes and false", refused, admits)
	}
}

// Check answers for the routes as they are now and leaves the set, its refusals
// and its log as they were.
func TestTrustedProxiesCheckChangesNothing(t *testing.T) {
	logs, routes := &lockedBuffer{}, &fakeRoutes{}
	routes.set(nil, "172.18.0.1")
	tp, _ := newTrustedProxies(t.Context(), []string{"10.0.0.5"}, trustOptions{src: routes.read, logger: slog.New(slog.NewTextHandler(logs, nil))})
	live, refused := tp.Live(), tp.Refused()
	routes.set(nil, "10.0.0.7")
	got, admits := tp.Check(nil, []string{"nope", "10.0.0.7", "10.1.0.0/16"})
	if !admits || !slices.Equal(got.Positions, []int{0}) || !slices.Equal(got.Relays, []int{1}) || got.RefusedSince.IsZero() {
		t.Errorf("Check = %+v, %v; want position 0 refused, 1 a relay, and true", got, admits)
	}
	if again := tp.Refused(); !slices.Equal(tp.Live(), live) || again.Positions != nil || again.Relays != nil || again.RefusedSince != refused.RefusedSince {
		t.Errorf("after Check: Live() = %v, Refused() = %+v; want %v and %+v", tp.Live(), again, live, refused)
	}
	if s := logs.String(); s != "" {
		t.Errorf("Check logged %q", s)
	}
}
