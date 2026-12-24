package httpclient_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/outbound/httpclient"
)

// tunnelProxy answers every CONNECT with a 200 and relays the tunnel to the
// requested host. When before is set, it runs with the connection's accept
// index once the CONNECT is read and before the answer.
func tunnelProxy(t *testing.T, before func(i int)) string {
	t.Helper()
	var accepted atomic.Int64
	return rawProxy(t, func(c net.Conn) {
		i := int(accepted.Add(1) - 1)
		_ = c.SetDeadline(time.Time{})
		br := bufio.NewReader(c)
		req, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		if before != nil {
			before(i)
		}
		up, err := net.Dial("tcp", req.Host)
		if err != nil {
			return
		}
		defer up.Close()
		_, _ = io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
		go func() { _, _ = io.Copy(up, br); _ = up.Close() }()
		_, _ = io.Copy(c, up)
	})
}

// slowTLSTarget answers each request after 600ms, past the 200ms answer
// bound the tests below set, so a bound left on the tunnel fails it.
func slowTLSTarget(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(600 * time.Millisecond)
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)
	return srv
}

func trustTarget(tr *http.Transport, srv *httptest.Server) *http.Transport {
	tr.TLSClientConfig = &tls.Config{RootCAs: srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs, MinVersion: tls.VersionTLS12}
	return tr
}

// A caller who replaces OnProxyConnectResponse on a built transport loses
// the typing of CONNECT answers and nothing else: a working tunnel outlives
// the answer bound. Not parallel: it shortens the package-wide bound.
func TestProxyConnect_window_ends_without_OnProxyConnectResponse(t *testing.T) {
	httpclient.SetConnectAnswerTimeout(t, 200*time.Millisecond)
	srv := slowTLSTarget(t)
	proxy := &url.URL{Scheme: "http", Host: tunnelProxy(t, nil)}
	for name, build := range transportBuilders(t) {
		t.Run(name, func(t *testing.T) {
			tr := trustTarget(build(httpclient.WithProxy(http.ProxyURL(proxy))), srv)
			tr.OnProxyConnectResponse = func(context.Context, *url.URL, *http.Request, *http.Response) error { return nil }
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := tr.RoundTrip(req)
			if err != nil {
				t.Fatalf("GET through a working tunnel = %q, want success", httpclient.LogSafeError(err))
			}
			_ = resp.Body.Close()
		})
	}
}

// Two NewClientConn calls that share one context share the dial context's
// Done channel, so neither connection keeps the answer bound once both are
// dialed: the first CONNECT, sent before the second dial, may be answered
// past it. Not parallel: it shortens the package-wide bound.
func TestProxyConnect_window_ends_on_dials_sharing_a_context(t *testing.T) {
	httpclient.SetConnectAnswerTimeout(t, 200*time.Millisecond)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(srv.Close)
	firstRead, secondRead := make(chan struct{}), make(chan struct{})
	addr := tunnelProxy(t, func(i int) {
		if i == 0 {
			close(firstRead)
			<-secondRead
			time.Sleep(400 * time.Millisecond)
			return
		}
		close(secondRead)
	})
	tr := httpclient.Transport(httpclient.WithProxy(http.ProxyURL(&url.URL{Scheme: "http", Host: addr})))
	trustTarget(tr, srv)
	type dialed struct {
		cc  *http.ClientConn
		err error
	}
	dial := func() chan dialed {
		ch := make(chan dialed, 1)
		go func() {
			cc, err := tr.NewClientConn(t.Context(), "https", srv.Listener.Addr().String())
			ch <- dialed{cc, err}
		}()
		return ch
	}
	first := dial()
	<-firstRead
	second := dial()
	for name, ch := range map[string]chan dialed{"first": first, "second": second} {
		d := <-ch
		if d.err != nil {
			t.Errorf("%s NewClientConn: %q", name, httpclient.LogSafeError(d.err))
			continue
		}
		t.Cleanup(func() { _ = d.cc.Close() })
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := d.cc.RoundTrip(req)
		if err != nil {
			t.Errorf("%s connection's request = %q, want success", name, httpclient.LogSafeError(err))
			continue
		}
		_ = resp.Body.Close()
	}
}

