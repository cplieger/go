package httpclient_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/cplieger/go/httpclient/v2"
)

// stalledTLSOrigin accepts TCP and never answers the TLS ClientHello.
func stalledTLSOrigin(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(10 * time.Second))
				_, _ = io.Copy(io.Discard, c)
			}()
		}
	}()
	return ln.Addr().String()
}

// retryClient is NewRetry over a clone of the default transport whose TLS
// handshake gives up after 100ms.
func retryClient(t *testing.T, cfg httpclient.TransportConfig) *http.Client {
	t.Helper()
	tr, err := httpclient.CloneDefaultTransport()
	if err != nil {
		t.Fatal(err)
	}
	tr.TLSHandshakeTimeout = 100 * time.Millisecond
	return httpclient.NewRetry(tr, httpclient.DefaultRedirectPolicy, cfg)
}

// markingBase is a base round tripper that fails every request with err.
func markingBase(err error) http.RoundTripper {
	return roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, err })
}

// urlTimeoutCase is one failure a raw client.Do on a retry client returns,
// with what the *url.Error around it must report.
type urlTimeoutCase struct {
	client    func(t *testing.T) *http.Client
	target    func(t *testing.T) string
	cause     string
	timeout   bool
	transient bool
	elapsed   bool
}

func urlTimeoutCases() map[string]urlTimeoutCase {
	timedOut := os.ErrDeadlineExceeded
	notTimedOut := errors.New("policy said no")
	stalled := func(t *testing.T) string { return "https://" + stalledTLSOrigin(t) }
	closed := func(t *testing.T) string { return "http://" + closedPort(t) }
	checkRetry := func(err error) func(t *testing.T) *http.Client {
		return func(t *testing.T) *http.Client {
			return retryClient(t, httpclient.TransportConfig{CheckRetry: func(context.Context, *http.Response, error) (bool, error) {
				return false, err
			}})
		}
	}
	base := func(err error) func(t *testing.T) *http.Client {
		return func(*testing.T) *http.Client {
			return httpclient.NewRetry(markingBase(err), httpclient.DefaultRedirectPolicy, httpclient.TransportConfig{MaxAttempts: -1})
		}
	}
	origin := func(*testing.T) string { return "http://origin.test/" }
	return map[string]urlTimeoutCase{
		"stalled origin handshake, retries exhausted": {
			client: func(t *testing.T) *http.Client {
				return retryClient(t, httpclient.TransportConfig{MaxAttempts: 2, BaseDelay: time.Millisecond})
			},
			target: stalled, cause: "timeout", timeout: true, transient: true,
		},
		"stalled origin handshake, MaxElapsedTime stop": {
			client: func(t *testing.T) *http.Client {
				return retryClient(t, httpclient.TransportConfig{
					MaxAttempts: 3, BaseDelay: time.Second, MaxElapsedTime: 300 * time.Millisecond,
				})
			},
			target: stalled, cause: "timeout", timeout: true, transient: true, elapsed: true,
		},
		"refused origin": {
			client: func(t *testing.T) *http.Client { return retryClient(t, httpclient.TransportConfig{MaxAttempts: -1}) },
			target: closed, cause: "refused", transient: true,
		},
		"CheckRetry failing with a timeout": {client: checkRetry(timedOut), target: closed, cause: "timeout", timeout: true, transient: true},
		"CheckRetry failing otherwise":      {client: checkRetry(notTimedOut), target: closed, cause: "unknown"},
		"base returning Permanent over a timeout": {
			client: base(httpclient.Permanent(timedOut)), target: origin, cause: "timeout", timeout: true,
		},
		"base returning Permanent over another failure": {client: base(httpclient.Permanent(notTimedOut)), target: origin, cause: "unknown"},
		"base returning MarkTransient over a timeout": {
			client: base(httpclient.MarkTransient(timedOut)), target: origin, cause: "timeout", timeout: true, transient: true,
		},
		"base returning MarkTransient over another failure": {
			client: base(httpclient.MarkTransient(notTimedOut)), target: origin, cause: "unknown", transient: true,
		},
		"base returning AttemptTimeout over a timeout": {
			client: base(httpclient.AttemptTimeout(timedOut)), target: origin, cause: "timeout", timeout: true, transient: true,
		},
		"base returning AttemptTimeout over another failure": {
			client: base(httpclient.AttemptTimeout(notTimedOut)), target: origin, cause: "unknown", transient: true,
		},
	}
}

// A raw client.Do on a retry client reports a timed-out attempt through
// (*url.Error).Timeout, which asks the error it holds and walks no chain, so
// each httpclient error RoundTrip can return answers it for its cause.
func TestRetryRoundTripper_url_error_Timeout_reads_the_cause(t *testing.T) {
	for name, tc := range urlTimeoutCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := get(t, tc.client(t), tc.target(t))
			urlErr, ok := errors.AsType[*url.Error](err)
			if !ok {
				t.Fatalf("client.Do's error %q is no *url.Error", httpclient.LogSafeError(err))
			}
			if got := urlErr.Timeout(); got != tc.timeout {
				t.Errorf("(*url.Error).Timeout() = %v, want %v", got, tc.timeout)
			}
			if got := httpclient.CauseOf(err).String(); got != tc.cause {
				t.Errorf("CauseOf = %s, want %s", got, tc.cause)
			}
			if got := httpclient.IsTransient(err); got != tc.transient {
				t.Errorf("IsTransient = %v, want %v", got, tc.transient)
			}
			if got := errors.Is(err, httpclient.ErrMaxElapsed); got != tc.elapsed {
				t.Errorf("errors.Is(err, ErrMaxElapsed) = %v, want %v", got, tc.elapsed)
			}
		})
	}
}
