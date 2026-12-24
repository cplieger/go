package httpclient

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/outbound/internal/proxyrule"
)

func runDo(t *testing.T, fn func(ctx context.Context) error, observed bool, opts ...DoOption) (ran int, attempts []Attempt, out Outcome) {
	all := append([]DoOption{WithMaxAttempts(3), WithBaseDelay(time.Microsecond)}, opts...)
	if observed {
		all = append(all, WithObserver(Observer{
			Attempt: func(a Attempt) { attempts = append(attempts, a) },
			Outcome: func(o Outcome) { out = o },
		}))
	}
	_, _ = Do(t.Context(), func(ctx context.Context) (struct{}, error) {
		ran++
		return struct{}{}, fn(ctx)
	}, all...)
	return ran, attempts, out
}

// firstAttempt ends the call from the observer, so no wait is slept.
func firstAttempt(t *testing.T, fn func(ctx context.Context) error, opts ...DoOption) (Attempt, int) {
	ctx, cancel := context.WithCancel(t.Context())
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
// an error over the bound is refused raw, reduced and by Do and GetBytes.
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
			if n, _, _ := runDo(t, func(context.Context) error { return err }, observed); n != attemptsFor(tc.transient) {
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
		if raw, reduced := IsTransient(err), IsTransient(LogSafeError(err)); raw || reduced {
			t.Errorf("%s: IsTransient raw %v, reduced %v, want false", name, raw, reduced)
		}
		if n, _, _ := runDo(t, func(context.Context) error { return err }, false); n != 1 {
			t.Errorf("%s: Do ran %d attempts, want 1", name, n)
		}
		if n, _, _ := runDo(t, func(context.Context) error { return err }, false, WithRateLimitRetry(time.Millisecond)); n != 1 {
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

// opOnly hands out its *net.OpError through As, to that type alone.
type opOnly struct{ op *net.OpError }

func (*opOnly) Error() string { return canaryText }
func (o *opOnly) As(target any) bool {
	p, ok := target.(**net.OpError)
	if ok {
		*p = o.op
	}
	return ok
}

// An As answer spends its target's slots at each place its owner appears,
// whatever the order of the branches: adapters handing out operations of two
// and four slots, one of them twice, fit at 128 slots in either order and are
// cut at 129 in either order.
func TestAnAsAnswerSpendsItsSlotsInEitherOrder(t *testing.T) {
	two := &opOnly{&net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}}
	four := &opOnly{&net.OpError{Op: "read", Net: "tcp", Err: &os.SyscallError{Syscall: "read", Err: errors.Join(syscall.ECONNRESET)}}}
	adapters := []error{two, four, two} // with the join: 1 + (1+2) + (1+4) + (1+2) = 12 slots
	for _, tc := range []struct {
		padding   int
		transient bool
	}{{116, true}, {117, false}} {
		for name, branches := range map[string][]error{
			"adapters first": append(slices.Clone(adapters), resets(tc.padding)...),
			"adapters last":  append(resets(tc.padding), adapters...),
		} {
			err := errors.Join(branches...)
			if raw, reduced := IsTransient(err), IsTransient(LogSafeError(err)); raw != tc.transient || reduced != tc.transient {
				t.Errorf("%d slots, %s: IsTransient raw %v, reduced %v, want %v", 12+tc.padding, name, raw, reduced, tc.transient)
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
			if transient, cause := IsTransient(e), CauseOf(e); !transient || cause != CauseTimeout {
				t.Errorf("%s, %s: IsTransient %v, CauseOf %v, want a retried timeout", name, form, transient, cause)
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

func overURL(err error) error { return &url.Error{Op: "Get", URL: "http://example.invalid/", Err: err} }

// WithAttemptTimeout marks an expired attempt only when the function's
// error is the deadline, answers it by its own Is, or is one *url.Error over
// such a value; the mark is on the error Do returns and on each Attempt.Err.
func TestTheAttemptTimeoutMarkReadsTheTopOfTheError(t *testing.T) {
	readTimeout := &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}
	for _, tc := range []struct {
		name     string
		build    func(deadline error) error
		marked   bool
		attempts int
	}{
		{"the deadline itself", func(d error) error { return d }, true, 3},
		{"its own Is", func(error) error { return deadlineIs{} }, true, 3},
		{"one *url.Error over it", overURL, true, 3},
		{"one *url.Error over its own Is", func(error) error { return overURL(deadlineIs{}) }, true, 3},
		{"two *url.Error envelopes over it", func(d error) error { return overURL(overURL(d)) }, false, 1},
		{"deeper under a wrapper", func(d error) error { return fmt.Errorf("fetch: %w", d) }, false, 1},
		{"a Transient wrapper over it", func(d error) error { return refuses{d} }, false, 1},
		{"one branch of a join", func(d error) error { return errors.Join(d, errors.New(canaryText)) }, false, 1},
		{"a retryable timeout of its own, deeper", func(error) error { return fmt.Errorf("fetch: %w", readTimeout) }, false, 3},
	} {
		ran := 0
		var attempts []Attempt
		_, err := Do(context.Background(), func(ctx context.Context) (struct{}, error) {
			ran++
			<-ctx.Done()
			return struct{}{}, tc.build(ctx.Err())
		}, WithMaxAttempts(3), WithBaseDelay(time.Microsecond), WithAttemptTimeout(time.Millisecond),
			WithObserver(Observer{Attempt: func(a Attempt) { attempts = append(attempts, a) }}))
		if ran != tc.attempts {
			t.Errorf("%s: Do ran %d attempts, want %d", tc.name, ran, tc.attempts)
		}
		if got := IsAttemptTimeout(err); got != tc.marked {
			t.Errorf("%s: IsAttemptTimeout of Do's error = %v, want %v", tc.name, got, tc.marked)
		}
		if len(attempts) != ran {
			t.Fatalf("%s: the observer saw %d attempts of %d", tc.name, len(attempts), ran)
		}
		for i, a := range attempts {
			if got := IsAttemptTimeout(a.Err); got != tc.marked {
				t.Errorf("%s: IsAttemptTimeout of attempt %d's Err = %v, want %v", tc.name, i+1, got, tc.marked)
			}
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
			if n, _, _ := runDo(t, func(context.Context) error { return err }, false); n != attemptsFor(tc.transient) {
				t.Errorf("%s, %s: Do ran %d attempts, want %d", tc.name, order, n, attemptsFor(tc.transient))
			}
		}
	}
	if !IsTransient(AttemptTimeout(says{})) {
		t.Error("a mark did not stand over the declared verdict it wraps")
	}
}

// A redirect hook's error comes with a response, so GetBytes never marks it
// as net/http's own bound on the attempt; the same timeout with no response
// is marked.
func TestGetBytesDoesNotMarkARedirectHooksError(t *testing.T) {
	stalled := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	t.Cleanup(stalled.Close)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/next", http.StatusFound)
	}))
	t.Cleanup(redirect.Close)
	ran := false
	hook := func(next *http.Request, _ []*http.Request) error {
		ran = true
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
	_, err := GetBytes(t.Context(), &http.Client{CheckRedirect: hook}, redirect.URL, WithMaxAttempts(1))
	if err == nil || !ran {
		t.Fatalf("GetBytes = %v with the hook run %v, want the hook's refusal", err, ran)
	}
	if marked, cause := IsAttemptTimeout(err), CauseOf(err); marked || cause != CauseTimeout {
		t.Errorf("a redirect hook's timeout: IsAttemptTimeout %v, CauseOf %v; want unmarked, %v", marked, cause, CauseTimeout)
	}
	_, err = GetBytes(t.Context(), &http.Client{Timeout: 20 * time.Millisecond}, stalled.URL, WithMaxAttempts(1))
	if !IsAttemptTimeout(err) {
		t.Errorf("the client's own timeout with no response: IsAttemptTimeout(%v) = false, want true", err)
	}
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
	cyc := &cycleJoin{}
	cyc.kids = []error{retryable, says{transient: true, wait: time.Second}, cyc}
	for _, tc := range []struct {
		name   string
		err    error
		status int
	}{
		{"404 first, past the bound", wide(126, refused, retryable), 0},
		{"503 first, past the bound", wide(126, retryable, refused), 0},
		{"a hint handed out over a chain past the bound, first", errors.Join(hinted, syscall.ECONNRESET), 0},
		{"a hint handed out over a chain past the bound, last", errors.Join(syscall.ECONNRESET, hinted), 0},
		{"a 503 and a hint ahead of a cycle", cyc, 0},
		{"404 first, within the bound", wide(125, refused, retryable), http.StatusNotFound},
		{"503 first, within the bound", wide(125, retryable, refused), http.StatusNotFound},
	} {
		a, n := firstAttempt(t, func(context.Context) error { return tc.err })
		if n != 1 || a.Status != tc.status || a.RetryAfter != 0 || a.Wait != 0 {
			t.Errorf("%s: %d attempts, Status %d, RetryAfter %v, Wait %v; want 1, %d, 0, 0", tc.name, n, a.Status, a.RetryAfter, a.Wait, tc.status)
		}
		if tc.status != 0 {
			continue
		}
		var tr Transient
		var hint RetryAfterHint
		r := LogSafeError(tc.err)
		if errors.As(r, &tr) || errors.As(r, &hint) {
			t.Errorf("%s: errors.As on the reduced error finds a Transient or RetryAfterHint answer", tc.name)
		}
	}
}

func TestAResponsesOwnStatusOutlivesAnErrorReadInPart(t *testing.T) {
	redirect := roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {"http://example.invalid/next"}, "Retry-After": {"7"}}, Body: http.NoBody}, nil
	})
	refuse := func(*http.Request, []*http.Request) error {
		return errors.Join(append([]error{NewStatusError(http.StatusServiceUnavailable, 5*time.Second)}, resets(200)...)...)
	}
	var attempts []Attempt
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	_, err := GetBytes(t.Context(), &http.Client{Transport: redirect, CheckRedirect: refuse}, "http://example.invalid/",
		WithMaxAttempts(3), WithBaseDelay(time.Microsecond), WithLogger(logger), WithObserver(Observer{Attempt: func(a Attempt) { attempts = append(attempts, a) }}))
	if err == nil || len(attempts) != 1 {
		t.Fatalf("GetBytes = %v after %d attempts, want one failed attempt", err, len(attempts))
	}
	if a := attempts[0]; a.Status != http.StatusFound || a.RetryAfter != 7*time.Second {
		t.Errorf("Attempt.Status %d, RetryAfter %v; want the response's 302 and 7s", a.Status, a.RetryAfter)
	}
	if strings.Contains(buf.String(), "status=503") {
		t.Errorf("a log record names the status of the error read in part: %s", buf.String())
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

// editingBody is a retryable response's body whose drain takes time and
// edits the response's Retry-After header.
type editingBody struct {
	header http.Header
	takes  time.Duration
}

func (b editingBody) Read([]byte) (int, error) {
	time.Sleep(b.takes)
	b.header.Set("Retry-After", "1")
	return 0, io.EOF
}

func (editingBody) Close() error { return nil }

func TestARetryAfterIsReadOnArrival(t *testing.T) {
	const hook, asked = 10 * time.Second, 30 * time.Second
	// first answers 503 with header h once, then 200, recording each send.
	first := func(sends *[]time.Time, h http.Header, body func(http.Header) io.ReadCloser) http.RoundTripper {
		return roundTripperFunc(func(*http.Request) (*http.Response, error) {
			*sends = append(*sends, time.Now())
			if len(*sends) == 1 {
				return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: h, Body: body(h)}, nil
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody}, nil
		})
	}
	noBody := func(http.Header) io.ReadCloser { return http.NoBody }
	record := func(got *[]Attempt) Observer { return Observer{Attempt: func(a Attempt) { *got = append(*got, a) }} }
	want := func(t *testing.T, got []Attempt, sends []time.Time, wait, gap time.Duration) {
		t.Helper()
		if len(got) == 0 || len(sends) != 2 {
			t.Fatalf("%d attempts, %d sends; want a retry", len(got), len(sends))
		}
		if a, sent := got[0], sends[1].Sub(sends[0]); a.RetryAfter != wait || a.Wait != wait || sent != gap {
			t.Errorf("RetryAfter %v, Wait %v, next send after %v; want %v, %v, %v", a.RetryAfter, a.Wait, sent, wait, wait, gap)
		}
	}
	roundTrip := func(t *testing.T, rt http.RoundTripper, cfg TransportConfig) {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://example.invalid/", http.NoBody)
		if resp, err := NewRetryRoundTripper(rt, cfg).RoundTrip(req); err == nil {
			_ = resp.Body.Close()
		}
	}
	t.Run("the transport, a CheckRetry that edits the header", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var sends []time.Time
			var got []Attempt
			h := http.Header{"Retry-After": {time.Now().Add(asked).UTC().Format(http.TimeFormat)}}
			check := func(_ context.Context, resp *http.Response, _ error) (bool, error) {
				if resp.StatusCode != http.StatusServiceUnavailable {
					return false, nil
				}
				resp.Header.Set("Retry-After", "1")
				time.Sleep(hook)
				return true, nil
			}
			roundTrip(t, first(&sends, h, noBody), TransportConfig{MaxAttempts: 2, CheckRetry: check, Observer: record(&got)})
			want(t, got, sends, asked, hook+asked)
		})
	})
	t.Run("GetBytes, a body drain that edits the header", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var sends []time.Time
			var got []Attempt
			h := http.Header{"Retry-After": {time.Now().Add(asked).UTC().Format(http.TimeFormat)}}
			drained := func(h http.Header) io.ReadCloser { return editingBody{header: h, takes: hook} }
			_, _ = GetBytes(t.Context(), &http.Client{Transport: first(&sends, h, drained)}, "http://example.invalid/", WithMaxAttempts(2), WithObserver(record(&got)))
			want(t, got, sends, asked, hook+asked)
		})
	})
	t.Run("the transport, an over-cap value", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var sends []time.Time
			var got []Attempt
			roundTrip(t, first(&sends, http.Header{"Retry-After": {"120"}}, noBody), TransportConfig{MaxAttempts: 2, Observer: record(&got)})
			want(t, got, sends, RetryAfterCap, RetryAfterCap)
		})
	})
	t.Run("GetBytes, an over-cap value", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var sends []time.Time
			var got []Attempt
			always := roundTripperFunc(func(*http.Request) (*http.Response, error) {
				sends = append(sends, time.Now())
				return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{"Retry-After": {"120"}}, Body: http.NoBody}, nil
			})
			_, err := GetBytes(t.Context(), &http.Client{Transport: always}, "http://example.invalid/", WithMaxAttempts(2), WithObserver(record(&got)))
			want(t, got, sends, RetryAfterCap, RetryAfterCap)
			hint, hinted := errors.AsType[RetryAfterHint](err)
			status, ok := errors.AsType[*StatusError](err)
			if !hinted || hint.RetryAfterHint() != RetryAfterCap || !ok || status.RetryAfter() != 120*time.Second {
				t.Errorf("the exhaustion: hint %v (%v), status error %v (%v); want a %v hint over a raw 2m0s", hinted, err, ok, status, RetryAfterCap)
			}
		})
	})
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
	_ = IsTransient(errors.Join(append(resets(126), asOnly{countedPanicTimeout{&n}})...)) // the join and 126 resets: the owner is slot 128
	if n != 0 {
		t.Errorf("a Timeout past the bound was asked %d times, want 0", n)
	}
	if got := CauseOf(panicTimeoutAs{}); got != CauseUnknown {
		t.Errorf("CauseOf a value whose own Timeout panicked = %v, want %v from no answer", got, CauseUnknown)
	}
}

