package httpclient_test

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/outbound/httpclient"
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
						for _, secret := range []string{user, pass} {
							if strings.Contains(rendered, secret) {
								t.Errorf("error rendering %q carries the proxy login", rendered)
							}
						}
					}
				}
			}
		})
	}
}

// socksScriptProxy is a SOCKS5 proxy that picks method, answers the login
// with login when method is username/password, and answers CONNECT with
// reply.
func socksScriptProxy(t *testing.T, method byte, login []byte, reply byte) string {
	t.Helper()
	return rawProxy(t, func(c net.Conn) {
		hdr := make([]byte, 2)
		if _, err := io.ReadFull(c, hdr); err != nil {
			return
		}
		if _, err := io.ReadFull(c, make([]byte, hdr[1])); err != nil {
			return
		}
		if _, err := c.Write([]byte{5, method}); err != nil || method == 0xff {
			return
		}
		if method == 2 {
			if _, _, ok := readLogin(c); !ok {
				return
			}
			if _, err := c.Write(login); err != nil {
				return
			}
		}
		if _, ok := readConnect(c); !ok {
			return
		}
		_, _ = c.Write([]byte{5, reply, 0, 1, 0, 0, 0, 0, 0, 0})
	})
}

// socksHangUpProxy is a SOCKS5 proxy that reads the whole greeting and closes
// the connection: with an RST when reset is set, else with a FIN. Unread
// bytes would turn the FIN into an RST.
func socksHangUpProxy(t *testing.T, reset bool) string {
	t.Helper()
	return rawProxy(t, func(c net.Conn) {
		hdr := make([]byte, 2)
		if _, err := io.ReadFull(c, hdr); err != nil {
			return
		}
		if _, err := io.ReadFull(c, make([]byte, hdr[1])); err != nil {
			return
		}
		if reset {
			_ = c.(*net.TCPConn).SetLinger(0)
		}
	})
}

// socksRefusal is a SOCKS5 proxy that takes the connection and then fails
// the handshake, and the reason and IsTransient verdict every door must
// report for it.
type socksRefusal struct {
	proxy     *url.URL
	reason    string
	markers   []string
	transient bool
	known     bool
}

func socksRefusals(t *testing.T) map[string]func(t *testing.T) socksRefusal {
	t.Helper()
	at := func(user *url.Userinfo, addr, reason string, transient, known bool) socksRefusal {
		return socksRefusal{
			proxy:  &url.URL{Scheme: "socks5h", User: user, Host: addr},
			reason: reason, transient: transient, known: known, markers: markersFor(addr),
		}
	}
	login := url.UserPassword(connectUser, connectPass)
	auth := func(method byte, reply []byte, user *url.Userinfo) func(t *testing.T) socksRefusal {
		return func(t *testing.T) socksRefusal {
			t.Helper()
			return at(user, socksScriptProxy(t, method, reply, 0), "proxy_auth_required", false, true)
		}
	}
	cases := map[string]func(t *testing.T) socksRefusal{
		"login_refused":        auth(2, []byte{1, 1}, login),
		"login_bad_version":    auth(2, []byte{5, 0}, login),
		"login_empty_user":     auth(2, []byte{1, 0}, url.UserPassword("", connectPass)),
		"no_acceptable_method": auth(0xff, nil, login),
		"reply_09_unassigned": func(t *testing.T) socksRefusal {
			t.Helper()
			return at(login, socksScriptProxy(t, 0, nil, 9), "proxy_refused", false, false)
		},
		"reset_mid_handshake": func(t *testing.T) socksRefusal {
			t.Helper()
			return at(login, socksHangUpProxy(t, true), "proxy_dial_failed", true, false)
		},
	}
	for _, r := range loadProxyTable(t).SOCKSReplies {
		cases[fmt.Sprintf("reply_%02d", r.Reply)] = func(t *testing.T) socksRefusal {
			t.Helper()
			return at(login, socksScriptProxy(t, 0, nil, byte(r.Reply)), r.Reason, r.Transient, true)
		}
	}
	return cases
}

