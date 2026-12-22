package httpclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

const canaryText = "c4nary-9f1"

// calls counts what the reduction and the queries after it ask a loud error.
type calls struct{ render, timeout, transient, hint, is, as, unwrap int }

// loud is an error from outside the package that writes the canary through
// every renderer and answers each classification method as set, counting
// each call.
type loud struct {
	c                  *calls
	child              error
	hint               time.Duration
	timeout, transient bool
	deadline           bool
}

func (e *loud) Error() string              { e.c.render++; return canaryText }
func (e *loud) Format(f fmt.State, _ rune) { e.c.render++; _, _ = io.WriteString(f, canaryText) }
func (e *loud) GoString() string           { e.c.render++; return canaryText }
func (e *loud) LogValue() slog.Value       { e.c.render++; return slog.StringValue(canaryText) }
func (e *loud) MarshalJSON() ([]byte, error) {
	e.c.render++
	return []byte(`"` + canaryText + `"`), nil
}
func (e *loud) Timeout() bool                 { e.c.timeout++; return e.timeout }
func (*loud) Temporary() bool                 { return false }
func (e *loud) IsTransient() bool             { e.c.transient++; return e.transient }
func (e *loud) RetryAfterHint() time.Duration { e.c.hint++; return e.hint }
func (e *loud) Is(target error) bool {
	e.c.is++
	return e.deadline && target == context.DeadlineExceeded
}
func (e *loud) As(any) bool   { e.c.as++; return false }
func (e *loud) Unwrap() error { e.c.unwrap++; return e.child }

// bodyTimeout is net/http's bare body timeout as a foreign type: a net.Error
// that matches context.DeadlineExceeded without being it.
type bodyTimeout struct{}

func (bodyTimeout) Error() string        { return "body read: " + canaryText }
func (bodyTimeout) Timeout() bool        { return true }
func (bodyTimeout) Temporary() bool      { return true }
func (bodyTimeout) Is(target error) bool { return target == context.DeadlineExceeded }

// canaryAddr is a net.Addr whose rendering carries the canary.
type canaryAddr struct{}

func (canaryAddr) Network() string { return "tcp" }
func (canaryAddr) String() string  { return canaryText + ":443" }

// rendered is every rendering a log line or a record can take of err.
func rendered(t *testing.T, err error) string {
	t.Helper()
	var text, js strings.Builder
	slog.New(slog.NewTextHandler(&text, nil)).Error("x", "error", err)
	slog.New(slog.NewJSONHandler(&js, nil)).Error("x", "error", err)
	record, jerr := json.Marshal(struct{ Err error }{err})
	if jerr != nil {
		t.Fatalf("json.Marshal: %v", jerr)
	}
	wrapped := fmt.Errorf("op: %w", err)
	return fmt.Sprintf("%v|%+v|%#v|%s|%#v|%s|%s|%s", err, err, err, err, wrapped, text.String(), js.String(), record)
}

type fixture struct {
	name      string
	build     func(c *calls) error
	class     string
	cause     Cause
	transient bool
	timeout   bool
	reach     func(error) bool
}

