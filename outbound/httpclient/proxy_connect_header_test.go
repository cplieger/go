package httpclient_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/outbound/httpclient"
)

// connectRecorder is a proxy, over TLS when useTLS, that records each
// CONNECT it reads and answers 403.
func connectRecorder(t *testing.T, useTLS bool) (string, *x509.CertPool, <-chan *http.Request) {
	t.Helper()
	got := make(chan *http.Request, 8)
	answer := func(rw io.ReadWriter) {
		req, err := http.ReadRequest(bufio.NewReader(rw))
		if err != nil {
			return
		}
		got <- req
		_, _ = io.WriteString(rw, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n")
	}
	if !useTLS {
		return rawProxy(t, func(c net.Conn) { answer(c) }), nil, got
	}
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.StartTLS()
	t.Cleanup(srv.Close)
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	cfg := srv.TLS.Clone()
	return rawProxy(t, func(c net.Conn) {
		if tc := tls.Server(c, cfg); tc.Handshake() == nil {
			answer(tc)
		}
	}), roots, got
}

// A built transport and every Clone of it send only net/http's own CONNECT
// headers: neither one's ProxyConnectHeader, and the login of the proxy URL
// chosen for that CONNECT alone.
func TestProxyConnectHeader_is_ignored_by_built_transports(t *testing.T) {
	t.Parallel()
	for name, useTLS := range map[string]bool{"http_proxy": false, "https_proxy": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			scheme := map[bool]string{false: "http", true: "https"}[useTLS]
			roots := x509.NewCertPool()
			type hop struct {
				proxy *url.URL
				got   <-chan *http.Request
				auth  string
			}
			hops := map[string]hop{}
			for host, login := range map[string]*url.Userinfo{
				"a.invalid": url.UserPassword("login-a", "pass-a"),
				"b.invalid": url.UserPassword("login-b", "pass-b"),
				"c.invalid": nil,
			} {
				addr, pool, got := connectRecorder(t, useTLS)
				if pool != nil {
					roots = pool
				}
				h := hop{proxy: &url.URL{Scheme: scheme, User: login, Host: addr}, got: got}
				if login != nil {
					pass, _ := login.Password()
					h.auth = "Basic " + base64.StdEncoding.EncodeToString([]byte(login.Username()+":"+pass))
				}
				hops[host] = h
			}
			original := httpclient.Transport(httpclient.WithProxy(func(r *http.Request) (*url.URL, error) {
				return hops[r.URL.Hostname()].proxy, nil
			}))
			if useTLS {
				original.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
			}
			original.ProxyConnectHeader = http.Header{"X-Tunnel": {"original"}, "Proxy-Authorization": {"Bearer original-field"}}
			clone := original.Clone()
			clone.ProxyConnectHeader = http.Header{"X-Tunnel": {"clone"}, "Proxy-Authorization": {"Bearer clone-field"}}
			for trName, tr := range map[string]*http.Transport{"original": original, "clone": clone} {
				client := &http.Client{Transport: tr, Timeout: 5 * time.Second}
				for host, h := range hops {
					err := get(t, client, "https://"+host+"/")
					if pce, ok := httpclient.ProxyConnectErrorOf(err); !ok || pce.ProxyConnectReason() != httpclient.ProxyRefused {
						t.Errorf("%s %s: err = %q, want proxy_refused", trName, host, httpclient.LogSafeError(err))
					}
					var req *http.Request
					select {
					case req = <-h.got:
					default:
						t.Fatalf("%s %s: the proxy read no CONNECT", trName, host)
					}
					if req.Method != http.MethodConnect || req.Host != host+":443" {
						t.Errorf("%s %s: %s %s, want CONNECT %s:443", trName, host, req.Method, req.Host, host)
					}
					want := http.Header{"User-Agent": {"Go-http-client/1.1"}}
					if h.auth != "" {
						want["Proxy-Authorization"] = []string{h.auth}
					}
					if !reflect.DeepEqual(req.Header, want) {
						t.Errorf("%s %s: CONNECT header = %q, want %q", trName, host, req.Header, want)
					}
				}
			}
		})
	}
}

// deadlineConn fails its SetDeadline calls as told, and when entered is set,
// signals the first deadline it is asked to set and holds it until release.
type deadlineConn struct {
	net.Conn
	failSet, failClear bool
	entered, release   chan struct{}
	closes, clears     atomic.Int32
}

