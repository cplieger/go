package httpclient_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/httpclient/v2"
)

// post sends one POST with a body that can be sent again.
func post(ctx context.Context, t *testing.T, rt http.RoundTripper, target string) error {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Idempotency-Key", "k")
	resp, err := rt.RoundTrip(req) //nolint:bodyclose // DrainClose below closes it
	if err == nil {
		httpclient.DrainClose(resp.Body)
	}
	return err
}

// deadAddress is the address of a listener that is closed.
func deadAddress(t *testing.T) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return "http://" + ln.Addr().String()
}

// hangUp is a server that reads a request and closes the connection.
func hangUp(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestUnsent(t *testing.T) {
	t.Parallel()
	untrusted := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(untrusted.Close)
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	quick := httpclient.TransportConfig{BaseDelay: time.Nanosecond}
	for name, wrap := range map[string]func(http.RoundTripper) http.RoundTripper{
		"WitnessSend": httpclient.WitnessSend,
		"the retries": func(next http.RoundTripper) http.RoundTripper { return httpclient.NewRetryRoundTripper(next, quick) },
		"the retries over both": func(next http.RoundTripper) http.RoundTripper {
			return httpclient.NewRetryRoundTripper(httpclient.WitnessSend(next), quick)
		},
	} {
		for what, c := range map[string]struct {
			ctx    context.Context
			next   http.RoundTripper
			target string
			want   bool
		}{
			"nobody listens":           {target: deadAddress(t), want: true},
			"a certificate is refused": {target: untrusted.URL, want: true},
			"the server hangs up":      {target: hangUp(t), want: false},
			"another transport": {next: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, errors.New("no trace")
			}), target: "http://app.example", want: false},
			"the context had ended": {ctx: ended, target: deadAddress(t), want: false},
		} {
			ctx, next := c.ctx, c.next
			if ctx == nil {
				ctx = t.Context()
			}
			if next == nil {
				next = httpclient.Transport()
			}
			err := post(ctx, t, wrap(next), c.target)
			if got := httpclient.Unsent(err); err == nil || got != c.want {
				t.Errorf("%s, %s: Unsent(%v) = %v, want %v", name, what, err, got, c.want)
			}
			if err != nil && httpclient.Unsent(&url.Error{Op: "Post", URL: "x", Err: err}) != c.want {
				t.Errorf("%s, %s: http.Client's wrapper hides the answer", name, what)
			}
		}
	}
	if httpclient.Unsent(nil) || httpclient.Unsent(errors.New("mine")) {
		t.Error("Unsent = true for an error nobody watched")
	}
}

// The mark changes neither the text nor the verdicts of what it marks.
func TestUnsent_keepsTheError(t *testing.T) {
	t.Parallel()
	target := deadAddress(t)
	plain := post(t.Context(), t, httpclient.Transport(), target)
	marked := post(t.Context(), t, httpclient.WitnessSend(httpclient.Transport()), target)
	if plain.Error() != marked.Error() || httpclient.CauseOf(marked) != httpclient.CauseRefused || !httpclient.IsTransient(marked) {
		t.Errorf("%v became %v, cause %v, transient %v", plain, marked, httpclient.CauseOf(marked), httpclient.IsTransient(marked))
	}
	if !httpclient.Unsent(httpclient.LogSafeError(marked)) {
		t.Error("LogSafeError lost the answer")
	}
}

// Several tries are unsent only when each of them was.
func TestUnsent_overSeveralTries(t *testing.T) {
	t.Parallel()
	dead, reads := deadAddress(t), hangUp(t)
	for name, c := range map[string]struct {
		targets []string
		want    bool
	}{
		"none left":            {targets: []string{dead, dead}, want: true},
		"the first left":       {targets: []string{reads, dead}, want: false},
		"the last left":        {targets: []string{dead, reads}, want: false},
		"the one between left": {targets: []string{dead, reads, dead}, want: false},
	} {
		for below, wrap := range map[string]func(http.RoundTripper) http.RoundTripper{
			"a transport": func(rt http.RoundTripper) http.RoundTripper { return rt },
			"a witness":   httpclient.WitnessSend,
		} {
			tries := 0
			next := wrap(httpclient.Transport())
			var last httpclient.Attempt
			rt := httpclient.NewRetryRoundTripper(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				u, err := url.Parse(c.targets[tries])
				if err != nil {
					return nil, err
				}
				tries++
				r = r.Clone(r.Context())
				r.URL = u
				return next.RoundTrip(r)
			}), httpclient.TransportConfig{
				BaseDelay: time.Nanosecond, MaxAttempts: len(c.targets),
				Observer: httpclient.Observer{Attempt: func(a httpclient.Attempt) { last = a }},
			})
			err := post(t.Context(), t, rt, "http://app.example")
			if tries != len(c.targets) || httpclient.Unsent(err) != c.want || httpclient.Unsent(last.Err) != c.want {
				t.Errorf("%s over %s: after %d tries Unsent(%v) = %v, want %v", name, below, tries, err, httpclient.Unsent(err), c.want)
			}
		}
	}
}

// A redirect's second hop follows a request that was answered.
func TestUnsent_afterARedirect(t *testing.T) {
	t.Parallel()
	dead := deadAddress(t)
	srv := httptest.NewServer(http.RedirectHandler(dead, http.StatusSeeOther))
	defer srv.Close()
	for name, rt := range map[string]http.RoundTripper{
		"WitnessSend": httpclient.WitnessSend(httpclient.Transport()),
		"the retries": httpclient.NewRetryRoundTripper(nil, httpclient.TransportConfig{MaxAttempts: -1}),
	} {
		client := &http.Client{Transport: rt}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, strings.NewReader("x"))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		if httpclient.CauseOf(err) != httpclient.CauseRefused || httpclient.Unsent(err) {
			t.Errorf("%s: %v, Unsent = %v; want the second hop's refusal and no proof", name, err, httpclient.Unsent(err))
		}
	}
}

// A call that is cancelled while net/http writes its headers never counts as unsent
// when the server got it.
func TestUnsent_whileCancelled(t *testing.T) {
	t.Parallel()
	for name, http2 := range map[string]bool{"HTTP/1.1": false, "HTTP/2": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var ran sync.Map
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				ran.Store(r.Header.Get("X-Call"), true)
				_, _ = io.Copy(io.Discard, r.Body)
			}))
			srv.EnableHTTP2 = http2
			srv.StartTLS()
			t.Cleanup(srv.Close)
			rt := httpclient.WitnessSend(srv.Client().Transport)
			var unsent []string
			for i := range 1500 {
				ctx, cancel := context.WithCancel(t.Context())
				var once atomic.Bool
				ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) {
					if once.CompareAndSwap(false, true) {
						go cancel()
					}
				}})
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, strings.NewReader("x"))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("X-Call", strconv.Itoa(i))
				resp, err := rt.RoundTrip(req) //nolint:bodyclose // DrainClose below closes it
				if err == nil {
					httpclient.DrainClose(resp.Body)
				}
				if httpclient.Unsent(err) {
					unsent = append(unsent, req.Header.Get("X-Call"))
				}
				cancel()
			}
			srv.Close() // waits for the handlers
			for _, call := range unsent {
				if _, ok := ran.Load(call); ok {
					t.Errorf("call %s ran, and its error says that it never left", call)
				}
			}
		})
	}
}
