package httpclient_test

import (
	"bufio"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/cplieger/go/httpclient/v2"
)

// A proxy that keeps silent, or stops in the middle of its answer, is named as the
// proxy, over plain TCP and over TLS. Of half a status line net/http keeps no fault. Not parallel: it shortens the package-wide bound.
func TestProxyConnect_aSilentProxyIsNamed(t *testing.T) {
	httpclient.SetConnectAnswerTimeout(t, 200*time.Millisecond)
	cert := httptest.NewUnstartedServer(nil)
	cert.StartTLS()
	t.Cleanup(cert.Close)
	for _, scheme := range []string{"http", "https"} {
		for name, says := range map[string]string{
			"nothing": "", "half a header": "HTTP/1.1 200 OK\r\nVia: x",
		} {
			t.Run(scheme+" "+name, func(t *testing.T) {
				addr := rawProxy(t, func(c net.Conn) {
					_ = c.SetDeadline(time.Now().Add(5 * time.Second))
					if scheme == "https" {
						c = tls.Server(c, cert.TLS)
					}
					br := bufio.NewReader(c)
					if _, err := http.ReadRequest(br); err != nil {
						return
					}
					_, _ = io.WriteString(c, says)
					_, _ = br.ReadByte() // until the client gives up
				})
				tr := httpclient.Transport(httpclient.WithProxy(http.ProxyURL(&url.URL{Scheme: scheme, Host: addr})))
				tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12} //nolint:gosec // a test's own certificate
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://target.example/", http.NoBody)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := tr.RoundTrip(req)
				if err == nil {
					_ = resp.Body.Close()
				}
				pce, ok := httpclient.ProxyConnectErrorOf(err)
				if !ok || pce.ProxyConnectReason() != httpclient.ProxyDialFailed || !pce.Timeout() {
					t.Errorf("RoundTrip = %v (%T), want the proxy named, and its time over", err, err)
				}
			})
		}
	}
}
