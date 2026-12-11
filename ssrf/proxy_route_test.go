package ssrf

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// perScheme is a WithProxy function answering a fresh copy of viaHTTP or
// viaHTTPS by the request's scheme, as HTTP_PROXY and HTTPS_PROXY do, and
// recording every URL it was asked about.
type perScheme struct {
	viaHTTP, viaHTTPS *url.URL
	asked             []string
	mu                sync.Mutex
}

func (f *perScheme) fn(r *http.Request) (*url.URL, error) {
	f.mu.Lock()
	f.asked = append(f.asked, r.URL.String())
	f.mu.Unlock()
	u := f.viaHTTP
	if r.URL.Scheme == "https" {
		u = f.viaHTTPS
	}
	if u == nil {
		return nil, nil
	}
	c := *u
	return &c, nil
}

// plainOrigin is an HTTP origin answering with the Host it was asked for.
func plainOrigin(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "origin:"+r.Host)
	}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

// The function is asked once per connection with the request's own scheme:
// HTTPS_PROXY alone proxies https on any port and leaves http direct, and
// differing HTTP_PROXY and HTTPS_PROXY send each scheme to its own proxy.
func TestWithProxy_routesByTheRequestScheme(t *testing.T) {
	t.Parallel()
	t.Run("https only, https on 8443", func(t *testing.T) {
		t.Parallel()
		origin, pool, _ := tlsOrigin(t)
		p := newConnectProxy(t, false, func(p *connectProxy) { p.origin = origin.Listener.Addr().String() })
		f := &perScheme{viaHTTPS: p.url("http")}
		client := proxiedClient(t, pool, WithResolver(nameResolver{"example.com": {publicV4}}), WithProxy(f.fn),
			WithAllowedPorts(8443))
		body, err := getBody(t, client, "https://example.com:8443/")
		if err != nil || body != "origin:example.com:8443" {
			t.Fatalf("GET = %q, %v; want origin:example.com:8443", body, err)
		}
		if got := p.requests(); len(got) != 1 || got[0].line != "CONNECT 8.8.8.8:8443 HTTP/1.1" {
			t.Errorf("proxy saw %+v, want one CONNECT 8.8.8.8:8443", got)
		}
		if want := []string{"https://example.com:8443/"}; !slices.Equal(f.asked, want) {
			t.Errorf("function asked about %q, want %q", f.asked, want)
		}
	})
	t.Run("https only, http dials direct", func(t *testing.T) {
		t.Parallel()
		p := newConnectProxy(t, false, nil)
		plain := plainOrigin(t)
		plainPort := plain.Listener.Addr().(*net.TCPAddr).AddrPort().Port()
		f := &perScheme{viaHTTPS: p.url("http")}
		loopback := func(a netip.Addr) bool { return a == netip.MustParseAddr("127.0.0.1") }
		client := proxiedClient(t, nil, WithResolver(nameResolver{"example.com": {netip.MustParseAddr("127.0.0.1")}}),
			WithAddressPolicy(loopback), WithProxy(f.fn), WithAllowedPorts(443, plainPort))
		authority := net.JoinHostPort("example.com", strconv.Itoa(int(plainPort)))
		if body, err := getBody(t, client, "http://"+authority+"/"); err != nil || body != "origin:"+authority {
			t.Errorf("GET on the origin's port = %q, %v; want origin:%s", body, err, authority)
		}
		// Port 443 needs privilege to listen on, so the direct dial there is
		// pinned by its own answer or failure, never the proxy's.
		_, err := getBody(t, client, "http://example.com:443/")
		if op, ok := errors.AsType[*net.OpError](err); err != nil && (!ok || op.Op != "dial" || op.Addr.String() != "127.0.0.1:443") {
			t.Errorf("GET on 443 error = %v, want the direct dial to 127.0.0.1:443", err)
		}
		if n := p.conns.Load(); n != 0 {
			t.Errorf("proxy accepted %d connections, want 0 for an http request", n)
		}
		if want := []string{"http://" + authority + "/", "http://example.com:443/"}; !slices.Equal(f.asked, want) {
			t.Errorf("function asked about %q, want %q", f.asked, want)
		}
	})
	for _, port := range []uint16{80, 443, 8443} {
		t.Run("each scheme its own proxy on "+strconv.Itoa(int(port)), func(t *testing.T) {
			t.Parallel()
			tlsSrv, pool, _ := tlsOrigin(t)
			plain := plainOrigin(t)
			forHTTP := newConnectProxy(t, false, func(p *connectProxy) { p.origin = plain.Listener.Addr().String() })
			forHTTPS := newConnectProxy(t, false, func(p *connectProxy) { p.origin = tlsSrv.Listener.Addr().String() })
			f := &perScheme{viaHTTP: forHTTP.url("http"), viaHTTPS: forHTTPS.url("http")}
			client := proxiedClient(t, pool, WithResolver(nameResolver{"example.com": {publicV4}}), WithProxy(f.fn),
				WithAllowedPorts(port))
			authority := net.JoinHostPort("example.com", strconv.Itoa(int(port)))
			for _, scheme := range []string{"http", "https"} {
				body, err := getBody(t, client, scheme+"://"+authority+"/")
				if err != nil || !strings.HasPrefix(body, "origin:example.com") {
					t.Errorf("GET %s = %q, %v; want the origin's answer", scheme, body, err)
				}
			}
			connect := "CONNECT 8.8.8.8:" + strconv.Itoa(int(port)) + " HTTP/1.1"
			for name, p := range map[string]*connectProxy{"http's proxy": forHTTP, "https's proxy": forHTTPS} {
				if got := p.requests(); len(got) != 1 || got[0].line != connect {
					t.Errorf("%s saw %+v, want one %s", name, got, connect)
				}
			}
		})
	}
}