// Do, its tunnel rewrite and its observer read one record of
// each attempt, so they ask an error's methods no more often than one
// standalone read does.
func TestAnAttemptsConsumersShareOneRead(t *testing.T) {
	var c calls
	op := &net.OpError{Op: opProxyConnect, Net: "tcp", Err: &loud{c: &c, timeout: true}}
	_ = IsTransient(op)
	one := c
	for _, observed := range []bool{false, true} {
		c = calls{}
		_, _, _ = runDo(t, func(context.Context) error { return op }, observed, WithMaxAttempts(1))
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
	const child = "httpclient-self-cyclic-op-child"
	if slices.Contains(flag.Args(), child) {
		debug.SetMaxStack(32 << 20)
		op := &net.OpError{Op: "read", Net: "tcp"}
		op.Err = op
		if IsTransient(opAlias{op}) {
			fmt.Println("retried")
			os.Exit(2)
		}
		_ = LogSafeError(opAlias{op}).Error()
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestASelfCyclicOpErrorHandedOutByAsEnds$", child)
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
}

func TestGetBytesKeepsItsExhaustionText(t *testing.T) {
	var out Outcome
	client := &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}, Body: http.NoBody}, nil
	})}
	_, err := GetBytes(t.Context(), client, "http://example.invalid/", WithMaxAttempts(2), WithBaseDelay(time.Microsecond),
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
	proxy := &ProxyError{Input: ProxyHTTP, Reason: proxyrule.NoScheme}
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
	temporary, _ := ne.(interface{ Temporary() bool }) // the method net.Error still declares, deprecated
	if !ok || temporary.Temporary() || ne.Timeout() {
		t.Errorf("errors.As to net.Error: %v, Temporary %v, Timeout %v; want a non-temporary answer", ok, ok && temporary.Temporary(), ok && ne.Timeout())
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

// failing is a transport whose every round trip fails with err, counting them.
func failing(err error, sent *int) http.RoundTripper {
	return roundTripperFunc(func(*http.Request) (*http.Response, error) { *sent++; return nil, err })
}

// A reduced SOCKS5 failure, from LogSafeError or GetBytes, keeps its recorded
// reason when a wrapper's As forwards to it, so beside a retryable dial
// failure, raw or itself reduced and forwarded, the verdict, the retries of
// every door and the rate-limit waits and statuses are the same in either
// order.
func TestAReducedSocksFailureKeepsItsReasonInEitherOrder(t *testing.T) {
	socksOp := &net.OpError{Op: opSocksConnect, Net: "tcp", Err: errors.New("unknown error host unreachable")}
	var once int
	_, fromGet := GetBytes(context.Background(), &http.Client{Transport: failing(socksOp, &once)}, "http://example.invalid/", WithMaxAttempts(1))
	if fromGet == nil {
		t.Fatal("GetBytes returned no error for a failed SOCKS5 connect")
	}
	dial := &net.OpError{Op: "dial", Net: "tcp", Err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}}
	limited := NewStatusError(http.StatusTooManyRequests, 2*time.Second)
	for source, socks := range map[string]error{"LogSafeError": LogSafeError(socksOp), "GetBytes": fromGet} {
		for dialForm, d := range map[string]error{"raw dial": dial, "reduced dial, forwarded": asAndUnwrap{LogSafeError(dial)}} {
			for order, branches := range map[string][]error{
				"socks first": {asAndUnwrap{socks}, d},
				"dial first":  {d, asAndUnwrap{socks}},
			} {
				name := source + ", " + dialForm + ", " + order
				err := errors.Join(branches...)
				if raw, reduced := IsTransient(err), IsTransient(LogSafeError(err)); !raw || !reduced {
					t.Errorf("%s: IsTransient raw %v, reduced %v, want true", name, raw, reduced)
				}
				if n, _, _ := runDo(t, func(context.Context) error { return err }, false); n != 3 {
					t.Errorf("%s: Do ran %d attempts, want 3", name, n)
				}
				var sent int
				_, _ = GetBytes(context.Background(), &http.Client{Transport: failing(err, &sent)}, "http://example.invalid/", WithMaxAttempts(3), WithBaseDelay(time.Microsecond))
				if sent != 3 {
					t.Errorf("%s: GetBytes sent %d requests, want 3", name, sent)
				}
				sent = 0
				rt := NewRetryRoundTripper(failing(err, &sent), TransportConfig{MaxAttempts: 3, BaseDelay: time.Microsecond})
				req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://example.invalid/", http.NoBody)
				_, _ = rt.RoundTrip(req) //nolint:bodyclose // no response: every round trip fails
				if sent != 3 {
					t.Errorf("%s: the retry round tripper sent %d requests, want 3", name, sent)
				}
				if pce, ok := ProxyConnectErrorOf(err); !ok || pce.ProxyConnectReason() != ProxyUnavailable {
					t.Errorf("%s: ProxyConnectErrorOf = %v, %v; want %v", name, pce, ok, ProxyUnavailable)
				}
				with429 := errors.Join(append(slices.Clone(branches), limited)...)
				for mode, opt := range map[string]DoOption{"retry": WithRateLimitRetry(10 * time.Second), "only": WithRateLimitOnly(10 * time.Second)} {
					if a, _ := firstAttempt(t, func(context.Context) error { return with429 }, opt); a.Wait != 2*time.Second || a.Status != http.StatusTooManyRequests {
						t.Errorf("%s, rate limit %s: Wait %v, Status %d; want 2s, 429", name, mode, a.Wait, a.Status)
					}
				}
			}
		}
	}
}

// builtFrom returns the *ProxyConnectError that ProxyConnectErrorOf builds
// from err and the one Do's tunnel rewrite returns for it, each as an error.
func builtFrom(t *testing.T, err error) map[string]error {
	t.Helper()
	pce, ok := ProxyConnectErrorOf(err)
	if !ok {
		t.Fatal("ProxyConnectErrorOf found no *ProxyConnectError for a failed tunnel")
	}
	_, rewritten := Do(context.Background(), func(context.Context) (struct{}, error) { return struct{}{}, err }, WithMaxAttempts(1))
	if _, ok := errors.AsType[*ProxyConnectError](rewritten); !ok {
		t.Fatalf("Do's error %v holds no *ProxyConnectError", rewritten)
	}
	return map[string]error{"ProxyConnectErrorOf": pce, "Do": rewritten}
}

// A *ProxyConnectError that ProxyConnectErrorOf builds, or Do's tunnel
// rewrite returns, for a tunnel at the top of the error or under one
// *url.Error, reaches only its bounded safe cause: network copies without
// addresses or free text, the sentinels and errnos within the inspection
// cutoff and none past it, the recorded Timeout, and no method of a foreign
// value once it is returned.
func TestABuiltProxyConnectErrorReachesOnlyItsSafeCause(t *testing.T) {
	addr := &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 3128}
	for _, top := range []bool{true, false} {
		var c calls
		dns := &net.DNSError{Err: canaryText, Name: "proxy.example.invalid", Server: "192.0.2.53:53", IsNotFound: true, UnwrapErr: &loud{c: &c}}
		// The refusal and the DNS error sit inside the 32-slot cutoff; EPIPE
		// follows 40 resets, past it.
		cause := errors.Join(append([]error{syscall.ECONNREFUSED, dns}, append(resets(40), syscall.EPIPE)...)...)
		op := &net.OpError{Op: opProxyConnect, Net: "tcp", Source: addr, Addr: addr, Err: cause}
		var err error = op
		where := "at the top"
		if !top {
			err, where = overURL(op), "under a *url.Error"
		}
		for name, e := range builtFrom(t, err) {
			got, ok := errors.AsType[*net.OpError](e)
			if !ok || got == op || got.Op != op.Op || got.Net != op.Net || got.Addr != nil || got.Source != nil {
				t.Errorf("%s, %s: errors.As to *net.OpError gave %+v, want a copy with Op and Net and no address", where, name, got)
			}
			gotDNS, ok := errors.AsType[*net.DNSError](e)
			if !ok || gotDNS == dns || gotDNS.Name != "" || gotDNS.Server != "" || gotDNS.Err != "" || !gotDNS.IsNotFound {
				t.Errorf("%s, %s: errors.As to *net.DNSError gave %+v, want a copy with no name, server or text", where, name, gotDNS)
			}
			if refused, reset, pipe := errors.Is(e, syscall.ECONNREFUSED), errors.Is(e, syscall.ECONNRESET), errors.Is(e, syscall.EPIPE); !refused || !reset || pipe {
				t.Errorf("%s, %s: errors.Is ECONNREFUSED %v, ECONNRESET %v, EPIPE %v; want true, true, false", where, name, refused, reset, pipe)
			}
			before := c
			_ = errors.Is(e, io.EOF)
			_ = errors.Is(e, context.DeadlineExceeded)
			_, _ = errors.AsType[net.Error](e)
			_, _ = errors.AsType[*os.SyscallError](e)
			if c != before {
				t.Errorf("%s, %s: a query after the return asked the foreign value: %+v, want %+v", where, name, c, before)
			}
		}
	}
	for _, timeout := range []bool{false, true} {
		var c calls
		op := &net.OpError{Op: opProxyConnect, Net: "tcp", Err: &loud{c: &c, timeout: timeout}}
		for name, e := range builtFrom(t, op) {
			pce, _ := errors.AsType[*ProxyConnectError](e)
			before := c
			if got := pce.Timeout(); got != timeout {
				t.Errorf("%s: Timeout() = %v, want the recorded %v", name, got, timeout)
			}
			if c != before {
				t.Errorf("%s: Timeout() asked the foreign value: %+v, want %+v", name, c, before)
			}
		}
	}
}

