package httpclient

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// neutral is n places of one leaf that names no cause and gives no verdict.
func neutral(n int) []error { return slices.Repeat([]error{errors.New(canaryText)}, n) }

// copyOf is the T errors.As hands out on err, nil for none.
func copyOf[T error](err error) error {
	if v, ok := errors.AsType[T](err); ok {
		return v
	}
	return nil
}

// firstAttemptErr is the Err of the first Attempt Do reports over fn's error.
func firstAttemptErr(t *testing.T, fnErr error) error {
	t.Helper()
	var got []Attempt
	_, _ = Do(t.Context(), func(context.Context) (struct{}, error) { return struct{}{}, fnErr },
		WithMaxAttempts(1), WithObserver(Observer{Attempt: func(a Attempt) { got = append(got, a) }}))
	if len(got) != 1 {
		t.Fatalf("%d attempts, want 1", len(got))
	}
	return got[0].Err
}

// pceOnly hands out its *ProxyConnectError through As, to that type alone.
type pceOnly struct{ pce *ProxyConnectError }

func (pceOnly) Error() string { return canaryText }
func (a pceOnly) As(target any) bool {
	p, ok := target.(**ProxyConnectError)
	if ok {
		*p = a.pce
	}
	return ok
}

// netOnly hands out its *net.OpError through As, to net.Error alone.
type netOnly struct{ op *net.OpError }

func (netOnly) Error() string { return canaryText }
func (a netOnly) As(target any) bool {
	p, ok := target.(*net.Error)
	if ok {
		*p = a.op
	}
	return ok
}

// deadlineJoin answers Is(context.DeadlineExceeded) by its own method over
// its branches.
type deadlineJoin struct{ kids []error }

func (deadlineJoin) Error() string        { return canaryText }
func (deadlineJoin) Is(target error) bool { return target == context.DeadlineExceeded } //nolint:errorlint // its own Is answers the sentinel by identity
func (j deadlineJoin) Unwrap() []error    { return j.kids }

func socksReply(text string) *net.OpError {
	return &net.OpError{Op: opSocksConnect, Net: "tcp", Err: errors.New(text)}
}

func TestAHandedOutValueSpendsItsOriginalSlotsWhenRejoined(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  error
		cost int // the raw error's slots
		form func(t *testing.T, raw error) error
	}{
		{"a URL over a kept sentinel", overURL(io.ErrUnexpectedEOF), 2, reduce},
		{"a URL over a mark", overURL(MarkTransient(io.ErrUnexpectedEOF)), 3, reduce},
		{"a URL over an error of yours", overURL(says{transient: true}), 2, reduce},
		{"an operation copy over a URL over a kept sentinel", &net.OpError{Op: "read", Net: "tcp", Err: overURL(io.ErrUnexpectedEOF)}, 3, extract[*net.OpError]},
		{"an operation copy over a URL over a mark", &net.OpError{Op: "read", Net: "tcp", Err: overURL(MarkTransient(io.ErrUnexpectedEOF))}, 4, extract[*net.OpError]},
		{"an operation copy over a URL over a proxy failure", &net.OpError{Op: "read", Net: "tcp", Err: overURL(&ProxyConnectError{reason: ProxyUnavailable})}, 3, extract[*net.OpError]},
		{"a DNS copy over a URL over a kept sentinel", &net.DNSError{Err: canaryText, Name: "host.invalid", IsTimeout: true, UnwrapErr: overURL(io.ErrUnexpectedEOF)}, 3, extract[*net.DNSError]},
		{"a syscall copy over a URL over an errno", &os.SyscallError{Syscall: "read", Err: overURL(syscall.ECONNRESET)}, 3, extract[*os.SyscallError]},
		{"an observed Do attempt over a URL over a tunnel", overURL(refusedDial()), 4, firstAttemptErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			form := tc.form(t, tc.raw)
			if form == nil {
				t.Fatal("no handed-out value")
			}
			fit := scanBudget - 1 - tc.cost // the join's slot, the resets, then the error
			for _, n := range []int{fit, fit + 1} {
				want := n == fit
				if raw, got := IsTransient(errors.Join(append(resets(n), tc.raw)...)), IsTransient(errors.Join(append(resets(n), form)...)); raw != want || got != want {
					t.Errorf("after %d resets: IsTransient raw %v, handed-out %v; want %v", n, raw, got, want)
				}
			}
		})
	}
}