func (c *deadlineConn) Close() error {
	c.closes.Add(1)
	return c.Conn.Close()
}

// Write after Close fails with the connection's own words.
func (c *deadlineConn) Write(b []byte) (int, error) {
	if c.closes.Load() > 0 {
		return 0, errDeadline
	}
	return c.Conn.Write(b)
}

const deadlineCanary = "canary-deadline-zq7"

var errDeadline = errors.New(deadlineCanary)

func (c *deadlineConn) SetDeadline(d time.Time) error {
	if c.entered != nil && !d.IsZero() {
		close(c.entered)
		c.entered = nil
		<-c.release
	}
	if d.IsZero() {
		c.clears.Add(1)
	}
	if (d.IsZero() && c.failClear) || (!d.IsZero() && c.failSet) {
		return errDeadline
	}
	return c.Conn.SetDeadline(d)
}

// dialWith dials as net.Dialer does and hands the connection to wrap.
func dialWith(wrap func(net.Conn) net.Conn) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return wrap(c), nil
	}
}

// A connection whose answer deadline cannot be set is closed before the
// CONNECT is sent, and one whose deadline cannot be cleared after a 200 is
// closed before the tunnel is used: both fail as proxy_dial_failed, with no
// word of the connection's own error.
func TestProxyConnect_deadline_failure_closes_the_connection(t *testing.T) {
	t.Parallel()
	t.Run("set", func(t *testing.T) {
		t.Parallel()
		peer := make(chan int, 1)
		addr := rawProxy(t, func(c net.Conn) {
			n, _ := c.Read(make([]byte, 1))
			peer <- n
		})
		var conn atomic.Pointer[deadlineConn]
		client := httpclient.New(5*time.Second,
			httpclient.WithProxy(http.ProxyURL(&url.URL{Scheme: "http", Host: addr})),
			httpclient.WithDialContext(dialWith(func(c net.Conn) net.Conn {
				d := &deadlineConn{Conn: c, failSet: true}
				conn.Store(d)
				return d
			})))
		err := get(t, client, "https://"+proxyTarget+"/")
		checkDeadlineFailure(t, err)
		checkPeerReadNothing(t, peer)
		d := conn.Load()
		if d == nil {
			t.Fatal("no connection was dialed")
		}
		if n := d.closes.Load(); n != 1 {
			t.Errorf("the connection was closed %d times, want once", n)
		}
	})
	t.Run("clear_after_refusal", func(t *testing.T) {
		t.Parallel()
		addr, _, _ := connectRecorder(t, false)
		var conn atomic.Pointer[deadlineConn]
		client := httpclient.New(5*time.Second,
			httpclient.WithProxy(http.ProxyURL(&url.URL{Scheme: "http", Host: addr})),
			httpclient.WithDialContext(dialWith(func(c net.Conn) net.Conn {
				d := &deadlineConn{Conn: c, failClear: true}
				conn.Store(d)
				return d
			})))
		err := get(t, client, "https://"+proxyTarget+"/")
		if d := conn.Load(); d == nil || d.clears.Load() == 0 {
			t.Fatal("the failing clear never ran")
		}
		if pce, ok := errors.AsType[*httpclient.ProxyConnectError](err); !ok || pce.ProxyConnectReason() != httpclient.ProxyRefused {
			t.Errorf("err = %q, want the 403's proxy_refused", httpclient.LogSafeError(err))
		}
	})
	t.Run("clear", func(t *testing.T) {
		t.Parallel()
		addr, peer := answer200(t)
		client := httpclient.New(5*time.Second,
			httpclient.WithProxy(http.ProxyURL(&url.URL{Scheme: "http", Host: addr})),
			httpclient.WithDialContext(dialWith(func(c net.Conn) net.Conn { return &deadlineConn{Conn: c, failClear: true} })))
		err := get(t, client, "https://"+proxyTarget+"/")
		checkDeadlineFailure(t, err)
		checkPeerReadNothing(t, peer)
	})
}

