package httpclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// asOnly hands its value to As alone, as an adapter that keeps a cause out
// of its chain does.
type asOnly struct{ v error }

func (asOnly) Error() string        { return canaryText }
func (a asOnly) As(target any) bool { return errors.As(a.v, target) }

// isOnly answers Is for its value alone.
type isOnly struct{ v error }

func (isOnly) Error() string          { return canaryText }
func (a isOnly) Is(target error) bool { return errors.Is(a.v, target) }

// asAndUnwrap hands its child to both As and Unwrap.
type asAndUnwrap struct{ child error }

func (asAndUnwrap) Error() string        { return canaryText }
func (w asAndUnwrap) As(target any) bool { return errors.As(w.child, target) }
func (w asAndUnwrap) Unwrap() error      { return w.child }

// yesAs says yes to every As and sets nothing.
type yesAs struct{}

func (yesAs) Error() string { return canaryText }
func (yesAs) As(any) bool   { return true }

func refusedDial() error {
	return &net.OpError{Op: "proxyconnect", Net: "tcp", Err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}}
}

// inForms is err raw, under a caller's wrapper, and reduced.
func inForms(err error) map[string]error {
	return map[string]error{"raw": err, "wrapped": &words{text: canaryText, err: err}, "reduced": LogSafeError(err)}
}

// A refusing status or a proxy's refusal in any branch of a join refuses the
// retry, whichever branch comes first (lead ruling 7806). Parity with
// v2.0.0-dev.20: the "a reset and a 401" and "a 503 and a reset" rows, and
// the reversed order of the rows whose refusal then comes first.
func TestIsTransientRefusesWhenAnyBranchRefuses(t *testing.T) {
	t.Parallel()
	reset := func() error { return &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET} }
	status := func(code int) func() error { return func() error { return NewStatusError(code, 0) } }
	proxy := func(r ProxyConnectReason) func() error { return func() error { return &ProxyConnectError{reason: r} } }
	for _, tc := range []struct {
		name          string
		first, second func() error
		transient     bool
	}{
		{"a 503 and a 401", status(http.StatusServiceUnavailable), status(http.StatusUnauthorized), false},
		{"a 503 and a 403", status(http.StatusServiceUnavailable), status(http.StatusForbidden), false},
		{"a 503 and a 429", status(http.StatusServiceUnavailable), status(http.StatusTooManyRequests), false},
		{"a reset and a 401", reset, status(http.StatusUnauthorized), false},
		{"a proxy failing on its side and a refusing one", proxy(ProxyUnavailable), proxy(ProxyRefused), false},
		{"a refused proxy dial and a proxy asking for a login", refusedDial, proxy(ProxyAuthRequired), false},
		{"a 503 and a reset", status(http.StatusServiceUnavailable), reset, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for order, in := range map[string]error{"in order": errors.Join(tc.first(), tc.second()), "reversed": errors.Join(tc.second(), tc.first())} {
				for form, e := range inForms(in) {
					if IsTransient(e) != tc.transient {
						t.Errorf("%s, %s: IsTransient = %v, want %v", order, form, IsTransient(e), tc.transient)
					}
				}
			}
		})
	}
}

// A failover transport that joins a refused proxy dial ahead of a proxy's
// login refusal is not retried (the regression of v2.0.0-dev.20).
func TestRetryRoundTripperDoesNotRetryAProxyRefusalAfterADialFailure(t *testing.T) {
	t.Parallel()
	attempts := 0
	rt := NewRetryRoundTripper(roundTripperFunc(func(*http.Request) (*http.Response, error) {
		attempts++
		return nil, &words{text: canaryText, err: errors.Join(refusedDial(), &ProxyConnectError{reason: ProxyAuthRequired})}
	}), TransportConfig{MaxAttempts: 3, BaseDelay: time.Millisecond})
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://feed.example/", http.NoBody)
	_, err := rt.RoundTrip(req) //nolint:bodyclose // error path, no body
	if attempts != 1 || err == nil {
		t.Errorf("attempts = %d (err %v), want one: a branch refused", attempts, err)
	}
}