func reduce(_ *testing.T, raw error) error { return LogSafeError(raw) }

func extract[T error](_ *testing.T, raw error) error { return copyOf[T](LogSafeError(raw)) }

func TestTheTextStopsAtSlot32ThroughURLEnvelopes(t *testing.T) {
	for _, envelopes := range []int{31, 32} {
		err := io.ErrUnexpectedEOF
		for range envelopes {
			err = overURL(err)
		}
		visible := envelopes < projectBudget
		r := LogSafeError(err)
		if errors.Is(r, io.ErrUnexpectedEOF) != visible || (r.Error() == classTransport) == visible {
			t.Errorf("%d envelopes: %q, matches the sentinel %v; want visible %v", envelopes, r.Error(), errors.Is(r, io.ErrUnexpectedEOF), visible)
		}
	}
}

func TestATypedProxyAnswerSurvivesReplay(t *testing.T) {
	handed, ok := LogSafeError(socksReply("unknown error host unreachable")).(*ProxyConnectError)
	if !ok || handed.ProxyConnectReason() != ProxyUnavailable {
		t.Fatalf("the reduced SOCKS failure is %v, want a proxy_unavailable *ProxyConnectError", handed)
	}
	err := branches{pceOnly{handed}, &ProxyConnectError{reason: ProxyRefused}}
	for form, e := range map[string]error{"raw": err, "reduced": LogSafeError(err)} {
		if pce, found := ProxyConnectErrorOf(e); !found || pce != handed {
			t.Errorf("%s: ProxyConnectErrorOf = %p, %v; want the handed-out %p", form, pce, found, handed)
		}
	}
	alias := pceOnly{handed}
	if raw, reduced := IsTransient(alias), IsTransient(LogSafeError(alias)); !raw || !reduced {
		t.Errorf("IsTransient of the alias raw %v, reduced %v; want true for proxy_unavailable", raw, reduced)
	}
	past := branches(append(neutral(scanBudget-1), pceOnly{handed}))
	if pce, found := ProxyConnectErrorOf(past); found || pce != nil {
		t.Errorf("an alias past the bound: ProxyConnectErrorOf = %v, %v; want nil, false", pce, found)
	}
}

func TestAnAutomaticAttemptMarkKeepsTheAttemptsRead(t *testing.T) {
	root := deadlineJoin{kids: resets(scanBudget - 1)} // 128 slots with its own
	expire := func(ctx context.Context) (struct{}, error) {
		<-ctx.Done()
		return struct{}{}, root
	}
	for _, observed := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			var attempts []Attempt
			opts := []DoOption{WithMaxAttempts(2), WithBaseDelay(time.Millisecond), WithAttemptTimeout(time.Second)}
			if observed {
				opts = append(opts, WithObserver(Observer{Attempt: func(a Attempt) { attempts = append(attempts, a) }}))
			}
			ran := 0
			_, err := Do(t.Context(), func(ctx context.Context) (struct{}, error) { ran++; return expire(ctx) }, opts...)
			if ran != 2 || !IsAttemptTimeout(err) || !IsTransient(err) {
				t.Errorf("observed %v: %d attempts, returned error marked %v, transient %v; want 2, true, true", observed, ran, IsAttemptTimeout(err), IsTransient(err))
			}
			if !observed {
				return
			}
			if len(attempts) != 2 {
				t.Fatalf("%d attempts observed, want 2", len(attempts))
			}
			if a := attempts[0]; !IsAttemptTimeout(a.Err) || !IsTransient(a.Err) || CauseOf(a.Err) != a.Cause {
				t.Errorf("Attempt.Err: marked %v, transient %v, cause %v against %v; want true, true and the same cause", IsAttemptTimeout(a.Err), IsTransient(a.Err), CauseOf(a.Err), a.Cause)
			}
		})
	}
	if IsTransient(AttemptTimeout(root)) {
		t.Error("a mark of yours over 128 slots is read whole; want it charged, so the read is cut")
	}
}

func TestAReducedTypedConnectRefusalKeepsItsWinner(t *testing.T) {
	refused := &ProxyConnectError{reason: ProxyRefused}
	r := LogSafeError(overURL(refused))
	if inspected, ok := errors.AsType[*ProxyConnectError](r); !ok || inspected == refused || inspected.ProxyConnectReason() != ProxyRefused {
		t.Errorf("errors.As on the reduction gave %p, %v; want a projected proxy_refused, not %p", inspected, ok, refused)
	}
	for form, e := range map[string]error{"reduced": r, "reduced and wrapped": &words{text: canaryText, err: r}} {
		if pce, ok := ProxyConnectErrorOf(e); !ok || pce != refused {
			t.Errorf("%s: ProxyConnectErrorOf = %p, %v; want the original %p", form, pce, ok, refused)
		}
	}
}

