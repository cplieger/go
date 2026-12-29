package webpush_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/ssrf/v2"
	"github.com/cplieger/go/webpush"
	"github.com/cplieger/go/webpush/internal/testhook"
	"github.com/cplieger/go/webpush/pushtest"
)

// markedSubscription puts pushtest.Marker in the endpoint's path and query.
func markedSubscription(srv *pushtest.Server) webpush.Subscription {
	sub := pushtest.Subscription(srv)
	sub.Endpoint = "https://fcm.googleapis.com/fcm/send/" + pushtest.Marker + "?m=" + pushtest.Marker
	return sub
}

// closedPortDial is a TLS dial to a loopback port nothing listens on.
func closedPortDial(t *testing.T) func(context.Context, string, string) (net.Conn, error) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	addr := c.LocalAddr().String() // held by the connection, and nothing listens there
	return func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
}

// captureLog sends the standard logger, and slog's default handler that
// writes through it, to a buffer until the test ends.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	t.Cleanup(func() {
		log.SetOutput(prev)
		log.SetFlags(flags)
	})
	return &buf
}

// TestSendFailuresHideEndpoint sends to an endpoint holding the marker,
// through every failure kind, the peer's own marker bytes included, and
// checks no rendering, no reachable error type and no standard-logger line
// holds it.
func TestSendFailuresHideEndpoint(t *testing.T) {
	tests := []struct {
		send func(t *testing.T, srv *pushtest.Server) (webpush.Result, error)
		name string
	}{
		{name: "timeout", send: func(t *testing.T, srv *pushtest.Server) (webpush.Result, error) {
			srv.SetMode(pushtest.ModeNeverAnswer)
			ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
			defer cancel()
			return newSender(t, srv).Send(ctx, markedSubscription(srv), message)
		}},
		{name: "refused connection", send: func(t *testing.T, srv *pushtest.Server) (webpush.Result, error) {
			v, err := testhook.NewSender(webpush.Config{Key: p256Key(t), Contact: contact}, testhook.Hooks{DialTLS: closedPortDial(t)})
			if err != nil {
				t.Fatal(err)
			}
			return v.(*webpush.Sender).Send(t.Context(), markedSubscription(srv), message)
		}},
		{name: "certificate for another name", send: func(t *testing.T, srv *pushtest.Server) (webpush.Result, error) {
			srv.SetMode(pushtest.ModeWrongName)
			return newSender(t, srv).Send(t.Context(), markedSubscription(srv), message)
		}},
		{name: "proxy failure", send: func(t *testing.T, srv *pushtest.Server) (webpush.Result, error) {
			p := pushtest.NewProxy(t, srv)
			p.SetStatus(http.StatusBadGateway)
			return proxiedSender(t, srv, p).Send(t.Context(), markedSubscription(srv), message)
		}},
		{name: "malformed status line", send: func(t *testing.T, srv *pushtest.Server) (webpush.Result, error) {
			srv.SetMode(pushtest.ModeMalformedStatus)
			return newSender(t, srv).Send(t.Context(), markedSubscription(srv), message)
		}},
		{name: "GOAWAY debug data", send: func(t *testing.T, srv *pushtest.Server) (webpush.Result, error) {
			srv.SetMode(pushtest.ModeGoAway)
			return newSender(t, srv).Send(t.Context(), markedSubscription(srv), message)
		}},
		{name: "Location with a control byte", send: func(t *testing.T, srv *pushtest.Server) (webpush.Result, error) {
			srv.SetMode(pushtest.ModeControlByteLocation)
			return newSender(t, srv).Send(t.Context(), markedSubscription(srv), message)
		}},
		{name: "Location not a URL", send: func(t *testing.T, srv *pushtest.Server) (webpush.Result, error) {
			srv.SetAnswer(pushtest.Answer{Status: http.StatusFound, Location: "https://%zz/" + pushtest.Marker})
			return newSender(t, srv).Send(t.Context(), markedSubscription(srv), message)
		}},
		{name: "bytes after the answer", send: func(t *testing.T, srv *pushtest.Server) (webpush.Result, error) {
			srv.SetMode(pushtest.ModeBytesAfterAnswer)
			return newSender(t, srv).Send(t.Context(), markedSubscription(srv), message)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logged := captureLog(t)
			srv := pushtest.NewServer(t)
			res, err := tt.send(t, srv)
			if s := fmt.Sprintf("%#v", res); strings.Contains(s, pushtest.Marker) {
				t.Errorf("marker in the Result: %s", s)
			}
			if err != nil {
				assertHidden(t, err)
			}
			// The server closes its side once it reads the client's FIN, so
			// every byte the client could log has arrived by then.
			waitClosed(t, srv, 5*time.Second)
			if strings.Contains(logged.String(), pushtest.Marker) {
				t.Errorf("marker in the standard logger: %s", logged)
			}
		})
	}
}

func assertHidden(t *testing.T, err error) {
	t.Helper()
	var js bytes.Buffer
	slog.New(slog.NewJSONHandler(&js, nil)).Error("send", "err", err)
	renderings := map[string]string{
		"Error()": err.Error(),
		"%v":      fmt.Sprintf("%v", err),
		"%+v":     fmt.Sprintf("%+v", err),
		"%#v":     fmt.Sprintf("%#v", err),
		"%s":      fmt.Sprintf("%s", err),
		"%q":      fmt.Sprintf("%q", err),
		"slog":    js.String(),
	}
	for name, s := range renderings {
		if strings.Contains(s, pushtest.Marker) {
			t.Errorf("marker in %s: %s", name, s)
		}
	}
	if u := errors.Unwrap(err); u != nil {
		t.Errorf("errors.Unwrap = %T, want nil", u)
	}
	for name, ok := range map[string]bool{
		"*url.Error":                        as[*url.Error](err),
		"*net.OpError":                      as[*net.OpError](err),
		"*net.DNSError":                     as[*net.DNSError](err),
		"*tls.CertificateVerificationError": as[*tls.CertificateVerificationError](err),
		"x509.HostnameError":                as[x509.HostnameError](err),
		"*ssrf.Error":                       as[*ssrf.Error](err),
		"*ssrf.ProxyError":                  as[*ssrf.ProxyError](err),
	} {
		if ok {
			t.Errorf("errors.As found a %s behind the *Error", name)
		}
	}
}

func as[T error](err error) bool {
	_, ok := errors.AsType[T](err)
	return ok
}
