package httpclient_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/cplieger/go/httpclient/v2"
)

// A server that swallows the connection costs one attempt, not the call: the time of
// the dialer is this package's own. The end of the caller's time stays final.
func TestMarkOwnTimeout(t *testing.T) {
	t.Parallel()
	expired := &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}
	past, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	stopped, stop := context.WithCancel(t.Context())
	stop()
	later, cancelLater := context.WithTimeout(t.Context(), time.Hour)
	defer cancelLater()
	soon, cancelSoon := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancelSoon()
	for name, c := range map[string]struct {
		ctx    context.Context //nolint:containedctx // a row of the table
		err    error
		marked bool
	}{
		"the dialer's time":                      {t.Context(), expired, true},
		"the dialer's time, the caller has more": {later, expired, true},
		"the caller's time":                      {past, expired, false},
		"a part of the caller's short time":      {soon, expired, false},
		"a call that was stopped":                {stopped, expired, false},
		"another fault":                          {t.Context(), &net.OpError{Op: "dial", Err: errors.New("no")}, false},
	} {
		_, err := httpclient.MarkOwnTimeout(func(context.Context, string, string) (net.Conn, error) { return nil, c.err })(c.ctx, "tcp", "x:1")
		if got := httpclient.IsAttemptTimeout(err); got != c.marked || !errors.Is(err, c.err) {
			t.Errorf("%s: marked %v, want %v; error %v", name, got, c.marked, err)
		}
	}
}

// Every transport this package builds counts its own time to connect as one attempt,
// and leaves a dialer of the app alone. Not parallel: it shortens that time.
func TestTransport_countsItsOwnTimeToConnect(t *testing.T) {
	httpclient.SetDialTimeout(t, time.Nanosecond)
	own := httpclient.WithDialContext((&net.Dialer{Timeout: time.Nanosecond}).DialContext)
	for name, build := range transportBuilders(t) {
		for of, tr := range map[string]*http.Transport{"its dialer": build(), "the app's dialer": build(own)} {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://192.0.2.1/", http.NoBody)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := tr.RoundTrip(req)
			if err == nil {
				_ = resp.Body.Close()
			}
			if got, want := httpclient.IsAttemptTimeout(err), of == "its dialer"; got != want || httpclient.IsTransient(err) != want {
				t.Errorf("%s, %s: marked %v, want %v: %v", name, of, got, want, err)
			}
		}
	}
}

// The retry loop goes on after such an attempt, and ends with the caller's time. Not
// parallel: it shortens the time to connect.
func TestGetBytes_triesASwallowedConnectionAgain(t *testing.T) {
	httpclient.SetDialTimeout(t, time.Nanosecond)
	for tries, d := range map[int]time.Duration{3: time.Hour, 1: 200 * time.Millisecond} {
		ctx, cancel := context.WithTimeout(t.Context(), d)
		var seen int
		_, err := httpclient.GetBytes(ctx, httpclient.New(0), "http://192.0.2.1/", httpclient.WithMaxAttempts(3), httpclient.WithLogger(slog.New(slog.DiscardHandler)),
			httpclient.WithBaseDelay(map[int]time.Duration{3: time.Millisecond, 1: time.Hour}[tries]), httpclient.WithObserver(httpclient.Observer{Attempt: func(httpclient.Attempt) { seen++ }}))
		cancel()
		if err == nil || seen != tries {
			t.Errorf("with %v left: %d tries (%v), want %d", d, seen, err, tries)
		}
	}
}

// A real dialer whose time is over before it can connect: its error reads as the
// caller's deadline until it is marked, and is tried again once it is.
func TestMarkOwnTimeout_ofARealDialer(t *testing.T) {
	t.Parallel()
	dial := (&net.Dialer{Deadline: time.Unix(1, 0)}).DialContext
	_, plain := dial(t.Context(), "tcp", "192.0.2.1:80")
	_, marked := httpclient.MarkOwnTimeout(dial)(t.Context(), "tcp", "192.0.2.1:80")
	if httpclient.IsTransient(plain) || !httpclient.IsTransient(marked) || httpclient.CauseOf(marked) != httpclient.CauseTimeout {
		t.Errorf("transient: plain %v, marked %v (%v); want only the marked one", httpclient.IsTransient(plain), httpclient.IsTransient(marked), marked)
	}
}

// However deep a fault is wrapped, its log-safe form gets the same verdicts.
func TestLogSafeError_agreesWhenDeep(t *testing.T) {
	t.Parallel()
	for _, leaf := range []error{
		httpclient.AttemptTimeout(os.ErrDeadlineExceeded), httpclient.Permanent(errors.New("no")), httpclient.NewStatusError(503, 0), &net.DNSError{IsTimeout: true},
	} {
		err := leaf
		for depth := 1; depth <= 70; depth++ {
			err = fmt.Errorf("deeper: %w", err)
			safe := httpclient.LogSafeError(err)
			if httpclient.IsTransient(safe) != httpclient.IsTransient(err) || httpclient.CauseOf(safe) != httpclient.CauseOf(err) || httpclient.IsAttemptTimeout(safe) != httpclient.IsAttemptTimeout(err) {
				t.Fatalf("%T under %d wrappers: transient %v and %v, cause %v and %v", leaf, depth, httpclient.IsTransient(err), httpclient.IsTransient(safe), httpclient.CauseOf(err), httpclient.CauseOf(safe))
			}
		}
	}
}