// The outcome of a call that ended on its last attempt's failure carries that
// attempt's diagnostic.
func TestTheOutcomeReusesTheLastAttemptsDiagnostic(t *testing.T) {
	_, attempts, out := runDo(t, func(context.Context) error { return Permanent(io.EOF) }, true)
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
		if transient, calls := IsTransient(err), n; transient || calls != 1 {
			t.Errorf("%s: IsTransient %v after %d Unwrap calls, want false after 1", name, transient, calls)
		}
		if ran, _, _ := runDo(t, func(context.Context) error { return err }, false); ran != 1 {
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
	if matched := errors.Is(LogSafeError(e), syscall.ECONNRESET); !matched || n != 16 {
		t.Errorf("the reduction matches the errno %v after %d Unwrap calls, want true after 16", matched, n)
	}
}

func TestCauseOfNamesWhatTheReadReached(t *testing.T) {
	shared := errors.Join(slices.Repeat([]error{errors.New(canaryText)}, 62)...)
	dns := &net.DNSError{Err: canaryText, Name: "host.invalid"}
	for _, tc := range []struct {
		name string
		last []error
		want Cause
	}{
		{"a reset at slot 128", []error{syscall.ECONNRESET, dns}, CauseReset},
		{"a DNS failure at slot 128", []error{dns, syscall.ECONNRESET}, CauseDNS},
	} {
		// The join and two 63-slot occurrences of shared fill 127 slots with
		// leaves that name no cause, so only slot 128 decides.
		err := errors.Join(append([]error{shared, shared}, tc.last...)...)
		if raw, reduced := CauseOf(err), CauseOf(LogSafeError(err)); raw != tc.want || reduced != tc.want {
			t.Errorf("%s: CauseOf raw %v, reduced %v, want %v", tc.name, raw, reduced, tc.want)
		}
	}
}

func TestProxyConnectErrorOfAnswersWhatItsReadReached(t *testing.T) {
	refused := &ProxyConnectError{reason: ProxyRefused}
	for _, tc := range []struct {
		name string
		err  error
		want ProxyConnectReason
	}{
		{"a tunnel read whole ahead of an oversized suffix", branches(append([]error{refusedDial()}, resets(200)...)), ProxyDialFailed},
		{"a later typed failure within the read", branches{refusedDial(), refused}, ProxyRefused},
		{"a typed failure past the read", branches(append(append([]error{refusedDial()}, resets(200)...), refused)), ProxyDialFailed},
	} {
		if pce, ok := ProxyConnectErrorOf(tc.err); !ok || pce.ProxyConnectReason() != tc.want {
			t.Errorf("%s: ProxyConnectErrorOf = %v, %v; want %v", tc.name, pce, ok, tc.want)
		}
	}
	first := &ProxyConnectError{reason: ProxyUnavailable}
	if pce, ok := ProxyConnectErrorOf(errors.Join(first, refused)); !ok || pce != first {
		t.Errorf("ProxyConnectErrorOf = %p, %v; want the first one, %p", pce, ok, first)
	}
	handed := &ProxyConnectError{reason: ProxyUnavailable}
	if pce, ok := ProxyConnectErrorOf(branches{refusedDial(), asOnly{handed}}); !ok || pce != handed {
		t.Errorf("a typed failure an As answer hands out after a tunnel: ProxyConnectErrorOf = %p, %v; want %p", pce, ok, handed)
	}
}

func TestReducedCopiesStayDetached(t *testing.T) {
	t.Run("a redirect refusal", func(t *testing.T) {
		redirect := &RedirectRefusedError{Origin: "https://example.invalid", Reason: RedirectNotAllowed}
		r := LogSafeError(redirect)
		a, okA := errors.AsType[*RedirectRefusedError](r)
		b, okB := errors.AsType[*RedirectRefusedError](r)
		if !okA || !okB || a == b || a == redirect || b == redirect {
			t.Fatalf("errors.As gave %p and %p for %p, want two fresh copies", a, b, redirect)
		}
		a.Origin, a.Reason = "https://edited.invalid", RedirectTooMany
		redirect.Origin, redirect.Reason = "https://changed.invalid", RedirectDowngrade
		c, _ := errors.AsType[*RedirectRefusedError](r)
		if c == a || c == redirect || c.Origin != "https://example.invalid" || c.Reason != RedirectNotAllowed || c.Error() != "redirects not allowed" {
			t.Errorf("a copy after both edits: %p (earlier %p, original %p), Origin %q, Reason %v, Error %q", c, a, redirect, c.Origin, c.Reason, c.Error())
		}
		if !errors.Is(r, redirect) {
			t.Error("errors.Is no longer matches the original *RedirectRefusedError")
		}
	})
	t.Run("a proxy setting refusal", func(t *testing.T) {
		proxy := &ProxyError{Input: ProxyHTTP, Reason: proxyrule.NoScheme}
		rp := LogSafeError(proxy)
		if _, direct := rp.(*ProxyError); direct {
			t.Error("a direct type assertion still finds the *ProxyError")
		}
		first, okFirst := errors.AsType[*ProxyError](rp)
		second, okSecond := errors.AsType[*ProxyError](rp)
		if !okFirst || !okSecond || first == second || first == proxy || second == proxy {
			t.Fatalf("errors.As gave %p and %p for %p, want two fresh copies", first, second, proxy)
		}
		first.Input, first.Reason = ProxyHTTPS, proxyrule.BadPort
		proxy.Input, proxy.Reason = ProxyHTTPS, proxyrule.NoHost
		again, _ := errors.AsType[*ProxyError](rp)
		if again == first || again == proxy || again.Input != ProxyHTTP || again.Reason != proxyrule.NoScheme || again.Error() != "invalid HTTP_PROXY: no_scheme" {
			t.Errorf("a copy after both edits: %p (earlier %p, original %p), Input %v, Reason %v, Error %q", again, first, proxy, again.Input, again.Reason, again.Error())
		}
		if !errors.Is(rp, proxy) {
			t.Error("errors.Is no longer matches the original *ProxyError")
		}
	})
	t.Run("a network timeout", func(t *testing.T) {
		// os.ErrDeadlineExceeded's own Temporary is true, so false tells the
		// recorded answer from the native one.
		timedOut := LogSafeError(&net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded})
		ne, ok := errors.AsType[net.Error](timedOut)
		temporary, _ := ne.(interface{ Temporary() bool })
		if !ok || !ne.Timeout() || temporary.Temporary() {
			t.Errorf("errors.As to net.Error on a reduced timeout: %v, %v; want Timeout true, Temporary false", ne, ok)
		}
	})
}