func TestElapsedAndExhaustionStopsHaveTheirOwnBoundedViews(t *testing.T) {
	stop := func(t *testing.T, err error) (Outcome, error) {
		var out Outcome
		rt := NewRetryRoundTripper(roundTripperFunc(func(*http.Request) (*http.Response, error) { return nil, err }),
			TransportConfig{MaxAttempts: 3, BaseDelay: time.Hour, MaxElapsedTime: time.Minute, Observer: Observer{Outcome: func(o Outcome) { out = o }}})
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://example.invalid/", http.NoBody)
		_, got := rt.RoundTrip(req) //nolint:bodyclose // no response: every round trip fails
		if !errors.Is(got, ErrMaxElapsed) {
			t.Fatalf("RoundTrip = %v, want the elapsed stop", got)
		}
		return out, got
	}
	t.Run("an elapsed stop over 32 marks", func(t *testing.T) {
		marks := errors.New(canaryText)
		for range projectBudget {
			marks = MarkTransient(marks)
		}
		out, got := stop(t, marks)
		if again := LogSafeError(got); again != got || out.Err != got {
			t.Errorf("LogSafeError gave %p, the outcome %p, for %p; want the same value", again, out.Err, got)
		}
	})
	t.Run("an elapsed stop at slot 32", func(t *testing.T) {
		_, got := stop(t, syscall.ECONNRESET)
		for _, depth := range []int{projectBudget - 2, projectBudget - 1} {
			visible := depth == projectBudget-2
			r := LogSafeError(deep(depth, got))
			if errors.Is(r, ErrMaxElapsed) != visible || errors.Is(r, syscall.ECONNRESET) {
				t.Errorf("the stop at slot %d: matches ErrMaxElapsed %v, the reset %v; want %v, false", depth+1, errors.Is(r, ErrMaxElapsed), errors.Is(r, syscall.ECONNRESET), visible)
			}
		}
	})
	t.Run("GetBytes's exhaustion", func(t *testing.T) {
		var attempts []Attempt
		var out Outcome
		failing := roundTripperFunc(func(*http.Request) (*http.Response, error) { return nil, deep(projectBudget-2, io.ErrUnexpectedEOF) })
		_, err := GetBytes(t.Context(), &http.Client{Transport: failing}, "http://example.invalid/", WithMaxAttempts(2), WithBaseDelay(time.Microsecond),
			WithObserver(Observer{Attempt: func(a Attempt) { attempts = append(attempts, a) }, Outcome: func(o Outcome) { out = o }}))
		if len(attempts) != 2 || !errors.Is(attempts[1].Err, io.ErrUnexpectedEOF) {
			t.Fatalf("attempts %+v, want two whose last shows the sentinel at slot 32", attempts)
		}
		if errors.Is(err, io.ErrUnexpectedEOF) || !IsTransient(err) || LogSafeError(err) != err || out.Err != err || !strings.HasPrefix(err.Error(), "retries exhausted after ") {
			t.Errorf("the exhaustion %q: matches the sentinel at slot 33 %v, transient %v, reduces to itself %v, is the outcome's %v", err, errors.Is(err, io.ErrUnexpectedEOF), IsTransient(err), LogSafeError(err) == err, out.Err == err)
		}
	})
}

func TestACopyAnswersItsOriginalsDirectTimeout(t *testing.T) {
	joined := &net.OpError{Op: "read", Net: "tcp", Err: errors.Join(os.ErrDeadlineExceeded, errors.New(canaryText))}
	r := LogSafeError(joined)
	cp, ok := errors.AsType[*net.OpError](r)
	if !ok || cp.Timeout() != joined.Timeout() || CauseOf(r) != CauseTimeout {
		t.Errorf("a copy over a join holding a deadline: %v, Timeout %v, CauseOf %v; want %v as the original, and a timeout cause", ok, ok && cp.Timeout(), CauseOf(r), joined.Timeout())
	}
	direct := &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}
	dcp, ok := errors.AsType[*net.OpError](LogSafeError(direct))
	if !ok || !dcp.Timeout() {
		t.Errorf("a copy over the deadline itself: %v, Timeout %v; want true", ok, ok && dcp.Timeout())
	}
}

