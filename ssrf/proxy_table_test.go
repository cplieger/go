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
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"
)

// sharedProxyTable is httpclient's testdata/ssrf_proxy_table.json, which
// keeps httpclient's proxy reasons on ssrf's labels and splits. Only the
// columns ssrf answers for are read.
type sharedProxyTable struct {
	Reasons []struct {
		HTTPClient string `json:"httpclient"`
		SSRF       string `json:"ssrf"`
	} `json:"reasons"`
	ConnectAnswers []struct {
		SSRF   string `json:"ssrf"`
		Status int    `json:"status"`
	} `json:"connect_answers"`
	Unretryable5xx []int `json:"unretryable_5xx"`
	DialFailures   []struct {
		Fixture string `json:"fixture"`
		Scheme  string `json:"scheme"`
		SSRF    string `json:"ssrf"`
	} `json:"dial_failures"`
	SOCKSReplies []struct {
		SSRF  string `json:"ssrf"`
		Reply int    `json:"reply"`
	} `json:"socks_replies"`
	ProxyURLs []struct {
		URL           string `json:"url"`
		ProxyFunc     string `json:"proxy_func"`
		CheckProxyURL string `json:"check_proxy_url"`
		Relation      string `json:"relation"`
	} `json:"proxy_urls"`
}

