package httpclient

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// runDo runs Do over fn with three attempts and a microsecond backoff,
// observed or not, and returns how often fn ran and what the observer saw.
func runDo(fn func(ctx context.Context) error, observed bool, opts ...DoOption) (ran int, attempts []Attempt, out Outcome) {
	all := append([]DoOption{WithMaxAttempts(3), WithBaseDelay(time.Microsecond)}, opts...)
	if observed {
		all = append(all, WithObserver(Observer{
			Attempt: func(a Attempt) { attempts = append(attempts, a) },
			Outcome: func(o Outcome) { out = o },
		}))
	}
	_, _ = Do(context.Background(), func(ctx context.Context) (struct{}, error) {
		ran++
		return struct{}{}, fn(ctx)
	}, all...)
	return ran, attempts, out
}

// firstAttempt runs fn once under Do with opts and returns the first Attempt,
// ending the call from the observer so no wait is slept.
func firstAttempt(fn func(ctx context.Context) error, opts ...DoOption) (Attempt, int) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var got []Attempt
	all := append([]DoOption{WithMaxAttempts(2), WithBaseDelay(time.Microsecond)}, opts...)
	all = append(all, WithObserver(Observer{Attempt: func(a Attempt) { got = append(got, a); cancel() }}))
	_, _ = Do(ctx, func(ctx context.Context) (struct{}, error) { return struct{}{}, fn(ctx) }, all...)
	if len(got) == 0 {
		return Attempt{}, 0
	}
	return got[0], len(got)
}

func resets(n int) []error {
	s := make([]error, n)
	for i := range s {
		s[i] = syscall.ECONNRESET
	}
	return s
}

func attemptsFor(transient bool) int {
	if transient {
		return 3
	}
	return 1
}

// An observer reads the record the retry decision reads, so it never
// changes how many attempts run; a *url.Error spends a slot of the read, so
// an error over the bound is refused raw, reduced and through every door.
func TestAnObserverNeverChangesTheAttemptCount(t *testing.T) {
	for _, tc := range []struct {
		leaves    int
		transient bool
	}{{126, true}, {127, false}} {
		err := &url.Error{Op: "Get", URL: "http://example.invalid/", Err: errors.Join(resets(tc.leaves)...)}
		if raw, reduced := IsTransient(err), IsTransient(LogSafeError(err)); raw != tc.transient || reduced != tc.transient {
			t.Errorf("%d leaves: IsTransient raw %v, reduced %v, want %v", tc.leaves, raw, reduced, tc.transient)
		}
		for _, observed := range []bool{false, true} {
			if n, _, _ := runDo(func(context.Context) error { return err }, observed); n != attemptsFor(tc.transient) {
				t.Errorf("%d leaves, observed %v: Do ran %d attempts, want %d", tc.leaves, observed, n, attemptsFor(tc.transient))
			}
		}
		var sent int
		client := &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
			sent++
			return nil, errors.Join(resets(tc.leaves)...)
		})}
		_, _ = GetBytes(context.Background(), client, "http://example.invalid/", WithMaxAttempts(3), WithBaseDelay(time.Microsecond))
		if sent != attemptsFor(tc.transient) {
			t.Errorf("%d leaves under net/http's *url.Error: GetBytes sent %d requests, want %d", tc.leaves, sent, attemptsFor(tc.transient))
		}
	}
}

// cycleJoin is a join that can hold itself.
type cycleJoin struct{ kids []error }

func (*cycleJoin) Error() string     { return canaryText }
func (c *cycleJoin) Unwrap() []error { return c.kids }