func TestReplayReadsTheFieldsFrozenAtCapture(t *testing.T) {
	op := &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	r := LogSafeError(op)
	op.Op, op.Net = "remote error", "udp"
	if got := CauseOf(r); got != CauseReset {
		t.Errorf("CauseOf the reduction after an edit of the original's Op: %v, want reset", got)
	}
	if cp, ok := errors.AsType[*net.OpError](LogSafeError(&words{text: canaryText, err: r})); !ok || cp.Op != "read" || cp.Net != "tcp" {
		t.Errorf("a copy after a new reduction: %v, Op %q, Net %q; want read, tcp", ok, cp.Op, cp.Net)
	}
	dns := &net.DNSError{Err: canaryText, Name: "host.invalid", IsTimeout: true}
	rd := LogSafeError(dns)
	dns.IsTimeout, dns.IsNotFound = false, true
	if cp, ok := errors.AsType[*net.DNSError](LogSafeError(&words{text: canaryText, err: rd})); !ok || !cp.IsTimeout || cp.IsNotFound {
		t.Errorf("a DNS copy after a new reduction: %v, IsTimeout %v, IsNotFound %v; want true, false", ok, cp.IsTimeout, cp.IsNotFound)
	}
	sc := &os.SyscallError{Syscall: "read", Err: syscall.ECONNRESET}
	rs := LogSafeError(sc)
	sc.Syscall = "write"
	if cp, ok := errors.AsType[*os.SyscallError](LogSafeError(&words{text: canaryText, err: rs})); !ok || cp.Syscall != "read" {
		t.Errorf("a syscall copy after a new reduction: %v, Syscall %q; want read", ok, cp.Syscall)
	}
	hangUp := &url.Error{Op: "Get", URL: "http://example.invalid/", Err: io.EOF}
	ra := LogSafeError(asOnly{hangUp})
	hangUp.Err = errors.New(canaryText)
	if got := CauseOf(ra); got != CauseReset {
		t.Errorf("CauseOf an alias's reduction after an edit of the URL's cause: %v, want reset", got)
	}
	pce := &ProxyConnectError{reason: ProxyUnavailable}
	rp := LogSafeError(&words{text: canaryText, err: pce})
	pce.reason = ProxyRefused
	if !IsTransient(rp) {
		t.Error("IsTransient after an edit of the original's reason: false, want the recorded proxy_unavailable's true")
	}
}

func TestProxyConnectErrorOfNeedsTheEligiblePlaceReadWhole(t *testing.T) {
	op, _ := refusedDial().(*net.OpError) // three slots: the operation, its syscall error, the errno
	for _, tc := range []struct {
		name  string
		err   error
		found bool
	}{
		// root, netOnly and its three-slot answer take 5 slots, then fillers.
		{"structural at slot 128 after a whole net.Error answer", branches(slices.Concat([]error{netOnly{op}}, neutral(scanBudget-6), []error{op})), false},
		{"structural at slot 126 after a whole net.Error answer", branches(slices.Concat([]error{netOnly{op}}, neutral(scanBudget-8), []error{op})), true},
		{"an As answer at slot 128 after a whole net.Error answer", branches(slices.Concat([]error{netOnly{op}}, neutral(scanBudget-7), []error{&opOnly{op}})), false},
		{"an As answer at slot 126 after a whole net.Error answer", branches(slices.Concat([]error{netOnly{op}}, neutral(scanBudget-9), []error{&opOnly{op}})), true},
	} {
		pce, found := ProxyConnectErrorOf(tc.err)
		if found != tc.found || found && pce.ProxyConnectReason() != ProxyDialFailed {
			t.Errorf("%s: ProxyConnectErrorOf = %v, %v; want found %v", tc.name, pce, found, tc.found)
		}
	}
}

func TestDoReturnsAnAlreadyReducedCallbackError(t *testing.T) {
	reducedTunnel := LogSafeError(refusedDial())
	for _, observed := range []bool{false, true} {
		opts := []DoOption{WithMaxAttempts(3), WithBaseDelay(time.Microsecond)}
		if observed {
			opts = append(opts, WithObserver(Observer{Attempt: func(Attempt) {}}))
		}
		ran := 0
		_, got := Do(t.Context(), func(context.Context) (struct{}, error) { ran++; return struct{}{}, reducedTunnel }, opts...)
		if want := attemptsFor(IsTransient(reducedTunnel)); ran != want || got != reducedTunnel {
			t.Errorf("observed %v: %d attempts, returned %p; want %d and the callback's %p", observed, ran, got, want, reducedTunnel)
		}
	}
}

