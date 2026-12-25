package webpush

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/cplieger/go/outbound/ssrf"
)

func TestOutcome(t *testing.T) {
	tests := []struct {
		status int
		want   Outcome
	}{
		{100, Rejected},
		{101, Rejected},
		{200, Accepted},
		{201, Accepted},
		{202, Accepted},
		{204, Accepted},
		{299, Accepted},
		{301, Rejected},
		{302, Rejected},
		{307, Rejected},
		{308, Rejected},
		{400, Rejected},
		{401, Unauthorized},
		{403, Unauthorized},
		{404, Gone},
		{406, Limited},
		{410, Gone},
		{413, TooLarge},
		{418, Rejected},
		{429, Limited},
		{499, Rejected},
		{500, Unavailable},
		{502, Unavailable},
		{503, Unavailable},
		{599, Unavailable},
		{600, Rejected},
	}
	for _, tt := range tests {
		t.Run(strconv.Itoa(tt.status), func(t *testing.T) {
			if got := outcome(tt.status); got != tt.want {
				t.Errorf("outcome(%d) = %d, want %d", tt.status, got, tt.want)
			}
		})
	}
}

func TestCauseName(t *testing.T) {
	proxyErr := func(r ssrf.ProxyReason) error { return &ssrf.ProxyError{Reason: r} }
	tests := []struct {
		err    error
		name   string
		reason Reason
		cause  string
	}{
		{name: "proxy scheme refused", err: proxyErr(ssrf.ProxySchemeRefused), reason: ReasonProxy, cause: "scheme_refused"},
		{name: "proxy invalid URL", err: proxyErr(ssrf.ProxyInvalidURL), reason: ReasonProxy, cause: "invalid_url"},
		{name: "proxy func failed", err: proxyErr(ssrf.ProxyFuncFailed), reason: ReasonProxy, cause: "func_failed"},
		{name: "proxy auth required", err: proxyErr(ssrf.ProxyAuthRequired), reason: ReasonProxy, cause: "auth_required"},
		{name: "proxy fixed host invalid", err: proxyErr(ssrf.ProxyFixedHostInvalid), reason: ReasonProxy, cause: "fixed_host_invalid"},
		{name: "proxy dial failed", err: proxyErr(ssrf.ProxyDialFailed), reason: ReasonTransport, cause: "dial_failed"},
		{name: "proxy timeout", err: proxyErr(ssrf.ProxyTimeout), reason: ReasonTransport, cause: "timeout"},
		{name: "proxy unavailable", err: proxyErr(ssrf.ProxyUnavailable), reason: ReasonTransport, cause: "unavailable"},
		{name: "wrapped proxy error", err: fmt.Errorf("dial: %w", proxyErr(ssrf.ProxyAuthRequired)), reason: ReasonProxy, cause: "auth_required"},
		{name: "ssrf refusal", err: ssrf.NewError(ssrf.KindNonPublicIP, "refused", nil), reason: ReasonTransport, cause: "non_public_ip"},
		{name: "bare EOF", err: io.EOF, reason: ReasonTransport, cause: "reset"},
		{name: "unexpected EOF", err: io.ErrUnexpectedEOF, reason: ReasonTransport, cause: "reset"},
		{name: "canceled", err: context.Canceled, reason: ReasonTransport, cause: "canceled"},
		{name: "wrapped canceled", err: fmt.Errorf("dial: %w", context.Canceled), reason: ReasonTransport, cause: "canceled"},
		{name: "deadline", err: context.DeadlineExceeded, reason: ReasonTransport, cause: "timeout"},
		{name: "unnamed", err: errors.New("something else"), reason: ReasonTransport, cause: "unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, name := causeName(tt.err)
			if r != tt.reason || name != tt.cause {
				t.Errorf("causeName = %s, %q, want %s, %q", r, name, tt.reason, tt.cause)
			}
		})
	}
}

func TestRequest(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s := testSender(t, &now)
	p, a := testKeys(t)
	endpoint := "https://fcm.googleapis.com/fcm/send/x?token=y"
	tg, e := checkSubscription(Subscription{Endpoint: endpoint, P256dh: p, Auth: a})
	if e != nil {
		t.Fatal(e)
	}
	t.Run("all headers", func(t *testing.T) {
		m := Message{Payload: []byte("hi"), TTL: 1900 * time.Millisecond, Urgency: UrgencyHigh, Topic: "t1"}
		req, err := s.request(context.Background(), endpoint, tg, m)
		if err != nil {
			t.Fatal(err)
		}
		if req.Method != http.MethodPost || req.URL.String() != endpoint || !req.Close {
			t.Errorf("request = %s %s Close %v, want POST %s Close true", req.Method, req.URL, req.Close, endpoint)
		}
		want := map[string]string{
			"Content-Encoding": "aes128gcm",
			"Content-Type":     "application/octet-stream",
			"Ttl":              "1",
			"Urgency":          "high",
			"Topic":            "t1",
		}
		for k, v := range want {
			if got := req.Header.Get(k); got != v {
				t.Errorf("%s = %q, want %q", k, got, v)
			}
		}
		if _, k := splitAuth(t, req.Header.Get("Authorization")); k != s.PublicKey() {
			t.Errorf("Authorization k = %q, want PublicKey()", k)
		}
		if req.ContentLength != headerLen+1024+tagLen {
			t.Errorf("ContentLength = %d, want %d", req.ContentLength, headerLen+1024+tagLen)
		}
	})
	t.Run("no urgency or topic", func(t *testing.T) {
		req, err := s.request(context.Background(), endpoint, tg, Message{TTL: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"Urgency", "Topic"} {
			if _, ok := req.Header[k]; ok {
				t.Errorf("%s header sent for a zero value", k)
			}
		}
		if got := req.Header.Get("TTL"); got != "3600" {
			t.Errorf("TTL = %q, want 3600", got)
		}
	})
}

func TestTransportDialsTLSWithoutProxy(t *testing.T) {
	s, err := New(Config{Key: testKey(t), Contact: testContact})
	if err != nil {
		t.Fatal(err)
	}
	if s.transport.DialTLSContext == nil {
		t.Fatal("DialTLSContext is nil with Config.Proxy nil: net/http's handshake would run outside the connect budget")
	}
	if s.transport.Proxy != nil {
		t.Error("transport.Proxy is set: webpush must never read the environment's proxy")
	}
}