// An error the client cannot read whole, over the bound or a cycle, is never
// retried: not by default, not under a rate-limit option, not when a
// CheckRetry asks for it.
func TestAnErrorReadInPartIsNeverRetried(t *testing.T) {
	cyc := &cycleJoin{}
	cyc.kids = []error{cyc, syscall.ECONNRESET}
	for name, err := range map[string]error{
		"over the bound": errors.Join(resets(128)...),
		"a cycle":        cyc,
	} {
		if IsTransient(err) || IsTransient(LogSafeError(err)) {
			t.Errorf("%s: IsTransient raw %v, reduced %v, want false", name, IsTransient(err), IsTransient(LogSafeError(err)))
		}
		if n, _, _ := runDo(func(context.Context) error { return err }, false); n != 1 {
			t.Errorf("%s: Do ran %d attempts, want 1", name, n)
		}
		if n, _, _ := runDo(func(context.Context) error { return err }, false, WithRateLimitRetry(time.Millisecond)); n != 1 {
			t.Errorf("%s: Do with a rate-limit option ran %d attempts, want 1", name, n)
		}
		var sent int
		rt := NewRetryRoundTripper(roundTripperFunc(func(*http.Request) (*http.Response, error) {
			sent++
			return nil, err
		}), TransportConfig{
			MaxAttempts: 3,
			BaseDelay:   time.Microsecond,
			CheckRetry:  func(context.Context, *http.Response, error) (bool, error) { return true, nil },
		})
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://example.invalid/", http.NoBody)
		_, _ = rt.RoundTrip(req) //nolint:bodyclose // no response: every round trip fails
		if sent != 1 {
			t.Errorf("%s: the transport sent %d requests when CheckRetry asked to retry, want 1", name, sent)
		}
	}
}

// A value met again spends its slots, and those of every value under it, at
// each place it appears, whatever the order of the branches around it.
func TestARepeatedValueSpendsItsSlotsAtEachPlace(t *testing.T) {
	for _, tc := range []struct {
		leaves    int
		transient bool
	}{{62, true}, {63, false}} {
		shared := errors.Join(resets(tc.leaves)...)
		for name, err := range map[string]error{
			"twice in a join":    errors.Join(shared, shared),
			"nested, one order":  errors.Join(shared, errors.Join(shared)),
			"nested, the other":  errors.Join(errors.Join(shared), shared),
			"reduced, one order": LogSafeError(errors.Join(shared, errors.Join(shared))),
		} {
			if got := IsTransient(err); got != tc.transient {
				t.Errorf("%d leaves, %s: IsTransient %v, want %v", tc.leaves, name, got, tc.transient)
			}
		}
	}
}

// An As-only *net.OpError holding the deadline cannot make a sibling's
// deadline match the caller's own expiry; on a real child edge it does.
func TestAnAsOnlyOpErrorCannotSupplyTheCallersDeadline(t *testing.T) {
	aliased := asOnly{&net.OpError{Op: "read", Net: "tcp", Err: context.DeadlineExceeded}}
	for name, err := range map[string]error{
		"alias first": errors.Join(aliased, bodyTimeout{}),
		"alias last":  errors.Join(bodyTimeout{}, aliased),
	} {
		for form, e := range map[string]error{"raw": err, "reduced": LogSafeError(err)} {
			if !IsTransient(e) || CauseOf(e) != CauseTimeout {
				t.Errorf("%s, %s: IsTransient %v, CauseOf %v, want a retried timeout", name, form, IsTransient(e), CauseOf(e))
			}
		}
	}
	child := errors.Join(&net.OpError{Op: "read", Net: "tcp", Err: context.DeadlineExceeded}, bodyTimeout{})
	if IsTransient(child) {
		t.Error("a real *net.OpError child holding the deadline was retried")
	}
}

// deadlineIs answers the deadline by its own Is method, as an error type
// that keeps its cause apart does.
type deadlineIs struct{}

func (deadlineIs) Error() string        { return canaryText }
func (deadlineIs) Is(target error) bool { return target == context.DeadlineExceeded }

// WithAttemptTimeout marks an expired attempt only when the function's
// error is the deadline, answers it by its own Is, or is one *url.Error over
// such a value.
func TestTheAttemptTimeoutMarkReadsTheTopOfTheError(t *testing.T) {
	for _, tc := range []struct {
		name     string
		build    func(deadline error) error
		attempts int
	}{
		{"the deadline itself", func(d error) error { return d }, 3},
		{"its own Is", func(error) error { return deadlineIs{} }, 3},
		{"one *url.Error over it", func(d error) error { return &url.Error{Op: "Get", URL: "http://example.invalid/", Err: d} }, 3},
		{"deeper under a wrapper", func(d error) error { return fmt.Errorf("fetch: %w", d) }, 1},
		{"a Transient wrapper over it", func(d error) error { return refuses{d} }, 1},
		{"one branch of a join", func(d error) error { return errors.Join(d, errors.New(canaryText)) }, 1},
	} {
		n, _, _ := runDo(func(ctx context.Context) error {
			<-ctx.Done()
			return tc.build(ctx.Err())
		}, false, WithAttemptTimeout(time.Millisecond))
		if n != tc.attempts {
			t.Errorf("%s: Do ran %d attempts, want %d", tc.name, n, tc.attempts)
		}
	}
}

