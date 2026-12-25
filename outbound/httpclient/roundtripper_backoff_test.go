package httpclient_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/outbound/httpclient"
)

// TestRetryRoundTripper_zero_base_delay_defaults_to_base: a zero base delay must
// default to the 1s base delay; the single retry sleep blows the 100ms
// deadline. A boundary mutant that keeps the delay at 0 runs the retry instantly.
func TestRetryRoundTripper_zero_base_delay_defaults_to_base(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	rt := httpclient.NewRetryRoundTripper(srv.Client().Transport, httpclient.TransportConfig{BaseDelay: 0, MaxAttempts: 2})
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, http.NoBody)

	resp, err := rt.RoundTrip(req)
	if resp != nil {
		resp.Body.Close()
	}
	if err == nil {
		t.Errorf("RoundTrip(baseDelay=0) err = nil, want context deadline (delay defaulted)")
	}
}

// TestRetryRoundTripper_default_backoff_doubles_between_retries: with doubling,
// the three jittered sleeps total >= 60+120+240 = 420ms (> 400ms deadline);
// without doubling they total <= 120*3 = 360ms. A mutant that skips SafeDouble
// finishes within the deadline and returns 503/nil.
func TestRetryRoundTripper_default_backoff_doubles_between_retries(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	rt := httpclient.NewRetryRoundTripper(srv.Client().Transport, httpclient.TransportConfig{BaseDelay: 120 * time.Millisecond, MaxAttempts: 4})
	ctx, cancel := context.WithTimeout(t.Context(), 400*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, http.NoBody)

	resp, err := rt.RoundTrip(req)
	if resp != nil {
		resp.Body.Close()
	}
	if err == nil {
		t.Errorf("RoundTrip(default backoff) err = nil, want context deadline (backoff must double)")
	}
}

// TestRetryRoundTripper_429_without_retry_after_uses_backoff: with no Retry-After,
// ParseRetryAfter==0 must NOT override the huge jittered backoff, so the retry
// sleep blows the 100ms deadline.
func TestRetryRoundTripper_429_without_retry_after_uses_backoff(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	rt := httpclient.NewRetryRoundTripper(srv.Client().Transport, httpclient.TransportConfig{BaseDelay: 10 * time.Second, MaxAttempts: 2})
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, http.NoBody)

	resp, err := rt.RoundTrip(req)
	if resp != nil {
		resp.Body.Close()
	}
	if err == nil {
		t.Errorf("RoundTrip(429 no Retry-After) err = nil, want context deadline (backoff used)")
	}
}

// TestRetryRoundTripper_sleep_error_aborts_with_bare_context_error: a
// deadline-interrupted sleep must abort RoundTrip and surface the bare context
// error, not a transport *url.Error from another attempt against the dead context.
func TestRetryRoundTripper_sleep_error_aborts_with_bare_context_error(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	rt := httpclient.NewRetryRoundTripper(srv.Client().Transport, httpclient.TransportConfig{BaseDelay: 10 * time.Second, MaxAttempts: 2})
	ctx, cancel := context.WithTimeout(t.Context(), 80*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, http.NoBody)

	resp, err := rt.RoundTrip(req)
	if resp != nil {
		resp.Body.Close()
	}
	if err == nil {
		t.Fatal("RoundTrip err = nil, want context error from interrupted sleep")
	}
	if _, ok := errors.AsType[*url.Error](err); ok {
		t.Errorf("RoundTrip err = %T (%v), want bare context error, not *url.Error", err, err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("RoundTrip err = %v, want context.DeadlineExceeded", err)
	}
}
