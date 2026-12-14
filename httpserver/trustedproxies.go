package httpserver

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// The route watch's reopen backoff doubles from its minimum to its ceiling.
const (
	minReopenBackoff = time.Second
	maxReopenBackoff = time.Minute
)

// routeReadBuffer holds one notification; a longer datagram is truncated,
// which loses nothing because no notification is parsed.
const routeReadBuffer = 8192

// TrustedProxies is the live trusted-proxy set: the stored entries less any
// range or default gateway address, rechecked at construction, on Replace and
// on every link, address or route change the host reports. Any refused entry,
// or gateway addresses it cannot read, leaves it trusting no proxy. It is
// safe for concurrent use.
type TrustedProxies struct {
	live       atomic.Pointer[trustSnapshot]
	src        routeSource
	open       func() (routeConn, error)
	event      func(string)
	logger     *slog.Logger
	cancel     context.CancelFunc
	done       chan struct{}
	kick       chan struct{}
	closeErr   error
	entries    []string
	minBackoff time.Duration
	maxBackoff time.Duration
	mu         sync.Mutex
	closeOnce  sync.Once
	closed     atomic.Bool
	sockDead   bool
}

// ProxyRefusals is what a TrustedProxies refuses, for the app's conditions.
type ProxyRefusals struct {
	RefusedSince     time.Time // when the current refusal began; zero when Positions is empty
	UnreadableSince  time.Time // when RoutesUnreadable began; zero when it is false
	Positions        []int     // the refused entries' zero-based positions, ascending
	RoutesUnreadable bool      // the gateway addresses unreadable, or the route watch lost
}

type trustSnapshot struct {
	live     []netip.Prefix
	gateways []netip.Addr
	refusals ProxyRefusals
	readable bool
}

// routeSource reads the host's default gateway addresses, unmapped.
type routeSource func() ([]netip.Addr, error)

// routeConn is the route watch's socket.
type routeConn interface {
	Read(p []byte) (int, error)
	SetReadDeadline(t time.Time) error
	Close() error
}

type trustOptions struct {
	src    routeSource
	open   func() (routeConn, error) // nil: no watch
	event  func(string)
	logger *slog.Logger
	min    time.Duration
	max    time.Duration
}

// NewTrustedProxies builds the live set from entries, returning the refused
// positions, and starts the route watch, which runs until ctx ends or Close.
// Off Linux it trusts no proxy and reports the routes unreadable.
func NewTrustedProxies(ctx context.Context, entries []string, logger *slog.Logger) (t *TrustedProxies, invalidIndexes []int) {
	src, open := platformRoutes()
	return newTrustedProxies(ctx, entries, trustOptions{src: src, open: open, logger: logger})
}

func newTrustedProxies(ctx context.Context, entries []string, o trustOptions) (t *TrustedProxies, invalidIndexes []int) {
	t = &TrustedProxies{
		src:        o.src,
		open:       o.open,
		event:      o.event,
		logger:     o.logger,
		done:       make(chan struct{}),
		kick:       make(chan struct{}, 1),
		entries:    slices.Clone(entries),
		minBackoff: cmpOr(o.min, minReopenBackoff),
		maxBackoff: cmpOr(o.max, maxReopenBackoff),
	}
	var conn routeConn
	if t.open != nil {
		var err error
		// The socket opens before the first read, so a change between them is heard.
		if conn, err = t.open(); err != nil {
			t.sockDead = true
			orDefault(t.logger).Warn("httpserver: route watch lost, so no proxy is trusted until it reopens", "error", err)
		}
	}
	t.mu.Lock()
	positions := t.checkLocked(false)
	t.mu.Unlock()
	if t.open == nil {
		close(t.done)
		return t, positions
	}
	wctx, cancel := context.WithCancel(ctx)
	t.cancel = cancel
	go t.run(wctx, conn)
	return t, positions
}

