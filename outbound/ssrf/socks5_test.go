package ssrf

import (
	"bytes"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
)

// socksRequest is what a test SOCKS5 server saw of one handshake. methods is
// the greeting's method bytes in hex.
type socksRequest struct {
	methods, user, pass, host string
	port                      uint16
	atyp                      byte
}

// String renders the username and password by their lengths, so a failed
// comparison never prints the test credentials.
func (r socksRequest) String() string {
	return fmt.Sprintf("{methods:%s user:%d bytes pass:%d bytes atyp:%d host:%s port:%d}",
		r.methods, len(r.user), len(r.pass), r.atyp, r.host, r.port)
}

// socksProxy is a SOCKS5 server on loopback. With user set it requires those
// credentials. It answers a CONNECT with rep and the reply's ATYP, BND.ADDR
// and BND.PORT bytes in bind, then on success splices the tunnel to origin
// whatever address was named. answer, when set, replaces the whole exchange.
type socksProxy struct {
	ln         net.Listener
	answer     func(net.Conn)
	origin     string
	user, pass string
	bind       []byte
	seen       []socksRequest
	mu         sync.Mutex
	conns      atomic.Int32
	rep        byte
}

func newSOCKSProxy(t *testing.T, configure func(*socksProxy)) *socksProxy {
	t.Helper()
	s := &socksProxy{bind: []byte{socksATypIPv4, 0, 0, 0, 0, 0, 0}}
	if configure != nil {
		configure(s)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Setup: listen: %v", err)
	}
	s.ln = ln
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
			s.conns.Add(1)
			wg.Go(func() {
				defer c.Close()
				if s.answer != nil {
					s.answer(c)
					return
				}
				s.serve(c)
			})
		}
	})
	return s
}

func (s *socksProxy) serve(c net.Conn) {
	var r socksRequest
	recorded := false
	record := func() {
		if !recorded {
			recorded = true
			s.mu.Lock()
			s.seen = append(s.seen, r)
			s.mu.Unlock()
		}
	}
	defer record()
	head := make([]byte, 2)
	if _, err := io.ReadFull(c, head); err != nil {
		return
	}
	methods := make([]byte, head[1])
	if _, err := io.ReadFull(c, methods); err != nil {
		return
	}
	r.methods = hex.EncodeToString(methods)
	choice := byte(socksNoAuth)
	if s.user != "" {
		choice = socksUserPass
	}
	if !bytes.Contains(methods, []byte{choice}) {
		choice = socksNoMethod
	}
	if choice == socksNoMethod {
		record()
	}
	if _, err := c.Write([]byte{socksVersion, choice}); err != nil || choice == socksNoMethod {
		_, _ = io.Copy(io.Discard, c)
		return
	}
	if choice == socksUserPass {
		status, ok := s.authenticate(c, &r)
		if status != 0 {
			record()
		}
		if _, err := c.Write([]byte{socksUserPassVer, status}); err != nil || !ok || status != 0 {
			_, _ = io.Copy(io.Discard, c)
			return
		}
	}
	if !readSOCKSConnect(c, &r) {
		return
	}
	record()
	reply := append([]byte{socksVersion, s.rep, 0}, s.bind...)
	if _, err := c.Write(reply); err != nil || s.rep != 0 {
		_, _ = io.Copy(io.Discard, c)
		return
	}
	up, err := net.Dial("tcp", s.origin)
	if err != nil {
		return
	}
	defer up.Close()
	go func() {
		_, _ = io.Copy(up, c)
		_ = up.Close()
	}()
	_, _ = io.Copy(c, up)
}

// authenticate reads an RFC 1929 request into r and returns the STATUS to
// answer, 0 when the credentials match, and whether the request was whole.
func (s *socksProxy) authenticate(c net.Conn, r *socksRequest) (byte, bool) {
	field := func() (string, bool) {
		n := make([]byte, 1)
		if _, err := io.ReadFull(c, n); err != nil {
			return "", false
		}
		b := make([]byte, n[0])
		_, err := io.ReadFull(c, b)
		return string(b), err == nil
	}
	ver := make([]byte, 1)
	if _, err := io.ReadFull(c, ver); err != nil {
		return 1, false
	}
	var ok bool
	if r.user, ok = field(); !ok {
		return 1, false
	}
	if r.pass, ok = field(); !ok {
		return 1, false
	}
	if r.user == s.user && r.pass == s.pass {
		return 0, true
	}
	return 1, true
}