// h2Origin is an HTTPS origin that speaks HTTP/2 and HTTP/1.1, answering with
// the protocol it served, and a pool trusting its certificate. It lists both
// in ALPN: httptest's h2 default lists h2 alone, and crypto/tls then lets an
// http/1.1-only client in with no protocol selected (golang/go#46310).
func h2Origin(t *testing.T) (*httptest.Server, *x509.CertPool) {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.Proto)
	}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.EnableHTTP2 = true
	srv.TLS = &tls.Config{NextProtos: []string{"h2", "http/1.1"}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	return srv, pool
}

// getWithALPN is getBody plus the protocol the origin's TLS negotiated.
func getWithALPN(t *testing.T, client *http.Client, target string) (body, alpn string, err error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, http.NoBody)
	if err != nil {
		t.Fatalf("Setup: NewRequest: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if resp.TLS != nil {
		alpn = resp.TLS.NegotiatedProtocol
	}
	return string(b), alpn, err
}

// The origin's ALPN through the tunnel follows the transport: h2 by default,
// and HTTP/1.1 when the transport runs no HTTP/2 client, even from a TLS
// configuration that lists h2, which is left as the caller set it.
func TestWithProxy_originALPNFollowsTheTransport(t *testing.T) {
	t.Parallel()
	http1Only := new(http.Protocols)
	http1Only.SetHTTP1(true)
	cases := map[string]struct {
		edit      func(*http.Transport)
		wantProto string
		wantALPN  string
	}{
		"default":            {wantProto: "HTTP/2.0", wantALPN: "h2"},
		"HTTP/1-only":        {edit: func(tr *http.Transport) { tr.Protocols = http1Only }, wantProto: "HTTP/1.1", wantALPN: "http/1.1"},
		"empty TLSNextProto": {edit: func(tr *http.Transport) { tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{} }, wantProto: "HTTP/1.1", wantALPN: "http/1.1"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			origin, pool := h2Origin(t)
			p := newConnectProxy(t, false, func(p *connectProxy) { p.origin = origin.Listener.Addr().String() })
			client := proxiedClient(t, pool, WithResolver(nameResolver{"example.com": {publicV4}}), WithProxy(proxyAt(p.url("http"))))
			tr := client.Transport.(*http.Transport)
			if tc.edit != nil {
				tr.TLSClientConfig.NextProtos = []string{"h2", "http/1.1"}
				tc.edit(tr)
			}
			body, alpn, err := getWithALPN(t, client, "https://example.com/")
			if err != nil || body != tc.wantProto || alpn != tc.wantALPN {
				t.Errorf("GET = %q over ALPN %q, %v; want %s over %s", body, alpn, err, tc.wantProto, tc.wantALPN)
			}
			if tc.edit != nil && !slices.Equal(tr.TLSClientConfig.NextProtos, []string{"h2", "http/1.1"}) {
				t.Errorf("transport's NextProtos = %q, want them unchanged", tr.TLSClientConfig.NextProtos)
			}
			if got := p.requests(); len(got) != 1 || got[0].line != "CONNECT 8.8.8.8:443 HTTP/1.1" {
				t.Errorf("proxy saw %+v, want one CONNECT 8.8.8.8:443", got)
			}
		})
	}
}

// A TLSClientConfig and Protocols set on the transport after SafeTransport
// returns are the ones the proxied origin dial uses: the roots trust the
// origin, and HTTP/1 only keeps an h2-capable origin on HTTP/1.1.
func TestWithProxy_usesFieldsSetAfterConstruction(t *testing.T) {
	t.Parallel()
	origin, pool := h2Origin(t)
	p := newConnectProxy(t, false, func(p *connectProxy) { p.origin = origin.Listener.Addr().String() })
	tr := SafeTransport(WithResolver(nameResolver{"example.com": {publicV4}}), WithProxy(proxyAt(p.url("http"))))
	t.Cleanup(tr.CloseIdleConnections)
	tr.TLSClientConfig = &tls.Config{RootCAs: pool, NextProtos: []string{"h2", "http/1.1"}, MinVersion: tls.VersionTLS12}
	tr.Protocols = new(http.Protocols)
	tr.Protocols.SetHTTP1(true)
	body, alpn, err := getWithALPN(t, &http.Client{Transport: tr}, "https://example.com/")
	if err != nil || body != "HTTP/1.1" || alpn != "http/1.1" {
		t.Errorf("GET = %q over ALPN %q, %v; want HTTP/1.1 over http/1.1", body, alpn, err)
	}
}

