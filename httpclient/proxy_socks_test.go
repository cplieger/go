package httpclient_test

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/httpclient/v2"
)

// socks5Server is a minimal RFC 1928 proxy that takes CONNECT alone, checks
// an RFC 1929 login when user is set, records each requested target and
// tunnels every one to origin, so it alone can deliver a request for
// proxyTarget. With refuse set it answers CONNECT with "host unreachable".
type socks5Server struct {
	ln         net.Listener
	origin     string
	user, pass string
	refuse     bool
	mu         sync.Mutex
	targets    []string
	conns      []net.Conn
}

func newSOCKS5Server(t *testing.T, origin, user, pass string, refuse bool) *socks5Server {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &socks5Server{ln: ln, origin: origin, user: user, pass: pass, refuse: refuse}
	var wg sync.WaitGroup
	// A kept-alive tunnel blocks serve until its connection closes.
	t.Cleanup(func() {
		ln.Close()
		s.mu.Lock()
		for _, c := range s.conns {
			c.Close()
		}
		s.mu.Unlock()
		wg.Wait()
	})
	wg.Go(func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.conns = append(s.conns, c)
			s.mu.Unlock()
			wg.Go(func() { s.serve(c, &wg) })
		}
	})
	return s
}

func (s *socks5Server) addr() string { return s.ln.Addr().String() }

func (s *socks5Server) received() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.targets...)
}

func (s *socks5Server) serve(c net.Conn, wg *sync.WaitGroup) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if !s.negotiate(c) {
		return
	}
	target, ok := readConnect(c)
	if !ok {
		return
	}
	s.mu.Lock()
	s.targets = append(s.targets, target)
	s.mu.Unlock()
	if s.refuse {
		_, _ = c.Write([]byte{5, 4, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	up, err := net.Dial("tcp", s.origin)
	if err != nil {
		_, _ = c.Write([]byte{5, 1, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	defer up.Close()
	if _, err := c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		return
	}
	wg.Go(func() { _, _ = io.Copy(up, c); up.Close() })
	_, _ = io.Copy(c, up)
}

// negotiate picks no-auth, or username and password when s.user is set, and
// checks the login.
func (s *socks5Server) negotiate(c net.Conn) bool {
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(c, hdr); err != nil || hdr[0] != 5 {
		return false
	}
	methods := make([]byte, hdr[1])
	if _, err := io.ReadFull(c, methods); err != nil {
		return false
	}
	want := byte(0)
	if s.user != "" {
		want = 2
	}
	if !strings.ContainsRune(string(methods), rune(want)) {
		_, _ = c.Write([]byte{5, 0xff})
		return false
	}
	if _, err := c.Write([]byte{5, want}); err != nil || want == 0 {
		return err == nil
	}
	user, pass, ok := readLogin(c)
	status := byte(0)
	if !ok || user != s.user || pass != s.pass {
		status = 1
	}
	_, err := c.Write([]byte{1, status})
	return err == nil && status == 0
}

func readLogin(c net.Conn) (user, pass string, ok bool) {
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
	if _, err := io.ReadFull(c, ver); err != nil || ver[0] != 1 {
		return "", "", false
	}
	user, ok = field()
	if !ok {
		return "", "", false
	}
	pass, ok = field()
	return user, pass, ok
}

// readConnect reads a CONNECT request and returns its target as host:port.
func readConnect(c net.Conn) (string, bool) {
	hdr := make([]byte, 4)
	if _, err := io.ReadFull(c, hdr); err != nil || hdr[0] != 5 || hdr[1] != 1 {
		return "", false
	}
	var host string
	switch hdr[3] {
	case 1, 4:
		ip := make([]byte, net.IPv4len)
		if hdr[3] == 4 {
			ip = make([]byte, net.IPv6len)
		}
		if _, err := io.ReadFull(c, ip); err != nil {
			return "", false
		}
		host = net.IP(ip).String()
	case 3:
		n := make([]byte, 1)
		if _, err := io.ReadFull(c, n); err != nil {
			return "", false
		}
		name := make([]byte, n[0])
		if _, err := io.ReadFull(c, name); err != nil {
			return "", false
		}
		host = string(name)
	default:
		return "", false
	}
	port := make([]byte, 2)
	if _, err := io.ReadFull(c, port); err != nil {
		return "", false
	}
	return net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(port)))), true
}

func TestProxyFunc_SOCKS5_request_reaches_the_origin(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "origin:"+r.Host+r.URL.Path)
	}))
	t.Cleanup(origin.Close)
	const user, pass = "Zx9Q", "Wq7Kp3Vm"
	for _, scheme := range []string{"socks5", "socks5h"} {
		for _, login := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s_login_%t", scheme, login), func(t *testing.T) {
				srvUser, srvPass, userinfo := "", "", ""
				if login {
					srvUser, srvPass, userinfo = user, pass, user+":"+pass+"@"
				}
				srv := newSOCKS5Server(t, origin.Listener.Addr().String(), srvUser, srvPass, false)
				proxy := scheme + "://" + userinfo + srv.addr()
				fn, err := httpclient.ProxyFunc(proxy, proxy, "")
				if err != nil {
					t.Fatal(err)
				}
				body, err := httpclient.GetBytes(t.Context(), httpclient.New(5*time.Second, httpclient.WithProxy(fn)),
					"http://"+proxyTarget+"/x", httpclient.WithMaxAttempts(1), httpclient.WithLogger(discardLogger()))
				if err != nil {
					t.Fatalf("GET through %s proxy: %v", scheme, err)
				}
				if got, want := string(body), "origin:"+proxyTarget+"/x"; got != want {
					t.Errorf("body = %q, want %q", got, want)
				}
				if got, want := srv.received(), []string{proxyTarget + ":80"}; len(got) != 1 || got[0] != want[0] {
					t.Errorf("SOCKS5 targets = %v, want %v", got, want)
				}
			})
		}
	}
}

func TestProxyFunc_SOCKS5_failure_renders_no_login_or_target(t *testing.T) {
	const user, pass = "Zx9Q", "Wq7Kp3Vm"
	cases := map[string]func(t *testing.T) string{
		"login_refused": func(t *testing.T) string {
			return newSOCKS5Server(t, closedPort(t), user, "other", false).addr()
		},
		"connect_refused": func(t *testing.T) string {
			return newSOCKS5Server(t, closedPort(t), user, pass, true).addr()
		},
		"proxy_unreachable": closedPort,
	}
	for name, proxyAddr := range cases {
		t.Run(name, func(t *testing.T) {
			proxy := "socks5h://" + user + ":" + pass + "@" + proxyAddr(t)
			fn, err := httpclient.ProxyFunc(proxy, proxy, "")
			if err != nil {
				t.Fatal(err)
			}
			client := httpclient.New(5*time.Second, httpclient.WithProxy(fn))
			for _, target := range []string{"http://" + proxyTarget + "/", "https://" + proxyTarget + "/"} {
				err := get(t, client, target)
				if safe := httpclient.LogSafeError(err).Error(); strings.Contains(safe, proxyTarget) {
					t.Errorf("LogSafeError renders %q, which names the target", safe)
				}
				for _, e := range []error{err, httpclient.LogSafeError(err)} {
					for _, rendered := range []string{e.Error(), fmt.Sprintf("%+v", e), fmt.Sprintf("%#v", e)} {
						if strings.Contains(rendered, pass) {
							t.Errorf("error rendering %q carries the proxy password", rendered)
						}
					}
				}
			}
		})
	}
}