// readSOCKSConnect reads a CONNECT request's address and port into r.
func readSOCKSConnect(c net.Conn, r *socksRequest) bool {
	head := make([]byte, 4)
	if _, err := io.ReadFull(c, head); err != nil || head[1] != socksConnect {
		return false
	}
	r.atyp = head[3]
	var addr []byte
	switch r.atyp {
	case socksATypIPv4:
		addr = make([]byte, net.IPv4len)
	case socksATypIPv6:
		addr = make([]byte, net.IPv6len)
	case socksATypDomain:
		n := make([]byte, 1)
		if _, err := io.ReadFull(c, n); err != nil {
			return false
		}
		addr = make([]byte, n[0])
	default:
		return false
	}
	port := make([]byte, 2)
	if _, err := io.ReadFull(c, addr); err != nil {
		return false
	}
	if _, err := io.ReadFull(c, port); err != nil {
		return false
	}
	r.port = binary.BigEndian.Uint16(port)
	if ip, ok := netip.AddrFromSlice(addr); ok && r.atyp != socksATypDomain {
		r.host = ip.String()
	} else {
		r.host = string(addr)
	}
	return true
}

func (s *socksProxy) requests() []socksRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]socksRequest(nil), s.seen...)
}

// url is the server's socks5 URL, with the test credentials when withAuth.
func (s *socksProxy) url(withAuth bool) *url.URL {
	u := &url.URL{Scheme: "socks5", Host: s.ln.Addr().String()}
	if withAuth {
		u.User = url.UserPassword(proxyUser, proxyPassword)
	}
	return u
}

// The SOCKS5 CONNECT carries the checked IP with the ATYP of its family, and
// the reply is read to its end whatever BND.ADDR type it has, so the origin's
// TLS starts on the first byte after it.
func TestWithProxy_socks5TunnelsToTheCheckedAddress(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		bind []byte
		ip   netip.Addr
		atyp byte
	}{
		"ipv4": {ip: publicV4, atyp: socksATypIPv4},
		"ipv6": {ip: publicV6, atyp: socksATypIPv6},
		"reply bound to an IPv6 address": {
			ip: publicV4, atyp: socksATypIPv4,
			bind: append(append([]byte{socksATypIPv6}, publicV6.AsSlice()...), 0x04, 0x38),
		},
		"reply bound to a name": {
			ip: publicV4, atyp: socksATypIPv4,
			bind: append([]byte{socksATypDomain, 9}, "proxy.lan\x04\x38"...),
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			origin, pool, hits := tlsOrigin(t)
			s := newSOCKSProxy(t, func(s *socksProxy) {
				s.origin = origin.Listener.Addr().String()
				if tc.bind != nil {
					s.bind = tc.bind
				}
			})
			client := proxiedClient(t, pool, WithResolver(nameResolver{"example.com": {tc.ip}}), WithProxy(proxyAt(s.url(false))))
			body, err := getBody(t, client, "https://example.com/")
			if err != nil || body != "origin:example.com" || hits.Load() != 1 {
				t.Fatalf("GET through the socks5 proxy = %q, %v after %d hits; want origin:example.com after 1", body, err, hits.Load())
			}
			want := socksRequest{methods: "00", atyp: tc.atyp, host: tc.ip.String(), port: 443}
			if got := s.requests(); len(got) != 1 || got[0] != want {
				t.Errorf("socks5 proxy saw %+v, want exactly %+v", got, want)
			}
		})
	}
}

