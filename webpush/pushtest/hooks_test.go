package pushtest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cplieger/go/webpush"
	"github.com/cplieger/go/webpush/internal/testhook"
)

// timedSender is NewSender's Sender with its per-Send bound set to bound.
func timedSender(t *testing.T, s *Server, bound time.Duration) *webpush.Sender {
	t.Helper()
	v, err := testhook.NewSender(webpush.Config{Key: newKey(t), Contact: contact},
		testhook.Hooks{DialTLS: s.dialTLS, RootCAs: s.roots, SendTimeout: bound})
	if err != nil {
		t.Fatal(err)
	}
	return v.(*webpush.Sender)
}

func TestSendBound(t *testing.T) {
	srv := NewServer(t)
	srv.SetMode(ModeNeverAnswer)
	start := time.Now()
	_, err := timedSender(t, srv, 200*time.Millisecond).Send(t.Context(), Subscription(srv), webpush.Message{TTL: time.Minute})
	elapsed := time.Since(start)
	e, ok := errors.AsType[*webpush.Error](err)
	if !ok || e.Reason != webpush.ReasonTransport || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Send error = %v, want transport and context.DeadlineExceeded", err)
	}
	if elapsed > 1200*time.Millisecond {
		t.Errorf("Send returned after %v, want within the 200 ms bound plus 1 s", elapsed)
	}
}

// TestSendConnectBudget stalls the TLS handshake under a 30 s caller
// deadline and a 30 s per-Send bound: the 5 s connect budget ends it.
func TestSendConnectBudget(t *testing.T) {
	srv := NewServer(t)
	srv.SetMode(ModeStallHandshake)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	start := time.Now()
	_, err := timedSender(t, srv, 30*time.Second).Send(ctx, Subscription(srv), webpush.Message{TTL: time.Minute})
	elapsed := time.Since(start)
	e, ok := errors.AsType[*webpush.Error](err)
	if !ok || e.Reason != webpush.ReasonTransport || e.Cause() != "timeout" {
		t.Errorf("Send error = %v, want transport: timeout", err)
	}
	if elapsed > 6*time.Second {
		t.Errorf("Send returned after %v, want by 6 s", elapsed)
	}
}
