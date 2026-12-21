package httpclient

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strconv"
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

// says is an error of its own with an IsTransient verdict and a
// RetryAfterHint.
type says struct {
	transient bool
	wait      time.Duration
}

func (says) Error() string                   { return canaryText }
func (s says) IsTransient() bool             { return s.transient }
func (s says) RetryAfterHint() time.Duration { return s.wait }

// hintsAs has a RetryAfterHint of its own and hands out another error
// through As alone.
type hintsAs struct {
	wait  time.Duration
	other error
}

func (hintsAs) Error() string                   { return canaryText }
func (hintsAs) IsTransient() bool               { return true }
func (h hintsAs) RetryAfterHint() time.Duration { return h.wait }
func (h hintsAs) As(target any) bool            { return errors.As(h.other, target) }

// hintChain is a chain of RetryAfterHints n deep.
type hintChain struct{ next error }

func (hintChain) Error() string                 { return canaryText }
func (c hintChain) Unwrap() error               { return c.next }
func (hintChain) RetryAfterHint() time.Duration { return time.Second }

func hintChainOf(n int) error {
	e := errors.New(canaryText)
	for range n {
		e = hintChain{next: e}
	}
	return e
}

// refuses wraps an error with an IsTransient verdict that says no.
type refuses struct{ err error }

func (refuses) Error() string     { return canaryText }
func (r refuses) Unwrap() error   { return r.err }
func (refuses) IsTransient() bool { return false }

func refusedDial() error {
	return &net.OpError{Op: "proxyconnect", Net: "tcp", Err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}}
}

func inForms(err error) map[string]error {
	return map[string]error{
		"raw": err, "wrapped": &words{text: canaryText, err: err}, "forwarded": asAndUnwrap{err},
		"reduced": LogSafeError(err), "forwarded, reduced": LogSafeError(asAndUnwrap{err}),
	}
}

// A status the client would not retry alone, a proxy's refusal or a verdict
// that says no in any branch of a join refuses the retry, whichever branch
// comes first.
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
		{"a 503 and a 404", status(http.StatusServiceUnavailable), status(http.StatusNotFound), false},
		{"a 503 and a 501", status(http.StatusServiceUnavailable), status(http.StatusNotImplemented), false},
		{"a marked reset and a 410", func() error { return MarkTransient(reset()) }, status(http.StatusGone), false},
		{"a 503 and a verdict that says no", status(http.StatusServiceUnavailable), func() error { return says{} }, false},
		{"a mark and a verdict that says no", func() error { return MarkTransient(errors.New(canaryText)) }, func() error { return says{} }, false},
		{"a 503 and a 408", status(http.StatusServiceUnavailable), status(http.StatusRequestTimeout), true},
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
// login refusal is not retried.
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

// A mark stands over the verdict of the error it wraps, never over a status
// the client would not retry alone, and a verdict over a mark stands over it.
func TestMarkTransientStandsOverTheVerdictBelowIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		in        error
		transient bool
	}{
		{"a verdict that says no", MarkTransient(says{}), true},
		{"a mark under a verdict that says no", refuses{MarkTransient(errors.New(canaryText))}, false},
		{"a 503", MarkTransient(NewStatusError(http.StatusServiceUnavailable, 0)), true},
		{"a 404", MarkTransient(NewStatusError(http.StatusNotFound, 0)), false},
		{"a 501", MarkTransient(NewStatusError(http.StatusNotImplemented, 0)), false},
	} {
		for form, e := range inForms(tc.in) {
			if IsTransient(e) != tc.transient {
				t.Errorf("%s, %s: IsTransient = %v, want %v", tc.name, form, IsTransient(e), tc.transient)
			}
		}
	}
}