// In a join, a branch whose own Transient says no wins in either order over
// an AttemptTimeout mark or a proxy failing on its side; a plain error beside
// them does not, and the refusals keep their veto. Over the error it wraps, a
// mark stands.
func TestADeclaredFalseVerdictWinsBesideAMark(t *testing.T) {
	marked := AttemptTimeout(context.DeadlineExceeded)
	up := &ProxyConnectError{reason: ProxyUnavailable}
	for _, tc := range []struct {
		name      string
		a, b      error
		transient bool
	}{
		{"a mark beside a declared no", marked, says{}, false},
		{"a mark beside a plain error", marked, errors.New(canaryText), true},
		{"an unavailable proxy beside a declared no", up, says{}, false},
		{"an unavailable proxy beside a plain error", up, errors.New(canaryText), true},
		{"a mark beside a refused status", marked, NewStatusError(http.StatusUnauthorized, 0), false},
		{"a mark beside a Permanent mark", marked, Permanent(errors.New(canaryText)), false},
	} {
		for order, err := range map[string]error{"first": errors.Join(tc.a, tc.b), "last": errors.Join(tc.b, tc.a)} {
			if raw, reduced := IsTransient(err), IsTransient(LogSafeError(err)); raw != tc.transient || reduced != tc.transient {
				t.Errorf("%s, %s: IsTransient raw %v, reduced %v, want %v", tc.name, order, raw, reduced, tc.transient)
			}
			if n, _, _ := runDo(func(context.Context) error { return err }, false); n != attemptsFor(tc.transient) {
				t.Errorf("%s, %s: Do ran %d attempts, want %d", tc.name, order, n, attemptsFor(tc.transient))
			}
		}
	}
	if !IsTransient(AttemptTimeout(says{})) {
		t.Error("a mark did not stand over the declared verdict it wraps")
	}
}

// A redirect hook's error comes with a response, so GetBytes never marks it
// as net/http's own bound on the attempt.
func TestGetBytesDoesNotMarkARedirectHooksError(t *testing.T) {
	stalled := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	t.Cleanup(stalled.Close)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/next", http.StatusFound)
	}))
	t.Cleanup(redirect.Close)
	hook := func(next *http.Request, _ []*http.Request) error {
		probe, err := http.NewRequestWithContext(next.Context(), http.MethodGet, stalled.URL, http.NoBody)
		if err != nil {
			return err
		}
		resp, err := (&http.Client{Timeout: 20 * time.Millisecond}).Do(probe)
		if resp != nil {
			_ = resp.Body.Close()
		}
		if ue, ok := errors.AsType[*url.Error](err); ok {
			return ue.Err
		}
		return err
	}
	_, err := GetBytes(context.Background(), &http.Client{CheckRedirect: hook}, redirect.URL, WithMaxAttempts(1))
	if err == nil {
		t.Fatal("GetBytes followed a refused redirect")
	}
	if IsAttemptTimeout(err) {
		t.Error("GetBytes marked a redirect hook's error as an attempt timeout")
	}
}

// ownAnswer reports whether err answers target by its own As method.
func ownAnswer(err error, target any) bool {
	a, ok := err.(interface{ As(any) bool })
	return ok && a.As(target)
}