// loadSharedProxyTable skips only outside the repository checkout, where the
// sibling module is absent (a consumer's go test all from the module cache).
func loadSharedProxyTable(t *testing.T) sharedProxyTable {
	t.Helper()
	b, err := os.ReadFile("../httpclient/testdata/ssrf_proxy_table.json")
	if errors.Is(err, fs.ErrNotExist) {
		if _, gitErr := os.Stat("../.git"); gitErr != nil {
			t.Skip("not in the cplieger/go checkout: httpclient's proxy table is not beside this module")
		}
	}
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	var tbl sharedProxyTable
	if err := json.NewDecoder(bytes.NewReader(b)).Decode(&tbl); err != nil {
		t.Fatalf("Setup: ../httpclient/testdata/ssrf_proxy_table.json: %v", err)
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

// Every httpclient proxy reason is an ssrf label behind "proxy_".
func TestSharedProxyTable_reasonsAreSSRFLabels(t *testing.T) {
	t.Parallel()
	for _, r := range loadSharedProxyTable(t).Reasons {
		if _, ok := proxyReasonByLabel(r.SSRF); !ok {
			t.Errorf("ssrf label %q (httpclient %q) is no ProxyReason", r.SSRF, r.HTTPClient)
		}
		if r.HTTPClient != "proxy_"+r.SSRF {
			t.Errorf("httpclient %q pairs with ssrf %q, want proxy_<label>", r.HTTPClient, r.SSRF)
		}
	}
}

// Each CONNECT status splits as the table says; an empty label means the
// tunnel opens.
func TestSharedProxyTable_connectAnswers(t *testing.T) {
	t.Parallel()
	for _, row := range loadSharedProxyTable(t).ConnectAnswers {
		t.Run(strconv.Itoa(row.Status), func(t *testing.T) {
			t.Parallel()
			got := connectReplyTo(row.Status)
			want := ProxyReason(0)
			if row.SSRF != "" {
				var ok bool
				if want, ok = proxyReasonByLabel(row.SSRF); !ok {
					t.Fatalf("ssrf label %q is no ProxyReason", row.SSRF)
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

// A 5xx CONNECT answer is refused exactly when the table lists it as one
// httpclient.IsRetryableStatus never retries, and unavailable otherwise.
func TestSharedProxyTable_unretryable5xx(t *testing.T) {
	t.Parallel()
	refused := map[int]bool{}
	for _, status := range loadSharedProxyTable(t).Unretryable5xx {
		if status < 500 || status > 599 || refused[status] {
			t.Fatalf("unretryable_5xx holds %d, want distinct codes in 500-599", status)
		}
		refused[status] = true
	}
	for status := 500; status <= 599; status++ {
		want := ProxyUnavailable
		if refused[status] {
			want = ProxyRefused
		}
		if got := connectReplyTo(status); got != want {
			t.Errorf("CONNECT %d = %v, want %v", status, got, want)
		}
	}
}

// Each SOCKS5 CONNECT reply code splits as the table says.
func TestSharedProxyTable_socksReplies(t *testing.T) {
	t.Parallel()
	for _, row := range loadSharedProxyTable(t).SOCKSReplies {
		t.Run(strconv.Itoa(row.Reply), func(t *testing.T) {
			t.Parallel()
			want, ok := proxyReasonByLabel(row.SSRF)
			if !ok {
				t.Fatalf("ssrf label %q is no ProxyReason", row.SSRF)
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
func TestSharedProxyTable_dialFailures(t *testing.T) {
	t.Parallel()
	for _, row := range loadSharedProxyTable(t).DialFailures {
		t.Run(row.Fixture+"_"+row.Scheme, func(t *testing.T) {
			t.Parallel()
			want, ok := proxyReasonByLabel(row.SSRF)
			if !ok {
				t.Fatalf("ssrf label %q is no ProxyReason", row.SSRF)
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

// CheckProxyURL gives each proxy URL the table's verdict, and the row's
// relation to httpclient's ProxyFunc column holds: agree is the same accept
// or refuse, socks5h is the scheme refused here, address is an IP literal
// accepted by both, since the proxy's own address is judged at no start-time
// check, and zone is a zoned IPv6 literal refused here alone.
func TestSharedProxyTable_proxyURLs(t *testing.T) {
	t.Parallel()
	for i, row := range loadSharedProxyTable(t).ProxyURLs {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			got := "accept"
			u, err := url.Parse(row.URL)
			if err != nil {
				got = "parse_error"
			} else if err := CheckProxyURL(u); err != nil {
				pe, ok := errors.AsType[*ProxyError](err)
				if !ok {
					t.Fatalf("CheckProxyURL(%q) = %v, want a *ProxyError", row.URL, err)
				}
				got = pe.Reason.String()
			}
			if got != row.CheckProxyURL {
				t.Errorf("CheckProxyURL(%q) = %s, want %s", row.URL, got, row.CheckProxyURL)
			}
			switch row.Relation {
			case "agree":
				if (row.ProxyFunc == "accept") != (row.CheckProxyURL == "accept") {
					t.Errorf("%q: ProxyFunc %s and CheckProxyURL %s disagree in an agree row", row.URL, row.ProxyFunc, row.CheckProxyURL)
				}
			case "socks5h":
				if u == nil || u.Scheme != "socks5h" || row.CheckProxyURL != ProxySchemeRefused.String() {
					t.Errorf("%q: a socks5h row needs a socks5h URL refused as scheme_refused, has %s", row.URL, row.CheckProxyURL)
				}
			case "address":
				if u == nil || row.ProxyFunc != "accept" || row.CheckProxyURL != "accept" {
					t.Errorf("%q: an address row needs both to accept, has %s and %s", row.URL, row.ProxyFunc, row.CheckProxyURL)
				} else if _, err := netip.ParseAddr(u.Hostname()); err != nil {
					t.Errorf("%q: an address row needs an IP literal host", row.URL)
				}
			case "zone":
				if u == nil || row.ProxyFunc != "accept" || row.CheckProxyURL != ProxyInvalidURL.String() {
					t.Errorf("%q: a zone row needs ProxyFunc to accept and invalid_url here, has %s and %s", row.URL, row.ProxyFunc, row.CheckProxyURL)
				} else if a, err := netip.ParseAddr(u.Hostname()); err != nil || a.Zone() == "" {
					t.Errorf("%q: a zone row needs a zoned IPv6 literal host", row.URL)
				}
			default:
				t.Errorf("%q: unknown relation %q", row.URL, row.Relation)
			}
		})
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
