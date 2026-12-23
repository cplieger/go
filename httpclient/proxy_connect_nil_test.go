package httpclient

import (
	"errors"
	"io"
	"net"
	"net/url"
	"testing"
)

// A transport can return a typed-nil *ProxyConnectError in an error
// interface, so every method answers on a nil receiver instead of panicking.
func TestProxyConnectError_nil_receiver(t *testing.T) {
	var p *ProxyConnectError
	chain := &url.Error{Op: "Get", URL: "https://proxied.invalid/", Err: p}
	t.Run("Error", func(t *testing.T) {
		if got := errors.Join(p).Error(); got != "httpclient: proxy connect failed" {
			t.Errorf("Error() = %q, want the fixed text", got)
		}
	})
	t.Run("Is", func(t *testing.T) {
		if errors.Is(chain, io.EOF) {
			t.Error("errors.Is(chain, io.EOF) = true, want false")
		}
	})
	t.Run("As", func(t *testing.T) {
		var op *net.OpError
		if errors.As(chain, &op) || op != nil {
			t.Errorf("errors.As(chain, *net.OpError) = %v, want false and nil", op)
		}
	})
	t.Run("Timeout", func(t *testing.T) {
		if chain.Timeout() {
			t.Error("url.Error.Timeout() = true, want false")
		}
	})
	t.Run("ProxyConnectReason", func(t *testing.T) {
		got, ok := errors.AsType[*ProxyConnectError](chain)
		if !ok {
			t.Fatal("errors.AsType found no *ProxyConnectError")
		}
		if r := got.ProxyConnectReason(); r != 0 {
			t.Errorf("ProxyConnectReason() = %v, want 0", r)
		}
	})
	t.Run("zero_value", func(t *testing.T) {
		var z ProxyConnectError
		if r := z.ProxyConnectReason(); r != 0 {
			t.Errorf("zero value ProxyConnectReason() = %v, want 0", r)
		}
		if got := z.Error(); got != "httpclient: proxy connect failed: ProxyConnectReason(0)" {
			t.Errorf("zero value Error() = %q", got)
		}
	})
	t.Run("placeOf", func(t *testing.T) {
		if s := p.placeOf(); s != nil {
			t.Errorf("placeOf() = %v, want nil", s)
		}
	})
}
