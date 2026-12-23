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
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/httpclient/v2"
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
					if v := req.Header.Values("X-Tunnel"); len(v) != 0 {
						t.Errorf("%s %s: X-Tunnel = %q, want none", trName, host, v)
					}
					if v := req.Header.Values("Proxy-Authorization"); len(v) > 1 || req.Header.Get("Proxy-Authorization") != h.auth {
						t.Errorf("%s %s: Proxy-Authorization = %q, want %q", trName, host, v, h.auth)
					}
					if ua := req.Header.Get("User-Agent"); ua != "Go-http-client/1.1" {
						t.Errorf("%s %s: User-Agent = %q, want net/http's default", trName, host, ua)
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
}

const deadlineCanary = "canary-deadline-zq7"

func (c *deadlineConn) SetDeadline(d time.Time) error {
	if c.entered != nil && !d.IsZero() {
		close(c.entered)
		c.entered = nil
		<-c.release
	}
	if (d.IsZero() && c.failClear) || (!d.IsZero() && c.failSet) {
		return errors.New(deadlineCanary)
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
		addr, _, got := connectRecorder(t, false)
		client := httpclient.New(5*time.Second,
			httpclient.WithProxy(http.ProxyURL(&url.URL{Scheme: "http", Host: addr})),
			httpclient.WithDialContext(dialWith(func(c net.Conn) net.Conn { return &deadlineConn{Conn: c, failSet: true} })))
		err := get(t, client, "https://"+proxyTarget+"/")
		checkDeadlineFailure(t, err)
		select {
		case req := <-got:
			t.Errorf("the proxy read %s %s, want no CONNECT", req.Method, req.Host)
		default:
		}
	})
	t.Run("clear", func(t *testing.T) {
		t.Parallel()
		addr, _ := connectProxyThen(t, false, func(rw io.ReadWriter) {
			_, _ = io.WriteString(rw, "HTTP/1.1 200 Connection established\r\n\r\n")
			_, _ = rw.Read(make([]byte, 1))
		})
		client := httpclient.New(5*time.Second,
			httpclient.WithProxy(http.ProxyURL(&url.URL{Scheme: "http", Host: addr})),
			httpclient.WithDialContext(dialWith(func(c net.Conn) net.Conn { return &deadlineConn{Conn: c, failClear: true} })))
		err := get(t, client, "https://"+proxyTarget+"/")
		checkDeadlineFailure(t, err)
	})
}

func checkDeadlineFailure(t *testing.T, err error) {
	t.Helper()
	if pce, ok := httpclient.ProxyConnectErrorOf(err); !ok || pce.ProxyConnectReason() != httpclient.ProxyDialFailed {
		t.Errorf("err = %q, want proxy_dial_failed", httpclient.LogSafeError(err))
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
	<-entered
	select {
	case err := <-request("https://b.invalid/"):
		if pce, ok := httpclient.ProxyConnectErrorOf(err); !ok || pce.ProxyConnectReason() != httpclient.ProxyRefused {
			t.Errorf("second request: err = %q, want proxy_refused", httpclient.LogSafeError(err))
		}
	case <-time.After(5 * time.Second):
		t.Error("the second request waited on the first one's deadline call")
	}
	close(release)
	if err := <-slow; err == nil {
		t.Error("first request succeeded, want the proxy's 403")
	}
}