// Unencrypted HTTP/2 without HTTP/1 makes net/http pool http and https
// connections by host and port alone (net/http/internal/http2 authorityAddr),
// so an https request could ride a plaintext connection routed for http.
// Every dial on such a transport is refused before fn is asked; with HTTP/1
// also on, the dial goes on to fn's answer.
func TestWithProxy_refusesUnencryptedHTTP2WithoutHTTP1(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		set     func(*http.Protocols)
		refused bool
	}{
		"h2 and h2c":     {set: func(p *http.Protocols) { p.SetHTTP2(true); p.SetUnencryptedHTTP2(true) }, refused: true},
		"h2c only":       {set: func(p *http.Protocols) { p.SetUnencryptedHTTP2(true) }, refused: true},
		"h1, h2 and h2c": {set: func(p *http.Protocols) { p.SetHTTP1(true); p.SetHTTP2(true); p.SetUnencryptedHTTP2(true) }},
		"h1 and h2c":     {set: func(p *http.Protocols) { p.SetHTTP1(true); p.SetUnencryptedHTTP2(true) }},
		"h2 without h1":  {set: func(p *http.Protocols) { p.SetHTTP2(true) }},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var asked atomic.Int32
			tr := SafeTransport(WithResolver(nameResolver{"example.com": {publicV4}}), WithProxy(func(*http.Request) (*url.URL, error) {
				asked.Add(1)
				return &url.URL{Scheme: "ftp", Host: "127.0.0.1:1"}, nil
			}))
			tr.Protocols = new(http.Protocols)
			tc.set(tr.Protocols)
			wantAsked := int32(2)
			if tc.refused {
				wantAsked = 0
			}
			for scheme, dial := range map[string]func(context.Context, string, string) (net.Conn, error){
				"http": tr.DialContext, "https": tr.DialTLSContext,
			} {
				conn, err := dial(t.Context(), "tcp", "example.com:443")
				if err == nil {
					_ = conn.Close()
				}
				e, isErr := errors.AsType[*Error](err)
				pe, isProxyErr := errors.AsType[*ProxyError](err)
				switch {
				case tc.refused && (!isErr || e.Kind != KindProtocolsRefused):
					t.Errorf("%s dial error = %v, want an *Error of kind %s", scheme, err, KindProtocolsRefused)
				case !tc.refused && (!isProxyErr || pe.Reason != ProxySchemeRefused):
					t.Errorf("%s dial error = %v, want a *ProxyError with reason %s", scheme, err, ProxySchemeRefused)
				}
			}
			if n := asked.Load(); n != wantAsked {
				t.Errorf("proxy function asked %d times, want %d", n, wantAsked)
			}
		})
	}
	t.Run("Protocols changed between dials", func(t *testing.T) {
		t.Parallel()
		tr := SafeTransport(WithResolver(nameResolver{"example.com": {publicV4}}), WithProxy(func(*http.Request) (*url.URL, error) {
			return &url.URL{Scheme: "ftp", Host: "127.0.0.1:1"}, nil
		}))
		steps := []struct {
			set     func(*http.Protocols)
			refused bool
		}{
			{},
			{set: func(p *http.Protocols) { p.SetUnencryptedHTTP2(true) }, refused: true},
			{set: func(p *http.Protocols) { p.SetHTTP1(true) }},
		}
		for i, step := range steps {
			if step.set != nil {
				if tr.Protocols == nil {
					tr.Protocols = new(http.Protocols)
				}
				step.set(tr.Protocols)
			}
			conn, err := tr.DialContext(t.Context(), "tcp", "example.com:443")
			if err == nil {
				_ = conn.Close()
			}
			e, isErr := errors.AsType[*Error](err)
			pe, isProxyErr := errors.AsType[*ProxyError](err)
			switch {
			case step.refused && (!isErr || e.Kind != KindProtocolsRefused):
				t.Errorf("dial %d error = %v, want an *Error of kind %s", i, err, KindProtocolsRefused)
			case !step.refused && (!isProxyErr || pe.Reason != ProxySchemeRefused):
				t.Errorf("dial %d error = %v, want a *ProxyError with reason %s", i, err, ProxySchemeRefused)
			}
		}
	})
}

// The origin's certificate is verified through the tunnel against the
// transport's roots and the requested host name.
func TestWithProxy_originTLSIsVerified(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		target  string
		trusted bool
		want    func(error) bool
	}{
		"untrusted certificate": {target: "https://example.com/", want: func(err error) bool {
			_, ok := errors.AsType[x509.UnknownAuthorityError](err)
			return ok
		}},
		"name mismatch": {target: "https://other.example.org/", trusted: true, want: func(err error) bool {
			_, ok := errors.AsType[x509.HostnameError](err)
			return ok
		}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			origin, pool, hits := tlsOrigin(t)
			if !tc.trusted {
				pool = x509.NewCertPool()
			}
			p := newConnectProxy(t, false, func(p *connectProxy) { p.origin = origin.Listener.Addr().String() })
			client := proxiedClient(t, pool, WithResolver(nameResolver{"example.com": {publicV4}, "other.example.org": {publicV4}}),
				WithProxy(proxyAt(p.url("http"))))
			body, err := getBody(t, client, tc.target)
			if err == nil || !tc.want(err) {
				t.Errorf("GET = %q, %v; want a certificate refusal", body, err)
			}
			if hits.Load() != 0 {
				t.Errorf("origin handler reached %d times, want 0", hits.Load())
			}
		})
	}
}

// certMarker is the only name markerCertOrigin's certificate holds.
const certMarker = "cert-marker.test"

// markerCertOrigin is an HTTPS origin whose self-signed certificate names
// only certMarker, and a pool trusting it.
func markerCertOrigin(t *testing.T) (*httptest.Server, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("Setup: key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{certMarker},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("Setup: certificate: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("Setup: parse certificate: %v", err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "origin")
	}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return srv, pool
}