// An error the client cannot read whole gives no status and no wait, and its
// reduction answers no Transient or RetryAfterHint for the whole; one that
// fits reports the status that decides, in either order.
func TestAnErrorReadInPartGivesNoStatusOrWait(t *testing.T) {
	refused, retryable := NewStatusError(http.StatusNotFound, 0), NewStatusError(http.StatusServiceUnavailable, time.Second)
	wide := func(fill int, first, last error) error {
		return errors.Join(append(append([]error{first}, resets(fill)...), last)...)
	}
	hinted := asOnly{hintChainOf(200)}
	for _, tc := range []struct {
		name   string
		err    error
		status int
	}{
		{"404 first, past the bound", wide(126, refused, retryable), 0},
		{"503 first, past the bound", wide(126, retryable, refused), 0},
		{"a hint handed out over a chain past the bound, first", errors.Join(hinted, syscall.ECONNRESET), 0},
		{"a hint handed out over a chain past the bound, last", errors.Join(syscall.ECONNRESET, hinted), 0},
		{"404 first, within the bound", wide(125, refused, retryable), http.StatusNotFound},
		{"503 first, within the bound", wide(125, retryable, refused), http.StatusNotFound},
	} {
		a, n := firstAttempt(func(context.Context) error { return tc.err })
		if n != 1 || a.Status != tc.status || a.RetryAfter != 0 || a.Wait != 0 {
			t.Errorf("%s: %d attempts, Status %d, RetryAfter %v, Wait %v; want 1, %d, 0, 0", tc.name, n, a.Status, a.RetryAfter, a.Wait, tc.status)
		}
		if tc.status != 0 {
			continue
		}
		var tr Transient
		var hint RetryAfterHint
		r := LogSafeError(tc.err)
		if ownAnswer(r, &tr) || ownAnswer(r, &hint) {
			t.Errorf("%s: the reduced error answers Transient or RetryAfterHint for the whole", tc.name)
		}
	}
}

