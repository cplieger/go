package proxyrule_test

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"

	"github.com/cplieger/go/proxyrule"
)

// An accepted URL leaves with the lowercase scheme net/http matches and no
// other change; a refused one is left as it came.
func TestCheckURL_lowercases_an_accepted_scheme(t *testing.T) {
	cases := []struct {
		name, scheme, host, want string
		reason                   proxyrule.Reason
	}{
		{"upper_https", "HTTPS", "proxy:3128", "https", accept},
		{"mixed_https", "Https", "proxy:3128", "https", accept},
		{"upper_http", "HTTP", "proxy:3128", "http", accept},
		{"upper_socks5h", "SOCKS5H", "proxy:1080", "socks5h", accept},
		{"lower_https", "https", "proxy:3128", "https", accept},
		{"refused_upper_https", "HTTPS", "-proxy:3128", "HTTPS", proxyrule.BadHost},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u := &url.URL{Scheme: tc.scheme, Host: tc.host, User: url.UserPassword("u", "p"), Path: "/"}
			want := *u
			want.Scheme = tc.want
			err := proxyrule.CheckURL(u)
			if tc.reason == accept && err != nil || tc.reason != accept && reasonOf(t, err) != tc.reason {
				t.Fatalf("CheckURL = %v, want reason %v", err, tc.reason)
			}
			if *u != want {
				t.Errorf("URL after CheckURL = %#v, want %#v", *u, want)
			}
		})
	}
	u, err := proxyrule.ParseURL("HTTPS://proxy:3128")
	if err != nil || u.Scheme != "https" {
		t.Errorf("ParseURL(HTTPS://proxy:3128) = (%v, %v), want scheme https", u, err)
	}
}

// A hand-built "HTTPS" or "Https" proxy that CheckURL accepts gets TLS from
// net/http on the proxy leg, for an http target (an absolute-form GET) and
// an https target (CONNECT) alike: the proxy records each request it got
// over TLS, and a plaintext dial would fail its handshake.
func TestCheckURL_uppercase_https_proxy_speaks_TLS(t *testing.T) {
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "target")
	}))
	defer target.Close()
	var mu sync.Mutex
	var seen []string
	proxy := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil {
			mu.Lock()
			seen = append(seen, r.Method+" "+r.Host)
			mu.Unlock()
		}
		if r.Method == http.MethodConnect {
			tunnel(w, r.Host)
			return
		}
		_, _ = io.WriteString(w, "proxied "+r.URL.String())
	}))
	defer proxy.Close()
	roots := x509.NewCertPool()
	roots.AddCert(proxy.Certificate())
	targets := []struct{ name, url, body, request string }{
		{"http_target", "http://target.invalid/", "proxied http://target.invalid/", "GET target.invalid"},
		{"https_target", target.URL + "/", "target", "CONNECT " + target.Listener.Addr().String()},
	}
	for _, scheme := range []string{"HTTPS", "Https"} {
		for _, tg := range targets {
			t.Run(scheme+"_"+tg.name, func(t *testing.T) {
				mu.Lock()
				seen = nil
				mu.Unlock()
				u := &url.URL{Scheme: scheme, Host: proxy.Listener.Addr().String()}
				if err := proxyrule.CheckURL(u); err != nil {
					t.Fatal(err)
				}
				tr := &http.Transport{Proxy: http.ProxyURL(u), TLSClientConfig: &tls.Config{RootCAs: roots}}
				defer tr.CloseIdleConnections()
				resp, err := (&http.Client{Transport: tr}).Get(tg.url)
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if err != nil || string(body) != tg.body {
					t.Errorf("body = (%q, %v), want %q", body, err, tg.body)
				}
				mu.Lock()
				defer mu.Unlock()
				if len(seen) != 1 || seen[0] != tg.request {
					t.Errorf("proxy saw %q over TLS, want [%q]", seen, tg.request)
				}
			})
		}
	}
}

// tunnel answers CONNECT as a forward proxy does: it dials host and copies
// bytes both ways until the client closes.
func tunnel(w http.ResponseWriter, host string) {
	dst, err := net.Dial("tcp", host)
	if err != nil {
		http.Error(w, "dial failed", http.StatusBadGateway)
		return
	}
	defer dst.Close()
	conn, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	if _, err := rw.WriteString("HTTP/1.1 200 Connection established\r\n\r\n"); err != nil || rw.Flush() != nil {
		return
	}
	go func() {
		_, _ = io.Copy(dst, rw.Reader)
		_ = dst.Close()
	}()
	_, _ = io.Copy(conn, dst)
}