// garbageOrigin is a TCP listener that answers a client's first bytes with
// five that are neither TLS nor HTTP.
func garbageOrigin(t *testing.T) (net.Addr, *x509.CertPool) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Setup: listen: %v", err)
	}
	var wg sync.WaitGroup
	t.Cleanup(func() {
		_ = ln.Close()
		wg.Wait()
	})
	wg.Go(func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Go(func() {
				defer c.Close()
				if _, err := c.Read(make([]byte, 1)); err == nil {
					_, _ = c.Write([]byte("ABCDE"))
				}
			})
		}
	})
	return ln.Addr(), x509.NewCertPool()
}

// serverAddr adapts an httptest origin to the address and pool the handshake
// error cases dial.
func serverAddr(origin func(*testing.T) (*httptest.Server, *x509.CertPool)) func(*testing.T) (net.Addr, *x509.CertPool) {
	return func(t *testing.T) (net.Addr, *x509.CertPool) {
		srv, pool := origin(t)
		return srv.Listener.Addr(), pool
	}
}

// A failed origin handshake, direct or tunnelled, renders fixed text in every
// format: no certificate name and no field holding the peer's bytes, while
// errors.As still reaches the TLS and x509 errors.
func TestWithProxy_originHandshakeErrorsAreFixedText(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		origin    func(t *testing.T) (net.Addr, *x509.CertPool)
		wantMsg   string
		forbidden string
		reaches   func(error) bool
	}{
		"certificate names another host": {
			origin: serverAddr(markerCertOrigin), wantMsg: "dial: origin TLS certificate verification failed", forbidden: certMarker,
			reaches: func(err error) bool {
				_, isVerify := errors.AsType[*tls.CertificateVerificationError](err)
				_, isHost := errors.AsType[x509.HostnameError](err)
				return isVerify && isHost
			},
		},
		"origin answers not TLS": {
			origin:  garbageOrigin,
			wantMsg: "dial: origin TLS handshake failed", forbidden: "RecordHeader",
			reaches: func(err error) bool {
				_, ok := errors.AsType[tls.RecordHeaderError](err)
				return ok
			},
		},
		"origin answers HTTP": {
			origin:  serverAddr(func(t *testing.T) (*httptest.Server, *x509.CertPool) { return plainOrigin(t), x509.NewCertPool() }),
			wantMsg: "dial: origin TLS handshake failed", forbidden: "RecordHeader",
			reaches: func(err error) bool {
				_, ok := errors.AsType[tls.RecordHeaderError](err)
				return ok && errors.Is(err, http.ErrSchemeMismatch)
			},
		},
	}
	for name, tc := range cases {
		for _, path := range []string{"direct", "tunnelled"} {
			t.Run(name+" "+path, func(t *testing.T) {
				t.Parallel()
				origin, pool := tc.origin(t)
				originPort := origin.(*net.TCPAddr).AddrPort().Port()
				opts := []TransportOption{
					WithResolver(nameResolver{"example.com": {netip.MustParseAddr("127.0.0.1")}}),
					WithAddressPolicy(func(netip.Addr) bool { return true }),
					WithAllowedPorts(originPort),
					WithProxy(func(*http.Request) (*url.URL, error) { return nil, nil }),
				}
				if path == "tunnelled" {
					p := newConnectProxy(t, false, func(p *connectProxy) { p.origin = origin.String() })
					opts[len(opts)-1] = WithProxy(proxyAt(p.url("http")))
				}
				_, err := getBody(t, proxiedClient(t, pool, opts...), "https://example.com:"+strconv.Itoa(int(originPort))+"/")
				ue, ok := errors.AsType[*url.Error](err)
				if !ok {
					t.Fatalf("GET error = %v, want a *url.Error", err)
				}
				if ue.Err.Error() != tc.wantMsg {
					t.Errorf("dial error = %q, want %q", ue.Err.Error(), tc.wantMsg)
				}
				for _, format := range []string{"%s", "%v", "%+v", "%#v"} {
					if strings.Contains(fmt.Sprintf(format, err), tc.forbidden) || strings.Contains(fmt.Sprintf(format, ue.Err), tc.forbidden) {
						t.Errorf("%s of the error holds %q", format, tc.forbidden)
					}
				}
				if !tc.reaches(err) {
					t.Errorf("errors.As does not reach the handshake's own error")
				}
			})
		}
	}
}

// Under WithProxy the origin handshake runs inside DialTLSContext, so a trace
// sees TLSHandshakeStart and TLSHandshakeDone only after it succeeded, and
// neither when it failed.
func TestWithProxy_traceSeesNoOriginHandshake(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		want    []string
		trusted bool
	}{
		"verified": {trusted: true, want: []string{"ConnectStart", "ConnectDone", "TLSHandshakeStart", "TLSHandshakeDone", "GotConn"}},
		"refused":  {want: []string{"ConnectStart", "ConnectDone"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			origin, pool, _ := tlsOrigin(t)
			if !tc.trusted {
				pool = x509.NewCertPool()
			}
			p := newConnectProxy(t, false, func(p *connectProxy) { p.origin = origin.Listener.Addr().String() })
			client := proxiedClient(t, pool, WithResolver(nameResolver{"example.com": {publicV4}}), WithProxy(proxyAt(p.url("http"))))
			var mu sync.Mutex
			var events []string
			record := func(e string) {
				mu.Lock()
				events = append(events, e)
				mu.Unlock()
			}
			trace := &httptrace.ClientTrace{
				ConnectStart:      func(string, string) { record("ConnectStart") },
				ConnectDone:       func(string, string, error) { record("ConnectDone") },
				TLSHandshakeStart: func() { record("TLSHandshakeStart") },
				TLSHandshakeDone:  func(tls.ConnectionState, error) { record("TLSHandshakeDone") },
				GotConn:           func(httptrace.GotConnInfo) { record("GotConn") },
			}
			req, err := http.NewRequestWithContext(httptrace.WithClientTrace(t.Context(), trace), http.MethodGet, "https://example.com/", http.NoBody)
			if err != nil {
				t.Fatalf("Setup: NewRequest: %v", err)
			}
			resp, err := client.Do(req)
			if err == nil {
				_ = resp.Body.Close()
			}
			if (err == nil) != tc.trusted {
				t.Errorf("GET error = %v, want an error %t", err, !tc.trusted)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(events, tc.want) {
				t.Errorf("trace events = %q, want %q", events, tc.want)
			}
		})
	}
}