func cmpOr(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// Replace swaps in a new stored set, rechecked against freshly read routes,
// and returns its refused positions with a nil error. With the watch's socket
// dead it also asks for an immediate reopen. After Close it changes nothing
// and returns nil positions and the closed error.
func (t *TrustedProxies) Replace(entries []string) ([]int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed.Load() {
		return nil, errClosed
	}
	t.entries = slices.Clone(entries)
	positions := t.checkLocked(false)
	if t.sockDead {
		select {
		case t.kick <- struct{}{}:
		default:
		}
	}
	return positions, nil
}

// Live returns a copy of the prefixes trusted now; empty while any entry is
// refused or the routes are unreadable.
func (t *TrustedProxies) Live() []netip.Prefix { return slices.Clone(t.live.Load().live) }

// Refused returns a copy of the current refusals. Every Since is UTC, whole
// seconds.
func (t *TrustedProxies) Refused() ProxyRefusals {
	r := t.live.Load().refusals
	r.Positions = slices.Clone(r.Positions)
	return r
}

// gateways is the default gateway set the last check read, and whether it
// could be read.
func (t *TrustedProxies) gateways() ([]netip.Addr, bool) {
	s := t.live.Load()
	return s.gateways, s.readable
}

// Close stops the route watch and returns once it has, with its socket
// closed. It is safe to call more than once and returns nil after the first.
func (t *TrustedProxies) Close() error {
	first := false
	t.closeOnce.Do(func() {
		first = true
		// Marked before the lock, so a re-read already waiting on it finds
		// the set closed whichever of the two takes it first.
		t.closed.Store(true)
		t.mu.Lock()
		if t.cancel != nil {
			t.cancel()
		}
		t.mu.Unlock()
		// Waited for outside the lock, which the watch takes on every re-read.
		<-t.done
	})
	if first {
		return t.closeErr
	}
	return nil
}

// checkLocked rechecks every stored entry against freshly read routes and
// publishes the result. byNetwork marks a change the watch heard.
func (t *TrustedProxies) checkLocked(byNetwork bool) []int {
	gws, err := t.src()
	if err != nil {
		gws = nil
	}
	readable := err == nil && !t.sockDead
	live, positions := vetEntries(t.entries, gws)
	if len(positions) > 0 || !readable {
		live = nil
	}
	prev := t.live.Load()
	r := nextRefusals(prev, positions, readable, utcSecond(time.Now()))
	t.live.Store(&trustSnapshot{refusals: r, live: live, gateways: gws, readable: readable})
	if byNetwork && prev != nil && !slices.Equal(prev.refusals.Positions, positions) {
		if len(positions) > 0 {
			orDefault(t.logger).Warn("httpserver: a network change refused a trusted proxy entry, so no proxy is trusted", "positions", loggedPositions(positions))
		} else {
			orDefault(t.logger).Warn("httpserver: a network change restored the trusted proxy set", "positions", loggedPositions(prev.refusals.Positions))
		}
	}
	return positions
}

// vetEntries returns each pinned entry that is no gateway address, and the
// positions of the rest; a blank entry is skipped but keeps its position.
func vetEntries(entries []string, gws []netip.Addr) (live []netip.Prefix, positions []int) {
	for i, e := range entries {
		s := strings.TrimSpace(e)
		if s == "" {
			continue
		}
		if p, ok := parseTrustedPrefix(s); ok && !slices.Contains(gws, p.Addr()) {
			live = append(live, p)
			continue
		}
		positions = append(positions, i)
	}
	return live, positions
}

// nextRefusals keeps each refusal's start from prev while it holds, and
// starts it at now when it begins.
func nextRefusals(prev *trustSnapshot, positions []int, readable bool, now time.Time) ProxyRefusals {
	r := ProxyRefusals{Positions: positions, RoutesUnreadable: !readable}
	if len(positions) > 0 {
		r.RefusedSince = now
		if prev != nil && len(prev.refusals.Positions) > 0 {
			r.RefusedSince = prev.refusals.RefusedSince
		}
	}
	if !readable {
		r.UnreadableSince = now
		if prev != nil && prev.refusals.RoutesUnreadable {
			r.UnreadableSince = prev.refusals.UnreadableSince
		}
	}
	return r
}

// recheck is the watch's re-read; false once the set is closed.
func (t *TrustedProxies) recheck() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed.Load() {
		return false
	}
	t.checkLocked(true)
	t.hook("recheck")
	return true
}

// setDead records the socket's state and rechecks, logging the change.
func (t *TrustedProxies) setDead(dead bool, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed.Load() {
		return
	}
	t.sockDead = dead
	t.checkLocked(false)
	if dead {
		orDefault(t.logger).Warn("httpserver: route watch lost, so no proxy is trusted until it reopens", "error", err)
	} else {
		orDefault(t.logger).Info("httpserver: route watch reopened and the routes re-read")
	}
}

func (t *TrustedProxies) hook(name string) {
	if t.event != nil {
		t.event(name)
	}
}

// run is the route watch: it serves each socket until it dies, then reopens
// with backoff for as long as ctx lives.
func (t *TrustedProxies) run(ctx context.Context, conn routeConn) {
	defer close(t.done)
	backoff := t.minBackoff
	for {
		if conn == nil {
			if !t.wait(ctx, backoff) {
				return
			}
			backoff = min(2*backoff, t.maxBackoff)
			c, err := t.open()
			if err != nil {
				continue
			}
			conn, backoff = c, t.minBackoff
			t.setDead(false, nil)
			t.hook("reopened")
		}
		if !t.serve(ctx, conn) {
			return
		}
		conn = nil
	}
}

// wait sleeps d, ended early by ctx or by Replace's kick, and reports whether
// an open may follow: never once ctx is done.
func (t *TrustedProxies) wait(ctx context.Context, d time.Duration) bool {
	t.hook("backoff")
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	case <-t.kick:
	}
	return ctx.Err() == nil
}

// serve reads conn until ctx ends or the socket dies, reporting a dead one,
// and closes conn only once its deadline function can no longer touch it.
func (t *TrustedProxies) serve(ctx context.Context, conn routeConn) (reopen bool) {
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = conn.SetReadDeadline(time.Unix(1, 0))
		close(done)
	})
	err := t.read(ctx, conn)
	if err != nil {
		t.setDead(true, err)
		t.hook("retire")
	}
	// A false stop means the function was started and stop does not wait
	// for it, so the close waits on done.
	if !stop() {
		<-done
	}
	if cerr := conn.Close(); err == nil {
		t.closeErr = cerr
	}
	return err != nil && ctx.Err() == nil
}

// read rechecks on every notification and on a dropped or unreadable one,
// returning nil when ctx ends or the set closes, or the error that killed the
// socket: an end of file, a closed file, or a second read error in a row.
func (t *TrustedProxies) read(ctx context.Context, conn routeConn) error {
	buf := make([]byte, routeReadBuffer)
	failed := false
	for {
		_, err := conn.Read(buf)
		if ctx.Err() != nil {
			return nil
		}
		switch {
		case err == nil, errors.Is(err, syscall.ENOBUFS):
			failed = false
		case failed, errors.Is(err, io.EOF), errors.Is(err, os.ErrClosed):
			return err
		default:
			failed = true
		}
		if !t.recheck() {
			return nil
		}
	}
}
