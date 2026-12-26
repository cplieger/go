package ssrf

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"testing"
)

// failingResolver fails every lookup with err.
type failingResolver struct{ err error }

func (r failingResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return nil, r.err
}

// selfWrapping is an error that wraps itself.
type selfWrapping struct{ _ int }

func (e *selfWrapping) Error() string { return "again" }
func (e *selfWrapping) Unwrap() error { return e }

// crashing is an error whose Unwrap crashes.
type crashing struct{}

func (crashing) Error() string { return "down" }
func (crashing) Unwrap() error { panic("down") }

// An error errors.As cannot walk, given by code of the app's own, refuses the
// connection and can be read like any other. It neither crashes nor hangs the
// program. A nil pointer is what a function returns whose error variable has a
// concrete type, and the app may have put its own words around it.
func TestAMalformedErrorIsAFailure(t *testing.T) {
	t.Parallel()
	origin, pool, _ := tlsOrigin(t)
	toOrigin := func(p *connectProxy) { p.origin = origin.Listener.Addr().String() }
	resolver := WithResolver(nameResolver{"example.com": {publicV4}})
	doors := map[string]func(t *testing.T, empty error) error{
		"the check of the origin's certificate": func(t *testing.T, empty error) error {
			p := newConnectProxy(t, false, toOrigin)
			client := proxiedClient(t, pool, resolver, WithProxy(http.ProxyURL(p.url("http"))))
			client.Transport.(*http.Transport).TLSClientConfig.VerifyConnection = func(tls.ConnectionState) error { return empty }
			_, err := getBody(t, client, "https://example.com/")
			return err
		},
		"the check of the proxy's certificate": func(t *testing.T, empty error) error {
			p := newConnectProxy(t, true, toOrigin)
			client := proxiedClient(t, pool, resolver, WithProxy(http.ProxyURL(p.url("https"))),
				WithProxyTLS(&tls.Config{InsecureSkipVerify: true, VerifyConnection: func(tls.ConnectionState) error { return empty }}))
			_, err := getBody(t, client, "https://example.com/")
			return err
		},
		"the lookup of a name": func(t *testing.T, empty error) error {
			_, err := SafeTransport(WithResolver(failingResolver{empty})).DialContext(t.Context(), "tcp", "example.com:443")
			return err
		},
	}
	var none *net.OpError
	for shape, empty := range map[string]error{
		"as it is": none,
		"wrapped":  fmt.Errorf("the app's check: %w", none),
		"joined":   errors.Join(errors.New("the app's check"), none),
		"a cycle":  &selfWrapping{},
		"crashing": crashing{},
	} {
		for door, fetch := range doors {
			t.Run(door+", "+shape, func(t *testing.T) {
				t.Parallel()
				err := fetch(t, empty)
				if err == nil {
					t.Fatal("the connection was made, want it refused")
				}
				if timeout, ok := errors.AsType[net.Error](err); ok && timeout.Timeout() {
					t.Errorf("%v reads as a timeout", err)
				}
			})
		}
	}
}