// silentOrigin is a TCP listener that accepts and never answers.
func silentOrigin(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Setup: listen: %v", err)
	}
	var wg sync.WaitGroup
	t.Cleanup(func() {
		_ = ln.Close()
		wg.Wait()
	})
	wg.Go(func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Go(func() {
				defer c.Close()
				_, _ = io.Copy(io.Discard, c)
			})
		}
	})
	return ln
}

// An origin TLS handshake over TLSHandshakeTimeout fails as an i/o timeout,
// direct or tunnelled, never as the context.DeadlineExceeded sentinel a
// caller reads as its own deadline.
func TestWithProxy_originHandshakeTimeoutIsNotTheCallersDeadline(t *testing.T) {
	t.Parallel()
	silent := silentOrigin(t)
	silentPort := silent.Addr().(*net.TCPAddr).AddrPort().Port()
	cases := map[string]func(t *testing.T) []TransportOption{
		"direct": func(*testing.T) []TransportOption {
			return []TransportOption{
				WithResolver(nameResolver{"example.com": {netip.MustParseAddr("127.0.0.1")}}),
				WithAddressPolicy(func(netip.Addr) bool { return true }),
				WithAllowedPorts(silentPort),
				WithProxy(func(*http.Request) (*url.URL, error) { return nil, nil }),
			}
		},
		"tunnelled": func(t *testing.T) []TransportOption {
			p := newConnectProxy(t, false, func(p *connectProxy) { p.origin = silent.Addr().String() })
			return []TransportOption{
				WithResolver(nameResolver{"example.com": {publicV4}}),
				WithAllowedPorts(silentPort),
				WithProxy(proxyAt(p.url("http"))),
			}
		},
	}
	for name, opts := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := proxiedClient(t, nil, opts(t)...)
			client.Transport.(*http.Transport).TLSHandshakeTimeout = 200 * time.Millisecond
			body, err := getBody(t, client, "https://example.com:"+strconv.Itoa(int(silentPort))+"/")
			ne, isNetErr := errors.AsType[net.Error](err)
			if err == nil || errors.Is(err, context.DeadlineExceeded) || !isNetErr || !ne.Timeout() {
				t.Errorf("GET = %q, %v; want an i/o timeout that is not context.DeadlineExceeded", body, err)
			}
		})
	}
}

// A proxied dial takes the networks a direct dial takes: udp is refused with
// the same kind, and tcp4 or tcp6 keep the checked addresses of that family.
func TestWithProxy_networkMatchesTheDirectDial(t *testing.T) {
	t.Parallel()
	t.Run("udp", func(t *testing.T) {
		t.Parallel()
		p := newConnectProxy(t, false, nil)
		resolver := WithResolver(nameResolver{"example.com": {publicV4}})
		for route, fn := range map[string]func(*http.Request) (*url.URL, error){
			"proxied": proxyAt(p.url("http")),
			"direct":  func(*http.Request) (*url.URL, error) { return nil, nil },
		} {
			conn, err := SafeTransport(resolver, WithProxy(fn)).DialContext(t.Context(), "udp", "example.com:443")
			if err == nil {
				_ = conn.Close()
				t.Fatalf("%s udp dial succeeded, want a refusal", route)
			}
			if e, ok := errors.AsType[*Error](err); !ok || e.Kind != KindNonPublicIP {
				t.Errorf("%s udp dial: error = %v, want an *Error of KindNonPublicIP", route, err)
			}
		}
		if n := p.conns.Load(); n != 0 {
			t.Errorf("proxy accepted %d connections, want 0", n)
		}
	})
	for network, want := range map[string]string{"tcp4": "8.8.8.8:443", "tcp6": "[2001:4860:4860::8888]:443"} {
		t.Run(network, func(t *testing.T) {
			t.Parallel()
			origin, _, _ := tlsOrigin(t)
			p := newConnectProxy(t, false, func(p *connectProxy) { p.origin = origin.Listener.Addr().String() })
			resolver := nameResolver{"example.com": {publicV6, publicV4}, "v6.example.com": {publicV4, publicV6}}
			tr := SafeTransport(WithResolver(resolver), WithProxy(proxyAt(p.url("http"))))
			for _, host := range []string{"example.com:443", "v6.example.com:443"} {
				conn, err := tr.DialContext(t.Context(), network, host)
				if err != nil {
					t.Fatalf("%s dial %s: %v", network, host, err)
				}
				_ = conn.Close()
			}
			got := p.requests()
			if len(got) != 2 || got[0].line != "CONNECT "+want+" HTTP/1.1" || got[1].line != got[0].line {
				t.Errorf("proxy saw %+v, want CONNECT %s twice", got, want)
			}
		})
	}
	t.Run("a fixed host on tcp4", func(t *testing.T) {
		t.Parallel()
		p := newConnectProxy(t, false, nil)
		tr := SafeTransport(WithProxy(proxyAt(p.url("http"))), WithFixedHosts("example.com"))
		conn, err := tr.DialContext(t.Context(), "tcp4", "example.com:443")
		if err == nil {
			_ = conn.Close()
			t.Fatal("tcp4 dial to a fixed host succeeded, want a refusal")
		}
		if n := p.conns.Load(); n != 0 {
			t.Errorf("proxy accepted %d connections, want 0", n)
		}
	})
}

