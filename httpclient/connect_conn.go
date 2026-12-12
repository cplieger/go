package httpclient

import (
	"context"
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
	if cc := p.conns[key].cc; cc != nil && cc.connecting.Swap(false) {
		_ = cc.SetDeadline(time.Time{})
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

// connectConn is a connection a built transport dialed while it had a proxy.
// Between its CONNECT and the answer, a read or write failure is a
// proxyconnect *net.OpError.
type connectConn struct {
	net.Conn
	owner      *connectConns
	key        <-chan struct{}
	connecting atomic.Bool
	closed     atomic.Bool
}

func (c *connectConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	return n, c.mark(err)
}

func (c *connectConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	return n, c.mark(err)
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
