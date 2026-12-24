package httpclient_test

import (
	"context"
	"io"
	"net/http"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/outbound/httpclient"
)

// TestRetryRoundTripper_does_not_mutate_caller_request verifies the
// http.RoundTripper contract: a change made on the way out touches only the per-attempt clone,
// never the caller's request.
func TestRetryRoundTripper_does_not_mutate_caller_request(t *testing.T) {
	var calls atomic.Int32
	transport := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Body:       io.NopCloser(strings.NewReader("err")),
				Header:     http.Header{},
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("ok")),
			Header:     http.Header{},
		}, nil
	})

	rt := httpclient.NewRetryRoundTripper(transport, httpclient.TransportConfig{BaseDelay: time.Millisecond, MaxAttempts: 3})

	req, _ := http.NewRequest(http.MethodGet, "http://example.com/test", http.NoBody)
	req.Header.Set("X-Original", "keep")

	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resp.Body.Close()

	if req.Header.Get("X-Mutated") != "" {
		t.Errorf("caller's request was mutated: X-Mutated = %q", req.Header.Get("X-Mutated"))
	}
	if req.Header.Get("X-Original") != "keep" {
		t.Errorf("caller's original header lost: X-Original = %q", req.Header.Get("X-Original"))
	}
}

// TestRetryRoundTripper_clone_isolates_caller_body verifies the caller's
// req.Body pointer is not replaced and every replayed attempt sees the full body.
func TestRetryRoundTripper_clone_isolates_caller_body(t *testing.T) {
	var calls atomic.Int32
	var bodies []string
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(req.Body)
		bodies = append(bodies, string(b))
		if calls.Add(1) == 1 {
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Body:       io.NopCloser(strings.NewReader("")),
				Header:     http.Header{},
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("ok")),
			Header:     http.Header{},
		}, nil
	})

	rt := httpclient.NewRetryRoundTripper(transport, httpclient.TransportConfig{BaseDelay: time.Millisecond, MaxAttempts: 3, RetryNonIdempotent: true})

	req, _ := http.NewRequest(http.MethodPost, "http://example.com", strings.NewReader("payload"))
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("payload")), nil
	}
	callerBody := req.Body

	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	resp.Body.Close()

	if req.Body != callerBody {
		t.Error("caller's req.Body was replaced (pointer changed)")
	}
	for i, b := range bodies {
		if b != "payload" {
			t.Errorf("attempt %d body = %q, want %q", i+1, b, "payload")
		}
	}
}

// TestRetryRoundTripper_clone_preserves_trailers verifies request Trailers
// survive the per-attempt Clone.
func TestRetryRoundTripper_clone_preserves_trailers(t *testing.T) {
	var attempt atomic.Int32
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		n := attempt.Add(1)
		if req.Trailer == nil || req.Trailer.Get("X-Checksum") != "abc123" {
			t.Errorf("attempt %d: Trailer missing or wrong, got %v", n, req.Trailer)
		}
		if n < 2 {
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Body:       io.NopCloser(strings.NewReader("")),
				Header:     http.Header{},
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("ok")),
			Header:     http.Header{},
		}, nil
	})

	rt := httpclient.NewRetryRoundTripper(transport, httpclient.TransportConfig{BaseDelay: time.Millisecond, MaxAttempts: 3})
	req, _ := http.NewRequest(http.MethodGet, "http://example.com/trailers", http.NoBody)
	req.Trailer = http.Header{"X-Checksum": {"abc123"}}

	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("error: %v", err)
	}
	resp.Body.Close()
}

// TestRetryRoundTripper_clone_preserves_host verifies a custom req.Host survives
// the per-attempt Clone.
func TestRetryRoundTripper_clone_preserves_host(t *testing.T) {
	var attempt atomic.Int32
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		n := attempt.Add(1)
		if req.Host != "custom.host.example" {
			t.Errorf("attempt %d: Host = %q, want 'custom.host.example'", n, req.Host)
		}
		if n < 2 {
			return &http.Response{
				StatusCode: http.StatusBadGateway,
				Body:       io.NopCloser(strings.NewReader("")),
				Header:     http.Header{},
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("ok")),
			Header:     http.Header{},
		}, nil
	})

	rt := httpclient.NewRetryRoundTripper(transport, httpclient.TransportConfig{BaseDelay: time.Millisecond, MaxAttempts: 3})
	req, _ := http.NewRequest(http.MethodGet, "http://example.com/hostclone", http.NoBody)
	req.Host = "custom.host.example"

	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("error: %v", err)
	}
	resp.Body.Close()
}

// TestRetryRoundTripper_cancel_during_backoff_no_goroutine_leak drives many
// cancelled-mid-backoff RoundTrips and asserts no goroutines are leaked.
func TestRetryRoundTripper_cancel_during_backoff_no_goroutine_leak(t *testing.T) {
	transport := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusServiceUnavailable,
			Body:       io.NopCloser(strings.NewReader("")),
			Header:     http.Header{},
		}, nil
	})

	before := runtime.NumGoroutine()
	for range 20 {
		ctx, cancel := context.WithCancel(t.Context())
		rt := httpclient.NewRetryRoundTripper(transport, httpclient.TransportConfig{BaseDelay: time.Hour, MaxAttempts: 11})
		go func() {
			time.Sleep(time.Millisecond)
			cancel()
		}()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.com/leak", http.NoBody)
		resp, _ := rt.RoundTrip(req)
		if resp != nil {
			resp.Body.Close()
		}
	}

	runtime.GC()
	time.Sleep(50 * time.Millisecond)
	if after := runtime.NumGoroutine(); after-before > 5 {
		t.Errorf("goroutine leak after cancellation: before=%d, after=%d", before, after)
	}
}