func TestAnEditedOperationCopyLeavesItsTunnelBehind(t *testing.T) {
	r := LogSafeError(socksReply("unknown error host unreachable"))
	for _, edited := range []bool{false, true} {
		cp, ok := errors.AsType[*net.OpError](r)
		if !ok {
			t.Fatal("the reduced tunnel hands out no operation")
		}
		if edited {
			cp.Op = "read"
		}
		pce, found := ProxyConnectErrorOf(cp)
		if edited && (found || IsTransient(cp)) || !edited && (!found || pce.ProxyConnectReason() != ProxyUnavailable || !IsTransient(cp)) {
			t.Errorf("edited %v: ProxyConnectErrorOf = %v, %v, IsTransient %v", edited, pce, found, IsTransient(cp))
		}
	}
}

func TestReplayKeepsTheEarlierCutAndVisibility(t *testing.T) {
	t.Run("a cut the earlier read never charged", func(t *testing.T) {
		branch := branches(append(neutral(96), errors.New(canaryText))) // its last child lies past the 128 slots
		r := LogSafeError(branches(append(neutral(30), branch)))
		kids := r.(interface{ Unwrap() []error }).Unwrap()
		reused := branches(slices.Concat(kids[30:31], neutral(29), []error{&net.DNSError{Err: canaryText, Name: "host.invalid"}}))
		if got := CauseOf(reused); got != CauseDNS {
			t.Errorf("CauseOf with the DNS failure at slot 128: %v, want dns", got)
		}
	})
	t.Run("a hang-up the earlier view hid", func(t *testing.T) {
		op := &net.OpError{Op: "read", Net: "tcp", Err: overURL(io.EOF)}
		r := LogSafeError(deep(projectBudget-2, op)) // the operation at slot 31, the URL at 32, io.EOF at 33
		cp := copyOf[*net.OpError](r)
		if cp == nil || errors.Is(r, io.EOF) || errors.Is(LogSafeError(cp), io.EOF) {
			t.Errorf("copy %v: the view matches io.EOF %v, the copy's reduction %v; want neither", cp, errors.Is(r, io.EOF), cp != nil && errors.Is(LogSafeError(cp), io.EOF))
		}
	})
	t.Run("a named hang-up at slot 32", func(t *testing.T) {
		r := LogSafeError(deep(projectBudget-1, errServerClosed))
		if !errors.Is(r, errServerClosed) || errors.Is(r, io.EOF) {
			t.Errorf("matches the hang-up %v, io.EOF %v; want true, false", errors.Is(r, errServerClosed), errors.Is(r, io.EOF))
		}
	})
}

func TestANewSocksOperationReadsItsDirectChild(t *testing.T) {
	const reply = "unknown error host unreachable"
	for _, tc := range []struct {
		name  string
		child error
	}{
		{"a URL over a reply", overURL(errors.New(reply))},
		{"a reply", errors.New(reply)},
	} {
		raw, _ := ProxyConnectErrorOf(&net.OpError{Op: opSocksConnect, Net: "tcp", Err: tc.child})
		got, _ := ProxyConnectErrorOf(&net.OpError{Op: opSocksConnect, Net: "tcp", Err: LogSafeError(tc.child)})
		if raw == nil || got == nil || got.ProxyConnectReason() != raw.ProxyConnectReason() {
			t.Errorf("%s: over the reduction %v, over the original %v; want the same reason", tc.name, got, raw)
		}
	}
}

type embedsPCE struct {
	*ProxyConnectError
	detail string
}

func (e embedsPCE) Error() string { return canaryText + e.detail }

type embedsPCEPtr struct {
	*ProxyConnectError
	detail string
}

func (e *embedsPCEPtr) Error() string { return canaryText + e.detail }

func TestAnErrorThatEmbedsAReducedOneIsReducedAsItself(t *testing.T) {
	built, ok := LogSafeError(refusedDial()).(*ProxyConnectError)
	if !ok {
		t.Fatal("the reduced tunnel is no *ProxyConnectError")
	}
	for name, err := range map[string]error{"by value": embedsPCE{built, "x"}, "by pointer": &embedsPCEPtr{built, "x"}} {
		r := LogSafeError(err)
		if r == err || strings.Contains(r.Error(), canaryText) {
			t.Errorf("%s: LogSafeError = %q, the same value %v; want a reduction without the caller's words", name, r.Error(), r == err)
		}
	}
}

