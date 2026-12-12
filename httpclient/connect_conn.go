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
// its Done channel names the connection the CONNECT runs on. The hooks read
// t, so a Clone of t sends t's ProxyConnectHeader.
func markConnect(t *http.Transport) {
	p := &connectConns{conns: map[<-chan struct{}]connectEntry{}}
	dial := t.DialContext
	//nolint:staticcheck // SA1019: net/http dials through a set Dial when DialContext is nil, so the wrapper keeps it.
	if d := t.Dial; dial == nil && d != nil {
		dial = func(_ context.Context, network, addr string) (net.Conn, error) { return d(network, addr) }
	}
	if dial == nil {
		var d net.Dialer
		dial = d.DialContext
	}
	t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dial(ctx, network, addr)
		if err != nil || c == nil || ctx.Done() == nil {
			return c, err
		}
		return p.add(ctx.Done(), c), nil
	}
	t.GetProxyConnectHeader = func(ctx context.Context, _ *url.URL, _ string) (http.Header, error) {
		p.open(ctx.Done())
		return t.ProxyConnectHeader, nil
	}
	t.OnProxyConnectResponse = func(ctx context.Context, proxyURL *url.URL, req *http.Request, resp *http.Response) error {
		p.answered(ctx.Done())
		return proxyConnectResponse(ctx, proxyURL, req, resp)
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

func (p *connectConns) add(key <-chan struct{}, c net.Conn) *connectConn {
	cc := &connectConn{Conn: c, owner: p, key: key}
	p.mu.Lock()
	defer p.mu.Unlock()
	e := p.conns[key]
	e.n++
	if e.cc != nil {
		e.cc.endWindow()
	}
	e.cc = nil
	if e.n == 1 {
		e.cc = cc
	}
	p.conns[key] = e
	return cc
}

func (p *connectConns) open(key <-chan struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if cc := p.conns[key].cc; cc != nil {
		cc.connecting.Store(true)
		_ = cc.SetDeadline(time.Now().Add(time.Duration(connectAnswerTimeout.Load())))
	}
}

func (p *connectConns) answered(key <-chan struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if cc := p.conns[key].cc; cc != nil {
		cc.endWindow()
	}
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
	owner      *connectConns
	key        <-chan struct{}
	connecting atomic.Bool
	answering  atomic.Bool
	closed     atomic.Bool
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
		c.endWindow()
	}
	n, err := c.Conn.Write(b)
	return n, c.mark(err)
}

// endWindow ends the CONNECT window and its answer deadline, once.
func (c *connectConn) endWindow() {
	if c.connecting.Swap(false) {
		_ = c.SetDeadline(time.Time{})
	}
}

func (c *connectConn) mark(err error) error {
	if err == nil || !c.connecting.Load() {
		return err
	}
	return &net.OpError{Op: "proxyconnect", Net: "tcp", Err: err}
}

// Close drops the connection once, however often net/http closes it.
func (c *connectConn) Close() error {
	if c.closed.CompareAndSwap(false, true) {
		c.owner.drop(c.key)
	}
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
