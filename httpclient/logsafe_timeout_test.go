package httpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const (
	timeoutCanary = "tok3n-t1me0ut"
	timedOut      = "request timed out"
)

// trailerBody is a response body whose trailer the transport already refused:
// once the request's context is done, a read returns the refusal, which
// quotes the line the peer sent.
type trailerBody struct{ ctx context.Context }

func (b trailerBody) Read([]byte) (int, error) {
	<-b.ctx.Done()
	return 0, textproto.ProtocolError("malformed MIME header line: " + timeoutCanary)
}

func (trailerBody) Close() error { return nil }

type trailerTransport struct{}

func (trailerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: trailerBody{r.Context()}, Request: r}, nil
}

// bodyTimeoutError returns the error a body read gets from an http.Client
// whose Timeout fired before the body's own error came back: net/http's
// timeout error, which copies that error's text and unwraps to nothing.
func bodyTimeoutError(t *testing.T) error {
	t.Helper()
	var readErr error
	synctest.Test(t, func(t *testing.T) {
		client := &http.Client{Timeout: time.Second, Transport: trailerTransport{}}
		resp, err := client.Get("http://peer.example/")
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		defer resp.Body.Close()
		time.Sleep(2 * time.Second)
		_, readErr = io.ReadAll(resp.Body)
	})
	if readErr == nil || !strings.Contains(readErr.Error(), timeoutCanary) || errors.Unwrap(readErr) != nil {
		t.Fatalf("premise gone: the body read returned %v, want net/http's timeout error over the trailer refusal", readErr)
	}
	return readErr
}

// renderings is every way a log line or a wrapper renders err.
func renderings(t *testing.T, err error) []string {
	t.Helper()
	var buf strings.Builder
	slog.New(slog.NewJSONHandler(&buf, nil)).Error("call failed", "err", err)
	js, jerr := json.Marshal(err)
	if jerr != nil {
		t.Fatalf("json.Marshal: %v", jerr)
	}
	return []string{
		err.Error(), fmt.Sprintf("%v", err), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err),
		fmt.Sprintf("%q", err), fmt.Sprintf("read body: %v", err), buf.String(), string(js),
	}
}

func assertTimeout(t *testing.T, got error) {
	t.Helper()
	if !errors.Is(got, context.DeadlineExceeded) {
		t.Errorf("errors.Is(%v, context.DeadlineExceeded) = false, want true", got)
	}
	if timeout, ok := got.(interface{ Timeout() bool }); !ok || !timeout.Timeout() {
		t.Errorf("LogSafeError = %#v reports no timeout itself", got)
	}
	if CauseOf(got) != CauseTimeout {
		t.Errorf("CauseOf = %v, want %v", CauseOf(got), CauseTimeout)
	}
}

func TestLogSafeError_body_timeout_renders_no_peer_text(t *testing.T) {
	t.Parallel()
	got := LogSafeError(bodyTimeoutError(t))
	if got.Error() != timedOut {
		t.Errorf("LogSafeError = %q, want %q", got, timedOut)
	}
	for _, r := range renderings(t, got) {
		if strings.Contains(r, timeoutCanary) {
			t.Errorf("a rendering of LogSafeError carries the peer text: %s", r)
		}
	}
	assertTimeout(t, got)
	if again := LogSafeError(got); again.Error() != timedOut {
		t.Errorf("LogSafeError twice = %q, want %q", again, timedOut)
	}
}

// foreignTimeout is a net.Error timeout of a type this package does not know,
// which unwraps to nothing and whose exported field a JSON encoder renders.
type foreignTimeout struct{ Msg string }

func (e foreignTimeout) Error() string { return e.Msg }
func (foreignTimeout) Timeout() bool   { return true }
func (foreignTimeout) Temporary() bool { return false }
func (foreignTimeout) Is(target error) bool {
	return target == context.DeadlineExceeded //nolint:errorlint // net/http's timeout error answers the same way
}

// notTimeout is the same shape whose Timeout reports false.
type notTimeout struct{ Msg string }

func (e notTimeout) Error() string { return e.Msg }
func (notTimeout) Timeout() bool   { return false }
func (notTimeout) Temporary() bool { return false }

func TestLogSafeError_timeout_leaf_renderings(t *testing.T) {
	t.Parallel()
	operand := foreignTimeout{"read " + timeoutCanary + ": stalled"}
	if js, _ := json.Marshal(operand); !strings.Contains(string(js), timeoutCanary) {
		t.Fatalf("premise gone: %s does not render the canary", js)
	}
	fixedBody := foreignTimeout{"context deadline exceeded (Client.Timeout or context cancellation while reading body)"}
	cases := []struct {
		name string
		in   error
		want string
	}{
		{"unknown timeout with an operand", operand, timedOut},
		{"the same under a wrapper", fmt.Errorf("read body: %w", operand), timedOut},
		{"the same under a *url.Error", &url.Error{Op: "Get", URL: "https://api.example/x", Err: operand}, timedOut},
		{"the same under a mark", MarkTransient(operand), timedOut},
		{"a connection deadline", &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}, timedOut},
		{"a wrapper over the context deadline", &net.OpError{Op: "dial", Net: "tcp", Err: context.DeadlineExceeded}, "dial tcp: context deadline exceeded"},
		{"a timeout that is not one", notTimeout{"stale " + timeoutCanary}, "stale " + timeoutCanary},
		{"Client.Timeout over a context error", fixedBody, fixedBody.Msg},
		{"the context deadline", context.DeadlineExceeded, "context deadline exceeded"},
		{"this package's class over a timeout", newDiag(classTransport, operand), classTransport},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := LogSafeError(tc.in)
			if got.Error() != tc.want {
				t.Errorf("LogSafeError = %q, want %q", got, tc.want)
			}
			if tc.want != timedOut {
				return
			}
			for _, r := range renderings(t, got) {
				if strings.Contains(r, timeoutCanary) {
					t.Errorf("a rendering of LogSafeError carries the operand: %s", r)
				}
			}
			if errors.Is(tc.in, context.DeadlineExceeded) && !errors.Is(got, context.DeadlineExceeded) {
				t.Errorf("LogSafeError = %v lost errors.Is(context.DeadlineExceeded)", got)
			}
			if netErr, ok := errors.AsType[net.Error](got); !ok || !netErr.Timeout() {
				t.Errorf("LogSafeError = %v reports no timeout", got)
			}
		})
	}
}
