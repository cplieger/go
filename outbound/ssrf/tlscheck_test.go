package ssrf

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"testing"
)

// A certificate check of the app that returns a nil pointer as its error has
// refused the connection, for the server and for an https proxy. The first look
// inside such an error crashed the program.
func TestACertificateCheckReturningANilPointerRefuses(t *testing.T) {
	t.Parallel()
	refuse := func(tls.ConnectionState) error {
		var refused *net.OpError
		return refused
	}
	look := func(t *testing.T, client *http.Client) error {
		t.Helper()
		_, err := getBody(t, client, "https://example.com/")
		if err == nil {
			t.Fatal("GET succeeded, want the certificate check's refusal")
		}
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			t.Errorf("GET = %v, reads as a timeout", err)
		}
		if _, ok := errors.AsType[*x509.UnknownAuthorityError](err); ok {
			t.Errorf("GET = %v, want the app's own refusal", err)
		}
		return err
	}
	origin, pool, _ := tlsOrigin(t)
	toTarget := WithResolver(&mockResolver{ips: []netip.Addr{publicV4}})
	t.Run("server", func(t *testing.T) {
		t.Parallel()
		p := newConnectProxy(t, false, func(p *connectProxy) { p.origin = origin.Listener.Addr().String() })
		client := proxiedClient(t, pool, toTarget, WithProxy(proxyAt(p.url("http"))))
		client.Transport.(*http.Transport).TLSClientConfig.VerifyConnection = refuse
		look(t, client)
	})
	t.Run("proxy", func(t *testing.T) {
		t.Parallel()
		p := newConnectProxy(t, true, func(p *connectProxy) { p.origin = origin.Listener.Addr().String() })
		roots := x509.NewCertPool()
		roots.AddCert(p.srv.Certificate())
		client := proxiedClient(t, pool, toTarget, WithProxy(proxyAt(p.url("https"))),
			WithProxyTLS(&tls.Config{RootCAs: roots, VerifyConnection: refuse, MinVersion: tls.VersionTLS12}))
		err := look(t, client)
		if pe, ok := errors.AsType[*ProxyError](err); !ok || pe.Reason != ProxyTLSFailed {
			t.Errorf("GET = %v, want a *ProxyError with reason tls_failed", err)
		}
	})
}
