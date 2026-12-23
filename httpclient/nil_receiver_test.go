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

// An app's round tripper can return a typed-nil *StatusError, which net/http
// puts in a *url.Error, so every method answers on a nil receiver.
func TestStatusError_nil_receiver(t *testing.T) {
	var s *StatusError
	chain := &url.Error{Op: "Get", URL: "https://status.invalid/", Err: s}
	got, ok := errors.AsType[*StatusError](chain)
	if !ok {
		t.Fatal("errors.AsType found no *StatusError")
	}
	t.Run("Error", func(t *testing.T) {
		if text := errors.Join(s).Error(); text != "httpclient: HTTP status error" {
			t.Errorf("Error() = %q, want the fixed text", text)
		}
	})
	t.Run("Is", func(t *testing.T) {
		for _, target := range []error{ErrUnauthorized, ErrForbidden, ErrRateLimited, ErrServerError} {
			if errors.Is(chain, target) {
				t.Errorf("errors.Is(chain, %v) = true, want false", target)
			}
		}
	})
	t.Run("RetryAfter", func(t *testing.T) {
		if d := got.RetryAfter(); d != 0 {
			t.Errorf("RetryAfter() = %v, want 0", d)
		}
	})
	t.Run("RequestOrigin", func(t *testing.T) {
		if o := got.RequestOrigin(); o != "" {
			t.Errorf("RequestOrigin() = %q, want empty", o)
		}
	})
	t.Run("IsTransient", func(t *testing.T) {
		tr, ok := errors.AsType[Transient](chain)
		if !ok {
			t.Fatal("errors.AsType found no Transient")
		}
		if tr.IsTransient() {
			t.Error("IsTransient() = true, want false")
		}
	})
}

// An app's CheckRedirect hook can return a typed-nil *RedirectRefusedError,
// which net/http puts in a *url.Error, so both methods answer on a nil
// receiver.
func TestRedirectRefusedError_nil_receiver(t *testing.T) {
	var r *RedirectRefusedError
	chain := &url.Error{Op: "Get", URL: "https://redirect.invalid/", Err: r}
	t.Run("Error", func(t *testing.T) {
		if text := errors.Join(r).Error(); text != "httpclient: redirect refused" {
			t.Errorf("Error() = %q, want the fixed text", text)
		}
	})
	t.Run("ResolvedOrigin", func(t *testing.T) {
		got, ok := errors.AsType[*RedirectRefusedError](chain)
		if !ok {
			t.Fatal("errors.AsType found no *RedirectRefusedError")
		}
		if o := got.ResolvedOrigin(); o != "" {
			t.Errorf("ResolvedOrigin() = %q, want empty", o)
		}
	})
}

// An app's body reader can return a typed-nil *ResponseTooLargeError, so both
// methods answer on a nil receiver.
func TestResponseTooLargeError_nil_receiver(t *testing.T) {
	var r *ResponseTooLargeError
	chain := &url.Error{Op: "Get", URL: "https://body.invalid/", Err: r}
	t.Run("Error", func(t *testing.T) {
		if text := errors.Join(r).Error(); text != "response body exceeds its limit" {
			t.Errorf("Error() = %q, want the fixed text", text)
		}
	})
	t.Run("Limit", func(t *testing.T) {
		got, ok := errors.AsType[*ResponseTooLargeError](chain)
		if !ok {
			t.Fatal("errors.AsType found no *ResponseTooLargeError")
		}
		if n := got.Limit(); n != 0 {
			t.Errorf("Limit() = %d, want 0", n)
		}
	})
}

// A caller's own function can return a typed-nil *ProxyError in an error
// interface, so both methods answer on a nil receiver.
func TestProxyError_nil_receiver(t *testing.T) {
	var p *ProxyError
	chain := errors.Join(p)
	t.Run("Error", func(t *testing.T) {
		if text := chain.Error(); text != "httpclient: invalid proxy setting" {
			t.Errorf("Error() = %q, want the fixed text", text)
		}
	})
	t.Run("ProxyReason", func(t *testing.T) {
		got, ok := errors.AsType[*ProxyError](chain)
		if !ok {
			t.Fatal("errors.AsType found no *ProxyError")
		}
		if text := got.ProxyReason(); text != "not a valid proxy setting" {
			t.Errorf("ProxyReason() = %q, want the fixed text", text)
		}
	})
}