// A Retry-After header is read once per response, so the wait the observer
// reports is the one the door sleeps.
func TestARetryAfterHeaderIsReadOnce(t *testing.T) {
	date := time.Now().Add(30 * time.Second).UTC().Format(http.TimeFormat)
	respond := roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{"Retry-After": {date}}, Body: http.NoBody}, nil
	})
	observe := func(cancel context.CancelFunc, got *[]Attempt) Observer {
		return Observer{Attempt: func(a Attempt) { *got = append(*got, a); cancel() }}
	}
	check := func(door string, got []Attempt) {
		if len(got) == 0 || got[0].Wait <= 0 || got[0].Wait != got[0].RetryAfter {
			t.Errorf("%s: attempts %+v, want one whose Wait equals its RetryAfter", door, got)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	var got []Attempt
	_, _ = GetBytes(ctx, &http.Client{Transport: respond}, "http://example.invalid/", WithMaxAttempts(2), WithObserver(observe(cancel, &got)))
	cancel()
	check("GetBytes", got)

	ctx, cancel = context.WithCancel(context.Background())
	got = nil
	rt := NewRetryRoundTripper(respond, TransportConfig{MaxAttempts: 2, Observer: observe(cancel, &got)})
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.invalid/", http.NoBody)
	if resp, _ := rt.RoundTrip(req); resp != nil {
		_ = resp.Body.Close()
	}
	cancel()
	check("the transport", got)
}

// countedPanicTimeout counts its Timeout calls, each of which panics.
type countedPanicTimeout struct{ n *int }

func (countedPanicTimeout) Error() string   { return canaryText }
func (p countedPanicTimeout) Timeout() bool { *p.n++; panic(canaryText) }
func (countedPanicTimeout) Temporary() bool { return false }

// panicTimeoutAs has a Timeout that panics and hands out a timeout through
// As.
type panicTimeoutAs struct{}

func (panicTimeoutAs) Error() string   { return canaryText }
func (panicTimeoutAs) Timeout() bool   { panic(canaryText) }
func (panicTimeoutAs) Temporary() bool { return false }
func (panicTimeoutAs) As(target any) bool {
	if p, ok := target.(*net.Error); ok {
		*p = bodyTimeout{}
		return true
	}
	return false
}

// Each method of an error is asked once per question in one read, never past
// the bound; a method that panics answers nothing, and no As answer stands in
// for it.
func TestEachMethodIsAskedOncePerQuestion(t *testing.T) {
	var n int
	_ = IsTransient(asOnly{countedPanicTimeout{&n}})
	if n != 1 {
		t.Errorf("a Timeout handed out by As was asked %d times, want 1", n)
	}
	n = 0
	_ = IsTransient(errors.Join(append(resets(127), asOnly{countedPanicTimeout{&n}})...))
	if n != 0 {
		t.Errorf("a Timeout past the bound was asked %d times, want 0", n)
	}
	if got := CauseOf(panicTimeoutAs{}); got != CauseUnknown {
		t.Errorf("CauseOf a value whose own Timeout panicked = %v, want %v from no answer", got, CauseUnknown)
	}
}

// Do, its tunnel rewrite, its observer and its log line read one record of
// each attempt, so they ask an error's methods no more often than one
// standalone read does.
func TestAnAttemptsConsumersShareOneRead(t *testing.T) {
	var c calls
	op := &net.OpError{Op: opProxyConnect, Net: "tcp", Err: &loud{c: &c, timeout: true}}
	_ = IsTransient(op)
	one := c
	for _, observed := range []bool{false, true} {
		c = calls{}
		_, _, _ = runDo(func(context.Context) error { return op }, observed, WithMaxAttempts(1))
		if c != one {
			t.Errorf("observed %v: Do asked %+v, want one read's %+v", observed, c, one)
		}
	}
}

// opAlias hands out its *net.OpError to As for that type and for net.Error
// alone.
type opAlias struct{ op *net.OpError }

func (opAlias) Error() string { return canaryText }
func (a opAlias) As(target any) bool {
	switch p := target.(type) {
	case **net.OpError:
		*p = a.op
	case *net.Error:
		*p = a.op
	default:
		return false
	}
	return true
}

// A *net.OpError handed out by As whose cause is itself ends the read and is
// not retried; it runs in its own process, so a read that recurses fails the
// test rather than the suite.
func TestASelfCyclicOpErrorHandedOutByAsEnds(t *testing.T) {
	const child = "HTTPCLIENT_SELF_CYCLIC_OP"
	if os.Getenv(child) == "1" {
		op := &net.OpError{Op: "read", Net: "tcp"}
		op.Err = op
		if IsTransient(opAlias{op}) {
			fmt.Println("retried")
			os.Exit(2)
		}
		_ = LogSafeError(opAlias{op}).Error()
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestASelfCyclicOpErrorHandedOutByAsEnds$")
	cmd.Env = append(os.Environ(), child+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		head, _, _ := bytes.Cut(out, []byte("\ngoroutine "))
		t.Fatalf("the read did not end cleanly: %v\n%s", err, head)
	}
}

// ProxyConnectErrorOf reads within the classifiers' one bound: a tunnel whose
// reason lies past it gives no answer.
func TestProxyConnectErrorOfReadsWithinTheClassifiersBound(t *testing.T) {
	op := &net.OpError{Op: opProxyConnect, Net: "tcp", Err: deep(8, &os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED})}
	if pce, ok := ProxyConnectErrorOf(errors.Join(append(resets(125), op)...)); ok {
		t.Errorf("a tunnel whose reason lies past the bound read %v", pce.ProxyConnectReason())
	}
	if pce, ok := ProxyConnectErrorOf(errors.Join(append(resets(100), op)...)); !ok || pce.ProxyConnectReason() != ProxyDialFailed {
		t.Errorf("a tunnel within the bound: %v, %v; want %v", pce, ok, ProxyDialFailed)
	}
}

// LogSafeError of a reduced error returns the same value; GetBytes's
// exhaustion error keeps its text through LogSafeError and the observer.
func TestLogSafeErrorOfAReducedErrorIsTheSameValue(t *testing.T) {
	for name, err := range map[string]error{
		"Permanent":       Permanent(io.EOF),
		"MarkTransient":   MarkTransient(io.EOF),
		"AttemptTimeout":  AttemptTimeout(context.DeadlineExceeded),
		"a failed tunnel": refusedDial(),
		"a foreign join":  errors.Join(io.EOF, errors.New(canaryText)),
		"a status":        NewStatusError(http.StatusServiceUnavailable, 0),
	} {
		r := LogSafeError(err)
		if again := LogSafeError(r); again != r {
			t.Errorf("%s: LogSafeError of its reduction returned another value", name)
		}
	}
	var out Outcome
	client := &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}, Body: http.NoBody}, nil
	})}
	_, err := GetBytes(context.Background(), client, "http://example.invalid/", WithMaxAttempts(2), WithBaseDelay(time.Microsecond),
		WithObserver(Observer{Outcome: func(o Outcome) { out = o }}))
	const prefix = "retries exhausted after"
	for name, e := range map[string]error{"returned": err, "reduced": LogSafeError(err), "observed": out.Err} {
		if e == nil || !strings.HasPrefix(e.Error(), prefix) {
			t.Errorf("GetBytes's exhaustion error, %s: %v, want the %q text", name, e, prefix)
		}
	}
}