// With a rate-limit option, a 429 beside a 401 is not retried, and without
// one a 429 in any branch is not retried either.
func TestDoRateLimitsReadEveryBranch(t *testing.T) {
	t.Parallel()
	status := func(code int) func() error { return func() error { return NewStatusError(code, 0) } }
	refused := func() error { return &ProxyConnectError{reason: ProxyRefused} }
	retry, only := []DoOption{WithRateLimitRetry(time.Millisecond)}, []DoOption{WithRateLimitOnly(time.Millisecond)}
	for _, tc := range []struct {
		name          string
		opts          []DoOption
		first, second func() error
		attempts      int
	}{
		{"retry a 429 beside a 401", retry, status(http.StatusTooManyRequests), status(http.StatusUnauthorized), 1},
		{"only a 429 beside a 403", only, status(http.StatusTooManyRequests), status(http.StatusForbidden), 1},
		{"retry a 429 beside a proxy refusal", retry, status(http.StatusTooManyRequests), refused, 1},
		{"only a 429 beside a proxy refusal", only, status(http.StatusTooManyRequests), refused, 1},
		{"retry a 429 beside a 503", retry, status(http.StatusServiceUnavailable), status(http.StatusTooManyRequests), 3},
		{"no option, a 429 beside a 503", nil, status(http.StatusServiceUnavailable), status(http.StatusTooManyRequests), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for order, in := range map[string][2]func() error{"in order": {tc.first, tc.second}, "reversed": {tc.second, tc.first}} {
				attempts := 0
				opts := append([]DoOption{WithMaxAttempts(3), WithBaseDelay(time.Millisecond), WithLogger(slog.New(slog.DiscardHandler))}, tc.opts...)
				_, _ = Do(t.Context(), func(context.Context) (int, error) {
					attempts++
					return 0, errors.Join(in[0](), in[1]())
				}, opts...)
				if attempts != tc.attempts {
					t.Errorf("%s: attempts = %d, want %d", order, attempts, tc.attempts)
				}
			}
		})
	}
}

// The classifiers read what an error hands out through As or Is alone, judged
// only for the question of the type asked.
func TestClassifiersReadAliases(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		in        error
		cause     Cause
		transient bool
	}{
		{"a hang-up behind As", asOnly{&url.Error{Op: "Get", URL: "http://feed.example/", Err: io.EOF}}, CauseReset, true},
		{"a TLS alert behind the second of two As adapters", errors.Join(
			asOnly{&net.OpError{Op: "read", Net: "tcp", Err: errors.New(canaryText)}},
			asOnly{&net.OpError{Op: "remote error", Net: "tcp", Err: errors.New(canaryText)}},
		), CauseTLS, false},
		{"a 401 behind As", asOnly{NewStatusError(http.StatusUnauthorized, 0)}, CauseUnknown, false},
		{"a proxy refusal behind As", asOnly{&ProxyConnectError{reason: ProxyRefused}}, CauseUnknown, false},
		{"a deadline handed out as a net.Error", asOnly{context.DeadlineExceeded}, CauseTimeout, true},
		{"an operation handed out as a net.Error answers by its own Timeout", asOnly{&net.OpError{
			Op: "read", Net: "tcp", Err: &words{text: canaryText, err: bodyTimeout{}},
		}}, CauseUnknown, false},
		{"a zero-valued record header refusal behind As", asOnly{tls.RecordHeaderError{}}, CauseTLS, false},
		{"an unexpected EOF behind Is", isOnly{io.ErrUnexpectedEOF}, CauseReset, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for form, e := range inForms(tc.in) {
				if CauseOf(e) != tc.cause || IsTransient(e) != tc.transient {
					t.Errorf("%s: CauseOf = %s, IsTransient = %v, want %s and %v", form, CauseOf(e), IsTransient(e), tc.cause, tc.transient)
				}
			}
		})
	}
	if reduced := LogSafeError(asOnly{context.DeadlineExceeded}); errors.Is(reduced, context.DeadlineExceeded) {
		t.Errorf("a deadline handed out by As alone reads errors.Is true after the reduction")
	}
}

// Every sentinel a reduction keeps keeps a foreign error's own Is answer for
// it, so errors.Is answers on the result what it answered on the input.
func TestReductionKeepsEverySentinelsIsAnswer(t *testing.T) {
	t.Parallel()
	for _, s := range keptErrors {
		if got := LogSafeError(isOnly{s}); !errors.Is(got, s) {
			t.Errorf("errors.Is(LogSafeError(isOnly{%v}), %v) = false, want true", s, s)
		}
	}
	if got := LogSafeError(isOnly{io.ErrUnexpectedEOF}); errors.Is(got, io.EOF) {
		t.Errorf("the reduction answers errors.Is for a sentinel its input did not match")
	}
}

// A proxy func that fails with an error matching io.ErrUnexpectedEOF through
// its own Is still matches it on the error the transport returns.
func TestRetryRoundTripperKeepsAProxyFuncsSentinel(t *testing.T) {
	t.Parallel()
	rt := NewRetryRoundTripper(Transport(WithProxy(func(*http.Request) (*url.URL, error) {
		return nil, isOnly{io.ErrUnexpectedEOF}
	})), TransportConfig{MaxAttempts: -1})
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://feed.example/", http.NoBody)
	_, err := rt.RoundTrip(req) //nolint:bodyclose // error path, no body
	if !errors.Is(err, io.ErrUnexpectedEOF) || CauseOf(err) != CauseReset {
		t.Errorf("RoundTrip err = %v: errors.Is %v, CauseOf %s, want the sentinel and reset", err,
			errors.Is(err, io.ErrUnexpectedEOF), CauseOf(err))
	}
}

