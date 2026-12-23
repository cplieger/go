package ssrf

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/proxyrule"
)

// proxyTable is testdata/proxy_table.json: the reason each proxy failure
// gives, and CheckProxyURL's verdict on each proxy URL.
type proxyTable struct {
	ConnectAnswers []struct {
		Reason string `json:"reason"`
		Note   string `json:"note"`
		Status int    `json:"status"`
	} `json:"connect_answers"`
	DialFailures []struct {
		Fixture string `json:"fixture"`
		Scheme  string `json:"scheme"`
		Reason  string `json:"reason"`
	} `json:"dial_failures"`
	SOCKSReplies []struct {
		Reason string `json:"reason"`
		Reply  int    `json:"reply"`
	} `json:"socks_replies"`
	ProxyURLs []struct {
		URL     string `json:"url"`
		Verdict string `json:"verdict"`
	} `json:"proxy_urls"`
}

func loadProxyTable(t *testing.T) proxyTable {
	t.Helper()
	b, err := os.ReadFile("testdata/proxy_table.json")
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var tbl proxyTable
	if err := dec.Decode(&tbl); err != nil {
		t.Fatalf("Setup: testdata/proxy_table.json: %v", err)
	}
	return tbl
}

func proxyReasonByLabel(label string) (ProxyReason, bool) {
	for r := ProxyFuncFailed; int(r) < len(proxyReasonNames); r++ {
		if r.String() == label {
			return r, true
		}
	}
	return 0, false
}

// Each CONNECT status splits as the table says; an empty label means the
// tunnel opens.
func TestProxyTable_connectAnswers(t *testing.T) {
	t.Parallel()
	for _, row := range loadProxyTable(t).ConnectAnswers {
		t.Run(strconv.Itoa(row.Status), func(t *testing.T) {
			t.Parallel()
			got := connectReplyTo(row.Status)
			want := ProxyReason(0)
			if row.Reason != "" {
				var ok bool
				if want, ok = proxyReasonByLabel(row.Reason); !ok {
					t.Fatalf("ssrf label %q is no ProxyReason", row.Reason)
				}
			}
			if got != want {
				t.Errorf("CONNECT %d = %v, want %v", row.Status, got, want)
			}
		})
	}
}

// connectReplyTo is httpConnectReply's reason for a CONNECT answer of status.
func connectReplyTo(status int) ProxyReason {
	client, server := net.Pipe()
	defer client.Close()
	go func() {
		defer server.Close()
		_, _ = fmt.Fprintf(server, "HTTP/1.1 %d Answer\r\n\r\n", status)
	}()
	got, _ := httpConnectReply(client)
	return got
}

// A CONNECT answer of 500 or more is unavailable exactly when
// proxyrule.RetryableConnectStatus accepts it, and refused otherwise.
func TestProxyTable_connect5xxIsTheProxyruleRule(t *testing.T) {
	t.Parallel()
	for status := 500; status <= 999; status++ {
		want := ProxyRefused
		if proxyrule.RetryableConnectStatus(status) {
			want = ProxyUnavailable
		}
		if got := connectReplyTo(status); got != want {
			t.Errorf("CONNECT %d = %v, want %v", status, got, want)
		}
	}
}

// Each SOCKS5 CONNECT reply code splits as the table says.
func TestProxyTable_socksReplies(t *testing.T) {
	t.Parallel()
	for _, row := range loadProxyTable(t).SOCKSReplies {
		t.Run(strconv.Itoa(row.Reply), func(t *testing.T) {
			t.Parallel()
			want, ok := proxyReasonByLabel(row.Reason)
			if !ok {
				t.Fatalf("ssrf label %q is no ProxyReason", row.Reason)
			}
			client, server := net.Pipe()
			defer client.Close()
			go func() {
				defer server.Close()
				_, _ = server.Write([]byte{socksVersion, byte(row.Reply), 0, socksATypIPv4, 0, 0, 0, 0, 0, 0})
			}()
			if got, _ := socks5Reply(client); got != want {
				t.Errorf("SOCKS5 reply %d = %v, want %v", row.Reply, got, want)
			}
		})
	}
}