// An upgraded (101) response body half-closes the connection New's transport
// dialed, as it does on net/http's own transport.
func TestBuiltTransport_upgraded_body_half_closes(t *testing.T) {
	t.Parallel()
	sawEOF := make(chan bool, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		c, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			sawEOF <- false
			return
		}
		defer c.Close()
		_, _ = brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: test\r\n\r\n")
		_ = brw.Flush()
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, err = io.ReadAll(brw)
		sawEOF <- err == nil
	}))
	t.Cleanup(srv.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "test")
	resp, err := httpclient.New(5 * time.Second).Transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	cw, ok := resp.Body.(interface{ CloseWrite() error })
	if !ok {
		t.Fatalf("the 101 body is %T, with no CloseWrite", resp.Body)
	}
	if err := cw.CloseWrite(); err != nil {
		t.Errorf("CloseWrite() = %v, want nil", err)
	}
	if !<-sawEOF {
		t.Error("the server read no EOF after CloseWrite")
	}
}

// An https proxy that closes the connection during its TLS handshake is a
// transient proxy_dial_failed reset at every door.
func TestProxyConnectError_https_proxy_closes_in_TLS_handshake(t *testing.T) {
	t.Parallel()
	for doorName, d := range doors(t) {
		t.Run(doorName, func(t *testing.T) {
			addr := rawProxy(t, func(c net.Conn) { _, _ = c.Read(make([]byte, 4096)) })
			pc := proxyCase{
				proxy:  &url.URL{Scheme: "https", User: url.UserPassword(connectUser, connectPass), Host: addr},
				reason: "proxy_dial_failed", cause: "reset", transient: true, dial: true, op: "proxyconnect",
				markers: markersFor(addr),
			}
			checkProxyFailure(t, d.run(t, pc, "https://"+proxyTarget+"/"), pc, d.typed)
		})
	}
}

// cappedConn caps every deadline set on it at 200ms from the call.
type cappedConn struct{ net.Conn }

func (c cappedConn) SetDeadline(d time.Time) error {
	if limit := time.Now().Add(200 * time.Millisecond); d.After(limit) {
		d = limit
	}
	return c.Conn.SetDeadline(d)
}

func cappedDial(ctx context.Context, network, addr string) (net.Conn, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	return cappedConn{c}, nil
}

func silentConnectProxy(t *testing.T) httpclient.TransportOption {
	t.Helper()
	addr, _ := connectProxyThen(t, false, func(rw io.ReadWriter) { _, _ = io.Copy(io.Discard, rw) })
	return httpclient.WithProxy(http.ProxyURL(&url.URL{Scheme: "http", Host: addr}))
}

func checkConnectStallTyped(t *testing.T, err error) {
	t.Helper()
	pce, ok := httpclient.ProxyConnectErrorOf(err)
	if !ok {
		t.Fatalf("error = %q, want a *ProxyConnectError", httpclient.LogSafeError(err))
	}
	if got := pce.ProxyConnectReason(); got != httpclient.ProxyDialFailed {
		t.Errorf("reason = %s, want %s", got, httpclient.ProxyDialFailed)
	}
	if !pce.Timeout() {
		t.Error("Timeout() = false, want true")
	}
}

// A dialer passed through WithDialContext sits under the CONNECT typing: its
// conn shortens the answer bound, and the stall it cuts short is a typed
// proxy_dial_failed timeout before the client's 10-second timeout.
func TestWithDialContext_dialer_keeps_CONNECT_typing(t *testing.T) {
	t.Parallel()
	proxy := silentConnectProxy(t)
	for name, build := range transportBuilders(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tr := build(proxy, httpclient.WithDialContext(cappedDial))
			checkConnectStallTyped(t, get(t, &http.Client{Transport: tr, Timeout: 10 * time.Second}, "https://"+proxyTarget+"/"))
		})
	}
}

// A DialContext that wraps and delegates to the built one keeps the typing
// and its bound. Not parallel: it shortens the package-wide bound.
func TestProxyConnect_delegating_DialContext_keeps_typing(t *testing.T) {
	httpclient.SetConnectAnswerTimeout(t, 200*time.Millisecond)
	proxy := silentConnectProxy(t)
	for name, build := range transportBuilders(t) {
		t.Run(name, func(t *testing.T) {
			tr := build(proxy)
			built := tr.DialContext
			var dialed atomic.Bool
			tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
				dialed.Store(true)
				return built(ctx, network, addr)
			}
			checkConnectStallTyped(t, get(t, &http.Client{Transport: tr, Timeout: 10 * time.Second}, "https://"+proxyTarget+"/"))
			if !dialed.Load() {
				t.Error("the wrapping DialContext was never called")
			}
		})
	}
}

func TestWithDialContext_nil_is_skipped(t *testing.T) {
	t.Parallel()
	if o := httpclient.WithDialContext(nil); o != nil {
		t.Errorf("WithDialContext(nil) = %v, want a nil option", o)
	}
}