// Do, GetBytes and the retry round tripper each refuse the retry of a join
// holding a status the client would not retry alone or a verdict that says
// no, in either order and under an adapter whose As forwards to the join.
func TestEveryDoorRefusesWhenAnyBranchRefuses(t *testing.T) {
	t.Parallel()
	unavailable := func() error { return NewStatusError(http.StatusServiceUnavailable, 0) }
	for name, pair := range map[string][2]func() error{
		"a 503 and a 404":                  {unavailable, func() error { return NewStatusError(http.StatusNotFound, 0) }},
		"a 503 and a verdict that says no": {unavailable, func() error { return &says{} }},
	} {
		for order, join := range map[string]func(retryable, refusal error) error{
			"in order":            func(a, b error) error { return errors.Join(a, b) },
			"reversed":            func(a, b error) error { return errors.Join(b, a) },
			"forwarded, in order": func(a, b error) error { return asAndUnwrap{errors.Join(a, b)} },
			"forwarded, reversed": func(a, b error) error { return asAndUnwrap{errors.Join(b, a)} },
		} {
			t.Run(name+", "+order, func(t *testing.T) {
				t.Parallel()
				var refusal error
				mk := func() error { refusal = pair[1](); return join(pair[0](), refusal) }
				quiet := WithLogger(slog.New(slog.DiscardHandler))
				calls := 0
				_, err := Do(t.Context(), func(context.Context) (int, error) { calls++; return 0, mk() },
					WithMaxAttempts(3), WithBaseDelay(time.Millisecond), quiet)
				if calls != 1 || !errors.Is(err, refusal) || IsTransient(err) {
					t.Errorf("Do: %d attempts, err %v; want 1 and the refusal", calls, err)
				}
				trips := 0
				failing := roundTripperFunc(func(*http.Request) (*http.Response, error) { trips++; return nil, mk() })
				_, err = GetBytes(t.Context(), &http.Client{Transport: failing}, "http://feed.example/",
					WithMaxAttempts(3), WithBaseDelay(time.Millisecond), quiet)
				if trips != 1 || !errors.Is(err, refusal) || IsTransient(err) {
					t.Errorf("GetBytes: %d round trips, err %v; want 1 and the refusal", trips, err)
				}
				trips = 0
				req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://feed.example/", http.NoBody)
				_, err = NewRetryRoundTripper(failing, TransportConfig{MaxAttempts: 3, BaseDelay: time.Millisecond}).RoundTrip(req) //nolint:bodyclose // error path, no body
				if trips != 1 || !errors.Is(err, refusal) || IsTransient(err) {
					t.Errorf("RetryRoundTripper: %d round trips, err %v; want 1 and the refusal", trips, err)
				}
			})
		}
	}
}

// The wait a retry honors is the longest the error carries, and the status Do
// reports and logs is the one that decides, whatever the order of a join.
func TestDoReadsWaitAndStatusWhateverTheOrder(t *testing.T) {
	t.Parallel()
	short, long := 2*time.Millisecond, 30*time.Millisecond
	for _, tc := range []struct {
		name          string
		opts          []DoOption
		first, second error
		wait          time.Duration // -1 for the backoff, which is not checked
		status        int
		retryAfter    time.Duration
		retried       bool
	}{
		{"two hints", nil, says{transient: true, wait: short}, says{transient: true, wait: long}, long, 0, long, true},
		{"two 429s", []DoOption{WithRateLimitRetry(time.Second)}, NewStatusError(http.StatusTooManyRequests, short), NewStatusError(http.StatusTooManyRequests, long), long, http.StatusTooManyRequests, long, true},
		{"a 503 and a 404", nil, NewStatusError(http.StatusServiceUnavailable, short), NewStatusError(http.StatusNotFound, 0), 0, http.StatusNotFound, 0, false},
		{"a 503 and a 500", nil, NewStatusError(http.StatusServiceUnavailable, short), NewStatusError(http.StatusInternalServerError, long), -1, http.StatusInternalServerError, long, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for order, in := range map[string]error{"in order": errors.Join(tc.first, tc.second), "reversed": errors.Join(tc.second, tc.first)} {
				var first *Attempt
				var logs bytes.Buffer
				record := WithObserver(Observer{Attempt: func(a Attempt) {
					if first == nil {
						first = &a
					}
				}})
				opts := []DoOption{WithMaxAttempts(2), WithBaseDelay(time.Millisecond), WithLogger(bufLogger(&logs)), record}
				_, _ = Do(t.Context(), func(context.Context) (int, error) { return 0, in }, append(opts, tc.opts...)...)
				if first == nil {
					t.Fatalf("%s: no attempt observed", order)
				}
				if first.Status != tc.status || first.RetryAfter != tc.retryAfter || tc.wait >= 0 && first.Wait != tc.wait {
					t.Errorf("%s: Status %d, RetryAfter %s, Wait %s; want %d, %s, %s", order, first.Status, first.RetryAfter, first.Wait, tc.status, tc.retryAfter, tc.wait)
				}
				line := strings.TrimSpace(retryLine(logs.String()))
				if tc.retried != strings.HasSuffix(line, " status="+strconv.Itoa(tc.status)) || !tc.retried && line != "" {
					t.Errorf("%s: the retry line %q, want status=%d (a retry: %v)", order, line, tc.status, tc.retried)
				}
			}
		})
	}
}

// A value's own RetryAfterHint is its wait, as errors.As finds it, over a
// longer one its As hands out, and the walk does not read that one: a chain
// longer than the walk's budget behind it leaves the branch beside it read.
func TestAValuesOwnHintStandsOverItsAsAnswer(t *testing.T) {
	t.Parallel()
	var first *Attempt
	attempts := 0
	_, _ = Do(t.Context(), func(context.Context) (int, error) {
		attempts++
		return 0, errors.Join(hintsAs{wait: 2 * time.Millisecond, other: hintChainOf(2 * scanBudget)}, says{transient: true})
	}, WithMaxAttempts(2), WithBaseDelay(time.Millisecond), WithLogger(slog.New(slog.DiscardHandler)),
		WithObserver(Observer{Attempt: func(a Attempt) {
			if first == nil {
				first = &a
			}
		}}))
	if attempts != 2 || first == nil || first.Wait != 2*time.Millisecond {
		t.Errorf("%d attempts, first %+v, want 2 attempts and a 2ms wait", attempts, first)
	}
}