// One walk asks a value it meets twice, in two branches or through both its
// parent's As and Unwrap, once.
func TestWalkAsksEachValueOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		build func(c *calls) error
		// unwraps is how often the child's Unwrap runs: the As adapter's own
		// errors.As calls also walk it.
		unwraps int
	}{
		{"a shared branch", func(c *calls) error {
			shared := &loud{c: c, timeout: true}
			return errors.Join(shared, &words{text: canaryText, err: shared})
		}, 1},
		{"a child behind As and Unwrap", func(c *calls) error { return asAndUnwrap{&loud{c: c, timeout: true}} }, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := &calls{}
			in := tc.build(c)
			if CauseOf(in) != CauseTimeout || c.timeout != 1 || c.transient != 1 {
				t.Errorf("CauseOf asked %+v, want Timeout and IsTransient once", *c)
			}
			*c = calls{}
			got := LogSafeError(in)
			if c.timeout != 1 || c.transient != 1 || tc.unwraps >= 0 && c.unwrap != tc.unwraps || CauseOf(got) != CauseTimeout {
				t.Errorf("the reduction asked %+v, want each once, and CauseOf %s timeout", *c, CauseOf(got))
			}
		})
	}
}

// A walk stops at its budget and never retries what it could not read whole,
// and a malformed answer is no answer.
func TestWalkIsBoundedAndGuarded(t *testing.T) {
	t.Parallel()
	resets := make([]error, 2*scanBudget)
	for i := range resets {
		resets[i] = &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	}
	wide := errors.Join(resets...)
	for form, e := range map[string]error{"raw": wide, "reduced": LogSafeError(wide)} {
		if CauseOf(e) != CauseReset || IsTransient(e) {
			t.Errorf("a join wider than the budget, %s: CauseOf = %s, IsTransient = %v, want reset and false", form, CauseOf(e), IsTransient(e))
		}
	}
	// A yes leaves a pointer or interface target nil, which is no answer; a
	// value-typed target (the x509 and TLS refusals) takes the yes as errors.As
	// does.
	for form, e := range inForms(yesAs{}) {
		if CauseOf(e) != CauseTLS || IsTransient(e) || IsPermanent(e) || IsAttemptTimeout(e) {
			t.Errorf("an As that says yes and sets nothing, %s: CauseOf = %s, IsTransient = %v, IsPermanent = %v",
				form, CauseOf(e), IsTransient(e), IsPermanent(e))
		}
	}
	nilText := reflect.Zero(reflect.TypeOf(errors.New(""))).Interface().(error)
	socks := &net.OpError{Op: "socks connect", Net: "tcp", Err: nilText}
	if got := LogSafeError(socks); got == nil || CauseOf(socks) != CauseUnknown {
		t.Errorf("a SOCKS5 failure with a nil text: LogSafeError = %v, CauseOf = %s", got, CauseOf(socks))
	}
}

// A cyclic error ends every classifier and Do: an Unwrap that returns its own
// error, and a *url.Error that holds itself.
func TestRawCyclesEnd(t *testing.T) {
	t.Parallel()
	n := 0
	self := selfWrap{n: &n}
	if CauseOf(self) != CauseUnknown || n != 1 {
		t.Errorf("CauseOf over a cycle = %s after %d unwraps, want unknown after one", CauseOf(self), n)
	}
	if IsTransient(self) || IsPermanent(self) || IsAttemptTimeout(self) || LogSafeError(self).Error() != classTransport {
		t.Errorf("a cycle read as retryable or a mark")
	}
	u := &url.Error{Op: "Get", URL: "http://feed.example/"}
	u.Err = u
	attempts := 0
	_, err := Do(t.Context(), func(context.Context) (int, error) { attempts++; return 0, u },
		WithMaxAttempts(2), WithBaseDelay(time.Millisecond), WithLogger(slog.New(slog.DiscardHandler)),
		WithObserver(Observer{Attempt: func(Attempt) {}, Outcome: func(Outcome) {}}))
	if err == nil || attempts != 1 {
		t.Errorf("Do over a cyclic *url.Error: attempts = %d, err nil %v", attempts, err == nil)
	}
}

// A copy errors.As hands out is the caller's to change: the reduction keeps
// its own.
func TestReducedNetworkCopiesAreDetached(t *testing.T) {
	t.Parallel()
	got := LogSafeError(&url.Error{Op: "Get", URL: "http://feed.example/", Err: &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}})
	first, ok := errors.AsType[*net.OpError](got)
	if !ok {
		t.Fatalf("LogSafeError = %v, want a *net.OpError copy", got)
	}
	first.Err = errors.New("edited")
	second, _ := errors.AsType[*net.OpError](got)
	if second == first || !errors.Is(second.Err, syscall.ECONNRESET) || CauseOf(got) != CauseReset {
		t.Errorf("an edit of one copy reached the reduction: %v", second.Err)
	}
}