// A host the function routes direct, as NO_PROXY does, dials direct with the
// guard: a LAN address the transport's policy allows is reached without the
// proxy, and one the default policy refuses stays refused.
func TestWithProxy_nilDialsDirectWithTheGuard(t *testing.T) {
	t.Parallel()
	origin := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "origin:"+r.Host)
	}))
	origin.Config.ErrorLog = log.New(io.Discard, "", 0)
	origin.Start()
	t.Cleanup(origin.Close)
	originPort := origin.Listener.Addr().(*net.TCPAddr).AddrPort().Port()
	lan := netip.MustParsePrefix("127.0.0.0/8")
	allowLAN := func(a netip.Addr) bool { return lan.Contains(a) || IsPublicAddr(a) }
	nas := net.JoinHostPort("nas.lan", strconv.Itoa(int(originPort)))
	resolver := nameResolver{"nas.lan": {netip.MustParseAddr("127.0.0.1")}, "example.com": {publicV4}}

	t.Run("LAN allowed", func(t *testing.T) {
		t.Parallel()
		p := newConnectProxy(t, false, func(p *connectProxy) { p.origin = origin.Listener.Addr().String() })
		f := &perScheme{viaHTTP: p.url("http"), viaHTTPS: p.url("http")}
		noProxy := func(r *http.Request) (*url.URL, error) {
			if r.URL.Hostname() == "nas.lan" {
				return nil, nil
			}
			return f.fn(r)
		}
		client := proxiedClient(t, nil, WithResolver(resolver), WithAddressPolicy(allowLAN), WithProxy(noProxy),
			WithAllowedPorts(originPort, 443))
		body, err := getBody(t, client, "http://"+nas+"/")
		if err != nil || body != "origin:"+nas {
			t.Fatalf("GET %s = %q, %v; want origin:%s", nas, body, err, nas)
		}
		if n := p.conns.Load(); n != 0 {
			t.Errorf("proxy accepted %d connections for the direct host, want 0", n)
		}
		conn, err := client.Transport.(*http.Transport).DialContext(t.Context(), "tcp", "example.com:443")
		if err != nil {
			t.Fatalf("dial example.com through the proxy: %v", err)
		}
		_ = conn.Close()
		if got := p.requests(); len(got) != 1 || got[0].line != "CONNECT 8.8.8.8:443 HTTP/1.1" {
			t.Errorf("proxy saw %+v, want one CONNECT 8.8.8.8:443 for the proxied host", got)
		}
	})
	t.Run("LAN refused by the default policy", func(t *testing.T) {
		t.Parallel()
		p := newConnectProxy(t, false, nil)
		tr := SafeTransport(WithResolver(resolver), WithProxy(func(*http.Request) (*url.URL, error) { return nil, nil }),
			WithAllowedPorts(originPort))
		conn, err := tr.DialContext(t.Context(), "tcp", nas)
		if err == nil {
			_ = conn.Close()
			t.Fatal("direct dial to a LAN address succeeded under the default policy")
		}
		if e, ok := errors.AsType[*Error](err); !ok || e.Kind != KindNonPublicIP {
			t.Errorf("error = %v, want an *Error of KindNonPublicIP", err)
		}
		if n := p.conns.Load(); n != 0 {
			t.Errorf("proxy accepted %d connections, want 0", n)
		}
	})
}

// SafeTransport copies the dialer it was given: a change to that dialer
// afterwards reaches neither the direct dial nor the proxy dial.
func TestWithDialer_changedAfterConstructionReachesNoDial(t *testing.T) {
	t.Parallel()
	origin := plainOrigin(t)
	originPort := origin.Listener.Addr().(*net.TCPAddr).AddrPort().Port()
	p := newConnectProxy(t, false, func(p *connectProxy) { p.origin = origin.Listener.Addr().String() })
	lan := netip.MustParsePrefix("127.0.0.0/8")
	allowLAN := func(a netip.Addr) bool { return lan.Contains(a) || IsPublicAddr(a) }
	noProxy := func(r *http.Request) (*url.URL, error) {
		if r.URL.Hostname() == "nas.lan" {
			return nil, nil
		}
		return p.url("http"), nil
	}
	d := &net.Dialer{Timeout: 5 * time.Second}
	tr := SafeTransport(WithDialer(d), WithAddressPolicy(allowLAN), WithProxy(noProxy), WithAllowedPorts(originPort, 443),
		WithResolver(nameResolver{"nas.lan": {netip.MustParseAddr("127.0.0.1")}, "example.com": {publicV4}}))
	d.LocalAddr = &net.UnixAddr{Name: "changed", Net: "unix"}
	for name, addr := range map[string]string{
		"direct":            net.JoinHostPort("nas.lan", strconv.Itoa(int(originPort))),
		"through the proxy": "example.com:443",
	} {
		t.Run(name, func(t *testing.T) {
			conn, err := tr.DialContext(t.Context(), "tcp", addr)
			if err != nil {
				t.Fatalf("dial %s after the dialer changed: %v", addr, err)
			}
			_ = conn.Close()
		})
	}
	if got := p.requests(); len(got) != 1 || got[0].line != "CONNECT 8.8.8.8:443 HTTP/1.1" {
		t.Errorf("proxy saw %+v, want one CONNECT 8.8.8.8:443", got)
	}
}