func retryLine(logs string) string {
	for line := range strings.Lines(logs) {
		if strings.Contains(line, `msg="httpclient: request failed, retrying"`) {
			return line
		}
	}
	return ""
}

// A reduced join answers Transient and RetryAfterHint as its walk found them,
// whatever the order of its branches.
func TestReducedJoinAnswersAsItsWalk(t *testing.T) {
	t.Parallel()
	yes, no := says{transient: true, wait: time.Second}, says{wait: 2 * time.Second}
	for order, in := range map[string]error{"in order": errors.Join(yes, no), "reversed": errors.Join(no, yes)} {
		got := LogSafeError(in)
		tr, isT := errors.AsType[Transient](got)
		h, isH := errors.AsType[RetryAfterHint](got)
		if !isT || tr.IsTransient() || !isH || h.RetryAfterHint() != 2*time.Second {
			t.Errorf("%s: Transient %v (%v), RetryAfterHint %v, want false and 2s", order, isT && tr.IsTransient(), isT, isH && h.RetryAfterHint() == 2*time.Second)
		}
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
		{"retry a 429 beside a 404", retry, status(http.StatusTooManyRequests), status(http.StatusNotFound), 1},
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
		{"a 401 behind As under a mark", MarkTransient(asOnly{NewStatusError(http.StatusUnauthorized, 0)}), CauseUnknown, false},
		{"a 404 behind As under a mark", MarkTransient(asOnly{NewStatusError(http.StatusNotFound, 0)}), CauseUnknown, false},
		{"a proxy refusal behind As beside a reset", errors.Join(asOnly{&ProxyConnectError{reason: ProxyRefused}}, syscall.ECONNRESET), CauseReset, false},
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
	for _, s := range []error{
		io.EOF, io.ErrUnexpectedEOF, io.ErrClosedPipe, io.ErrNoProgress,
		http.ErrSchemeMismatch, http.ErrBodyReadAfterClose, context.Canceled, context.DeadlineExceeded,
		os.ErrDeadlineExceeded, net.ErrClosed,
		ErrUnauthorized, ErrForbidden, ErrRateLimited, ErrServerError, ErrMaxElapsed,
		ErrUnknownCause, ErrNoCertsInPEM, errRequestFailed, errServerClosed,
	} {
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

// selfPtr is a pointer that unwraps to itself, counting each call.
type selfPtr struct{ n *int }

func (*selfPtr) Error() string { return canaryText }
func (e *selfPtr) Unwrap() error {
	*e.n++
	return e
}

// A cyclic error ends every classifier and Do: an Unwrap that returns its own
// error, and a *url.Error that holds itself.
func TestRawCyclesEnd(t *testing.T) {
	t.Parallel()
	n := 0
	self := selfWrap{n: &n}
	// A value with no pointer identity is read again at each place it
	// appears, so the read unwraps it once per slot until its budget ends.
	if got := CauseOf(self); got != CauseUnknown || n != scanBudget {
		t.Errorf("CauseOf over a cycle = %s after %d unwraps, want unknown after %d", got, n, scanBudget)
	}
	if IsTransient(self) || IsPermanent(self) || IsAttemptTimeout(self) || LogSafeError(self).Error() != classTransport {
		t.Errorf("a cycle read as retryable or a mark")
	}
	m := 0
	if got := CauseOf(&selfPtr{n: &m}); got != CauseUnknown || m != 1 {
		t.Errorf("CauseOf over a pointer that holds itself = %s after %d unwraps, want unknown after 1", got, m)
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
// timeout or a reset beside it: the retry reads CauseOf's cause.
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
// one CheckRetry gets, the observer's and GetBytes's; under a transport's own
// wrapper it is not marked, and is retried as a timeout unless the wrapper
// says no; each keeps its own errors.Is answer for the deadline.
func TestHeaderTimeoutIsAnAttemptTimeoutOnEveryProtocol(t *testing.T) {
	t.Parallel()
	traced := func(err error) error { return fmt.Errorf("trace: %w", err) }
	refused := func(err error) error { return refuses{err} }
	for _, tc := range []struct {
		name              string
		h2                bool
		wrap              func(error) error
		marked, transient bool
	}{
		{"HTTP 1.1", false, nil, true, true},
		{"HTTP 2", true, nil, true, true},
		{"HTTP 1.1 wrapped", false, traced, false, true},
		{"HTTP 2 wrapped", true, traced, false, true},
		{"HTTP 1.1 under a verdict that says no", false, refused, false, false},
	} {
		h2 := tc.h2
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, base, major := stalledServer(t, h2)
			base.ResponseHeaderTimeout = 50 * time.Millisecond
			var tr http.RoundTripper = base
			if tc.wrap != nil {
				tr = roundTripperFunc(func(r *http.Request) (*http.Response, error) {
					resp, err := base.RoundTrip(r)
					if err != nil {
						err = tc.wrap(err)
					}
					return resp, err
				})
			}
			var checked, observed error
			rt := NewRetryRoundTripper(tr, TransportConfig{
				MaxAttempts: 2,
				CheckRetry:  func(_ context.Context, _ *http.Response, err error) (bool, error) { checked = err; return false, nil },
				Observer:    Observer{Attempt: func(a Attempt) { observed = a.Err }},
			})
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
			_, err := rt.RoundTrip(req) //nolint:bodyclose // error path, no body
			// The handler may not have run when the bound fires; errors.Is below
			// tells the protocols apart as well.
			if got, want := major.Load(), map[bool]int32{false: 1, true: 2}[h2]; got != 0 && got != want {
				t.Fatalf("the request came in over HTTP/%d, want HTTP/%d", got, want)
			}
			for label, e := range map[string]error{"returned": err, "checked": checked, "observed": observed} {
				if IsAttemptTimeout(e) != tc.marked || IsTransient(e) != tc.transient || errors.Is(e, context.DeadlineExceeded) != !h2 {
					t.Errorf("%s error %v: IsAttemptTimeout %v, IsTransient %v, errors.Is deadline %v",
						label, e, IsAttemptTimeout(e), IsTransient(e), errors.Is(e, context.DeadlineExceeded))
				}
			}
			_, err = GetBytes(t.Context(), &http.Client{Transport: tr}, srv.URL, WithMaxAttempts(1), WithLogger(slog.New(slog.DiscardHandler)))
			if CauseOf(err) != CauseTimeout || IsTransient(err) != tc.transient || IsAttemptTimeout(err) != tc.marked {
				t.Errorf("GetBytes err %v: CauseOf %s, IsTransient %v, IsAttemptTimeout %v, want timeout, %v and %v",
					err, CauseOf(err), IsTransient(err), IsAttemptTimeout(err), tc.transient, tc.marked)
			}
		})
	}
}

// A caller's deadline that ends the round trip first is not marked.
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

// ProxyConnectErrorOf passes over a nil *ProxyConnectError and reads a
// tunnel's *net.OpError behind another *net.OpError.
func TestProxyConnectErrorOfPassesOverWhatIsNoTunnel(t *testing.T) {
	t.Parallel()
	direct := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	for _, tc := range []struct {
		name string
		in   error
		want ProxyConnectReason
	}{
		{"a nil one ahead of a refusal", errors.Join((*ProxyConnectError)(nil), &ProxyConnectError{reason: ProxyRefused}), ProxyRefused},
		{"a direct dial failure ahead of a refused proxy dial", errors.Join(direct, refusedDial()), ProxyDialFailed},
	} {
		if pce, ok := ProxyConnectErrorOf(tc.in); !ok || pce == nil || pce.ProxyConnectReason() != tc.want {
			t.Errorf("%s: ProxyConnectErrorOf = %v, %v, want %s", tc.name, pce, ok, tc.want)
		}
	}
	const slots = 128 // ProxyConnectErrorOf reads at most 128 slots
	// The root and slots-4 nil slots leave the last three slots for the
	// tunnel's operation and its cause, so its reason is read whole.
	last := branches(append(make([]error, slots-4), refusedDial()))
	if pce, ok := ProxyConnectErrorOf(last); !ok || pce == nil || pce.ProxyConnectReason() != ProxyDialFailed {
		t.Errorf("a tunnel whose cause fills the last slots: ProxyConnectErrorOf = %v, %v, want proxy_dial_failed", pce, ok)
	}
	n := 0
	for name, in := range map[string]error{
		"a nil one beside a direct dial failure":               errors.Join((*ProxyConnectError)(nil), direct),
		"a tunnel in the last slot, its cause past the budget": branches(append(make([]error, slots-2), refusedDial())),
		"a tunnel one slot past the budget":                    branches(append(make([]error, slots-1), refusedDial())),
		"a cycle":                                              selfWrap{n: &n},
	} {
		if pce, ok := ProxyConnectErrorOf(in); ok || pce != nil {
			t.Errorf("%s: ProxyConnectErrorOf = %v, %v, want nil, false", name, pce, ok)
		}
	}
	if n == 0 || n > slots {
		t.Errorf("the cycle was unwrapped %d times, want at most %d in the one read", n, slots)
	}
}
