package httpclient

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/outbound/ssrf"
)

// The errors of an ssrf transport keep their words in a log, and a proxy that
// failed on its side is worth another try.
func TestErrorsOfSSRF(t *testing.T) {
	for _, tt := range []struct {
		err   error
		again bool
		text  string
	}{
		{&ssrf.ProxyError{Reason: ssrf.ProxyUnavailable}, true, "ssrf proxy: unavailable"},
		{&ssrf.ProxyError{Reason: ssrf.ProxyRefused}, false, "ssrf proxy: refused"},
		{ssrf.NewError(ssrf.KindNonPublicIP, "IP is not public", nil), false, "IP is not public"},
	} {
		wrapped := &net.OpError{Op: "dial", Err: tt.err}
		if got := IsTransient(wrapped); got != tt.again {
			t.Errorf("IsTransient(%v) = %v", tt.err, got)
		}
		if got := LogSafeError(wrapped).Error(); got != tt.text {
			t.Errorf("LogSafeError = %q, want %q", got, tt.text)
		}
	}
}

// Whoever has gone gets no request sent for them.
func TestDoAfterTheEnd(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := Do(ctx, func(context.Context) (int, error) { t.Error("it was called"); return 0, nil })
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Do = %v, want the end of the context", err)
	}
}

// Strange answers and errors of a transport crash nothing.
func TestStrangeTransport(t *testing.T) {
	n := 0
	client := NewRetryRoundTripper(roundTrip(func(r *http.Request) (*http.Response, error) {
		if n++; n == 1 {
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Request: r}, nil // no body, as http.Client allows
		}
		return nil, &net.OpError{Op: "read"} // and nothing in it
	}), TransportConfig{MaxAttempts: 2, BaseDelay: time.Millisecond})
	resp, err := client.RoundTrip(httptest.NewRequest(http.MethodGet, "http://a.example/?key=geheim", http.NoBody))
	if err == nil {
		resp.Body.Close()
	}
	if n != 2 || err == nil || strings.Contains(LogSafeError(err).Error(), "geheim") {
		t.Errorf("after %d tries: %v", n, err)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
