package httpclient_test

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/cplieger/go/httpclient/v2"
	"github.com/cplieger/go/proxyrule"
)

// net/http compares a proxy's scheme byte for byte and dials any it does not
// know without TLS, so a password for an "HTTPS" proxy would leave in clear.
func TestWithProxy_refusesASchemeDialedWithoutTLS(t *testing.T) {
	for _, scheme := range []string{"HTTPS", "Https", "ftp", ""} {
		t.Run("scheme="+scheme, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			dialed := make(chan struct{})
			go func() {
				if c, err := ln.Accept(); err == nil {
					c.Close()
					close(dialed)
				}
			}()
			proxy := &url.URL{Scheme: scheme, Host: ln.Addr().String(), User: url.UserPassword("user", "pass")}
			client := httpclient.New(5*time.Second, httpclient.WithProxy(http.ProxyURL(proxy)))
			resp, err := client.Get("http://example.test/")
			if err == nil {
				resp.Body.Close()
			}
			refused, ok := errors.AsType[*proxyrule.Error](err)
			if !ok || refused.Reason != proxyrule.UnsupportedScheme {
				t.Errorf("Get = %v, want a *proxyrule.Error for the scheme", err)
			}
			ln.Close()
			select {
			case <-dialed:
				t.Error("the proxy was dialed")
			default:
			}
		})
	}
}
