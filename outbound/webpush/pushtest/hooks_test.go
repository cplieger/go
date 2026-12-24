package pushtest

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/outbound/webpush"
	"github.com/cplieger/go/outbound/webpush/internal/testhook"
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

// TestSendCanceledDialLeavesNoIdleConnection ends the caller's context
// while the TLS dial still runs, so net/http keeps dialing (it detaches the
// dial from the request) and gets a connection no request uses. The peer
// then sends bytes on it: net/http logs bytes read on an idle HTTP/1
// connection through the standard logger (transport.go,
// readLoopPeekFailLocked), so the transport must close it, not pool it.
func TestSendCanceledDialLeavesNoIdleConnection(t *testing.T) {
	var logged bytes.Buffer
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(&logged)
	t.Cleanup(func() {
		log.SetOutput(prev)
		log.SetFlags(flags)
	})
	srv := NewServer(t)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{srv.certs.leaf}, NextProtos: []string{alpnHTTP1}, MinVersion: tls.VersionTLS12,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		if err := c.(*tls.Conn).Handshake(); err != nil {
			return
		}
		time.Sleep(300 * time.Millisecond)
		_, _ = io.WriteString(c, Marker)
		_, _ = io.Copy(io.Discard, c)
	}()
	slowDial := func(ctx context.Context, _, addr string) (net.Conn, error) {
		time.Sleep(300 * time.Millisecond)
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		var d net.Dialer
		c, err := d.DialContext(ctx, "tcp", ln.Addr().String())
		if err != nil {
			return nil, err
		}
		tc := tls.Client(c, &tls.Config{RootCAs: srv.roots, ServerName: host, NextProtos: []string{alpnHTTP1}, MinVersion: tls.VersionTLS12})
		if err := tc.HandshakeContext(ctx); err != nil {
			_ = c.Close()
			return nil, err
		}
		return tc, nil
	}
	v, err := testhook.NewSender(webpush.Config{Key: newKey(t), Contact: contact}, testhook.Hooks{DialTLS: slowDial, RootCAs: srv.roots})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := v.(*webpush.Sender).Send(ctx, Subscription(srv), webpush.Message{TTL: time.Minute}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Send error = %v, want context.DeadlineExceeded", err)
	}
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Error("the dialed connection is still open 3 s after the send ended")
	}
	if strings.Contains(logged.String(), Marker) {
		t.Errorf("marker in the standard logger: %s", logged.String())
	}
}