// A reduced error inside a new error is read again from its record: the
// text stays within the reduction's bound, errors.Is no longer matches the
// earlier reduced value, and its foreign value is not asked again.
func TestAReducedErrorInsideANewErrorIsReadAgain(t *testing.T) {
	var c calls
	leaf := LogSafeError(&loud{c: &c, transient: true})
	asked := c
	r := leaf
	for range 10 {
		r = LogSafeError(errors.Join(r, r))
	}
	if lines := strings.Count(r.Error(), "\n") + 1; lines > projectBudget {
		t.Errorf("ten self-joins render %d lines, want at most %d", lines, projectBudget)
	}
	if errors.Is(r, leaf) {
		t.Error("errors.Is still matches the earlier reduced value")
	}
	if c != asked {
		t.Errorf("reading the reduced error again asked its foreign value: %+v, want %+v", c, asked)
	}
}

// errors.As on a reduction hands out a fresh copy of each of the library's
// errors with fields an app can set; a direct type assertion no longer finds
// them, errors.Is still matches the original, and a body-limit error is kept.
func TestLogSafeErrorHandsOutCopiesOfMutableErrors(t *testing.T) {
	se := NewStatusError(http.StatusServiceUnavailable, time.Second)
	r := LogSafeError(se)
	if _, direct := r.(*StatusError); direct {
		t.Error("a direct type assertion still finds the *StatusError")
	}
	a, okA := errors.AsType[*StatusError](r)
	b, okB := errors.AsType[*StatusError](r)
	if !okA || !okB || a == b || a == se || a.Code != se.Code || a.RetryAfter() != time.Second {
		t.Fatalf("errors.As gave %p and %p for %p", a, b, se)
	}
	a.Code, se.Code = http.StatusNotFound, http.StatusTeapot
	if c, _ := errors.AsType[*StatusError](r); c.Code != http.StatusServiceUnavailable {
		t.Errorf("an edit reached the reduction: Code %d", c.Code)
	}
	if !errors.Is(r, se) {
		t.Error("errors.Is no longer matches the original *StatusError")
	}
	redirect := &RedirectRefusedError{Origin: "https://example.invalid", Reason: RedirectNotAllowed}
	if got, ok := errors.AsType[*RedirectRefusedError](LogSafeError(redirect)); !ok || got == redirect || got.Origin != redirect.Origin || got.Reason != redirect.Reason {
		t.Errorf("errors.As gave %+v for %+v, want a fresh equal copy", got, redirect)
	}
	proxy := &ProxyError{Input: ProxyHTTP, Reason: ProxyNoScheme}
	if got, ok := errors.AsType[*ProxyError](LogSafeError(proxy)); !ok || got == proxy || *got != *proxy {
		t.Errorf("errors.As gave %+v for %+v, want a fresh equal copy", got, proxy)
	}
	limit := NewResponseTooLargeError(10)
	if got, ok := errors.AsType[*ResponseTooLargeError](LogSafeError(limit)); !ok || got != limit {
		t.Error("the *ResponseTooLargeError was not kept")
	}
	client := &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{}, Body: http.NoBody}, nil
	})}
	_, err := GetBytes(context.Background(), client, "http://example.invalid/")
	if _, direct := err.(*StatusError); direct {
		t.Error("GetBytes's status error still answers a direct type assertion")
	}
	if _, ok := errors.AsType[*StatusError](err); !ok {
		t.Error("GetBytes's status error no longer answers errors.As")
	}
}

