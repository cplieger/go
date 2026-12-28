package httpclient

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type closeSpy struct {
	io.Reader
	closed atomic.Bool
}

func (c *closeSpy) Close() error {
	c.closed.Store(true)
	return nil
}

// A write whose context ended before it was sent has provably not run.
func TestWitnessSend_contextEndedBefore(t *testing.T) {
	var served atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { served.Add(1) }))
	defer srv.Close()
	cause := errors.New("the person left")
	ends := map[string]struct {
		end  func(context.Context) context.Context
		want error
	}{
		"canceled": {func(ctx context.Context) context.Context {
			ctx, cancel := context.WithCancel(ctx)
			cancel()
			return ctx
		}, context.Canceled},
		"canceled with a cause": {func(ctx context.Context) context.Context {
			ctx, cancel := context.WithCancelCause(ctx)
			cancel(cause)
			return ctx
		}, context.Canceled},
		"past its deadline": {func(ctx context.Context) context.Context {
			ctx, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
			cancel()
			return ctx
		}, context.DeadlineExceeded},
	}
	layers := map[string]func(http.RoundTripper) http.RoundTripper{
		"a witness": WitnessSend,
		"a round tripper over a witness": func(next http.RoundTripper) http.RoundTripper {
			return WitnessSend(throughTripper{WitnessSend(next)})
		},
		"a retry": func(next http.RoundTripper) http.RoundTripper {
			return NewRetryRoundTripper(next, TransportConfig{})
		},
	}
	for name, end := range ends {
		for over, layer := range layers {
			t.Run(name+" over "+over, func(t *testing.T) {
				transport := &http.Transport{}
				defer transport.CloseIdleConnections()
				body := &closeSpy{Reader: strings.NewReader("write")}
				req, err := http.NewRequestWithContext(end.end(t.Context()), http.MethodPost, srv.URL, body)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := layer(transport).RoundTrip(req)
				if err == nil {
					_ = resp.Body.Close()
					t.Fatal("RoundTrip answers under an ended context")
				}
				if !errors.Is(err, end.want) || errors.Is(err, cause) {
					t.Errorf("error %v, want %v alone", err, end.want)
				}
				if !Unsent(err) {
					t.Errorf("Unsent(%v) = false, want true", err)
				}
				if !body.closed.Load() {
					t.Error("the body stays open")
				}
			})
		}
	}
	if n := served.Load(); n != 0 {
		t.Errorf("the server saw %d requests, want none", n)
	}
}

// A try that left decides for the call, also when the next one was never sent.
func TestUnsent_canceledAfterATryThatLeft(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var served atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		served.Add(1)
		panic(http.ErrAbortHandler)
	}))
	defer srv.Close()
	rt := NewRetryRoundTripper(&http.Transport{DisableKeepAlives: true}, TransportConfig{
		MaxAttempts: 3, BaseDelay: time.Nanosecond, RetryNonIdempotent: true,
		PrepareRetry: func(*http.Request) error { cancel(); return nil },
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, strings.NewReader("write"))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := rt.RoundTrip(req)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("RoundTrip answers")
	}
	if served.Load() != 1 || Unsent(err) {
		t.Errorf("the server saw %d tries, Unsent(%v) = %v, want 1 and false", served.Load(), err, Unsent(err))
	}
}

// The end of a call between two tries keeps the proof of the tries before it.
func TestUnsent_endedBetweenTries(t *testing.T) {
	answering := func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}, Body: http.NoBody, Request: req}, nil
	}
	always := func(context.Context, *http.Response, error) (bool, error) { return true, nil }
	for name, c := range map[string]struct {
		next  http.RoundTripper
		check CheckRetry
		want  bool
	}{
		"in the wait after a refused connection": {refusedTransport(), nil, true},
		"in the wait after an answer":            {roundTripperFunc(answering), nil, false},
		"by a policy that would go on":           {refusedTransport(), always, true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			rt := NewRetryRoundTripper(c.next, TransportConfig{
				MaxAttempts: 3, BaseDelay: time.Hour, RetryNonIdempotent: true, CheckRetry: c.check,
				OnRetry: func(int, *http.Request, *http.Response, error) { cancel() },
			})
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://app.example/", http.NoBody)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := rt.RoundTrip(req)
			if err == nil {
				_ = resp.Body.Close()
				t.Fatal("RoundTrip answers")
			}
			if !errors.Is(err, context.Canceled) || Unsent(err) != c.want {
				t.Errorf("Unsent(%v) = %v, want %v and context.Canceled", err, Unsent(err), c.want)
			}
		})
	}
}

func refusedTransport() http.RoundTripper {
	return &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	}}
}

// Of an error too large to read whole nothing is proven.
func TestUnsent_errorTooLarge(t *testing.T) {
	proof := error(&sendError{Err: syscall.ECONNREFUSED})
	small, large := []error{proof}, []error{proof}
	for range 200 {
		large = append(large, errors.New("another"))
	}
	if err := errors.Join(small...); !Unsent(err) {
		t.Errorf("Unsent(%v) = false, want true", err)
	}
	if Unsent(errors.Join(large...)) {
		t.Error("Unsent = true for an error that is not read whole")
	}
}
