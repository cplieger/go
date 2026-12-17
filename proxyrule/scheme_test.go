package proxyrule_test

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/cplieger/go/proxyrule"
)

// An accepted URL leaves with the lowercase scheme net/http matches; a
// refused one is left as it came.
func TestCheckURL_lowercases_an_accepted_scheme(t *testing.T) {
	cases := []struct {
		name, scheme, host, want string
	}{
		{"upper_https", "HTTPS", "proxy:3128", "https"},
		{"mixed_https", "Https", "proxy:3128", "https"},
		{"upper_http", "HTTP", "proxy:3128", "http"},
		{"upper_socks5h", "SOCKS5H", "proxy:1080", "socks5h"},
		{"lower_https", "https", "proxy:3128", "https"},
		{"refused_upper_https", "HTTPS", "-proxy:3128", "HTTPS"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u := &url.URL{Scheme: tc.scheme, Host: tc.host}
			_ = proxyrule.CheckURL(u)
			if u.Scheme != tc.want {
				t.Errorf("scheme after CheckURL = %q, want %q", u.Scheme, tc.want)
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
// an https target (CONNECT) alike. A plaintext dial would fail the proxy's
// TLS handshake.
func TestCheckURL_uppercase_https_proxy_speaks_TLS(t *testing.T) {
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "target")
	}))
	defer target.Close()
	proxy := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			tunnel(w, r.Host)
			return
		}
		_, _ = io.WriteString(w, "proxied "+r.URL.String())
	}))
	defer proxy.Close()
	roots := x509.NewCertPool()
	roots.AddCert(proxy.Certificate())
	targets := []struct{ name, url, body string }{
		{"http_target", "http://target.invalid/", "proxied http://target.invalid/"},
		{"https_target", target.URL + "/", "target"},
	}
	for _, scheme := range []string{"HTTPS", "Https"} {
		for _, tg := range targets {
			t.Run(scheme+"_"+tg.name, func(t *testing.T) {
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
