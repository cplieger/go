package httpclient

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"
)

// connectAnswerTimeout bounds a proxy's CONNECT answer, in nanoseconds. It
// sits under net/http's own one-minute bound (transport.go, dialConn), which
// closes the connection and returns a bare context.DeadlineExceeded that names
// no proxy, so this one fires first. Atomic so a test can shorten it.
var connectAnswerTimeout = func() *atomic.Int64 {
	var d atomic.Int64
	d.Store(int64(59 * time.Second))
	return &d
}()

// markConnect makes t report a failure between its CONNECT and the proxy's
// answer as a proxyconnect *net.OpError, which net/http returns unwrapped
// (golang/go transport.go, dialConn). net/http hands DialContext,
// GetProxyConnectHeader and OnProxyConnectResponse the same dial context, so
// its Done channel names the connection the CONNECT runs on. The getter
// returns no header, so t and every Clone of it send only net/http's own
// CONNECT headers, whatever ProxyConnectHeader holds. t must carry a
// DialContext: baseTransport sets one and WithDialContext never sets nil.
func markConnect(t *http.Transport) {
	p := &connectConns{conns: map[<-chan struct{}]connectEntry{}}
	dial := t.DialContext
	t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dial(ctx, network, addr)
		if err != nil || c == nil || ctx.Done() == nil {
			return c, err
		}
		return p.add(ctx.Done(), c), nil
	}
	t.GetProxyConnectHeader = func(ctx context.Context, _ *url.URL, _ string) (http.Header, error) {
		return nil, p.open(ctx.Done())
	}
	t.OnProxyConnectResponse = func(ctx context.Context, proxyURL *url.URL, req *http.Request, resp *http.Response) error {
		ended := p.answered(ctx.Done())
		if err := proxyConnectResponse(ctx, proxyURL, req, resp); err != nil {
			return err
		}
		return ended
	}
}

// connectConns holds each open connection under its dial context's Done
// channel, with the count of open connections dialed under it. A channel two
// dials share names neither, so neither is marked.
type connectConns struct {
	conns map[<-chan struct{}]connectEntry
	mu    sync.Mutex
}

type connectEntry struct {
	cc *connectConn
	n  int
}

// add tracks c under key. A second dial under a key ends the first
// connection's window, so neither keeps the answer bound.
func (p *connectConns) add(key <-chan struct{}, c net.Conn) *connectConn {
	cc := &connectConn{Conn: c, owner: p, key: key}
	p.mu.Lock()
	e := p.conns[key]
	e.n++
	prev := e.cc
	e.cc = nil
	if e.n == 1 {
		e.cc = cc
	}
	p.conns[key] = e
	p.mu.Unlock()
	if prev != nil {
		_ = prev.endWindow()
	}
	return cc
}

// tracked returns the one connection tracked under key, or nil. The deadline
// calls on it run outside the lock every built transport and its clones share.
func (p *connectConns) tracked(key <-chan struct{}) *connectConn {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.conns[key].cc
}

func (p *connectConns) open(key <-chan struct{}) error {
	if cc := p.tracked(key); cc != nil {
		return cc.openWindow()
	}
	return nil
}

func (p *connectConns) answered(key <-chan struct{}) error {
	if cc := p.tracked(key); cc != nil {
		return cc.endWindow()
	}
	return nil
}

func (p *connectConns) drop(key <-chan struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e := p.conns[key]
	e.n--
	if e.n <= 0 {
		delete(p.conns, key)
		return
	}
	p.conns[key] = e
}

// connectConn is every connection a built transport dials. While its
// CONNECT is unanswered, a read or write failure is a proxyconnect
// *net.OpError. The window ends at OnProxyConnectResponse or, when a caller
// replaced that hook, at the first write after the answer began to arrive:
// net/http writes nothing between the CONNECT and its answer.
type connectConn struct {
	net.Conn
	ended      error // the window's last answer, under window
	owner      *connectConns
	key        <-chan struct{}
	window     sync.Mutex // orders the deadline calls, phase and ended
	connecting atomic.Bool
	answering  atomic.Bool
	closed     atomic.Bool
	phase      windowPhase
}

// windowPhase is where a connection's one CONNECT window stands.
type windowPhase uint8

const (
	windowUnopened windowPhase = iota
	windowOpen
	windowEnded
)

// openWindow opens the window once and sets the answer deadline. A
// connection whose deadline cannot be set is closed before the CONNECT is
// sent, as proxy_dial_failed.
func (c *connectConn) openWindow() error {
	c.window.Lock()
	defer c.window.Unlock()
	if c.phase != windowUnopened || c.closed.Load() {
		return nil
	}
	if err := c.SetDeadline(time.Now().Add(time.Duration(connectAnswerTimeout.Load()))); err != nil {
		c.phase = windowEnded
		c.ended = &ProxyConnectError{reason: ProxyDialFailed}
		_ = c.Close()
		return c.ended
	}
	c.phase = windowOpen
	c.connecting.Store(true)
	return nil
}

func (c *connectConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 && c.connecting.Load() {
		c.answering.Store(true)
	}
	return n, c.mark(err)
}

func (c *connectConn) Write(b []byte) (int, error) {
	if c.answering.Load() {
		if err := c.endWindow(); err != nil {
			return 0, err
		}
	}
	n, err := c.Conn.Write(b)
	return n, c.mark(err)
}

// endWindow ends the window for good, an unopened one included, and clears
// the answer deadline; a later call returns the first one's answer. Failures
// stay marked until the clear returns. A connection whose deadline cannot be
// cleared is closed, as proxy_dial_failed, so no tunnel keeps the bound.
func (c *connectConn) endWindow() error {
	c.window.Lock()
	defer c.window.Unlock()
	if c.phase == windowEnded {
		return c.ended
	}
	opened := c.phase == windowOpen
	c.phase = windowEnded
	if !opened {
		return nil
	}
	if err := c.SetDeadline(time.Time{}); err != nil {
		c.ended = &ProxyConnectError{reason: ProxyDialFailed}
		_ = c.Close()
	}
	c.connecting.Store(false)
	c.answering.Store(c.ended != nil)
	return c.ended
}

func (c *connectConn) mark(err error) error {
	if err == nil || !c.connecting.Load() {
		return err
	}
	return &net.OpError{Op: opProxyConnect, Net: "tcp", Err: err}
}

// Close drops and closes the connection once, however often net/http and
// this package close it; a later call returns net.ErrClosed.
func (c *connectConn) Close() error {
	if !c.closed.CompareAndSwap(false, true) {
		return net.ErrClosed
	}
	c.owner.drop(c.key)
	return c.Conn.Close()
}

// ReadFrom keeps the inner connection's io.ReaderFrom, such as sendfile,
// for the request bodies net/http copies onto it.
func (c *connectConn) ReadFrom(r io.Reader) (int64, error) { return io.Copy(c.Conn, r) }

// CloseWrite keeps the inner connection's half-close, which net/http's
// upgraded (101) response body forwards to.
func (c *connectConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return errors.ErrUnsupported
}
