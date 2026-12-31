package httpclient_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/core/slogx/capture"
	"github.com/cplieger/go/httpclient/v2"
)

// always is a transport that gives one answer again and again: err, or a response.
type always struct {
	err         error
	body, after string
	code, sent  int
}

func (a *always) RoundTrip(*http.Request) (*http.Response, error) {
	a.sent++
	if a.err != nil {
		return nil, a.err
	}
	return &http.Response{StatusCode: a.code, Header: http.Header{"Retry-After": {a.after}}, Body: io.NopCloser(strings.NewReader(a.body))}, nil
}

var errRefused = &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}

// A deadline that comes before the next attempt gives the last failure at once, with its
// cause, from each of the three doors.
func TestDeadline_beforeTheNextAttempt(t *testing.T) {
	doors := map[string]func(ctx context.Context, next http.RoundTripper) error{
		"Do": func(ctx context.Context, next http.RoundTripper) error {
			_, err := httpclient.Do(ctx, func(context.Context) (int, error) {
				resp, err := next.RoundTrip(nil)
				if err != nil {
					return 0, err
				}
				return resp.StatusCode, resp.Body.Close()
			}, httpclient.WithBaseDelay(8*time.Second))
			return err
		},
		"GetBytes": func(ctx context.Context, next http.RoundTripper) error {
			_, err := httpclient.GetBytes(ctx, &http.Client{Transport: next, CheckRedirect: httpclient.DefaultRedirectPolicy}, "http://jellyfin.example/", httpclient.WithBaseDelay(8*time.Second))
			return err
		},
		"NewRetry": func(ctx context.Context, next http.RoundTripper) error {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://jellyfin.example/", http.NoBody)
			if err != nil {
				return err
			}
			resp, err := httpclient.NewRetry(next, httpclient.DefaultRedirectPolicy, httpclient.TransportConfig{BaseDelay: 8 * time.Second}).Do(req)
			if err != nil {
				return err
			}
			return resp.Body.Close()
		},
	}
	for name, door := range doors {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
				defer cancel()
				next := &always{err: errRefused}
				start := time.Now()
				err := door(ctx, next)
				if got := httpclient.CauseOf(err); got != httpclient.CauseRefused {
					t.Errorf("the cause is %v (%v), want refused", got, err)
				}
				if errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("%v says that the deadline ended the call", err)
				}
				if waited := time.Since(start); waited != 0 || next.sent != 1 {
					t.Errorf("%d attempts and %v of waiting, want one and none", next.sent, waited)
				}
			})
		})
	}
}

// With time enough the next attempt runs. A deadline during an attempt, and a context that
// somebody cancels while the client waits, end the call as before.
func TestDeadline_elseUnchanged(t *testing.T) {
	try := func(ctx context.Context, fn func(ctx context.Context) (int, error)) error {
		_, err := httpclient.Do(ctx, fn, httpclient.WithBaseDelay(8*time.Second))
		return err
	}
	fails := func(context.Context) (int, error) { return 0, errRefused }
	t.Run("time enough", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			n := 0
			if err := try(ctx, func(context.Context) (int, error) { n++; return fails(ctx) }); httpclient.CauseOf(err) != httpclient.CauseRefused || n != 3 {
				t.Errorf("%d attempts, %v, want three", n, err)
			}
		})
	})
	t.Run("the deadline ends an attempt", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			if err := try(ctx, func(ctx context.Context) (int, error) { <-ctx.Done(); return fails(ctx) }); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%v, want the deadline", err)
			}
		})
	})
	t.Run("somebody cancels during the wait", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
			time.AfterFunc(time.Second, cancel)
			if err := try(ctx, fails); !errors.Is(err, context.Canceled) {
				t.Errorf("%v, want the cancellation", err)
			}
		})
	})
	t.Run("cancelled before, and the deadline is near", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			cancel()
			_, err := httpclient.Do(ctx, func(context.Context) (int, error) {
				return 0, &httpclient.StatusError{Code: http.StatusTooManyRequests}
			}, httpclient.WithRateLimitOnly(time.Minute))
			if !errors.Is(err, context.Canceled) {
				t.Errorf("%v, want the cancellation", err)
			}
		})
	})
}

// A server that asks for a longer wait than the caller has: the retrying client hands on its
// answer, whole, and does not wait for the deadline.
func TestDeadline_theLastAnswerComesBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://jellyfin.example/", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		next := &always{code: http.StatusServiceUnavailable, body: "back in a minute", after: "60"}
		retries := 0
		start := time.Now()
		resp, err := httpclient.NewRetry(next, httpclient.DefaultRedirectPolicy, httpclient.TransportConfig{OnRetry: func(int, *http.Request, *http.Response, error) { retries++ }}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil || string(body) != "back in a minute" || resp.StatusCode != http.StatusServiceUnavailable {
			t.Errorf("status %d, body %q, %v", resp.StatusCode, body, err)
		}
		if waited := time.Since(start); waited != 0 || next.sent != 1 || retries != 0 {
			t.Errorf("%d attempts, %d told as retried, %v of waiting", next.sent, retries, waited)
		}
		_ = resp.Body.Close()
	})
}

// The line for the end names the attempts that were made.
func TestDeadline_theLineCountsWhatWasMade(t *testing.T) {
	opts := []httpclient.Option{httpclient.WithBaseDelay(8 * time.Second), httpclient.WithMaxAttempts(9)}
	for line, call := range map[string]func(ctx context.Context, log httpclient.Option) error{
		"httpclient: retries exhausted": func(ctx context.Context, log httpclient.Option) error {
			_, err := httpclient.Do(ctx, func(context.Context) (int, error) { return 0, errRefused }, opts[0], opts[1], log)
			return err
		},
		"http retries exhausted": func(ctx context.Context, log httpclient.Option) error {
			client := &http.Client{Transport: &always{err: errRefused}, CheckRedirect: httpclient.DefaultRedirectPolicy}
			_, err := httpclient.GetBytes(ctx, client, "http://jellyfin.example/", opts[0], opts[1], log)
			return err
		},
	} {
		t.Run(line, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				log, rec := capture.New()
				ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
				defer cancel()
				if err := call(ctx, httpclient.WithLogger(log)); httpclient.CauseOf(err) != httpclient.CauseRefused {
					t.Fatal(err)
				}
				if n := rec.Count(line); n != 1 || !rec.HasAttr(capture.Message(line), "attempts", "2") {
					t.Errorf("%d lines, %q, want one with 2 attempts", n, rec.Messages())
				}
			})
		})
	}
}
