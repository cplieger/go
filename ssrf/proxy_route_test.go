package ssrf

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
)

// perScheme is a WithProxy function answering a fresh copy of viaHTTP or
// viaHTTPS by the request's scheme, as an environment-driven function parses
// its URL anew, and recording every URL it was asked about.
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

// A dial never learns its request's scheme, so the function is asked about
// both: one answer for both is used on any port, and differing answers pick
// by port 80 or 443 and are refused on any other port.
func TestWithProxy_asksPerSchemeAndPicksByPort(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		port           uint16
		httpOff        bool
		sameForBoth    bool
		wantHTTPProxy  bool
		wantHTTPSProxy bool
		wantAmbiguous  bool
	}{
		"equal answers on 8989":     {port: 8989, sameForBoth: true, wantHTTPProxy: true},
		"differing answers on 80":   {port: 80, wantHTTPProxy: true},
		"differing answers on 443":  {port: 443, wantHTTPSProxy: true},
		"differing answers on 8443": {port: 8443, wantAmbiguous: true},
		"one direct on 8443":        {port: 8443, httpOff: true, wantAmbiguous: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			origin, _, _ := tlsOrigin(t)
			splice := func(p *connectProxy) { p.origin = origin.Listener.Addr().String() }
			forHTTP, forHTTPS := newConnectProxy(t, false, splice), newConnectProxy(t, false, splice)
			f := &perScheme{viaHTTP: forHTTP.url("http"), viaHTTPS: forHTTPS.url("http")}
			if tc.sameForBoth {
				f.viaHTTPS = forHTTP.url("http")
			}
			if tc.httpOff {
				f.viaHTTP = nil
			}
			tr := SafeTransport(WithResolver(nameResolver{"example.com": {publicV4}}), WithProxy(f.fn),
				WithAllowedPorts(80, 443, 8443, 8989))
			port := strconv.Itoa(int(tc.port))
			conn, err := tr.DialContext(t.Context(), "tcp", net.JoinHostPort("example.com", port))
			if tc.wantAmbiguous {
				pe, ok := errors.AsType[*ProxyError](err)
				if !ok || pe.Reason != ProxySchemeAmbiguous || pe.Error() != "ssrf proxy: proxy_scheme_ambiguous" {
					t.Errorf("error = %v, want ssrf proxy: proxy_scheme_ambiguous", err)
				}
			} else if err != nil {
				t.Fatalf("dial: %v", err)
			}
			if conn != nil {
				_ = conn.Close()
			}
			wantAsked := []string{"http://example.com:" + port + "/", "https://example.com:" + port + "/"}
			if !slices.Equal(f.asked, wantAsked) {
				t.Errorf("function asked about %q, want %q", f.asked, wantAsked)
			}
			connect := "CONNECT 8.8.8.8:" + port + " HTTP/1.1"
			for proxyName, p := range map[string]struct {
				proxy *connectProxy
				want  bool
			}{"http's proxy": {forHTTP, tc.wantHTTPProxy}, "https's proxy": {forHTTPS, tc.wantHTTPSProxy}} {
				got := p.proxy.requests()
				if p.want && (len(got) != 1 || got[0].line != connect) {
					t.Errorf("%s saw %+v, want one %s", proxyName, got, connect)
				}
				if !p.want && p.proxy.conns.Load() != 0 {
					t.Errorf("%s accepted %d connections, want 0", proxyName, p.proxy.conns.Load())
				}
			}
		})
	}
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

// countingResolver answers not-found and counts its lookups.
type countingResolver struct{ calls atomic.Int32 }

func (r *countingResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	r.calls.Add(1)
	return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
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
		resolver := &countingResolver{}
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
		resolver := &countingResolver{}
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
// tunnel, so an unlisted host that resolves to a private address is refused
// before the proxy sees it.
func TestWithFixedHosts_redirectOffTheListIsChecked(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		ip        netip.Addr
		wantCalls []string
	}{
		"public":  {ip: publicV4, wantCalls: []string{"CONNECT example.com:80 HTTP/1.1", "CONNECT 8.8.8.8:80 HTTP/1.1"}},
		"private": {ip: netip.MustParseAddr("10.0.0.1"), wantCalls: []string{"CONNECT example.com:80 HTTP/1.1"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			origin := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Host == "example.com" {
					http.Redirect(w, r, "http://other.example.com/", http.StatusFound)
					return
				}
				_, _ = io.WriteString(w, "origin:"+r.Host)
			}))
			origin.Config.ErrorLog = log.New(io.Discard, "", 0)
			origin.Start()
			t.Cleanup(origin.Close)
			p := newConnectProxy(t, false, func(p *connectProxy) { p.origin = origin.Listener.Addr().String() })
			client := proxiedClient(t, nil, WithResolver(nameResolver{"other.example.com": {tc.ip}}),
				WithProxy(proxyAt(p.url("http"))), WithFixedHosts("example.com"), WithAllowedPorts(80))

			body, err := getBody(t, client, "http://example.com/")
			if tc.ip == publicV4 && (err != nil || body != "origin:other.example.com") {
				t.Errorf("GET = %q, %v; want origin:other.example.com after the redirect", body, err)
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

// An entry the target check would refuse fails every proxied dial with
// fixed_host_invalid before the proxy is reached.
func TestWithFixedHosts_refusesAnInvalidEntry(t *testing.T) {
	t.Parallel()
	for name, entry := range map[string]string{
		"single label": "localhost",
		"non-ASCII":    "bücher.example",
		"IP literal":   "10.0.0.1",
		"empty":        "",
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