// Username/password is offered beside no authentication only when the URL
// carries userinfo, and a refused or missing login fails with auth_required.
func TestWithProxy_socks5UsernamePassword(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		serverPass string
		want       socksRequest
		serverAuth bool
		sendAuth   bool
		reason     ProxyReason
	}{
		"accepted": {
			serverAuth: true, sendAuth: true, serverPass: proxyPassword,
			want: socksRequest{methods: "0002", user: proxyUser, pass: proxyPassword, atyp: socksATypIPv4, host: "8.8.8.8", port: 443},
		},
		"wrong password": {
			serverAuth: true, sendAuth: true, serverPass: "other", reason: ProxyAuthRequired,
			want: socksRequest{methods: "0002", user: proxyUser, pass: proxyPassword},
		},
		"required, none sent": {serverAuth: true, reason: ProxyAuthRequired, want: socksRequest{methods: "00"}},
		"offered, not needed": {
			sendAuth: true,
			want:     socksRequest{methods: "0002", atyp: socksATypIPv4, host: "8.8.8.8", port: 443},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			origin, pool, hits := tlsOrigin(t)
			s := newSOCKSProxy(t, func(s *socksProxy) {
				s.origin = origin.Listener.Addr().String()
				if tc.serverAuth {
					s.user, s.pass = proxyUser, tc.serverPass
				}
			})
			client := proxiedClient(t, pool, WithResolver(nameResolver{"example.com": {publicV4}}), WithProxy(proxyAt(s.url(tc.sendAuth))))
			body, err := getBody(t, client, "https://example.com/")
			if tc.reason == 0 && (err != nil || body != "origin:example.com") {
				t.Errorf("GET = %q, %v; want origin:example.com", body, err)
			}
			if tc.reason != 0 {
				if pe, ok := errors.AsType[*ProxyError](err); !ok || pe.Reason != tc.reason || hits.Load() != 0 {
					t.Errorf("GET error = %v after %d origin hits, want a *ProxyError with reason %s and none", err, hits.Load(), tc.reason)
				}
			}
			if got := s.requests(); len(got) != 1 || got[0] != tc.want {
				t.Errorf("socks5 proxy saw %+v, want exactly %+v", got, tc.want)
			}
		})
	}
}

// socks5h has the proxy resolve the target, which the address check never
// sees, so it is refused in any case without a connection to the proxy.
func TestWithProxy_socks5hIsRefused(t *testing.T) {
	t.Parallel()
	for _, scheme := range []string{"socks5h", "SOCKS5H", "socks4", "socks"} {
		t.Run(scheme, func(t *testing.T) {
			t.Parallel()
			s := newSOCKSProxy(t, nil)
			u := s.url(true)
			u.Scheme = scheme
			tr := SafeTransport(WithResolver(nameResolver{"example.com": {publicV4}}), WithProxy(proxyAt(u)))
			conn, err := tr.DialContext(t.Context(), "tcp", "example.com:443")
			if err == nil {
				_ = conn.Close()
				t.Fatal("dial succeeded, want a refusal")
			}
			want := "ssrf proxy " + s.ln.Addr().String() + ": scheme_refused"
			if pe, ok := errors.AsType[*ProxyError](err); !ok || pe.Reason != ProxySchemeRefused || pe.Error() != want {
				t.Errorf("error = %v, want %s", err, want)
			}
			if n := s.conns.Load(); n != 0 {
				t.Errorf("socks5 proxy accepted %d connections, want 0", n)
			}
		})
	}
}

// socksAnswering is a proxyFailure through a test SOCKS5 server set up by
// configure, its URL carrying the test credentials.
func socksAnswering(reason ProxyReason, configure func(*socksProxy)) proxyFailure {
	return proxyFailure{reason: reason, setup: func(t *testing.T, origin string) []TransportOption {
		t.Helper()
		s := newSOCKSProxy(t, func(s *socksProxy) {
			s.origin = origin
			configure(s)
		})
		return []TransportOption{WithProxy(proxyAt(s.url(true)))}
	}}
}