func fixtures() []fixture {
	return []fixture{
		{name: "a loud leaf", build: func(c *calls) error { return &loud{c: c} }, class: classTransport},
		{
			name: "a loud leaf that says transient", build: func(c *calls) error { return &loud{c: c, transient: true} },
			class: classTransport, transient: true,
		},
		{
			name: "a loud leaf with a retry wait", build: func(c *calls) error { return &loud{c: c, hint: 3 * time.Second} },
			class: classTransport,
			reach: func(e error) bool {
				h, ok := errors.AsType[RetryAfterHint](e)
				return ok && h.RetryAfterHint() == 3*time.Second
			},
		},
		{
			name: "a loud timeout that says not transient", build: func(c *calls) error { return &loud{c: c, timeout: true} },
			class: classTransport, cause: CauseTimeout, timeout: true,
		},
		{
			name: "a loud wrapper over io.EOF", build: func(c *calls) error { return &loud{c: c, child: io.EOF} }, class: "EOF",
			reach: func(e error) bool { return errors.Is(e, io.EOF) },
		},
		{
			name: "a loud error matching the deadline", build: func(c *calls) error { return &loud{c: c, deadline: true, timeout: true} },
			class: classTransport, cause: CauseTimeout, timeout: true,
			reach: func(e error) bool { return errors.Is(e, context.DeadlineExceeded) && !factsOf(e).callerContext() },
		},
		{
			name: "net/http's body timeout", build: func(*calls) error { return bodyTimeout{} }, class: classTransport,
			cause: CauseTimeout, transient: true, timeout: true,
			reach: func(e error) bool { return errors.Is(e, context.DeadlineExceeded) },
		},
		{name: "a path error", build: func(*calls) error {
			return &fs.PathError{Op: "open", Path: "/run/" + canaryText, Err: syscall.EACCES}
		}, class: "file operation failed", reach: func(e error) bool {
			_, path := errors.AsType[*fs.PathError](e)
			return !path && errors.Is(e, fs.ErrPermission) && errors.Is(e, syscall.EACCES)
		}},
		{name: "a dial error", build: func(*calls) error {
			return &net.OpError{Op: "dial", Net: "tcp", Addr: canaryAddr{}, Err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}}
		}, class: "connection refused", cause: CauseRefused, transient: true, reach: func(e error) bool {
			op, ok := errors.AsType[*net.OpError](e)
			return ok && op.Op == "dial" && op.Addr == nil && op.Source == nil
		}},
		{name: "a lookup error", build: func(*calls) error {
			return &net.DNSError{Err: canaryText, Name: canaryText, Server: canaryText, IsNotFound: true}
		}, class: classTransport, cause: CauseDNS, transient: true, reach: func(e error) bool {
			d, ok := errors.AsType[*net.DNSError](e)
			return ok && d.Name == "" && d.Err == "" && d.Server == "" && d.IsNotFound
		}},
		{name: "a failed tunnel", build: func(c *calls) error {
			return &net.OpError{Op: "proxyconnect", Net: "tcp", Addr: canaryAddr{}, Err: &loud{c: c}}
		}, class: "httpclient: proxy connect failed: proxy_dial_failed", reach: func(e error) bool {
			pce, ok := ProxyConnectErrorOf(e)
			op, opOK := errors.AsType[*net.OpError](e)
			return ok && pce.ProxyConnectReason() == ProxyDialFailed && opOK && op.Op == "proxyconnect" && op.Addr == nil
		}},
		{name: "a refused redirect", build: func(*calls) error {
			return &RedirectRefusedError{Reason: RedirectDowngrade, Origin: "http://" + canaryText}
		}, class: "refusing scheme downgrade", reach: func(e error) bool {
			r, ok := errors.AsType[*RedirectRefusedError](e)
			return ok && r.Origin == "http://"+canaryText
		}},
		{name: "a certificate the peer's chain fails", build: func(*calls) error {
			return &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}
		}, class: "tls: certificate signed by unknown authority", cause: CauseTLS, reach: func(e error) bool {
			_, ok := errors.AsType[*tls.CertificateVerificationError](e)
			return ok
		}},
		{
			name: "a body over its cap", build: func(*calls) error { return &http.MaxBytesError{Limit: 7} }, class: classTransport,
			cause: CauseTooLarge,
		},
		{name: "a tunnel that timed out", build: func(c *calls) error {
			return &net.OpError{Op: "proxyconnect", Net: "tcp", Err: &loud{c: c, timeout: true}}
		}, class: "httpclient: proxy connect failed: proxy_dial_failed", cause: CauseTimeout, timeout: true},
	}
}

// placement puts a fixture somewhere in a tree. shows reports whether the
// result's text still carries the fixture's class, and timedOut whether its
// Timeout reports the fixture's own verdict or always true.
type placement struct {
	name     string
	put      func(error) error
	shows    bool
	timedOut bool
}

var placements = []placement{
	{"directly", func(e error) error { return e }, true, false},
	{"under a *url.Error", func(e error) error { return &url.Error{Op: "Get", URL: "https://" + canaryText + "/", Err: e} }, true, false},
	{"under a caller's words", func(e error) error { return &words{text: canaryText, err: e} }, true, false},
	{"under Permanent", Permanent, true, false},
	{"under MarkTransient", MarkTransient, true, false},
	{"under AttemptTimeout", AttemptTimeout, true, true},
	{"under a retry step", func(e error) error { return newStageError("prepare retry", e) }, false, false},
	{"under the elapsed stop", func(e error) error { return newElapsedError(e) }, false, false},
	{"in a join", func(e error) error { return errors.Join(io.ErrClosedPipe, e) }, true, false},
}

