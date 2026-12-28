package httpclient_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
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

// A key can stand in a header, in a login, in the query and, as with a webhook, in the
// path.
func TestWithProxy_seesNoKey(t *testing.T) {
	t.Parallel()
	type ctxKey struct{}
	var saw *http.Request
	refused := errors.New("asked")
	tr := httpclient.Transport(httpclient.WithProxy(func(r *http.Request) (*url.URL, error) {
		saw = r
		return nil, refused
	}))
	req, err := http.NewRequestWithContext(context.WithValue(t.Context(), ctxKey{}, "mine"), http.MethodPost,
		"https://k3y:k3y@app.example:8443/hooks/k3y?token=k3y#k3y", strings.NewReader("k3y"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Api-Key", "k3y")
	resp, err := tr.RoundTrip(req)
	if err == nil {
		resp.Body.Close()
	}
	if !errors.Is(err, refused) || saw == nil {
		t.Fatalf("RoundTrip = %v, want the proxy function's own error", err)
	}
	if text := fmt.Sprintf("%+v %+v", saw, saw.URL); strings.Contains(text, "k3y") || saw.Body != nil {
		t.Errorf("the proxy function sees a key: %s", text)
	}
	if saw.Method != http.MethodPost || saw.URL.String() != "https://app.example:8443" || saw.Host != "app.example:8443" || saw.Context().Value(ctxKey{}) != "mine" {
		t.Errorf("it sees %s %s, the host %q and the context's value %v, want all four", saw.Method, saw.URL, saw.Host, saw.Context().Value(ctxKey{}))
	}
	if req.Header.Get("X-Api-Key") != "k3y" || req.URL.Path != "/hooks/k3y" {
		t.Error("the request itself was changed")
	}
}
