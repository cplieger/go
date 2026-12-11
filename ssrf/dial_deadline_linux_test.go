//go:build linux

package ssrf

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// blackhole listens on ip and port with a full accept queue, so Linux drops
// every further SYN and a dial there hangs until its deadline. Port 0 picks
// one; the port is returned.
func blackhole(t *testing.T, ip netip.Addr, port int) int {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatalf("socket: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: ip.As4(), Port: port}); err != nil {
		t.Fatalf("bind %s:%d: %v", ip, port, err)
	}
	if err := syscall.Listen(fd, 0); err != nil {
		t.Fatalf("listen: %v", err)
	}
	sa, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatalf("getsockname: %v", err)
	}
	port = sa.(*syscall.SockaddrInet4).Port
	addr := net.JoinHostPort(ip.String(), strconv.Itoa(port))
	for range 8 {
		c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err != nil {
			return port
		}
		t.Cleanup(func() { _ = c.Close() })
	}
	t.Fatalf("%s still accepts connections, want its queue full", addr)
	return 0
}

// A dial shares its deadline between the checked addresses as net.Dialer
// does, so a blackholed first address leaves time for the second.
func TestDial_sharesTheDeadlineBetweenAddresses(t *testing.T) {
	t.Parallel()
	dead, live := netip.MustParseAddr("127.0.0.2"), netip.MustParseAddr("127.0.0.3")
	second := netip.MustParseAddr("8.8.4.4")
	allowAll := func(netip.Addr) bool { return true }

	t.Run("a direct dial reaches the second address", func(t *testing.T) {
		t.Parallel()
		port := blackhole(t, dead, 0)
		ln, err := net.Listen("tcp", net.JoinHostPort(live.String(), strconv.Itoa(port)))
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		tr := SafeTransport(WithResolver(&mockResolver{ips: []netip.Addr{dead, live}}),
			WithAddressPolicy(allowAll), WithAllowedPorts(uint16(port)))
		dialWithin(t, deadlineIn(t, 5*time.Second), tr.DialContext, "example.com:"+strconv.Itoa(port), ln.Addr().String(), 4*time.Second)
	})
	t.Run("a single address keeps the whole budget", func(t *testing.T) {
		t.Parallel()
		port := blackhole(t, dead, 0)
		tr := SafeTransport(WithResolver(&mockResolver{ips: []netip.Addr{dead}}),
			WithAddressPolicy(allowAll), WithAllowedPorts(uint16(port)))
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		start := time.Now()
		conn, err := tr.DialContext(ctx, "tcp", "example.com:"+strconv.Itoa(port))
		if err == nil {
			_ = conn.Close()
			t.Fatal("dial connected, want a timeout")
		}
		if took := time.Since(start); took < 2900*time.Millisecond {
			t.Errorf("dial gave up after %v, want the whole 3s", took)
		}
	})
	t.Run("a tunnel reaches the second target", func(t *testing.T) {
		t.Parallel()
		p, tr := hangingTunnel(t, nil, publicV4, second)
		dialWithin(t, deadlineIn(t, 5*time.Second), tr.DialContext, "example.com:443", "", 4*time.Second)
		wantSecondConnect(t, p)
	})
	// net/http dials with a context that has no deadline, so the dialer's
	// timeout is the budget the targets share.
	t.Run("a tunnel shares the dialer's timeout under a context with no deadline", func(t *testing.T) {
		t.Parallel()
		p, tr := hangingTunnel(t, &net.Dialer{Timeout: 5 * time.Second}, publicV4, second)
		dialWithin(t, context.WithoutCancel(t.Context()), tr.DialContext, "example.com:443", "", 4*time.Second)
		wantSecondConnect(t, p)
	})
	t.Run("a tunnel shares the dialer's timeout when it ends before the context", func(t *testing.T) {
		t.Parallel()
		p, tr := hangingTunnel(t, &net.Dialer{Timeout: 4 * time.Second}, publicV4, second)
		dialWithin(t, deadlineIn(t, 30*time.Second), tr.DialContext, "example.com:443", "", 3500*time.Millisecond)
		wantSecondConnect(t, p)
	})
	t.Run("a single tunnel target keeps the dialer's whole timeout", func(t *testing.T) {
		t.Parallel()
		_, tr := hangingTunnel(t, &net.Dialer{Timeout: 3 * time.Second}, publicV4)
		start := time.Now()
		conn, err := tr.DialContext(context.WithoutCancel(t.Context()), "tcp", "example.com:443")
		took := time.Since(start)
		if err == nil {
			_ = conn.Close()
			t.Fatal("dial connected, want a timeout")
		}
		if took < 2900*time.Millisecond || took > 4*time.Second {
			t.Errorf("dial gave up after %v, want the dialer's 3s", took)
		}
	})
	t.Run("a proxy dial reaches the proxy's second address", func(t *testing.T) {
		t.Parallel()
		origin, _, _ := tlsOrigin(t)
		p := newConnectProxy(t, false, func(p *connectProxy) { p.origin = origin.Listener.Addr().String() })
		blackhole(t, dead, int(p.port()))
		u := p.url("http")
		u.Host = net.JoinHostPort("proxy.lan", strconv.Itoa(int(p.port())))
		resolver := nameResolver{"example.com": {publicV4}, "proxy.lan": {dead, netip.MustParseAddr("127.0.0.1")}}
		tr := SafeTransport(WithResolver(resolver), WithProxy(proxyAt(u)))
		dialWithin(t, deadlineIn(t, 5*time.Second), tr.DialContext, "example.com:443", "", 4*time.Second)
	})
}

// hangingTunnel returns a CONNECT proxy that never answers for 8.8.8.8:443 and
// tunnels any other target to a TLS origin, and a transport through it with
// dialer d (nil for the default) that resolves every name to ips.
func hangingTunnel(t *testing.T, d *net.Dialer, ips ...netip.Addr) (*connectProxy, *http.Transport) {
	t.Helper()
	origin, _, _ := tlsOrigin(t)
	p := newConnectProxy(t, false, func(p *connectProxy) {
		p.origin, p.hang = origin.Listener.Addr().String(), "8.8.8.8:443"
	})
	return p, SafeTransport(WithResolver(&mockResolver{ips: ips}), WithProxy(proxyAt(p.url("http"))), WithDialer(d))
}

func wantSecondConnect(t *testing.T, p *connectProxy) {
	t.Helper()
	if got := p.requests(); len(got) != 2 || got[1].line != "CONNECT 8.8.4.4:443 HTTP/1.1" {
		t.Errorf("proxy saw %+v, want CONNECT 8.8.8.8:443 then 8.8.4.4:443", got)
	}
}

func deadlineIn(t *testing.T, d time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), d)
	t.Cleanup(cancel)
	return ctx
}

// dialWithin dials addr under ctx and requires a connection, to want when
// set, within limit.
func dialWithin(t *testing.T, ctx context.Context, dial func(context.Context, string, string) (net.Conn, error), addr, want string, limit time.Duration) {
	t.Helper()
	start := time.Now()
	conn, err := dial(ctx, "tcp", addr)
	took := time.Since(start)
	if err != nil {
		t.Fatalf("dial %s after %v: %v", addr, took, err)
	}
	defer conn.Close()
	if want != "" && conn.RemoteAddr().String() != want {
		t.Errorf("dial %s reached %s, want %s", addr, conn.RemoteAddr(), want)
	}
	if took > limit {
		t.Errorf("dial %s took %v, want under %v", addr, took, limit)
	}
}