// With OnProxyConnectResponse replaced, the first write after a 200 ends the
// window, and a deadline that cannot be cleared there fails that write as
// proxy_dial_failed, never with the connection's own error.
func TestProxyConnect_failed_clear_fails_the_first_tunnel_write(t *testing.T) {
	t.Parallel()
	addr, peer := answer200(t)
	tr := httpclient.Transport(httpclient.WithProxy(http.ProxyURL(&url.URL{Scheme: "http", Host: addr})),
		httpclient.WithDialContext(dialWith(func(c net.Conn) net.Conn { return &deadlineConn{Conn: c, failClear: true} })))
	tr.OnProxyConnectResponse = func(context.Context, *url.URL, *http.Request, *http.Response) error { return nil }
	checkDeadlineFailure(t, get(t, &http.Client{Transport: tr, Timeout: 5 * time.Second}, "https://"+proxyTarget+"/"))
	checkPeerReadNothing(t, peer)
}

// answer200 is a proxy that answers a CONNECT with 200 and reports how many
// bytes the client then wrote before the connection closed.
func answer200(t *testing.T) (string, <-chan int) {
	t.Helper()
	peer := make(chan int, 1)
	addr, _ := connectProxyThen(t, false, func(rw io.ReadWriter) {
		_, _ = io.WriteString(rw, "HTTP/1.1 200 Connection established\r\n\r\n")
		n, _ := rw.Read(make([]byte, 1))
		peer <- n
	})
	return addr, peer
}

func checkPeerReadNothing(t *testing.T, peer <-chan int) {
	t.Helper()
	select {
	case n := <-peer:
		if n != 0 {
			t.Errorf("the proxy read %d byte(s), want the connection closed first", n)
		}
	case <-time.After(5 * time.Second):
		t.Error("the connection to the proxy was never closed")
	}
}

func checkDeadlineFailure(t *testing.T, err error) {
	t.Helper()
	if pce, ok := errors.AsType[*httpclient.ProxyConnectError](err); !ok || pce.ProxyConnectReason() != httpclient.ProxyDialFailed {
		t.Errorf("err = %q, want a *ProxyConnectError of proxy_dial_failed", httpclient.LogSafeError(err))
	}
	if _, ok := errors.AsType[*net.OpError](err); ok {
		t.Errorf("err = %q holds a *net.OpError, want no connection cause", httpclient.LogSafeError(err))
	}
	if errors.Is(err, errDeadline) {
		t.Errorf("err = %q reaches the connection's own error", httpclient.LogSafeError(err))
	}
	for _, text := range []string{err.Error(), httpclient.LogSafeError(err).Error()} {
		if strings.Contains(text, deadlineCanary) {
			t.Errorf("error text %q quotes the connection's own error", text)
		}
	}
}

// A slow deadline call on one connection holds no lock the transport's other
// dials need: a second request dials and is answered while the first one's
// deadline call is still running.
func TestProxyConnect_deadline_call_holds_no_shared_lock(t *testing.T) {
	t.Parallel()
	addr, _, _ := connectRecorder(t, false)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	t.Cleanup(free)
	var first atomic.Bool
	client := httpclient.New(10*time.Second,
		httpclient.WithProxy(http.ProxyURL(&url.URL{Scheme: "http", Host: addr})),
		httpclient.WithDialContext(dialWith(func(c net.Conn) net.Conn {
			if first.CompareAndSwap(false, true) {
				return &deadlineConn{Conn: c, entered: entered, release: release}
			}
			return c
		})))
	request := func(target string) <-chan error {
		done := make(chan error, 1)
		go func() {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, http.NoBody)
			if err == nil {
				var resp *http.Response
				if resp, err = client.Do(req); err == nil {
					_ = resp.Body.Close()
				}
			}
			done <- err
		}()
		return done
	}
	slow := request("https://a.invalid/")
	select {
	case <-entered:
	case err := <-slow:
		t.Fatalf("first request ended before its deadline call: %q", httpclient.LogSafeError(err))
	case <-time.After(5 * time.Second):
		t.Fatal("the first request never set its answer deadline")
	}
	select {
	case err := <-request("https://b.invalid/"):
		if pce, ok := httpclient.ProxyConnectErrorOf(err); !ok || pce.ProxyConnectReason() != httpclient.ProxyRefused {
			t.Errorf("second request: err = %q, want proxy_refused", httpclient.LogSafeError(err))
		}
	case <-time.After(5 * time.Second):
		t.Error("the second request waited on the first one's deadline call")
	}
	free()
	if err := <-slow; err == nil {
		t.Error("first request succeeded, want the proxy's 403")
	}
}