func TestACopyOverANestedTunnelAnswersItsDirectTimeout(t *testing.T) {
	inner := &net.OpError{Op: opProxyConnect, Net: "tcp", Err: errors.Join(os.ErrDeadlineExceeded, io.EOF)}
	for name, outer := range map[string]*net.OpError{
		"directly":      {Op: "read", Net: "tcp", Err: inner},
		"through a URL": {Op: "read", Net: "tcp", Err: overURL(inner)},
	} {
		if cp, ok := errors.AsType[*net.OpError](LogSafeError(outer)); !ok || cp.Timeout() != outer.Timeout() {
			t.Errorf("%s: the outer copy: %v, Timeout %v; want %v as the original", name, ok, ok && cp.Timeout(), outer.Timeout())
		}
	}
}

func TestATypedProxyAnswerKeepsItsCauseAndItsRecordedReason(t *testing.T) {
	hangUp := &net.OpError{Op: opProxyConnect, Net: "tcp", Err: io.EOF}
	wantTransient, wantCause := IsTransient(hangUp), CauseOf(hangUp)
	for name, raw := range map[string]error{"rooted at the operation": hangUp, "rooted at a URL": overURL(hangUp)} {
		built, ok := LogSafeError(raw).(*ProxyConnectError)
		if !ok {
			t.Fatalf("%s: the reduction is no *ProxyConnectError", name)
		}
		alias := pceOnly{built}
		if transient, cause := IsTransient(alias), CauseOf(alias); transient != wantTransient || cause != wantCause {
			t.Errorf("%s: an alias handing it out reads %v, %v; the operation %v, %v", name, transient, cause, wantTransient, wantCause)
		}
	}
	p := &ProxyConnectError{reason: ProxyUnavailable}
	r := LogSafeError(pceOnly{p})
	*p = ProxyConnectError{}
	if !IsTransient(r) {
		t.Error("IsTransient of a reduced alias after the handed-out value was cleared: false, want the recorded proxy_unavailable's true")
	}
	flipped := func() error {
		p := &ProxyConnectError{reason: ProxyUnavailable}
		return branches{p, flipAs{p}}
	}
	if raw, reduced := IsTransient(flipped()), IsTransient(LogSafeError(flipped())); !raw || !reduced {
		t.Errorf("an alias that changes the pointer its read already froze: IsTransient raw %v, reduced %v; want the frozen proxy_unavailable's true", raw, reduced)
	}
}

// flipAs changes its proxy failure's reason, then hands it out to As.
type flipAs struct{ p *ProxyConnectError }

func (flipAs) Error() string { return canaryText }
func (a flipAs) As(target any) bool {
	t, ok := target.(**ProxyConnectError)
	if ok {
		a.p.reason, *t = ProxyRefused, a.p
	}
	return ok
}

func TestAJoinReadsADoorsMarkPastItsPaidSlots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, marked := Do(t.Context(), func(ctx context.Context) (struct{}, error) {
			<-ctx.Done()
			return struct{}{}, context.DeadlineExceeded
		}, WithMaxAttempts(1), WithAttemptTimeout(time.Second))
		if !IsAttemptTimeout(marked) {
			t.Fatalf("Do = %v, want the attempt's mark", marked)
		}
		if join := errors.Join(append(neutral(scanBudget-1), marked)...); !IsAttemptTimeout(join) {
			t.Error("a join whose paid slots run out before the door's mark: IsAttemptTimeout false, want true")
		}
		// root, opOnly and its 126-slot answer fill the read; the last branch is a cut.
		big := &net.OpError{Op: "read", Net: "tcp", Err: errors.Join(neutral(scanBudget - 4)...)}
		cut := LogSafeError(branches{&opOnly{big}, errors.New(canaryText)}).(interface{ Unwrap() []error }).Unwrap()[1]
		join := errors.Join(slices.Concat(neutral(scanBudget-1), []error{cut, marked})...)
		if raw, reduced := IsAttemptTimeout(join), IsAttemptTimeout(LogSafeError(join)); !raw || !reduced {
			t.Errorf("a join that reaches an earlier cut and then the door's mark past its paid slots: IsAttemptTimeout raw %v, reduced %v; want true", raw, reduced)
		}
	})
}