// A join that a TLS refusal or an oversized body ends is not retried for a
// timeout or a reset beside it: the retry reads CauseOf's cause. These rows
// also pass on v2.0.0-dev.20; they pin the order.
func TestIsTransientFollowsTheSelectedCause(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		in   error
		want Cause
	}{
		{"a certificate refusal and a timeout", errors.Join(x509.UnknownAuthorityError{}, bodyTimeout{}), CauseTLS},
		{"an oversized body and a reset", errors.Join(&http.MaxBytesError{Limit: 1}, syscall.ECONNRESET), CauseTooLarge},
	} {
		for form, e := range inForms(tc.in) {
			if CauseOf(e) != tc.want || IsTransient(e) {
				t.Errorf("%s, %s: CauseOf = %s, IsTransient = %v, want %s and false", tc.name, form, CauseOf(e), IsTransient(e), tc.want)
			}
		}
	}
}

// stalledServer answers no headers until the request ends, over HTTP/1.1 or
// HTTP/2, and reports the protocol each request came in on.
func stalledServer(t *testing.T, h2 bool) (srv *httptest.Server, tr *http.Transport, major *atomic.Int32) {
	t.Helper()
	major = new(atomic.Int32)
	srv = httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		major.Store(int32(r.ProtoMajor))
		<-r.Context().Done()
	}))
	srv.EnableHTTP2 = h2
	srv.StartTLS()
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	tr = Transport()
	tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return srv, tr, major
}

// net/http's response-header timeout of one round trip reads as an attempt
// timeout over HTTP/1.1 and HTTP/2 alike, on the error RoundTrip returns, the
// one CheckRetry gets, the observer's and GetBytes's; each keeps its own
// errors.Is answer for the deadline.
func TestHeaderTimeoutIsAnAttemptTimeoutOnEveryProtocol(t *testing.T) {
	t.Parallel()
	for name, h2 := range map[string]bool{"HTTP/1.1": false, "HTTP/2": true} {
		t.Run(strings.ReplaceAll(name, "/", " "), func(t *testing.T) {
			t.Parallel()
			srv, tr, major := stalledServer(t, h2)
			tr.ResponseHeaderTimeout = 50 * time.Millisecond
			var checked, observed error
			rt := NewRetryRoundTripper(tr, TransportConfig{
				MaxAttempts: 2,
				CheckRetry:  func(_ context.Context, _ *http.Response, err error) (bool, error) { checked = err; return false, nil },
				Observer:    Observer{Attempt: func(a Attempt) { observed = a.Err }},
			})
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
			_, err := rt.RoundTrip(req) //nolint:bodyclose // error path, no body
			if want := map[bool]int32{false: 1, true: 2}[h2]; major.Load() != want {
				t.Fatalf("the request came in over HTTP/%d, want HTTP/%d", major.Load(), want)
			}
			for label, e := range map[string]error{"returned": err, "checked": checked, "observed": observed} {
				if !IsAttemptTimeout(e) || !IsTransient(e) || errors.Is(e, context.DeadlineExceeded) != !h2 {
					t.Errorf("%s error %v: IsAttemptTimeout %v, IsTransient %v, errors.Is deadline %v",
						label, e, IsAttemptTimeout(e), IsTransient(e), errors.Is(e, context.DeadlineExceeded))
				}
			}
			_, err = GetBytes(t.Context(), &http.Client{Transport: tr}, srv.URL, WithMaxAttempts(1), WithLogger(slog.New(slog.DiscardHandler)))
			if !IsAttemptTimeout(err) {
				t.Errorf("GetBytes err %v: IsAttemptTimeout false", err)
			}
		})
	}
}

// A caller's deadline that ends the round trip first is not marked. Parity
// with v2.0.0-dev.20, which marks nothing.
func TestCallerDeadlineBeforeTheHeaderTimeoutIsNotMarked(t *testing.T) {
	t.Parallel()
	srv, tr, _ := stalledServer(t, false)
	tr.ResponseHeaderTimeout = time.Minute
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, http.NoBody)
	_, err := NewRetryRoundTripper(tr, TransportConfig{MaxAttempts: -1}).RoundTrip(req) //nolint:bodyclose // error path, no body
	if err == nil || IsAttemptTimeout(err) || IsTransient(err) {
		t.Errorf("RoundTrip err %v: IsAttemptTimeout %v, IsTransient %v, want neither", err, IsAttemptTimeout(err), IsTransient(err))
	}
}