// errors.As to net.Error on a reduction answers the recorded Timeout and
// Temporary false.
func TestAReducedNetworkErrorIsNeverTemporary(t *testing.T) {
	r := LogSafeError(&net.OpError{Op: "accept", Net: "tcp", Err: syscall.EMFILE})
	ne, ok := errors.AsType[net.Error](r)
	if !ok || ne.Temporary() || ne.Timeout() {
		t.Errorf("errors.As to net.Error: %v, Temporary %v, Timeout %v; want a non-temporary answer", ok, ok && ne.Temporary(), ok && ne.Timeout())
	}
}

// On a reduced error, ProxyConnectErrorOf reads the original's record, so it
// finds a tunnel past the text's cutoff, which errors.As does not reach.
func TestProxyConnectErrorOfReadsTheWholeRecordOfAReducedError(t *testing.T) {
	leaves := make([]error, 40)
	for i := range leaves {
		leaves[i] = &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	}
	r := LogSafeError(errors.Join(append(leaves, refusedDial())...))
	if _, visible := errors.AsType[*ProxyConnectError](r); visible {
		t.Fatal("the tunnel is within the text's cutoff; the test needs it past")
	}
	if pce, ok := ProxyConnectErrorOf(r); !ok || pce.ProxyConnectReason() != ProxyDialFailed {
		t.Errorf("ProxyConnectErrorOf the reduction = %v, %v; want %v", pce, ok, ProxyDialFailed)
	}
}

// A reduced SOCKS5 failure keeps its recorded reason when a wrapper's As
// forwards to it, so beside a retryable dial failure the verdict and the
// rate-limit waits are the same in either order.
func TestAReducedSocksFailureKeepsItsReasonInEitherOrder(t *testing.T) {
	socks := LogSafeError(&net.OpError{Op: opSocksConnect, Net: "tcp", Err: errors.New("unknown error host unreachable")})
	dial := &net.OpError{Op: "dial", Net: "tcp", Err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}}
	limited := NewStatusError(http.StatusTooManyRequests, 2*time.Second)
	for name, branches := range map[string][]error{
		"socks first": {asAndUnwrap{socks}, dial},
		"dial first":  {dial, asAndUnwrap{socks}},
	} {
		err := errors.Join(branches...)
		if !IsTransient(err) || !IsTransient(LogSafeError(err)) {
			t.Errorf("%s: IsTransient raw %v, reduced %v, want true", name, IsTransient(err), IsTransient(LogSafeError(err)))
		}
		if n, _, _ := runDo(func(context.Context) error { return err }, false); n != 3 {
			t.Errorf("%s: Do ran %d attempts, want 3", name, n)
		}
		if pce, ok := ProxyConnectErrorOf(err); !ok || pce.ProxyConnectReason() != ProxyUnavailable {
			t.Errorf("%s: ProxyConnectErrorOf = %v, %v; want %v", name, pce, ok, ProxyUnavailable)
		}
		with429 := errors.Join(append(slices.Clone(branches), limited)...)
		for mode, opt := range map[string]DoOption{"retry": WithRateLimitRetry(10 * time.Second), "only": WithRateLimitOnly(10 * time.Second)} {
			if a, _ := firstAttempt(func(context.Context) error { return with429 }, opt); a.Wait != 2*time.Second {
				t.Errorf("%s, rate limit %s: Wait %v, want 2s", name, mode, a.Wait)
			}
		}
	}
}

// A *ProxyConnectError that ProxyConnectErrorOf builds, or Do's tunnel
// rewrite returns, holds copies: its *net.OpError keeps Op and Net and drops
// its addresses, and no query asks the foreign value under it again.
func TestABuiltProxyConnectErrorHoldsCopies(t *testing.T) {
	addr := &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 3128}
	var c calls
	op := &net.OpError{Op: opProxyConnect, Net: "tcp", Source: addr, Addr: addr, Err: &loud{c: &c}}
	pce, ok := ProxyConnectErrorOf(op)
	if !ok {
		t.Fatal("no *ProxyConnectError for a failed tunnel")
	}
	_, rewritten := Do(context.Background(), func(context.Context) (struct{}, error) { return struct{}{}, op }, WithMaxAttempts(1))
	for name, e := range map[string]error{"ProxyConnectErrorOf": pce, "Do": rewritten} {
		got, ok := errors.AsType[*net.OpError](e)
		if !ok || got == op || got.Op != op.Op || got.Net != op.Net || got.Addr != nil || got.Source != nil {
			t.Errorf("%s: errors.As gave %+v, want a copy with Op and Net and no address", name, got)
		}
	}
	before := c
	_ = errors.Is(pce, io.EOF)
	_ = pce.Timeout()
	if c != before {
		t.Errorf("a query asked the foreign cause again: %+v, want %+v", c, before)
	}
}

