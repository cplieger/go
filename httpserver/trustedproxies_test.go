package httpserver

import (
	"context"
	"errors"
	"io"
	"log/slog"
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

// waitWatchesBack waits until as many watches run as before. run closes done
// as it returns, so its frame can still be on the stack just after Close.
func waitWatchesBack(t *testing.T, before int) {
	t.Helper()
	waitFor(t, "the watch goroutine to return", func() bool { return watchesRunning() == before })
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

func TestTrustedProxiesRefusesAGatewayEntry(t *testing.T) {
	for _, tc := range []struct {
		name      string
		entries   []string
		gateways  []string
		positions []int
	}{
		{name: "an IPv4 gateway", entries: []string{"10.0.0.5", "172.17.0.1"}, gateways: []string{"172.17.0.1"}, positions: []int{1}},
		{name: "an IPv6 gateway", entries: []string{"fe80::1", "2001:db8::5"}, gateways: []string{"fe80::1"}, positions: []int{0}},
		{name: "an IPv4-mapped gateway", entries: []string{"10.0.0.5", "::ffff:172.17.0.1"}, gateways: []string{"172.17.0.1"}, positions: []int{1}},
		{name: "a gateway in CIDR form", entries: []string{"172.17.0.1/32", "", "10.0.0.5"}, gateways: []string{"172.17.0.1"}, positions: []int{0}},
		{name: "a range and a gateway", entries: []string{"10.0.0.0/8", "172.17.0.1"}, gateways: []string{"172.17.0.1"}, positions: []int{0, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gws []netip.Addr
			for _, g := range tc.gateways {
				gws = append(gws, netip.MustParseAddr(g))
			}
			tp, positions := newTrustedProxies(t.Context(), tc.entries, trustOptions{src: staticRoutes(gws)})
			if !slices.Equal(positions, tc.positions) {
				t.Errorf("positions = %v, want %v", positions, tc.positions)
			}
			if live := tp.Live(); len(live) != 0 {
				t.Errorf("Live() = %v, want empty", live)
			}
			r := tp.Refused()
			if !slices.Equal(r.Positions, tc.positions) || !wholeUTCSecond(r.RefusedSince) {
				t.Errorf("Refused() = %+v, want positions %v since a whole UTC second", r, tc.positions)
			}
			if r.RoutesUnreadable || !r.UnreadableSince.IsZero() {
				t.Errorf("Refused() = %+v, want the routes readable", r)
			}
		})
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

func TestTrustedProxiesFailsClosedOnUnreadableRoutes(t *testing.T) {
	routes := &fakeRoutes{}
	routes.set(errors.New("no route file"))
	tp, positions := newTrustedProxies(t.Context(), []string{"10.0.0.5"}, trustOptions{src: routes.read})
	if positions != nil {
		t.Errorf("positions = %v, want none", positions)
	}
	if live := tp.Live(); len(live) != 0 {
		t.Errorf("Live() = %v, want empty", live)
	}
	r := tp.Refused()
	if !r.RoutesUnreadable || !wholeUTCSecond(r.UnreadableSince) || r.Positions != nil {
		t.Errorf("Refused() = %+v, want the routes unreadable since a whole UTC second", r)
	}
	if _, readable := tp.gateways(); readable {
		t.Error("gateways() readable with no route file")
	}
	routes.set(nil, "172.17.0.1")
	if _, err := tp.Replace([]string{"10.0.0.5"}); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if live, want := tp.Live(), prefixes("10.0.0.5/32"); !slices.Equal(live, want) {
		t.Errorf("Live() after a clean read = %v, want %v", live, want)
	}
	if r := tp.Refused(); r.RoutesUnreadable || !r.UnreadableSince.IsZero() {
		t.Errorf("Refused() after a clean read = %+v, want readable", r)
	}
	if gws, readable := tp.gateways(); !readable || !slices.Equal(gws, []netip.Addr{netip.MustParseAddr("172.17.0.1")}) {
		t.Errorf("gateways() = %v, %v; want 172.17.0.1, true", gws, readable)
	}
}

func TestTrustedProxiesReplaceKeepsTheRefusalStart(t *testing.T) {
	routes := &fakeRoutes{}
	routes.set(nil, "172.17.0.1")
	tp, _ := newTrustedProxies(t.Context(), []string{"172.17.0.1"}, trustOptions{src: routes.read})
	since := tp.Refused().RefusedSince
	positions, err := tp.Replace([]string{"10.0.0.5", "10.0.0.0/8"})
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

func TestNewTrustedProxiesOffLinuxTrustsNoProxy(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("the route watch is Linux's; routewatch_linux_test.go covers it")
	}
	tp, positions := NewTrustedProxies(t.Context(), []string{"10.0.0.5"}, nil)
	if err := tp.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	if positions != nil {
		t.Errorf("positions = %v, want none", positions)
	}
	if live := tp.Live(); len(live) != 0 {
		t.Errorf("Live() = %v, want empty", live)
	}
	if r := tp.Refused(); !r.RoutesUnreadable {
		t.Errorf("Refused() = %+v, want the routes unreadable", r)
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
			f := newWatch(t, []string{"10.0.0.5"}, conn, time.Millisecond)
			reads := f.routes.count()
			f.routes.set(nil, "10.0.0.5")
			conn.send(msg)
			f.waitEvent(t, "recheck", 1)
			if got := f.routes.count(); got != reads+1 {
				t.Errorf("route reads = %d, want %d", got, reads+1)
			}
			if live := f.tp.Live(); len(live) != 0 {
				t.Errorf("Live() = %v after the entry became a gateway, want empty", live)
			}
			if r := f.tp.Refused(); !slices.Equal(r.Positions, []int{0}) {
				t.Errorf("Positions = %v, want [0]", r.Positions)
			}
			f.routes.set(nil, "172.17.0.1")
			conn.send(msg)
			f.waitEvent(t, "recheck", 2)
			if live, want := f.tp.Live(), prefixes("10.0.0.5/32"); !slices.Equal(live, want) {
				t.Errorf("Live() = %v after the gateway moved, want %v", live, want)
			}
			logs := f.logs.String()
			if !strings.Contains(logs, "level=WARN msg=\"httpserver: a network change refused a trusted proxy entry, so no proxy is trusted\" positions=[1]") ||
				!strings.Contains(logs, "level=WARN msg=\"httpserver: a network change restored the trusted proxy set\" positions=[1]") {
				t.Errorf("logs = %q, want the refusal and the restore, each naming the first entry as position 1", logs)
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

func TestRouteWatchDeadSocketTrustsNoProxyUntilReopened(t *testing.T) {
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
			f := newWatch(t, []string{"10.0.0.5"}, conn, time.Millisecond)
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
			if live, want := f.tp.Live(), prefixes("10.0.0.5/32"); !slices.Equal(live, want) {
				t.Errorf("Live() after the reopen = %v, want %v", live, want)
			}
			if r := f.tp.Refused(); r.RoutesUnreadable || !r.UnreadableSince.IsZero() {
				t.Errorf("Refused() after the reopen = %+v, want readable", r)
			}
			if n := conn.closes.Load(); n != 1 {
				t.Errorf("dead socket closed %d times, want 1", n)
			}
			logs := f.logs.String()
			if n := strings.Count(logs, "route watch lost"); n != 1 {
				t.Errorf("%d lost lines over several failed reopens, want 1: %q", n, logs)
			}
			if n := strings.Count(logs, "level=INFO msg=\"httpserver: route watch reopened and the routes re-read\""); n != 1 {
				t.Errorf("%d reopen lines, want 1: %q", n, logs)
			}
		})
	}
}

func TestRouteWatchFirstOpenFailingTrustsNoProxy(t *testing.T) {
	f := newWatch(t, []string{"10.0.0.5"}, nil, time.Millisecond)
	if r := f.tp.Refused(); !r.RoutesUnreadable || len(f.tp.Live()) != 0 {
		t.Errorf("Refused() = %+v, Live() = %v; want unreadable and empty", r, f.tp.Live())
	}
	f.conns <- newFakeConn()
	f.waitEvent(t, "reopened", 1)
	if live, want := f.tp.Live(), prefixes("10.0.0.5/32"); !slices.Equal(live, want) {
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
		p, err := f.tp.Replace([]string{"10.0.0.6", "10.0.0.7"})
		done <- replaced{positions: p, err: err}
	}()
	<-entered
	if got := f.routes.count(); got != reads+1 {
		t.Errorf("route reads = %d, want %d", got, reads+1)
	}
	f.routes.set(nil, "172.17.0.1")
	f.conns <- newFakeConn()
	close(release)
	if r := <-done; r.err != nil || !slices.Equal(r.positions, []int{0}) {
		t.Fatalf("Replace = %v, %v; want [0] from a fresh route read", r.positions, r.err)
	}
	f.waitEvent(t, "reopened", 1)
	if live, want := f.tp.Live(), prefixes("10.0.0.6/32", "10.0.0.7/32"); !slices.Equal(live, want) {
		t.Errorf("Live() after the reopen = %v, want %v", live, want)
	}
}

func TestTrustedProxiesCloseWaitsForReplaceAndSwapsNothing(t *testing.T) {
	conn := newFakeConn()
	f := newWatch(t, []string{"10.0.0.5"}, conn, time.Millisecond)
	entered, release := f.routes.hold()
	replaced := make(chan []int, 1)
	go func() {
		p, _ := f.tp.Replace([]string{"10.0.0.5", "10.0.0.0/8"})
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
	if positions, err := f.tp.Replace([]string{"10.0.0.0/8"}); !errors.Is(err, errClosed) || positions != nil {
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
			p, err := f.tp.Replace([]string{"10.0.0.6", "10.0.0.0/8"})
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