// A SOCKS5 proxy that takes the connection and then refuses the login or the
// CONNECT fails every door with a *ProxyConnectError, read from net/http's
// own refusal: its reason and IsTransient verdict follow the refusal, the
// "socks connect" *net.OpError stays reachable, and no login or proxy address
// renders.
func TestProxyConnectError_SOCKS5_refusal_through_every_door(t *testing.T) {
	for name, mk := range socksRefusals(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for doorName, d := range doors(t) {
				t.Run(doorName, func(t *testing.T) {
					rc := mk(t)
					err := d.run(t, proxyCase{proxy: rc.proxy}, "http://"+proxyTarget+"/")
					checkSOCKSRefusal(t, err, rc, d.typed)
				})
			}
		})
	}
}

// A SOCKS5 proxy that never answers the greeting fails the handshake on the
// connection's deadline, which reads proxy_dial_failed and a transient
// timeout. The deadline is the connection's own: a request deadline would
// race net/http's context error.
func TestProxyConnectError_SOCKS5_handshake_deadline(t *testing.T) {
	addr := stalledTLSProxy(t)
	rc := socksRefusal{
		proxy:  &url.URL{Scheme: "socks5h", User: url.UserPassword(connectUser, connectPass), Host: addr},
		reason: "proxy_dial_failed", transient: true, markers: markersFor(addr),
	}
	client := proxyCase{proxy: rc.proxy}.newClient(t)
	client.Timeout = 0
	tr := client.Transport.(*http.Transport)
	dial := tr.DialContext
	tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		c, err := dial(ctx, network, address)
		if err == nil {
			_ = c.SetDeadline(time.Now().Add(200 * time.Millisecond))
		}
		return c, err
	}
	target := "http://" + proxyTarget + "/"
	t.Run("New client.Do", func(t *testing.T) {
		err := get(t, client, target)
		checkSOCKSRefusal(t, err, rc, false)
		if got := httpclient.CauseOf(err); got != httpclient.CauseTimeout {
			t.Errorf("CauseOf = %s, want timeout", got)
		}
	})
	t.Run("Do", func(t *testing.T) {
		_, err := doRawGet(t, client, target, httpclient.WithMaxAttempts(1))
		checkSOCKSRefusal(t, err, rc, true)
		if got := httpclient.CauseOf(err); got != httpclient.CauseTimeout {
			t.Errorf("CauseOf = %s, want timeout", got)
		}
	})
}

func checkSOCKSRefusal(t *testing.T, err error, rc socksRefusal, typed bool) {
	t.Helper()
	if err == nil {
		t.Fatal("request succeeded, want a SOCKS5 refusal")
	}
	safe := httpclient.LogSafeError(err)
	for label, e := range map[string]error{"error": err, "LogSafeError": safe} {
		if got := httpclient.IsTransient(e); got != rc.transient {
			t.Errorf("IsTransient(%s) = %v, want %v", label, got, rc.transient)
		}
		if op, ok := errors.AsType[*net.OpError](e); !ok || op.Op != "socks connect" {
			t.Errorf("errors.AsType[*net.OpError](%s) = %v; want the socks connect OpError", label, ok)
		}
	}
	if _, ok := errors.AsType[*httpclient.ProxyConnectError](err); typed && !ok {
		t.Errorf("error %q holds no *ProxyConnectError", safe)
	}
	if got := httpclient.SOCKSTextKnown(err); got != rc.known {
		t.Errorf("SOCKSTextKnown = %v, want %v", got, rc.known)
	}
	assertRendersNone(t, "LogSafeError", safe, rc.markers)
	pce, ok := httpclient.ProxyConnectErrorOf(err)
	if !ok {
		t.Fatalf("ProxyConnectErrorOf(%q) = false, want reason %s", safe, rc.reason)
	}
	if got := pce.ProxyConnectReason().String(); got != rc.reason {
		t.Errorf("ProxyConnectReason() = %q, want %q", got, rc.reason)
	}
	assertRendersNone(t, "ProxyConnectErrorOf's value", pce, rc.markers)
}