// A listed host is named in the tunnel and never resolved client-side, over
// HTTP CONNECT and over SOCKS5 with ATYP domain; the entry matches ignoring
// case and a trailing dot.
func TestWithFixedHosts_tunnelsByName(t *testing.T) {
	t.Parallel()
	t.Run("http CONNECT", func(t *testing.T) {
		t.Parallel()
		origin, pool, _ := tlsOrigin(t)
		p := newConnectProxy(t, false, func(p *connectProxy) { p.origin = origin.Listener.Addr().String() })
		resolver := &tallyResolver{}
		client := proxiedClient(t, pool, WithResolver(resolver), WithProxy(proxyAt(p.url("http"))),
			WithFixedHosts("api.example.org", "Example.COM."))
		body, err := getBody(t, client, "https://example.com/")
		if err != nil || body != "origin:example.com" {
			t.Fatalf("GET = %q, %v; want origin:example.com", body, err)
		}
		if got := p.requests(); len(got) != 1 || got[0].line != "CONNECT example.com:443 HTTP/1.1" || got[0].host != "example.com:443" {
			t.Errorf("proxy saw %+v, want one CONNECT example.com:443", got)
		}
		if n := resolver.calls.Load(); n != 0 {
			t.Errorf("resolver asked %d times, want 0 for a listed host", n)
		}
	})
	t.Run("socks5 ATYP domain", func(t *testing.T) {
		t.Parallel()
		origin, pool, _ := tlsOrigin(t)
		s := newSOCKSProxy(t, func(s *socksProxy) { s.origin = origin.Listener.Addr().String() })
		resolver := &tallyResolver{}
		client := proxiedClient(t, pool, WithResolver(resolver), WithProxy(proxyAt(s.url(false))), WithFixedHosts("example.com"))
		body, err := getBody(t, client, "https://example.com/")
		if err != nil || body != "origin:example.com" {
			t.Fatalf("GET = %q, %v; want origin:example.com", body, err)
		}
		want := socksRequest{methods: "00", atyp: socksATypDomain, host: "example.com", port: 443}
		if got := s.requests(); len(got) != 1 || got[0] != want {
			t.Errorf("socks5 proxy saw %+v, want exactly %+v", got, want)
		}
		if n := resolver.calls.Load(); n != 0 {
			t.Errorf("resolver asked %d times, want 0 for a listed host", n)
		}
	})
}

// A redirect from a listed host to an unlisted one takes the checked-IP
// tunnel, for an exact entry and for a suffix entry, so an unlisted host that
// resolves to a private address is refused before the proxy sees it.
func TestWithFixedHosts_redirectOffTheListIsChecked(t *testing.T) {
	t.Parallel()
	for list, entry := range map[string]struct{ fixed, from string }{
		"exact":  {fixed: "example.com", from: "example.com"},
		"suffix": {fixed: ".example.com", from: "api.example.com"},
	} {
		cases := map[string]struct {
			ip        netip.Addr
			wantCalls []string
		}{
			"public":  {ip: publicV4, wantCalls: []string{"CONNECT " + entry.from + ":80 HTTP/1.1", "CONNECT 8.8.8.8:80 HTTP/1.1"}},
			"private": {ip: netip.MustParseAddr("10.0.0.1"), wantCalls: []string{"CONNECT " + entry.from + ":80 HTTP/1.1"}},
		}
		for name, tc := range cases {
			t.Run(list+"/"+name, func(t *testing.T) {
				t.Parallel()
				origin := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Host == entry.from {
						http.Redirect(w, r, "http://other.example.org/", http.StatusFound)
						return
					}
					_, _ = io.WriteString(w, "origin:"+r.Host)
				}))
				origin.Config.ErrorLog = log.New(io.Discard, "", 0)
				origin.Start()
				t.Cleanup(origin.Close)
				p := newConnectProxy(t, false, func(p *connectProxy) { p.origin = origin.Listener.Addr().String() })
				client := proxiedClient(t, nil, WithResolver(nameResolver{"other.example.org": {tc.ip}}),
					WithProxy(proxyAt(p.url("http"))), WithFixedHosts(entry.fixed), WithAllowedPorts(80))

				body, err := getBody(t, client, "http://"+entry.from+"/")
				if tc.ip == publicV4 && (err != nil || body != "origin:other.example.org") {
					t.Errorf("GET = %q, %v; want origin:other.example.org after the redirect", body, err)
				}
				if tc.ip != publicV4 {
					if e, ok := errors.AsType[*Error](err); !ok || e.Kind != KindNonPublicIP {
						t.Errorf("GET error = %v, want an *Error of KindNonPublicIP for the redirect", err)
					}
				}
				var lines []string
				for _, r := range p.requests() {
					lines = append(lines, r.line)
				}
				if !slices.Equal(lines, tc.wantCalls) {
					t.Errorf("proxy saw %q, want %q", lines, tc.wantCalls)
				}
			})
		}
	}
}

