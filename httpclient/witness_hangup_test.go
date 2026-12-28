package httpclient

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// hangUpServer accepts each connection and closes it at once, as a proxy that restarts
// does in the TLS handshake. It counts them.
func hangUpServer(t *testing.T) (addr string, conns *atomic.Int32) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	conns = new(atomic.Int32)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			conns.Add(1)
			// The client hello is read first: closing over unread bytes sends a reset,
			// which is another error than the end of the stream this test is about.
			_, _ = c.Read(make([]byte, 4096))
			_ = c.Close()
		}
	}()
	return l.Addr().String(), conns
}

type throughTripper struct{ next http.RoundTripper }

func (t throughTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.next.RoundTrip(req)
}

func TestWitnessSendKeepsAHangUpRetried(t *testing.T) {
	tests := map[string]func(http.RoundTripper) http.RoundTripper{
		"retry over the transport": func(next http.RoundTripper) http.RoundTripper {
			return next
		},
		"retry over a witness": WitnessSend,
		"retry over a round tripper over a witness": func(next http.RoundTripper) http.RoundTripper {
			return throughTripper{WitnessSend(next)}
		},
		"retry over a witness over a witness": func(next http.RoundTripper) http.RoundTripper {
			return WitnessSend(throughTripper{WitnessSend(next)})
		},
	}
	for name, layers := range tests {
		t.Run(name, func(t *testing.T) {
			addr, conns := hangUpServer(t)
			transport := &http.Transport{}
			defer transport.CloseIdleConnections()
			client := &http.Client{Transport: NewRetryRoundTripper(layers(transport), TransportConfig{MaxAttempts: 3, BaseDelay: time.Millisecond})}
			resp, err := client.Get("https://" + addr)
			if err == nil {
				_ = resp.Body.Close()
				t.Fatal("no error from a server that hangs up")
			}
			if got := conns.Load(); got != 3 {
				t.Errorf("connections = %d, want 3; the error is %v", got, err)
			}
			if !errors.Is(err, io.EOF) {
				t.Errorf("error %v is no io.EOF", err)
			}
			if !Unsent(err) {
				t.Errorf("Unsent(%v) = false, want true", err)
			}
		})
	}
}

func TestWitnessSendKeepsAHangUpRetriedByDo(t *testing.T) {
	for name, layer := range map[string]func(http.RoundTripper) http.RoundTripper{
		"the transport": func(next http.RoundTripper) http.RoundTripper { return next },
		"a witness":     WitnessSend,
	} {
		t.Run(name, func(t *testing.T) {
			addr, conns := hangUpServer(t)
			transport := &http.Transport{}
			defer transport.CloseIdleConnections()
			client := &http.Client{Transport: layer(transport)}
			_, err := Do(t.Context(), func(ctx context.Context) (struct{}, error) {
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+addr, http.NoBody)
				if err != nil {
					return struct{}{}, err
				}
				resp, err := client.Do(req)
				if err == nil {
					err = resp.Body.Close()
				}
				return struct{}{}, err
			}, WithMaxAttempts(3), WithBaseDelay(time.Millisecond))
			if got := conns.Load(); got != 3 {
				t.Errorf("connections = %d, want 3; the error is %v", got, err)
			}
			if !IsTransient(err) {
				t.Errorf("IsTransient(%v) = false, want true", err)
			}
		})
	}
}