// The outcome of a call that ended on its last attempt's failure carries that
// attempt's diagnostic.
func TestTheOutcomeReusesTheLastAttemptsDiagnostic(t *testing.T) {
	_, attempts, out := runDo(func(context.Context) error { return Permanent(io.EOF) }, true)
	if len(attempts) != 1 || attempts[0].Err == nil || attempts[0].Err != out.Err {
		t.Errorf("attempts %+v, outcome %+v: want one attempt whose Err is the outcome's", attempts, out)
	}
}

// cycleOne is a wrapper that counts its Unwrap calls and can reach itself.
type cycleOne struct {
	next error
	n    *int
}

func (*cycleOne) Error() string   { return canaryText }
func (c *cycleOne) Unwrap() error { *c.n++; return c.next }

// A cycle ends the read in either order: its verdict is terminal, the value
// is asked once, and its reduction stays bounded.
func TestACycleRefusesRetryInEitherOrder(t *testing.T) {
	var n int
	a := &cycleOne{n: &n}
	b := errors.Join(a, says{})
	a.next = b
	for name, err := range map[string]error{
		"mark first": errors.Join(MarkTransient(b), a),
		"mark last":  errors.Join(a, MarkTransient(b)),
	} {
		n = 0
		if IsTransient(err) || n != 1 {
			t.Errorf("%s: IsTransient %v after %d Unwrap calls, want false after 1", name, IsTransient(err), n)
		}
		if ran, _, _ := runDo(func(context.Context) error { return err }, false); ran != 1 {
			t.Errorf("%s: Do ran %d attempts, want 1", name, ran)
		}
		if lines := strings.Count(LogSafeError(err).Error(), "\n") + 1; lines > projectBudget {
			t.Errorf("%s: the reduction renders %d lines", name, lines)
		}
	}
}

// signedZero unwraps to a Permanent mark when it is negative zero, which ==
// cannot tell from positive zero.
type signedZero float64

func (signedZero) Error() string { return canaryText }
func (z signedZero) Unwrap() error {
	if math.Signbit(float64(z)) {
		return Permanent(io.EOF)
	}
	return nil
}

// sliceWrap is a wrapper of no pointer identity that counts its Unwrap calls.
type sliceWrap struct {
	kids []error
	n    *int
}

func (sliceWrap) Error() string     { return canaryText }
func (w sliceWrap) Unwrap() []error { *w.n++; return w.kids }

// The read merges values by pointer identity alone: two equal values of no
// pointer identity are read apart, and each is asked once where it appears.
func TestTheReadMergesValuesByPointerIdentityAlone(t *testing.T) {
	pos, neg := signedZero(0), signedZero(math.Copysign(0, -1))
	for name, err := range map[string]error{
		"positive first": errors.Join(pos, neg, syscall.ECONNRESET),
		"negative first": errors.Join(neg, pos, syscall.ECONNRESET),
	} {
		if IsTransient(err) || IsTransient(LogSafeError(err)) {
			t.Errorf("%s: the Permanent mark under negative zero was not read", name)
		}
	}
	var n int
	var e error = syscall.ECONNRESET
	for range 16 {
		e = sliceWrap{kids: []error{e}, n: &n}
	}
	if got := CauseOf(e); got != CauseReset || n != 16 {
		t.Errorf("CauseOf = %v after %d Unwrap calls, want %v after 16", got, n, CauseReset)
	}
	n = 0
	if r := LogSafeError(e); !errors.Is(r, syscall.ECONNRESET) || n != 16 {
		t.Errorf("the reduction matches the errno %v after %d Unwrap calls, want true after 16", errors.Is(r, syscall.ECONNRESET), n)
	}
}