// words is a caller's wrapper that holds its own text beside its cause and
// renders nothing until asked, unlike fmt.Errorf, which renders at once.
type words struct {
	err  error
	text string
}

func (w *words) Error() string { return w.text + ": " + w.err.Error() }
func (w *words) Unwrap() error { return w.err }

// asTargets is how many types an error's As is asked about.
const asTargets = 17

// Every fixture, in every place, renders a class of its type and none of the
// foreign words, answers what it answered before the reduction, and asks each
// foreign method once per question (Is once per probe sentinel, As once per
// type a classifier reads), then never again however the result is read.
func TestLogSafeErrorProjectsEveryPlacement(t *testing.T) {
	t.Parallel()
	for _, fx := range fixtures() {
		t.Run(fx.name, func(t *testing.T) {
			t.Parallel()
			for _, pl := range placements {
				t.Run(pl.name, func(t *testing.T) {
					t.Parallel()
					projectsIn(t, fx, pl)
				})
			}
		})
	}
}

func projectsIn(t *testing.T, fx fixture, pl placement) {
	t.Helper()
	c := &calls{}
	in := pl.put(fx.build(c))
	rawCause := CauseOf(in)
	_, fxNet := errors.AsType[net.Error](fx.build(&calls{}))
	rawNet, rawNetOK := errors.AsType[net.Error](in)
	rawHint, rawHintOK := errors.AsType[RetryAfterHint](in)
	rawTimeout, rawWait := rawNetOK && rawNet.Timeout(), time.Duration(0)
	if rawHintOK {
		rawWait = rawHint.RetryAfterHint()
	}
	*c = calls{}
	got := LogSafeError(in)
	after := *c
	if c.render != 0 || c.timeout > 1 || c.transient > 1 || c.hint > 1 || c.is > len(probeSentinels) || c.as > asTargets || c.unwrap > 1 {
		t.Errorf("the reduction asked %+v, want no rendering and each method once per question", *c)
	}
	if pl.shows != strings.Contains(got.Error(), fx.class) {
		t.Errorf("LogSafeError = %q, want the class %q in it: %v", got, fx.class, pl.shows)
	}
	if all := rendered(t, got); strings.Contains(all, canaryText) {
		t.Errorf("a rendering of the result carries the canary: %s", all)
	}
	wantCause := fx.cause
	if pl.timedOut && wantCause == CauseUnknown {
		wantCause = CauseTimeout
	}
	if CauseOf(got) != wantCause || CauseOf(got) != rawCause {
		t.Errorf("CauseOf = %s, want %s, as on the input (%s)", CauseOf(got), wantCause, rawCause)
	}
	if fx.reach != nil && !fx.reach(got) {
		t.Errorf("LogSafeError = %q no longer answers what its input answered", got)
	}
	switch pl.name {
	case "directly", "under a *url.Error", "under a caller's words":
		if IsTransient(got) != fx.transient {
			t.Errorf("IsTransient = %v, want %v", IsTransient(got), fx.transient)
		}
	}
	wantTimeout := fx.timeout || pl.timedOut
	if timedOutAny(got) != wantTimeout {
		t.Errorf("Timeout = %v, want %v", timedOutAny(got), wantTimeout)
	}
	ne, gotNet := errors.AsType[net.Error](got)
	if fxNet && !gotNet {
		t.Errorf("errors.As net.Error found nothing, want the fixture's answer")
	}
	if gotNet && rawNetOK && ne.Timeout() != rawTimeout {
		t.Errorf("errors.As net.Error: Timeout = %v, want %v as on the input", ne.Timeout(), rawTimeout)
	}
	if h, ok := errors.AsType[RetryAfterHint](got); ok != rawHintOK || ok && h.RetryAfterHint() != rawWait {
		t.Errorf("errors.As RetryAfterHint: found %v, want %v with the wait %s", ok, rawHintOK, rawWait)
	}
	if again := LogSafeError(got); again.Error() != got.Error() || CauseOf(again) != wantCause {
		t.Errorf("LogSafeError(LogSafeError) = %q, want %q unchanged", again, got)
	}
	_ = errors.Is(got, context.Canceled)
	if *c != after {
		t.Errorf("reading the result asked %+v after the reduction's %+v", *c, after)
	}
}