// Each failure to reach the proxy, or of the proxy before the tunnel is up,
// fails a dial through WithProxy with the table's label. The stalled
// handshake and the unanswered CONNECT wait out the 10-second bound.
func TestProxyTable_dialFailures(t *testing.T) {
	t.Parallel()
	for _, row := range loadProxyTable(t).DialFailures {
		t.Run(row.Fixture+"_"+row.Scheme, func(t *testing.T) {
			t.Parallel()
			want, ok := proxyReasonByLabel(row.Reason)
			if !ok {
				t.Fatalf("ssrf label %q is no ProxyReason", row.Reason)
			}
			u := &url.URL{Scheme: row.Scheme, User: url.UserPassword(proxyUser, proxyPassword)}
			opts := []TransportOption{WithResolver(nameResolver{"example.com": {publicV4}})}
			switch row.Fixture {
			case "closed_port":
				u.Host = closedPort(t)
			case "unresolvable_name":
				u.Host = "proxy.invalid:3128"
			case "untrusted_certificate":
				u.Host = newConnectProxy(t, true, nil).srv.Listener.Addr().String()
			case "tls_alert":
				u.Host = alertingTLSProxy(t)
			case "stalled_tls_handshake":
				u.Host = stalledTLSProxy(t)
			case "connect_hang_up", "connect_no_answer":
				var roots *x509.CertPool
				u.Host, roots = connectThenProxy(t, row.Scheme == "https", row.Fixture == "connect_no_answer")
				if roots != nil {
					opts = append(opts, WithProxyTLS(&tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}))
				}
			case "socks_hang_up":
				u.Host = socksHangUpProxy(t)
			default:
				t.Fatalf("unknown fixture %q", row.Fixture)
			}
			client := proxiedClient(t, nil, append(opts, WithProxy(proxyAt(u)))...)
			body, err := getBody(t, client, "https://example.com/")
			if pe, ok := errors.AsType[*ProxyError](err); !ok || pe.Reason != want {
				t.Errorf("GET = %q, %v; want a *ProxyError with reason %s", body, err, want)
			}
		})
	}
}

// CheckProxyURL gives each proxy URL the table's verdict, and the rows reach
// every rule of the one grammar CheckURL judges.
func TestProxyTable_proxyURLs(t *testing.T) {
	t.Parallel()
	rules := map[proxyrule.Reason]bool{}
	for i, row := range loadProxyTable(t).ProxyURLs {
		got := "accept"
		u, err := url.Parse(row.URL)
		if err != nil {
			got = "parse_error"
		} else {
			if pe, ok := errors.AsType[*proxyrule.Error](proxyrule.CheckURL(u)); ok {
				rules[pe.Reason] = true
			}
			if err := CheckProxyURL(u); err != nil {
				pe, ok := errors.AsType[*ProxyError](err)
				if !ok {
					t.Fatalf("CheckProxyURL(%q) = %v, want a *ProxyError", row.URL, err)
				}
				got = pe.Reason.String()
			}
		}
		if got != row.Verdict {
			t.Errorf("row %d: CheckProxyURL(%q) = %s, want %s", i, row.URL, got, row.Verdict)
		}
	}
	for r := proxyrule.UnsupportedScheme; !strings.HasPrefix(r.String(), "Reason("); r++ {
		if !rules[r] {
			t.Errorf("no proxy_urls row breaks the grammar as %s", r)
		}
	}
}

// rawProxy is a loopback listener that runs serve on each connection it
// accepts, for up to 15 seconds.
func rawProxy(t *testing.T, serve func(net.Conn)) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Setup: listen: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(15 * time.Second))
				serve(c)
			}()
		}
	}()
	return l.Addr().String()
}

// alertingTLSProxy answers every TLS ClientHello with a fatal
// handshake_failure alert record (RFC 5246 section 7.2).
func alertingTLSProxy(t *testing.T) string {
	t.Helper()
	return rawProxy(t, func(c net.Conn) {
		_, _ = c.Read(make([]byte, 1024))
		_, _ = c.Write([]byte{0x15, 0x03, 0x03, 0x00, 0x02, 0x02, 0x28})
		_, _ = io.Copy(io.Discard, c)
	})
}

// connectThenProxy reads every CONNECT head, over TLS with a certificate
// roots trusts when useTLS is set, then closes the TCP connection, or holds
// it unanswered when hold is set.
func connectThenProxy(t *testing.T, useTLS, hold bool) (addr string, roots *x509.CertPool) {
	t.Helper()
	var cfg *tls.Config
	if useTLS {
		srv := httptest.NewUnstartedServer(http.NotFoundHandler())
		srv.StartTLS()
		t.Cleanup(srv.Close)
		roots = x509.NewCertPool()
		roots.AddCert(srv.Certificate())
		cfg = srv.TLS.Clone()
	}
	return rawProxy(t, func(c net.Conn) {
		var rw io.ReadWriter = c
		if cfg != nil {
			tc := tls.Server(c, cfg)
			if tc.Handshake() != nil {
				return
			}
			rw = tc
		}
		br := bufio.NewReader(rw)
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			if line == "\r\n" {
				break
			}
		}
		if hold {
			_, _ = io.Copy(io.Discard, rw)
		}
	}), roots
}

// socksHangUpProxy reads a whole SOCKS5 greeting and closes the connection.
func socksHangUpProxy(t *testing.T) string {
	t.Helper()
	return rawProxy(t, func(c net.Conn) {
		hdr := make([]byte, 2)
		if _, err := io.ReadFull(c, hdr); err == nil {
			_, _ = io.ReadFull(c, make([]byte, hdr[1]))
		}
	})
}

// stalledTLSProxy accepts TCP and never answers the TLS ClientHello, so the
// handshake waits out proxyHandshakeTimeout.
func stalledTLSProxy(t *testing.T) string {
	t.Helper()
	return rawProxy(t, func(c net.Conn) { _, _ = io.Copy(io.Discard, c) })
}