func socksFailures() map[string]proxyFailure {
	return map[string]proxyFailure{
		"socks5 refuses":       socksAnswering(ProxyRefused, func(s *socksProxy) { s.rep = 0x02 }),
		"socks5 unreachable":   socksAnswering(ProxyUnavailable, func(s *socksProxy) { s.rep = 0x04 }),
		"socks5 wrong login":   socksAnswering(ProxyAuthRequired, func(s *socksProxy) { s.user, s.pass = proxyUser, "other" }),
		"socks5 closes":        socksAnswering(ProxyClosed, func(s *socksProxy) { s.answer = func(net.Conn) {} }),
		"socks5 not SOCKS":     socksAnswering(ProxyBadResponse, func(s *socksProxy) { s.answer = rawAnswer("HTTP/1.1 400 Bad Request\r\n\r\n") }),
		"socks5 bad reply":     socksAnswering(ProxyBadResponse, func(s *socksProxy) { s.bind = []byte{0x09, 0, 0, 0, 0, 0, 0} }),
		"socks5 method unsent": socksAnswering(ProxyBadResponse, func(s *socksProxy) { s.answer = rawAnswer("\x05\x01") }),
		"socks5 echoes the login": socksAnswering(ProxyBadResponse, func(s *socksProxy) {
			s.answer = rawAnswer("\x01" + string(rune(len(proxyUser))) + proxyUser + string(rune(len(proxyPassword))) + proxyPassword)
		}),
		"socks5 reply RSV set": socksAnswering(ProxyBadResponse, func(s *socksProxy) {
			s.answer = rawAnswer("\x05\x00\x05\x00\x01\x01\x00\x00\x00\x00\x00\x00")
		}),
	}
}

// The SOCKS5 CONNECT request carries an address with its family's ATYP,
// whatever it renders as, and a name with ATYP domain and its length.
func TestSocks5Request(t *testing.T) {
	t.Parallel()
	cases := []struct {
		target tunnelTarget
		want   []byte
	}{
		{tunnelTarget{ip: netip.MustParseAddr("8.8.8.8")}, []byte{5, 1, 0, 1, 8, 8, 8, 8, 0x01, 0xbb}},
		{tunnelTarget{ip: publicV6}, append(append([]byte{5, 1, 0, 4}, publicV6.AsSlice()...), 0x01, 0xbb)},
		{tunnelTarget{ip: netip.MustParseAddr("::ffff:8.8.8.8")}, append(append([]byte{5, 1, 0, 4}, netip.MustParseAddr("::ffff:8.8.8.8").AsSlice()...), 0x01, 0xbb)},
		{tunnelTarget{name: "example.com"}, append(append([]byte{5, 1, 0, 3, 11}, "example.com"...), 0x01, 0xbb)},
	}
	for _, tc := range cases {
		if got := socks5Request(tc.target, 443); !bytes.Equal(got, tc.want) {
			t.Errorf("socks5Request(%v) = %x, want %x", tc.target, got, tc.want)
		}
	}
}

// A zoned or invalid resolver address never reaches a SOCKS5 proxy, whatever
// the address policy allows, so no target is sent without its zone or as a
// name.
func TestWithProxy_socks5NeverSeesAZonedOrInvalidAddress(t *testing.T) {
	t.Parallel()
	allowAll := func(netip.Addr) bool { return true }
	cases := map[string]netip.Addr{
		"zoned link-local": netip.MustParseAddr("fe80::1%eth0"),
		"zoned global":     netip.MustParseAddr("2606:4700::1111%eth0"),
		"zero":             {},
	}
	for name, ip := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSOCKSProxy(t, nil)
			client := proxiedClient(t, x509.NewCertPool(), WithAddressPolicy(allowAll),
				WithResolver(nameResolver{"example.com": {ip}}), WithProxy(proxyAt(s.url(false))))
			_, err := getBody(t, client, "https://example.com/")
			if serr, ok := errors.AsType[*Error](err); !ok || serr.Kind != KindNonPublicIP {
				t.Errorf("GET with a %s answer = %v, want a KindNonPublicIP refusal", name, err)
			}
			if n := s.conns.Load(); n != 0 {
				t.Errorf("socks5 proxy got %d connections, want 0", n)
			}
		})
	}
}