// timedOutAny is the Timeout a caller reads from the outermost error.
func timedOutAny(err error) bool {
	t, ok := err.(interface{ Timeout() bool })
	return ok && t.Timeout()
}

// panicky panics in every method, Error included.
type panicky struct{}

func (panicky) Error() string                 { panic(canaryText) }
func (panicky) Timeout() bool                 { panic(canaryText) }
func (panicky) IsTransient() bool             { panic(canaryText) }
func (panicky) Is(error) bool                 { panic(canaryText) }
func (panicky) As(any) bool                   { panic(canaryText) }
func (panicky) Unwrap() error                 { panic(canaryText) }
func (panicky) RetryAfterHint() time.Duration { panic(canaryText) }

// selfWrap is its own cause. It panics past a count no bounded walk reaches,
// so a walk that lost its cycle bound fails at once rather than hanging.
type selfWrap struct{ n *int }

func (selfWrap) Error() string { return canaryText }

func (e selfWrap) Unwrap() error {
	*e.n++
	if *e.n > 1<<16 {
		panic("httpclient: a cycle was never ended")
	}
	return e
}

// branches is a foreign join returning a fixed set of branches.
type branches []error

func (branches) Error() string     { return canaryText }
func (b branches) Unwrap() []error { return b }

func deep(n int, leaf error) error {
	for range n {
		leaf = fmt.Errorf("%s: %w", canaryText, leaf)
	}
	return leaf
}

// A hostile or degenerate error reduces without a panic, a hang or a nil,
// to a fixed class.
func TestLogSafeErrorSurvivesHostileErrors(t *testing.T) {
	t.Parallel()
	n := 0
	shared := &loud{c: &calls{}}
	for _, tc := range []struct {
		name string
		in   error
		want string
	}{
		{"every method panics", panicky{}, classTransport},
		{"a typed nil foreign pointer", (*loud)(nil), classTransport},
		{"a typed nil *url.Error", (*url.Error)(nil), "request failed"},
		{"a typed nil *StatusError", (*StatusError)(nil), "request failed"},
		{"a typed nil *net.OpError", (*net.OpError)(nil), classTransport},
		{"a nil child", &loud{c: &calls{}}, classTransport},
		{"no branches", branches{}, "request failed"},
		{"nil branches", branches{nil, nil}, "request failed"},
		{"a cycle", selfWrap{n: &n}, classTransport},
		{"a shared node", errors.Join(shared, shared), classTransport + "\n" + classTransport},
		{"inside the budget", deep(projectBudget-2, io.EOF), "EOF"},
		{"past the budget", deep(projectBudget+8, io.EOF), classTransport},
		{"a nil tail once the budget is spent", branches{deep(projectBudget-2, io.EOF), nil}, "EOF"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := LogSafeError(tc.in)
			if got == nil || got.Error() != tc.want {
				t.Errorf("LogSafeError = %v, want %q", got, tc.want)
			}
			if all := rendered(t, got); strings.Contains(all, canaryText) {
				t.Errorf("a rendering carries the canary: %s", all)
			}
			if CauseOf(got) != CauseUnknown || IsTransient(got) {
				t.Errorf("CauseOf = %s, IsTransient = %v, want unknown and false", CauseOf(got), IsTransient(got))
			}
		})
	}
	if n > scanBudget {
		t.Errorf("the cycle was unwrapped %d times, past the read's budget of %d", n, scanBudget)
	}
}