func TestAKeptValueSpendsTheSlotsOfWhatItUnwrapsTo(t *testing.T) {
	caFile := &caFileError{cause: ErrNoCertsInPEM, setting: canaryText, reason: canaryText}
	for name, tc := range map[string]struct{ kept, under error }{
		"the named hang-up": {errServerClosed, io.EOF},
		"a CA file error":   {caFile, ErrNoCertsInPEM},
	} {
		// 29 wrappers, the join, the kept value at slot 31 and its cause at 32.
		r := LogSafeError(deep(projectBudget-3, errors.Join(tc.kept, io.ErrUnexpectedEOF)))
		if !errors.Is(r, tc.under) || errors.Is(r, io.ErrUnexpectedEOF) {
			t.Errorf("%s: matches its cause %v, the sentinel at slot 33 %v; want true, false", name, errors.Is(r, tc.under), errors.Is(r, io.ErrUnexpectedEOF))
		}
	}
}

func TestAHiddenChildStaysHiddenUnderAKeptValue(t *testing.T) {
	e := LogSafeError(deep(projectBudget-1, errServerClosed)) // the hang-up at slot 32, its io.EOF hidden
	for range projectBudget - 1 {
		e = e.(interface{ Unwrap() []error }).Unwrap()[0]
	}
	r := LogSafeError(&words{text: canaryText, err: e})
	if !errors.Is(r, errServerClosed) || errors.Is(r, io.EOF) {
		t.Errorf("the hang-up reduced again: matches it %v, io.EOF %v; want true, false", errors.Is(r, errServerClosed), errors.Is(r, io.EOF))
	}
}

func TestAnIntactCopyKeepsItsRecordedTunnelReason(t *testing.T) {
	socks := socksReply("unknown error host unreachable") // two slots
	filler := &net.OpError{Op: "read", Net: "tcp", Err: errors.Join(neutral(120)...)}
	// root, netOnly and its two-slot answer, opOnly and its 122-slot answer:
	// the operation's second place is slot 128, its reply past the read.
	r := LogSafeError(branches{netOnly{socks}, &opOnly{filler}, socks})
	rendered, ok := r.(interface{ Unwrap() []error }).Unwrap()[2].(*ProxyConnectError)
	if !ok || rendered.ProxyConnectReason() != ProxyUnavailable {
		t.Fatalf("the rendered tunnel is %v, want proxy_unavailable", rendered)
	}
	cp := copyOf[*net.OpError](rendered)
	if again, ok := LogSafeError(cp).(*ProxyConnectError); !ok || again.ProxyConnectReason() != ProxyUnavailable {
		t.Errorf("the copy's reduction is %v, want the recorded proxy_unavailable", again)
	}
	// A tunnel over a mark over a DNS failure, three slots: its second place is
	// slot 127, so the mark is read and the DNS failure is not.
	lookup := &net.OpError{Op: opProxyConnect, Net: "tcp", Err: MarkTransient(&net.DNSError{Err: canaryText, Name: "host.invalid"})}
	filler = &net.OpError{Op: "read", Net: "tcp", Err: errors.Join(neutral(scanBudget - 10)...)}
	r = LogSafeError(branches{netOnly{lookup}, &opOnly{filler}, lookup})
	rendered, ok = r.(interface{ Unwrap() []error }).Unwrap()[2].(*ProxyConnectError)
	if !ok || rendered.ProxyConnectReason() != ProxyLookupFailed {
		t.Fatalf("the rendered lookup tunnel is %v, want proxy_lookup_failed", rendered)
	}
	if again, ok := LogSafeError(copyOf[*net.OpError](rendered)).(*ProxyConnectError); !ok || again.ProxyConnectReason() != ProxyLookupFailed {
		t.Errorf("the copy over a mark: its reduction is %v, want the recorded proxy_lookup_failed", again)
	}
}

func TestACopysPlaceholderCauseReducesToItself(t *testing.T) {
	cp, ok := errors.AsType[*net.OpError](LogSafeError(&net.OpError{Op: "read", Net: "tcp"}))
	if !ok || cp.Err == nil || LogSafeError(cp.Err) != cp.Err {
		t.Errorf("a copy of an operation with no cause: %v, cause %v; want a placeholder that reduces to itself", ok, cp)
	}
}
