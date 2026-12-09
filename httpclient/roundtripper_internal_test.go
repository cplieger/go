package httpclient

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

// White-box tests for unexported retry helpers whose arms the public doors
// cannot reach deterministically (NewRetryRoundTripper always sets a
// transport).

// TestSchedule_run_surfaces_sleep_error pins that an interrupted backoff
// sleep stops the loop with the context error after the pause hook ran, and
// that the stop is not reported as exhaustion. The context is canceled before
// the call, so SleepCtx returns at once (no scheduler race).
func TestSchedule_run_surfaces_sleep_error(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var attempts, pauses, settles int
	exhausted, err := schedule{attempts: 3, baseDelay: time.Second}.run(ctx,
		func(int) (bool, time.Duration) { attempts++; return false, 0 },
		func(retry int, _ time.Duration) {
			pauses++
			if retry != 1 {
				t.Errorf("pause retry = %d, want 1", retry)
			}
		},
		func(time.Duration) { settles++ })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("run(canceled ctx) err = %v, want errors.Is(err, context.Canceled)", err)
	}
	if exhausted {
		t.Error("run(canceled ctx) exhausted = true, want false")
	}
	if attempts != 1 || pauses != 1 || settles != 1 {
		t.Errorf("attempts, pauses, settles = %d, %d, %d, want 1, 1, 1", attempts, pauses, settles)
	}
}

// TestRetryRoundTripper_transport_defaults_when_next_nil pins the nil-transport
// fallback: a zero value and NewRetryRoundTripper(nil, ...) both send through
// one proxy-cleared transport that is not http.DefaultTransport.
func TestRetryRoundTripper_transport_defaults_when_next_nil(t *testing.T) {
	for name, rt := range map[string]*RetryRoundTripper{
		"zero value":                {},
		"NewRetryRoundTripper(nil)": NewRetryRoundTripper(nil, TransportConfig{}),
	} {
		got := rt.transport()
		if got == http.DefaultTransport {
			t.Errorf("%s: transport() is http.DefaultTransport, want a private clone", name)
		}
		tr, ok := got.(*http.Transport)
		if !ok || tr != sharedDirect {
			t.Errorf("%s: transport() = %T, want the shared direct transport", name, got)
			continue
		}
		if tr.Proxy != nil {
			t.Errorf("%s: transport() has a Proxy function, want none", name)
		}
	}
}

func TestNewRetryRoundTripper_panics_when_init_found_no_transport(t *testing.T) {
	saved := sharedDirect
	t.Cleanup(func() { sharedDirect = saved })
	sharedDirect = nil
	defer func() {
		msg, _ := recover().(string)
		if !strings.Contains(msg, "http.DefaultTransport was not *http.Transport") {
			t.Errorf("NewRetryRoundTripper panicked with %q, want the message naming http.DefaultTransport", msg)
		}
	}()
	NewRetryRoundTripper(nil, TransportConfig{})
}