// A RoundTripper's error that wraps fixed errors with %w twice around words of
// its own reads as those branches alone, so the words reach neither the error
// GetBytes returns nor its observer.
func TestGetBytesDropsAMultiWrappersText(t *testing.T) {
	t.Parallel()
	client := &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("upstream said %s: %w, %w", canaryText, io.ErrUnexpectedEOF, io.EOF)
	})}
	var observed error
	_, err := GetBytes(t.Context(), client, "http://feed.example/", WithMaxAttempts(1),
		WithLogger(slog.New(slog.DiscardHandler)),
		WithObserver(Observer{Outcome: func(o Outcome) { observed = o.Err }}))
	for label, e := range map[string]error{"returned": err, "observed": observed} {
		if e == nil {
			t.Fatalf("%s error is nil, want the failure", label)
		}
		if all := rendered(t, e); strings.Contains(all, canaryText) {
			t.Errorf("%s error renders the wrapper's words: %s", label, all)
		}
		if !errors.Is(e, io.ErrUnexpectedEOF) || !errors.Is(e, io.EOF) {
			t.Errorf("%s error lost a branch: %v", label, e)
		}
	}
}

// A failed tunnel beside a timeout in one error keeps both where they sit, so
// the retry policy still sees the timeout and retries.
func TestRetryRoundTripperKeepsATimeoutBesideAFailedTunnel(t *testing.T) {
	t.Parallel()
	attempts := 0
	rt := NewRetryRoundTripper(roundTripperFunc(func(*http.Request) (*http.Response, error) {
		attempts++
		tunnel := &net.OpError{Op: "proxyconnect", Net: "tcp", Err: errors.New(canaryText)}
		return nil, fmt.Errorf("%w", errors.Join(tunnel, os.ErrDeadlineExceeded))
	}), TransportConfig{MaxAttempts: 2, BaseDelay: time.Millisecond})
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://feed.example/", http.NoBody)
	_, err := rt.RoundTrip(req) //nolint:bodyclose // error path, no body
	if attempts != 2 {
		t.Errorf("attempts = %d, want the timeout retried once", attempts)
	}
	if _, ok := ProxyConnectErrorOf(err); !ok || CauseOf(err) != CauseTimeout {
		t.Errorf("RoundTrip err = %q: CauseOf %s, want the tunnel and the timeout both kept", err, CauseOf(err))
	}
}

// isTimeout asks a leaf's Timeout once under every wrapper this package
// builds, and a reduced error answers from what it recorded.
func TestTimeoutAsksEachNodeOnceUnderEveryWrapper(t *testing.T) {
	t.Parallel()
	c := &calls{}
	raw := newStageError("prepare retry", newElapsedError(fmt.Errorf("%w", &loud{c: c})))
	if isTimeout(raw) || c.timeout != 1 {
		t.Errorf("isTimeout asked the leaf %d times, want once", c.timeout)
	}
	reduced := LogSafeError(raw)
	asked := c.timeout
	if isTimeout(reduced) || c.timeout != asked {
		t.Errorf("isTimeout on the reduced error asked the leaf %d more times, want none", c.timeout-asked)
	}
}

// A hang-up under a second client's *url.Error reads as a reset, as it does
// under the first: a transport that sends through another client.
func TestCauseOfReadsAHangUpUnderEveryURLError(t *testing.T) {
	t.Parallel()
	inner := &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) { return nil, io.EOF })}
	outer := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		return inner.Do(r.Clone(r.Context()))
	})}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://feed.example/", http.NoBody)
	_, err := outer.Do(req) //nolint:bodyclose // error path, no body
	if _, nested := errors.AsType[*url.Error](errors.Unwrap(err)); !nested {
		t.Fatalf("err = %v, want a *url.Error under another", err)
	}
	for label, e := range map[string]error{"raw": err, "reduced": LogSafeError(err)} {
		if CauseOf(e) != CauseReset || !IsTransient(e) {
			t.Errorf("%s: CauseOf = %s, IsTransient = %v, want reset and true", label, CauseOf(e), IsTransient(e))
		}
	}
}

// A deadline that one join branch matches and a network error in another are
// not one caller's deadline, so the failure stays retryable; a network error
// that itself reports the deadline still is the caller's.
func TestCallerDeadlineIsJudgedOnTheBranchThatCarriesIt(t *testing.T) {
	t.Parallel()
	reset := &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	for _, tc := range []struct {
		name      string
		in        error
		transient bool
	}{
		{"a body timeout beside a reset", errors.Join(bodyTimeout{}, reset), true},
		{"a dial that reports the deadline", &net.OpError{Op: "dial", Net: "tcp", Err: bodyTimeout{}}, false},
	} {
		for label, e := range map[string]error{"raw": tc.in, "reduced": LogSafeError(tc.in)} {
			if IsTransient(e) != tc.transient {
				t.Errorf("%s, %s: IsTransient = %v, want %v", tc.name, label, IsTransient(e), tc.transient)
			}
		}
	}
}