func TestEveryDoorsOutcomeReusesTheLastAttemptsDiagnostic(t *testing.T) {
	answer := func(code int) http.RoundTripper {
		return roundTripperFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: code, Header: http.Header{}, Body: http.NoBody}, nil
		})
	}
	get := func(ctx context.Context, code int, stop func()) (attempts []Attempt, out Outcome) {
		_, _ = GetBytes(ctx, &http.Client{Transport: answer(code)}, "http://example.invalid/", WithMaxAttempts(2), WithBaseDelay(time.Microsecond),
			WithObserver(Observer{Attempt: func(a Attempt) { attempts = append(attempts, a); stop() }, Outcome: func(o Outcome) { out = o }}))
		return attempts, out
	}
	trip := func(cfg TransportConfig, rt http.RoundTripper) (attempts []Attempt, out Outcome) {
		cfg.Observer = Observer{Attempt: func(a Attempt) { attempts = append(attempts, a) }, Outcome: func(o Outcome) { out = o }}
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://example.invalid/", http.NoBody)
		if resp, _ := NewRetryRoundTripper(rt, cfg).RoundTrip(req); resp != nil {
			_ = resp.Body.Close()
		}
		return attempts, out
	}
	last := func(attempts []Attempt) error {
		if len(attempts) == 0 {
			return nil
		}
		return attempts[len(attempts)-1].Err
	}
	refused := roundTripperFunc(func(*http.Request) (*http.Response, error) { return nil, Permanent(syscall.ECONNREFUSED) })
	reused := map[string]func() ([]Attempt, Outcome){
		"GetBytes, a status it does not retry": func() ([]Attempt, Outcome) { return get(t.Context(), http.StatusNotFound, func() {}) },
		"the transport, an error it does not retry": func() ([]Attempt, Outcome) {
			return trip(TransportConfig{BaseDelay: time.Microsecond}, refused)
		},
	}
	for name, run := range reused {
		attempts, out := run()
		if len(attempts) != 1 || last(attempts) == nil || last(attempts) != out.Err {
			t.Errorf("%s: attempts %+v, outcome %+v: want one attempt whose Err is the outcome's", name, attempts, out)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	checks := 0
	own := map[string]struct {
		run      func() ([]Attempt, Outcome)
		attempts int
		is       func(error) bool
	}{
		"GetBytes's exhaustion": {
			run:      func() ([]Attempt, Outcome) { return get(t.Context(), http.StatusServiceUnavailable, func() {}) },
			attempts: 2,
			is:       func(err error) bool { return strings.HasPrefix(err.Error(), "retries exhausted after ") },
		},
		"a context stop": {
			run:      func() ([]Attempt, Outcome) { return get(ctx, http.StatusServiceUnavailable, cancel) },
			attempts: 1,
			is:       func(err error) bool { return errors.Is(err, context.Canceled) },
		},
		"a retry hook's failure": {
			run: func() ([]Attempt, Outcome) {
				check := func(context.Context, *http.Response, error) (bool, error) {
					checks++
					return false, errors.New(canaryText)
				}
				return trip(TransportConfig{CheckRetry: check}, refused)
			},
			attempts: 1,
			is:       func(err error) bool { return err.Error() == "httpclient: check retry" && checks == 1 },
		},
	}
	for name, tc := range own {
		attempts, out := tc.run()
		if len(attempts) != tc.attempts || out.Err == nil || out.Err == last(attempts) || !tc.is(out.Err) {
			t.Errorf("%s: %d attempts, outcome %v, last attempt's %v: want %d attempts and an outcome error of its own", name, len(attempts), out.Err, last(attempts), tc.attempts)
		}
	}
}

func TestTheRetryLineNamesTheDecidingStatus(t *testing.T) {
	socksOp := &net.OpError{Op: opSocksConnect, Net: "tcp", Err: errors.New("unknown error host unreachable")}
	forwarded := asAndUnwrap{LogSafeError(socksOp)}
	limited := asAndUnwrap{LogSafeError(NewStatusError(http.StatusTooManyRequests, 2*time.Second))}
	for order, err := range map[string]error{"socks first": errors.Join(forwarded, limited), "429 first": errors.Join(limited, forwarded)} {
		for mode, opt := range map[string]DoOption{"retry": WithRateLimitRetry(10 * time.Second), "only": WithRateLimitOnly(10 * time.Second)} {
			var buf bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
			if a, _ := firstAttempt(t, func(context.Context) error { return err }, opt, WithLogger(logger)); a.Status != http.StatusTooManyRequests {
				t.Errorf("%s, rate limit %s: Attempt.Status %d, want 429", order, mode, a.Status)
			}
			retry := ""
			for line := range strings.Lines(buf.String()) {
				if strings.Contains(line, "request failed, retrying") {
					retry = line
				}
			}
			if !strings.Contains(retry, " status=429 ") && !strings.HasSuffix(strings.TrimSpace(retry), " status=429") {
				t.Errorf("%s, rate limit %s: the retry record %q names no status=429", order, mode, retry)
			}
		}
	}
}

func TestAnErrorReadInPartRefusesTheRateLimitRetry(t *testing.T) {
	limited := NewStatusError(http.StatusTooManyRequests, time.Millisecond)
	cyc := &cycleJoin{}
	cyc.kids = []error{limited, cyc}
	marked := AttemptTimeout(context.DeadlineExceeded)
	for _, tc := range []struct {
		name     string
		err      error
		attempts int
	}{
		{"a 429 ahead of a suffix past the bound", errors.Join(append([]error{limited}, resets(200)...)...), 1},
		{"a 429 ahead of a cycle", cyc, 1},
		{"a whole 429 beside a declared no", errors.Join(limited, says{}), 3},
		{"a mark beside a proxy's refusal", errors.Join(marked, &ProxyConnectError{reason: ProxyRefused}), 1},
		{"a mark beside a part not read", errors.Join(append([]error{marked}, resets(200)...)...), 1},
	} {
		for mode, opt := range map[string]DoOption{"retry": WithRateLimitRetry(time.Millisecond), "only": WithRateLimitOnly(time.Millisecond)} {
			for _, observed := range []bool{false, true} {
				n, attempts, _ := runDo(t, func(context.Context) error { return tc.err }, observed, opt)
				if n != tc.attempts {
					t.Errorf("%s, rate limit %s, observed %v: Do ran %d attempts, want %d", tc.name, mode, observed, n, tc.attempts)
				}
				if observed && tc.attempts == 1 && (len(attempts) != 1 || attempts[0].Wait != 0 || attempts[0].RetryAfter != 0) {
					t.Errorf("%s, rate limit %s: attempts %+v, want one with no wait and no Retry-After", tc.name, mode, attempts)
				}
			}
		}
	}
	for name, err := range map[string]error{"past the bound": errors.Join(resets(200)...), "a cycle": cyc} {
		for _, observed := range []bool{false, true} {
			var watch Observer
			if observed {
				watch = Observer{Attempt: func(Attempt) {}}
			}
			var sent int
			_, _ = GetBytes(t.Context(), &http.Client{Transport: failing(err, &sent)}, "http://example.invalid/",
				WithMaxAttempts(3), WithBaseDelay(time.Microsecond), WithObserver(watch))
			if sent != 1 {
				t.Errorf("%s, observed %v: GetBytes sent %d requests, want 1", name, observed, sent)
			}
			sent = 0
			rt := NewRetryRoundTripper(failing(err, &sent), TransportConfig{MaxAttempts: 3, BaseDelay: time.Microsecond, Observer: watch})
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://example.invalid/", http.NoBody)
			_, _ = rt.RoundTrip(req) //nolint:bodyclose // no response: every round trip fails
			if sent != 1 {
				t.Errorf("%s, observed %v: the transport sent %d requests, want 1", name, observed, sent)
			}
		}
	}
}