// A leading-dot entry admits a host with at least one label before the
// suffix, named in the tunnel as requested and never resolved client-side;
// case and one trailing dot are ignored on both sides.
func TestWithFixedHosts_suffixEntryTunnelsASubdomainByName(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ entry, host, want string }{
		"one label":           {entry: ".notify.windows.com", host: "wns2-db5p.notify.windows.com", want: "wns2-db5p.notify.windows.com"},
		"two labels":          {entry: ".notify.windows.com", host: "a.wns2.notify.windows.com", want: "a.wns2.notify.windows.com"},
		"case and root label": {entry: ".Notify.Windows.COM.", host: "WNS2-db5p.notify.windows.com.", want: "wns2-db5p.notify.windows.com"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			origin := plainOrigin(t)
			p := newConnectProxy(t, false, func(p *connectProxy) { p.origin = origin.Listener.Addr().String() })
			resolver := &tallyResolver{}
			client := proxiedClient(t, nil, WithResolver(resolver), WithProxy(proxyAt(p.url("http"))),
				WithFixedHosts("example.com", tc.entry), WithAllowedPorts(80))
			body, err := getBody(t, client, "http://"+tc.host+"/")
			if err != nil || body != "origin:"+tc.host {
				t.Fatalf("GET = %q, %v; want origin:%s", body, err, tc.host)
			}
			if got := p.requests(); len(got) != 1 || got[0].line != "CONNECT "+tc.want+":80 HTTP/1.1" {
				t.Errorf("proxy saw %+v, want one CONNECT %s:80", got, tc.want)
			}
			if n := resolver.calls.Load(); n != 0 {
				t.Errorf("resolver asked %d times, want 0 for a host under a listed suffix", n)
			}
		})
	}
}

// A suffix entry never admits the bare name, a look-alike sharing its tail,
// or a host under it that is not a valid name: each takes the checked-IP
// tunnel, or is refused before the proxy.
func TestWithFixedHosts_suffixEntryLeavesOtherHostsChecked(t *testing.T) {
	t.Parallel()
	resolver := nameResolver{"notify.windows.com": {publicV4}, "evilnotify.windows.com": {publicV4}}
	for name, host := range map[string]string{
		"bare name":  "notify.windows.com",
		"look-alike": "evilnotify.windows.com",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			origin := plainOrigin(t)
			p := newConnectProxy(t, false, func(p *connectProxy) { p.origin = origin.Listener.Addr().String() })
			tr := SafeTransport(WithResolver(resolver), WithProxy(proxyAt(p.url("http"))), WithFixedHosts(".notify.windows.com"))
			conn, err := tr.DialContext(t.Context(), "tcp", host+":443")
			if err != nil {
				t.Fatalf("dial %s: %v", host, err)
			}
			_ = conn.Close()
			if got := p.requests(); len(got) != 1 || got[0].line != "CONNECT 8.8.8.8:443 HTTP/1.1" {
				t.Errorf("proxy saw %+v, want one CONNECT 8.8.8.8:443", got)
			}
		})
	}
	for name, host := range map[string]string{
		"interior space": "a b.notify.windows.com",
		"empty label":    ".notify.windows.com",
		"non-ASCII":      "bücher.notify.windows.com",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newConnectProxy(t, false, nil)
			tr := SafeTransport(WithResolver(resolver), WithProxy(proxyAt(p.url("http"))), WithFixedHosts(".notify.windows.com"))
			conn, err := tr.DialContext(t.Context(), "tcp", host+":443")
			if err == nil {
				_ = conn.Close()
				t.Fatalf("dial %q succeeded, want a refusal", host)
			}
			if n := p.conns.Load(); n != 0 {
				t.Errorf("proxy accepted %d connections, want 0", n)
			}
		})
	}
}

// An entry the target check would refuse fails every proxied dial with
// fixed_host_invalid before the proxy is reached.
func TestWithFixedHosts_refusesAnInvalidEntry(t *testing.T) {
	t.Parallel()
	for name, entry := range map[string]string{
		"single label":   "localhost",
		"non-ASCII":      "bücher.example",
		"IP literal":     "10.0.0.1",
		"empty":          "",
		"over 253 bytes": strings.Repeat("a.", 126) + "ab",
		"dot alone":      ".",
		"two dots":       "..",
		"double dot":     "..notify.windows.com",
		"inner empty":    ".notify..windows.com",
		"suffix a TLD":   ".com",
		"suffix an IP":   ".10.0.0.1",
		"dotted space":   ".notify windows.com",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			origin, _, _ := tlsOrigin(t)
			p := newConnectProxy(t, false, func(p *connectProxy) { p.origin = origin.Listener.Addr().String() })
			tr := SafeTransport(WithResolver(nameResolver{"example.com": {publicV4}}), WithProxy(proxyAt(p.url("http"))),
				WithFixedHosts("example.com", entry))
			conn, err := tr.DialContext(t.Context(), "tcp", "example.com:443")
			if err == nil {
				_ = conn.Close()
				t.Fatal("dial succeeded, want a refusal")
			}
			want := "ssrf proxy " + p.srv.Listener.Addr().String() + ": fixed_host_invalid"
			if pe, ok := errors.AsType[*ProxyError](err); !ok || pe.Reason != ProxyFixedHostInvalid || pe.Error() != want {
				t.Errorf("error = %v, want %s", err, want)
			}
			if n := p.conns.Load(); n != 0 {
				t.Errorf("proxy accepted %d connections, want 0", n)
			}
		})
	}
}