// The public retry doors retry a timeout a RoundTripper wrapped with %w.
func TestRetryDoorsRetryAWrappedTimeout(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]func(*testing.T, http.RoundTripper){
		"GetBytes": func(t *testing.T, rt http.RoundTripper) {
			_, _ = GetBytes(t.Context(), &http.Client{Transport: rt}, "http://feed.example/", WithMaxAttempts(2),
				WithBaseDelay(time.Millisecond), WithLogger(slog.New(slog.DiscardHandler)))
		},
		"RetryRoundTripper": func(t *testing.T, rt http.RoundTripper) {
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://feed.example/", http.NoBody)
			_, _ = NewRetryRoundTripper(rt, TransportConfig{MaxAttempts: 2, BaseDelay: time.Millisecond}).RoundTrip(req) //nolint:bodyclose // error path, no body
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			attempts := 0
			run(t, roundTripperFunc(func(*http.Request) (*http.Response, error) {
				attempts++
				return nil, fmt.Errorf("upstream: %w", bodyTimeout{})
			}))
			if attempts != 2 {
				t.Errorf("attempts = %d, want the wrapped timeout retried", attempts)
			}
		})
	}
}

// The transport's step and its elapsed stop report a timeout under a network
// error that says no, through their own Timeout, as every wrapper the package
// builds does.
func TestTransportWrappersReportAHiddenTimeout(t *testing.T) {
	t.Parallel()
	hidden := func() error {
		return errors.Join(&net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}, bodyTimeout{})
	}
	unavailable := func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}, Body: http.NoBody, Request: r}, nil
	}
	for name, cfg := range map[string]struct {
		base http.RoundTripper
		tc   TransportConfig
		want string
	}{
		"prepare retry": {
			roundTripperFunc(unavailable),
			TransportConfig{MaxAttempts: 2, BaseDelay: time.Millisecond, PrepareRetry: func(*http.Request) error { return hidden() }},
			"httpclient: prepare retry",
		},
		"elapsed stop": {
			roundTripperFunc(func(*http.Request) (*http.Response, error) { return nil, hidden() }),
			TransportConfig{MaxAttempts: 3, BaseDelay: time.Millisecond, MaxElapsedTime: time.Nanosecond},
			"max elapsed time exceeded",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://feed.example/", http.NoBody)
			_, err := NewRetryRoundTripper(cfg.base, cfg.tc).RoundTrip(req) //nolint:bodyclose // error path, no body
			if err == nil || err.Error() != cfg.want || !timedOutAny(err) {
				t.Errorf("RoundTrip err = %v, want %q whose Timeout reports true", err, cfg.want)
			}
		})
	}
}

// CauseOf finds a TLS alert and a tunnel's hang-up in either branch of a join,
// on the error and on its reduction.
func TestCauseOfReadsEveryBranch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		found, decoy func() error
		want         Cause
	}{
		{
			"a TLS alert",
			func() error { return &net.OpError{Op: "remote error", Net: "tcp", Err: errors.New(canaryText)} },
			func() error { return &net.OpError{Op: "read", Net: "tcp", Err: errors.New(canaryText)} }, CauseTLS,
		},
		{
			"a tunnel's hang-up",
			func() error { return &net.OpError{Op: "proxyconnect", Net: "tcp", Err: io.EOF} },
			func() error { return &net.OpError{Op: "proxyconnect", Net: "tcp", Err: errors.New(canaryText)} }, CauseReset,
		},
	} {
		for order, in := range map[string]error{"first": errors.Join(tc.found(), tc.decoy()), "second": errors.Join(tc.decoy(), tc.found())} {
			for label, e := range map[string]error{"raw": in, "reduced": LogSafeError(in)} {
				if got := CauseOf(e); got != tc.want {
					t.Errorf("%s in the %s branch, %s: CauseOf = %s, want %s", tc.name, order, label, got, tc.want)
				}
			}
		}
	}
}
