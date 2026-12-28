package callgate_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/httpclient/v2"
)

// reduced is err as a GetBytes call that a gate refused returns it: under
// net/http's *url.Error, reduced by httpclient's LogSafeError.
func reduced(err error) error {
	return httpclient.LogSafeError(&url.Error{Op: "Post", URL: "https://api.example.test/items?token=cred-marker", Err: err})
}

// boxed holds a refusal behind its As and Is alone, beside children of its
// own, as a reduction that keeps the value it reduces in a box can.
type boxed struct {
	re       *callgate.RefusedError
	children []error
}

func (boxed) Error() string { return "transport failure" }

func (b boxed) Unwrap() []error { return b.children }

func (b boxed) Is(target error) bool { return errors.Is(b.re, target) }

func (b boxed) As(target any) bool { return errors.As(b.re, target) }

type asOnly struct{ re *callgate.RefusedError }

func (asOnly) Error() string { return "transport failure" }

func (a asOnly) As(target any) bool { return errors.As(a.re, target) }

// nilAs answers As for a *RefusedError with a nil one.
type nilAs struct{}

func (nilAs) Error() string { return "nil as" }

func (nilAs) As(target any) bool {
	p, ok := target.(**callgate.RefusedError)
	if ok {
		*p = nil
	}
	return ok
}

// dialsTooLong is a transport whose connections never open in time.
func dialsTooLong() *http.Transport {
	return &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}
	}}
}

// slowDial is the error of a write whose connection took too long to open.
func slowDial(t *testing.T, watch func(http.RoundTripper) http.RoundTripper) error {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://up.example/", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := watch(dialsTooLong()).RoundTrip(req)
	if err == nil {
		resp.Body.Close()
	}
	if httpclient.CauseOf(err) != httpclient.CauseTimeout {
		t.Fatalf("the dial failed with %v, want a timeout", err)
	}
	return err
}

func TestOutcomeOfTable(t *testing.T) {
	sendErr := errors.New("send failed")
	gateRefusal := &callgate.RefusedError{Code: "upstream_held", Service: service}
	writeRedirect := &callgate.RefusedError{Code: "write_redirect", Service: service, Err: callgate.ErrWriteRedirect}
	type row struct {
		name string
		err  error
		a    callgate.Answer
		want callgate.Outcome
	}
	rows := []row{
		{"nil_error", nil, callgate.Answer{Kind: callgate.Transient, Unsure: true}, callgate.OutcomeOK},
		{"gate_refusal", gateRefusal, callgate.Answer{Unsure: true}, callgate.OutcomeRefused},
		{"gate_refusal_wrapped", fmt.Errorf("forge: %w", gateRefusal), callgate.Answer{Kind: callgate.Transient}, callgate.OutcomeRefused},
		{"write_redirect", writeRedirect, callgate.Answer{Kind: callgate.OK}, callgate.OutcomeUnknown},
		{"write_redirect_wrapped", fmt.Errorf("forge: %w", writeRedirect), callgate.Answer{Kind: callgate.OK}, callgate.OutcomeUnknown},
		{"write_redirect_after_a_refusal", errors.Join(gateRefusal, writeRedirect), callgate.Answer{Kind: callgate.OK}, callgate.OutcomeUnknown},
		{"write_redirect_reduced", reduced(writeRedirect), callgate.Answer{Kind: callgate.OK}, callgate.OutcomeUnknown},
		{"gate_refusal_reduced", reduced(gateRefusal), callgate.Answer{Kind: callgate.Transient}, callgate.OutcomeRefused},
		{"write_redirect_after_a_refusal_reduced", reduced(fmt.Errorf("forge: %w", errors.Join(gateRefusal, writeRedirect))), callgate.Answer{Kind: callgate.OK}, callgate.OutcomeUnknown},
		{"write_redirect_boxed_with_children", boxed{writeRedirect, []error{errBusy}}, callgate.Answer{Kind: callgate.OK}, callgate.OutcomeUnknown},
		{"write_redirect_behind_as_alone", asOnly{writeRedirect}, callgate.Answer{Kind: callgate.OK}, callgate.OutcomeUnknown},
		{"write_redirect_sentinel_alone", fmt.Errorf("forge: %w", callgate.ErrWriteRedirect), callgate.Answer{Kind: callgate.OK}, callgate.OutcomeUnknown},
		{"write_redirect_sentinel_before_a_typed_nil", errors.Join(callgate.ErrWriteRedirect, (*url.Error)(nil)), callgate.Answer{Kind: callgate.OK}, callgate.OutcomeUnknown},
		{"write_redirect_behind_as_alone_before_a_typed_nil", errors.Join(asOnly{writeRedirect}, (*url.Error)(nil)), callgate.Answer{Kind: callgate.OK}, callgate.OutcomeUnknown},
		{"unsure_beside_a_nil_refusal", nilAs{}, callgate.Answer{Kind: callgate.OK, Unsure: true}, callgate.OutcomeUnknown},
		{"write_redirect_after_a_typed_nil_refusal", errors.Join((*callgate.RefusedError)(nil), writeRedirect), callgate.Answer{Kind: callgate.OK}, callgate.OutcomeUnknown},
		{"gate_refusal_after_a_typed_nil_refusal", errors.Join((*callgate.RefusedError)(nil), gateRefusal), callgate.Answer{Kind: callgate.Transient}, callgate.OutcomeRefused},
		{"unsure_ok", sendErr, callgate.Answer{Kind: callgate.OK, Unsure: true}, callgate.OutcomeUnknown},
		{"unsure_refused", sendErr, callgate.Answer{Kind: callgate.Refused, Attributed: true, Unsure: true}, callgate.OutcomeUnknown},
		{"unsure_dns", sendErr, callgate.Answer{Kind: callgate.Transient, Cause: httpclient.CauseDNS, Unsure: true}, callgate.OutcomeUnknown},
		{"no_kind", sendErr, callgate.Answer{Status: http.StatusConflict}, callgate.OutcomeUnknown},
		{"a_slow_dial", slowDial(t, httpclient.WitnessSend), callgate.Answer{Kind: callgate.Transient, Cause: httpclient.CauseTimeout}, callgate.OutcomeRefused},
		{"a_slow_dial_nobody_watched", slowDial(t, func(rt http.RoundTripper) http.RoundTripper { return rt }), callgate.Answer{Kind: callgate.Transient, Cause: httpclient.CauseTimeout}, callgate.OutcomeUnknown},
		{"a_slow_dial_the_classifier_doubts", slowDial(t, httpclient.WitnessSend), callgate.Answer{Kind: callgate.Transient, Cause: httpclient.CauseTimeout, Unsure: true}, callgate.OutcomeUnknown},
	}
	for _, k := range []callgate.Kind{callgate.OK, callgate.Refused, callgate.Limited, callgate.Deferred} {
		for _, attributed := range []bool{false, true} {
			for _, status := range []int{0, http.StatusBadRequest, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity, http.StatusTooManyRequests, http.StatusForbidden} {
				rows = append(rows, row{fmt.Sprintf("kind%d_attributed%v_status%d", k, attributed, status), sendErr, callgate.Answer{Kind: k, Attributed: attributed, Status: status}, callgate.OutcomeRefused})
			}
		}
	}
	for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, http.StatusInternalServerError} {
		rows = append(rows,
			row{fmt.Sprintf("transient_%d_attributed", status), sendErr, callgate.Answer{Kind: callgate.Transient, Status: status, Attributed: true}, callgate.OutcomeRefused},
			row{fmt.Sprintf("transient_%d_unattributed", status), sendErr, callgate.Answer{Kind: callgate.Transient, Status: status}, callgate.OutcomeUnknown},
		)
	}
	for _, status := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther} {
		rows = append(rows, row{fmt.Sprintf("redirect_%d", status), sendErr, callgate.Answer{Kind: callgate.OK, Status: status}, callgate.OutcomeUnknown})
	}
	rows = append(rows, row{"redirect_303_transient", sendErr, callgate.Answer{Kind: callgate.Transient, Status: http.StatusSeeOther, Attributed: true}, callgate.OutcomeUnknown})
	rows = append(rows, row{"redirect_307", sendErr, callgate.Answer{Kind: callgate.OK, Status: http.StatusTemporaryRedirect}, callgate.OutcomeRefused})
	for _, c := range []httpclient.Cause{httpclient.CauseDNS, httpclient.CauseRefused, httpclient.CauseTLS, httpclient.CauseTimeout, httpclient.CauseReset, httpclient.CauseTooLarge, httpclient.CauseUnknown} {
		for _, attributed := range []bool{false, true} {
			rows = append(rows, row{fmt.Sprintf("no_proof_%v_attributed%v", c, attributed), sendErr, callgate.Answer{Kind: callgate.Transient, Cause: c, Attributed: attributed}, callgate.OutcomeUnknown})
		}
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			if got := callgate.OutcomeOf(r.err, r.a); got != r.want {
				t.Errorf("OutcomeOf(%v, %+v) = %d, want %d", r.err, r.a, got, r.want)
			}
		})
	}
}

// What the write itself met decides, whatever error fn hands back after it.
func TestAct_theWriteItselfDecides(t *testing.T) {
	heldElsewhere := &callgate.RefusedError{Code: callgate.CodeHeld, Service: "another"}
	noName := &net.DNSError{Err: "no such host", Name: "other.test", IsNotFound: true}
	answered := func(status int) http.RoundTripper {
		return roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Header: http.Header{}, Body: http.NoBody, Request: r}, nil
		})
	}
	// The body is sent as it is read, and its source fails for a name.
	lateBody := roundTripFunc(func(r *http.Request) (*http.Response, error) { return nil, noName })
	for name, c := range map[string]struct {
		transport http.RoundTripper
		then      error // fn's error after the write, or the write's own
		want      callgate.Outcome
	}{
		"a slow dial": {dialsTooLong(), nil, callgate.OutcomeRefused},
		"a slow dial, and an error that hides it": {dialsTooLong(), transient(httpclient.CauseTimeout), callgate.OutcomeRefused},
		"a cause without a proof":                 {lateBody, nil, callgate.OutcomeUnknown},
		"200, then another gate refuses a read":   {answered(http.StatusOK), heldElsewhere, callgate.OutcomeUnknown},
		"422, then another gate refuses a read":   {answered(http.StatusUnprocessableEntity), heldElsewhere, callgate.OutcomeRefused},
		"303, then a read that never left":        {answered(http.StatusSeeOther), transient(httpclient.CauseDNS), callgate.OutcomeUnknown},
	} {
		inBubble(t, name, func(t *testing.T) {
			var s callgate.Set
			g, b := add(t, &s, newStore(), "user:1", []func(*callgate.Config){writesBy})
			rt := g.Wrap(c.transport)
			res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error {
				err := sendAs(ctx, rt, http.MethodPost, "", "write", nil)
				if c.then != nil {
					return c.then
				}
				return &upErr{msg: "the write failed", a: callgate.Answer{Kind: callgate.Transient, Cause: httpclient.CauseOf(err)}, err: err}
			})
			if res.Outcome != c.want {
				t.Errorf("Act = %v (%v), want %v", res.Outcome, res.Err, c.want)
			}
		})
	}
}

// An error of another attempt is never read as the write's own answer, also where both
// were answered with the same status.
func TestAct_anotherAttemptSaysNothingOfTheWrite(t *testing.T) {
	refused := answer(callgate.Answer{Kind: callgate.OK, Status: http.StatusOK})
	type sender func(ctx context.Context, method string) error
	for name, c := range map[string]struct {
		fn   func(ctx context.Context, send sender, release func()) error
		want callgate.Outcome
	}{
		"the write alone": {func(ctx context.Context, send sender, _ func()) error {
			return errors.Join(send(ctx, http.MethodPost), refused)
		}, callgate.OutcomeRefused},
		"a read that ended before it": {func(ctx context.Context, send sender, release func()) error {
			release()
			return errors.Join(send(ctx, http.MethodGet), send(ctx, http.MethodPost), refused)
		}, callgate.OutcomeRefused},
		"a read under way beside it": {func(ctx context.Context, send sender, release func()) error {
			read := make(chan error)
			go func() { read <- send(ctx, http.MethodGet) }()
			synctest.Wait()
			err := send(ctx, http.MethodPost)
			release()
			return errors.Join(err, <-read, refused)
		}, callgate.OutcomeUnknown},
	} {
		inBubble(t, name, func(t *testing.T) {
			g := newGate(t, newStore(), writesBy)
			b := g.Bind(t.Context(), secret("key-a"))
			held := make(chan struct{})
			rt := g.Wrap(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodGet {
					<-held
				}
				return status(http.StatusOK)(r)
			}))
			res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error {
				return c.fn(ctx, func(ctx context.Context, method string) error {
					return sendAs(ctx, rt, method, "", "write", nil)
				}, func() { close(held) })
			})
			if res.Outcome != c.want {
				t.Errorf("Act = %+v, want outcome %d", res, c.want)
			}
		})
	}
}

// A write that Admit let through may have run until its hook tells more.
func TestAct_admittedWrite(t *testing.T) {
	failed := errors.New("the client gave up")
	for name, c := range map[string]struct {
		hook func(*callgate.Admitted)
		want callgate.Outcome
	}{
		"nothing told yet":     {func(*callgate.Admitted) {}, callgate.OutcomeUnknown},
		"sent, no answer":      {func(a *callgate.Admitted) { a.Done(true, 0) }, callgate.OutcomeUnknown},
		"sent, refused":        {func(a *callgate.Admitted) { a.Done(true, http.StatusConflict) }, callgate.OutcomeRefused},
		"answered, not ended":  {func(a *callgate.Admitted) { a.Headers(http.StatusConflict, http.Header{}) }, callgate.OutcomeRefused},
		"never sent after all": {func(a *callgate.Admitted) { a.Done(false, 0) }, callgate.OutcomeRefused},
	} {
		inBubble(t, name, func(t *testing.T) {
			g := newGate(t, newStore(), writesBy)
			b := g.Bind(t.Context(), secret("key-a"))
			res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error {
				read, err := g.Admit(ctx, callgate.Attempt{Known: true})
				if err != nil {
					return err
				}
				read.Done(true, http.StatusOK)
				write, err := g.Admit(ctx, callgate.Attempt{Write: true, Known: true})
				if err != nil {
					return err
				}
				c.hook(write)
				return failed
			})
			if res.Outcome != c.want {
				t.Errorf("Act = %+v, want outcome %d", res, c.want)
			}
		})
	}
}

// A goroutine that fn leaves behind sends no write once Act has answered.
func TestAct_refusesAnAttemptAfterFnReturned(t *testing.T) {
	inBubble(t, "late", func(t *testing.T) {
		sent := false
		g := newGate(t, newStore(), writesBy)
		b := g.Bind(t.Context(), secret("key-a"))
		rt := g.Wrap(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			sent = true
			return status(http.StatusOK)(r)
		}))
		answered, late := make(chan struct{}), make(chan error)
		res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error {
			go func() {
				<-answered
				late <- sendAs(ctx, rt, http.MethodPost, "", "write", nil)
			}()
			return errors.New("fn waited long enough")
		})
		close(answered)
		if err := <-late; !errors.Is(err, context.Canceled) || sent {
			t.Errorf("the late write: sent %v, error %v; want it refused with context.Canceled after %+v", sent, err, res)
		}
	})
}

// A client that was replaced while the action waited says nothing of the action's write.
func TestAct_keepsItsWriteFactOverAReconfigure(t *testing.T) {
	inBubble(t, "replaced", func(t *testing.T) {
		st := newStore()
		g := newGate(t, st, writesBy)
		b := g.Bind(t.Context(), secret("key-a"))
		rt := g.Wrap(roundTripFunc(cut))
		res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error {
			onlyReads := func(c *callgate.Config) {
				c.WriteOf = func(*http.Request) (write, known bool) { return false, true }
			}
			if err := g.Reconfigure(config(st, onlyReads)); err != nil {
				t.Fatalf("Reconfigure: %v", err)
			}
			return sendAs(ctx, rt, http.MethodPost, "", "write", nil)
		})
		if res.Outcome != callgate.OutcomeUnknown {
			t.Errorf("Act = %+v, want OutcomeUnknown for a write that was cut", res)
		}
	})
}

// A deadline joined to a doubt of the classifier keeps the doubt.
func TestAct_aDeadlineKeepsTheDoubt(t *testing.T) {
	inBubble(t, "doubt", func(t *testing.T) {
		g := newGate(t, newStore(), writesBy)
		b := g.Bind(t.Context(), secret("key-a"))
		rt := g.Wrap(status(http.StatusConflict))
		res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error {
			_ = sendAs(ctx, rt, http.MethodPost, "", "write", nil)
			return errors.Join(answer(callgate.Answer{Kind: callgate.OK, Status: http.StatusConflict, Unsure: true}), context.DeadlineExceeded)
		})
		if res.Outcome != callgate.OutcomeUnknown || !res.Answer.Unsure {
			t.Errorf("Act = %+v, want OutcomeUnknown and the doubt", res)
		}
	})
}

// TestOutcomeOfCommandTable is an arr command's table: each row is the
// Answer an arr client's classifier hands for one failure, and a command
// may have run on a 2xx it could not attribute, on a retryable status the
// arr did not attribute, and on every cause without a proof.
func TestOutcomeOfCommandTable(t *testing.T) {
	sendErr := errors.New("command failed")
	rows := []struct {
		name string
		a    callgate.Answer
		want callgate.Outcome
	}{
		{"2xx_not_attributed", callgate.Answer{Kind: callgate.OK, Status: http.StatusCreated, Unsure: true}, callgate.OutcomeUnknown},
		{"502_not_attributed", callgate.Answer{Kind: callgate.Transient, Status: http.StatusBadGateway}, callgate.OutcomeUnknown},
		{"503_not_attributed", callgate.Answer{Kind: callgate.Transient, Status: http.StatusServiceUnavailable}, callgate.OutcomeUnknown},
		{"503_attributed", callgate.Answer{Kind: callgate.Transient, Status: http.StatusServiceUnavailable, Attributed: true}, callgate.OutcomeRefused},
		{"500_under_another_version", callgate.Answer{Kind: callgate.Transient, Status: http.StatusInternalServerError, Attributed: true}, callgate.OutcomeRefused},
		{"send_check_refused", callgate.Answer{Kind: callgate.OK}, callgate.OutcomeRefused},
		{"400_not_attributed", callgate.Answer{Kind: callgate.OK, Status: http.StatusBadRequest}, callgate.OutcomeRefused},
		{"404_not_attributed", callgate.Answer{Kind: callgate.OK, Status: http.StatusNotFound}, callgate.OutcomeRefused},
		{"401", callgate.Answer{Kind: callgate.Refused, Status: http.StatusUnauthorized}, callgate.OutcomeRefused},
		{"403", callgate.Answer{Kind: callgate.OK, Status: http.StatusForbidden}, callgate.OutcomeRefused},
		{"dns_without_a_proof", callgate.Answer{Kind: callgate.Transient, Cause: httpclient.CauseDNS}, callgate.OutcomeUnknown},
		{"refused_without_a_proof", callgate.Answer{Kind: callgate.Transient, Cause: httpclient.CauseRefused}, callgate.OutcomeUnknown},
		{"tls_fault_of_an_open_connection", callgate.Answer{Kind: callgate.Transient, Cause: httpclient.CauseTLS}, callgate.OutcomeUnknown},
		{"timeout_may_have_run", callgate.Answer{Kind: callgate.Transient, Cause: httpclient.CauseTimeout}, callgate.OutcomeUnknown},
		{"reset_may_have_run", callgate.Answer{Kind: callgate.Transient, Cause: httpclient.CauseReset}, callgate.OutcomeUnknown},
		{"unknown_may_have_run", callgate.Answer{Kind: callgate.Transient, Cause: httpclient.CauseUnknown}, callgate.OutcomeUnknown},
		{"too_large_may_have_run", callgate.Answer{Kind: callgate.Transient, Cause: httpclient.CauseTooLarge}, callgate.OutcomeUnknown},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			if got := callgate.OutcomeOf(sendErr, r.a); got != r.want {
				t.Errorf("OutcomeOf(%+v) = %d, want %d", r.a, got, r.want)
			}
		})
	}
}

func TestActCompletesAfterCallerCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(t.Context(), secret("key-a"))
		ctx, cancel := context.WithCancel(t.Context())
		type key struct{}
		ctx = context.WithValue(ctx, key{}, "press")
		var sawCancel, sawValue bool
		r := b.Act(ctx, callgate.Person, func(ctx context.Context) error {
			cancel()
			time.Sleep(time.Second)
			sawCancel = ctx.Err() != nil
			sawValue = ctx.Value(key{}) == "press"
			return nil
		})
		if r.Outcome != callgate.OutcomeOK || r.Err != nil {
			t.Errorf("Act after its caller left = %+v, want OutcomeOK", r)
		}
		if sawCancel || !sawValue {
			t.Errorf("the write saw its caller's cancel %v, kept its values %v; want false, true", sawCancel, sawValue)
		}
	})
}

func TestActKeepsCallerDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGate(t, newStore(), hookFed)
		b := g.Bind(t.Context(), secret("key-a"))
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		want, _ := ctx.Deadline()
		var sentUnder time.Time
		r := b.Act(ctx, callgate.Person, func(ctx context.Context) error {
			adm := admitted(t, ctx, g, knownWrite)
			sentUnder, _ = ctx.Deadline()
			<-ctx.Done()
			adm.Done(true, 0)
			return ctx.Err()
		})
		if !sentUnder.Equal(want) {
			t.Errorf("the write was sent under deadline %v, want the caller's %v", sentUnder, want)
		}
		if r.Outcome != callgate.OutcomeUnknown || !errors.Is(r.Err, context.DeadlineExceeded) {
			t.Errorf("a sent write cut by its deadline = %+v, want OutcomeUnknown with the deadline's error", r)
		}
	})
}

// A write queued from a tab the person closed is never sent: the waits
// before the send follow the caller's cancel.
func TestActNotSentAfterCallerLeft(t *testing.T) {
	notSent := func(t *testing.T, r callgate.Result, called bool, want error) {
		t.Helper()
		if called {
			t.Error("the write was sent after its caller left")
		}
		if r.Outcome != callgate.OutcomeRefused || !errors.Is(r.Err, want) || r.Answer != (callgate.Answer{}) {
			t.Errorf("Act = %+v, want OutcomeRefused with %v and no answer", r, want)
		}
	}
	inBubble(t, "left_before_act", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		called := false
		r := b.Act(ctx, callgate.Person, func(context.Context) error { called = true; return nil })
		notSent(t, r, called, context.Canceled)
		if ran, err := ran(t, b, callgate.Person); !ran || err != nil {
			t.Errorf("the next call: ran %v, err %v; want it run", ran, err)
		}
	})
	inBubble(t, "left_waiting_for_a_slot", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		var wg sync.WaitGroup
		free1 := hold(t, t.Context(), b, callgate.Person, &wg)
		free2 := hold(t, t.Context(), b, callgate.Person, &wg)
		ctx, cancel := context.WithCancel(t.Context())
		var called bool
		var r callgate.Result
		wg.Go(func() {
			r = b.Act(ctx, callgate.Person, func(context.Context) error { called = true; return nil })
		})
		synctest.Wait()
		cancel()
		synctest.Wait()
		free1()
		free2()
		wg.Wait()
		notSent(t, r, called, context.Canceled)
	})
	inBubble(t, "left_waiting_for_a_trial", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		curveHeld(t, b)
		var entered atomic.Int32
		release := make(chan struct{})
		trial := entering(t, b, callgate.Background, &entered, release, nil)
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		got := make(chan callgate.Result, 1)
		var called atomic.Bool
		go func() {
			got <- b.Act(ctx, callgate.Person, func(context.Context) error { called.Store(true); return nil })
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()
		close(release)
		if err := <-trial; err != nil {
			t.Errorf("the trial: %v", err)
		}
		notSent(t, <-got, called.Load(), context.Canceled)
	})
	inBubble(t, "left_waiting_for_spacing", func(t *testing.T) {
		b := newGate(t, newStore(), func(c *callgate.Config) { c.Spacing = time.Minute }).Bind(t.Context(), secret("key-a"))
		if r := b.Act(t.Context(), callgate.Background, returns(nil)); r.Outcome != callgate.OutcomeOK {
			t.Fatalf("the first Background action = %+v", r)
		}
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, cancel)
		called := false
		start := time.Now()
		r := b.Act(ctx, callgate.Background, func(context.Context) error { called = true; return nil })
		if took := time.Since(start); took != time.Second {
			t.Errorf("Act returned after %v, want at the caller's cancel 1s in", took)
		}
		notSent(t, r, called, context.Canceled)
	})
	inBubble(t, "deadline_passed_waiting", func(t *testing.T) {
		b := newGate(t, newStore(), func(c *callgate.Config) { c.Spacing = time.Minute }).Bind(t.Context(), secret("key-a"))
		_ = b.Act(t.Context(), callgate.Background, returns(nil))
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		called := false
		r := b.Act(ctx, callgate.Background, func(context.Context) error { called = true; return nil })
		notSent(t, r, called, context.DeadlineExceeded)
	})
}

func TestActResult(t *testing.T) {
	inBubble(t, "upstream_refusal", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		fail := okErr(http.StatusConflict)
		r := b.Act(t.Context(), callgate.Person, returns(fail))
		if r.Outcome != callgate.OutcomeRefused || !errors.Is(r.Err, fail) || r.Answer.Kind != callgate.OK || r.Answer.Status != http.StatusConflict {
			t.Errorf("Act = %+v, want OutcomeRefused with the classified 409", r)
		}
	})
	inBubble(t, "may_have_run", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		r := b.Act(t.Context(), callgate.Person, returns(transient(httpclient.CauseReset)))
		if r.Outcome != callgate.OutcomeUnknown || r.Answer.Cause != httpclient.CauseReset {
			t.Errorf("Act = %+v, want OutcomeUnknown after a reset", r)
		}
	})
	inBubble(t, "gate_refusal_sends_nothing", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		_ = b.Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{RetryAfter: time.Minute})))
		called := false
		r := b.Act(t.Context(), callgate.Person, func(context.Context) error { called = true; return nil })
		if called || r.Outcome != callgate.OutcomeRefused {
			t.Errorf("Act during a hold: ran %v, %+v; want OutcomeRefused and no send", called, r)
		}
		refusal(t, r.Err, "upstream_held")
	})
	inBubble(t, "learns", func(t *testing.T) {
		st := newStore()
		b := newGate(t, st).Bind(t.Context(), secret("key-a"))
		_ = b.Act(t.Context(), callgate.Person, returns(attributedRefused()))
		if _, found := st.record(t); !found {
			t.Error("an action's attributed refusal disabled nothing")
		}
	})
}

func TestActBackgroundMeetsCooldownAndCap(t *testing.T) {
	inBubble(t, "cooling", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		cool(t, b)
		called := false
		r := b.Act(t.Context(), callgate.Background, func(context.Context) error { called = true; return nil })
		if called || r.Outcome != callgate.OutcomeRefused {
			t.Errorf("a Background action during a cooldown: ran %v, %+v", called, r)
		}
		refusal(t, r.Err, "upstream_cooling")
		if r := b.Act(t.Context(), callgate.Person, returns(nil)); r.Outcome != callgate.OutcomeOK {
			t.Errorf("a Person action during a cooldown = %+v, want OutcomeOK", r)
		}
	})
	inBubble(t, "paced", func(t *testing.T) {
		g := newGate(t, newStore(), func(c *callgate.Config) {
			c.TimeCap = &callgate.TimeCap{Window: time.Minute, Cap: 30 * time.Second}
		})
		rt := g.Wrap(&upstream{took: 30 * time.Second})
		b := g.Bind(t.Context(), secret("key-a"))
		_ = b.Call(t.Context(), callgate.Person, attempt(rt, "", nil))
		r := b.Act(t.Context(), callgate.Background, returns(nil))
		if r.Outcome != callgate.OutcomeRefused {
			t.Errorf("a Background action at the time cap = %+v", r)
		}
		refusal(t, r.Err, "upstream_paced")
		if r := b.Act(t.Context(), callgate.Person, returns(nil)); r.Outcome != callgate.OutcomeOK {
			t.Errorf("a Person action at the time cap = %+v, want OutcomeOK", r)
		}
	})
}

func TestActRefusesHeld(t *testing.T) {
	b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
	called := false
	r := b.Act(t.Context(), callgate.Held, func(context.Context) error { called = true; return nil })
	if called || r.Outcome != callgate.OutcomeRefused || !errors.Is(r.Err, callgate.ErrActionClass) {
		t.Errorf("Act with Held: ran %v, %+v; want OutcomeRefused with ErrActionClass", called, r)
	}
}

func TestSettle(t *testing.T) {
	unknown := callgate.Result{Outcome: callgate.OutcomeUnknown, Answer: callgate.Answer{Kind: callgate.Transient, Cause: httpclient.CauseReset}, Err: errBusy}
	rereadErr := errors.New("re-read failed")
	cases := []struct {
		name       string
		in         callgate.Result
		done       bool
		err        error
		want       callgate.Outcome
		reread     bool
		keepsInErr bool
	}{
		{name: "done", in: unknown, done: true, want: callgate.OutcomeOK, reread: true},
		{name: "not_done", in: unknown, want: callgate.OutcomeUnknown, reread: true, keepsInErr: true},
		{name: "reread_fails", in: unknown, err: rereadErr, want: callgate.OutcomeUnknown, reread: true, keepsInErr: true},
		{name: "reread_fails_done", in: unknown, done: true, err: rereadErr, want: callgate.OutcomeUnknown, reread: true, keepsInErr: true},
		{name: "ok_not_reread", in: callgate.Result{Outcome: callgate.OutcomeOK}, done: false, want: callgate.OutcomeOK},
		{name: "refused_not_reread", in: callgate.Result{Outcome: callgate.OutcomeRefused, Err: errBusy}, done: true, want: callgate.OutcomeRefused, keepsInErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			got := callgate.Settle(t.Context(), tc.in, func(context.Context) (bool, error) { called = true; return tc.done, tc.err })
			if called != tc.reread {
				t.Errorf("re-read ran %v, want %v", called, tc.reread)
			}
			if got.Outcome != tc.want {
				t.Errorf("Settle = %+v, want outcome %d", got, tc.want)
			}
			if tc.keepsInErr && !errors.Is(got.Err, tc.in.Err) {
				t.Errorf("Settle's error %v lost the action's %v", got.Err, tc.in.Err)
			}
			if got.Outcome == callgate.OutcomeOK && (got.Err != nil || got.Answer != (callgate.Answer{})) {
				t.Errorf("a settled OK carries %+v, want no error and no answer", got)
			}
		})
	}
}

// An action with no re-read passes a nil reread and keeps its result.
func TestSettleNilReread(t *testing.T) {
	for _, in := range []callgate.Result{
		{Outcome: callgate.OutcomeUnknown, Answer: callgate.Answer{Kind: callgate.Transient, Cause: httpclient.CauseReset}, Err: errBusy},
		{Outcome: callgate.OutcomeOK},
		{Outcome: callgate.OutcomeRefused, Err: errBusy},
	} {
		t.Run(fmt.Sprintf("outcome_%d", in.Outcome), func(t *testing.T) {
			var got callgate.Result
			func() {
				defer func() {
					if p := recover(); p != nil {
						t.Fatalf("Settle with a nil re-read panicked: %v", p)
					}
				}()
				got = callgate.Settle(t.Context(), in, nil)
			}()
			if got.Outcome != in.Outcome || got.Answer != in.Answer || !errors.Is(got.Err, in.Err) || (got.Err == nil) != (in.Err == nil) {
				t.Errorf("Settle(nil) = %+v, want %+v unchanged", got, in)
			}
		})
	}
}

func TestSettleWithoutBinding(t *testing.T) {
	// A container start over a host channel: no reply came, so the app
	// builds the Answer itself and re-reads the host's runner list.
	errNoReply := errors.New("host: no reply to the start")
	a := callgate.Answer{Kind: callgate.Transient, Unsure: true}
	r := callgate.Result{Outcome: callgate.OutcomeOf(errNoReply, a), Answer: a, Err: errNoReply}
	if r.Outcome != callgate.OutcomeUnknown {
		t.Fatalf("OutcomeOf a start with no reply = %d, want OutcomeUnknown", r.Outcome)
	}
	runners := []string{"runner-7"}
	got := callgate.Settle(t.Context(), r, func(context.Context) (bool, error) {
		return slices.Contains(runners, "runner-7"), nil
	})
	if got.Outcome != callgate.OutcomeOK {
		t.Errorf("Settle after the runner was listed = %+v, want OutcomeOK", got)
	}
}

func TestResultError(t *testing.T) {
	cut := errors.New("connection reset")
	held := &callgate.RefusedError{Code: callgate.CodeHeld, Service: service}
	redirect := &callgate.RefusedError{Code: callgate.CodeWriteRedirect, Service: service, Err: callgate.ErrWriteRedirect}
	bareRedirect := &callgate.RefusedError{Code: callgate.CodeWriteRedirect, Err: callgate.ErrWriteRedirect}
	canary := errors.New("token=canary-in-err")
	leaky := &callgate.RefusedError{Code: callgate.CodeWriteRedirect, Service: service, Until: time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC), Err: canary}
	leakyRebuilt := &callgate.RefusedError{Code: callgate.CodeWriteRedirect, Service: service, Until: leaky.Until}
	reread := callgate.Settle(t.Context(), callgate.Result{Outcome: callgate.OutcomeUnknown, Err: cut},
		func(context.Context) (bool, error) { return false, errBusy })
	cooldown := &callgate.RefusedError{Code: callgate.CodeCooldownActive, Until: time.Now().Add(time.Minute)}
	redirectReread := callgate.Settle(t.Context(), callgate.Result{Outcome: callgate.OutcomeUnknown, Err: redirect},
		func(context.Context) (bool, error) { return false, cooldown })
	tests := []struct {
		name     string
		r        callgate.Result
		same     error                  // Error() returns this error itself
		redirect *callgate.RefusedError // Error() is a refusal alone with this Code, Service and Until, and ErrWriteRedirect itself as Err
		matches  []error
		absent   []error
	}{
		{name: "ok", r: callgate.Result{Outcome: callgate.OutcomeOK}},
		{name: "refused_held", r: callgate.Result{Outcome: callgate.OutcomeRefused, Err: held}, same: held},
		{name: "call_held", r: callgate.Result{Err: held}, same: held},
		{name: "unknown_cut", r: callgate.Result{Outcome: callgate.OutcomeUnknown, Err: cut}, matches: []error{callgate.ErrOutcomeUnknown, cut}},
		{name: "unknown_held", r: callgate.Result{Outcome: callgate.OutcomeUnknown, Err: held}, matches: []error{callgate.ErrOutcomeUnknown, callgate.ErrHeld}},
		{name: "unknown_write_redirect", r: callgate.Result{Outcome: callgate.OutcomeUnknown, Err: redirect}, redirect: redirect, absent: []error{callgate.ErrOutcomeUnknown}},
		{name: "unknown_write_redirect_after_a_refusal", r: callgate.Result{Outcome: callgate.OutcomeUnknown, Err: errors.Join(held, redirect)}, redirect: redirect, absent: []error{callgate.ErrOutcomeUnknown, callgate.ErrHeld}},
		{name: "unknown_nil_err", r: callgate.Result{Outcome: callgate.OutcomeUnknown}, same: callgate.ErrOutcomeUnknown},
		{name: "unknown_reread_failed", r: reread, matches: []error{callgate.ErrOutcomeUnknown, cut, errBusy}},
		{name: "write_redirect_reread_refused", r: redirectReread, redirect: redirect, absent: []error{callgate.ErrOutcomeUnknown, callgate.ErrCooldownActive}},
		{name: "unknown_write_redirect_reduced", r: callgate.Result{Outcome: callgate.OutcomeUnknown, Err: reduced(redirect)}, redirect: redirect, absent: []error{callgate.ErrOutcomeUnknown}},
		{name: "unknown_write_redirect_boxed_with_children", r: callgate.Result{Outcome: callgate.OutcomeUnknown, Err: boxed{redirect, []error{errBusy}}}, redirect: redirect, absent: []error{callgate.ErrOutcomeUnknown}},
		{name: "unknown_write_redirect_after_a_refusal_reduced", r: callgate.Result{Outcome: callgate.OutcomeUnknown, Err: reduced(fmt.Errorf("forge: %w", errors.Join(held, redirect)))}, redirect: redirect, absent: []error{callgate.ErrOutcomeUnknown, callgate.ErrHeld}},
		{name: "unknown_write_redirect_sentinel_alone", r: callgate.Result{Outcome: callgate.OutcomeUnknown, Err: fmt.Errorf("forge: %w", callgate.ErrWriteRedirect)}, redirect: bareRedirect, absent: []error{callgate.ErrOutcomeUnknown}},
		{name: "unknown_write_redirect_drops_its_cause", r: callgate.Result{Outcome: callgate.OutcomeUnknown, Err: leaky}, redirect: leakyRebuilt, absent: []error{callgate.ErrOutcomeUnknown, canary}},
		{name: "unknown_write_redirect_reduced_drops_its_cause", r: callgate.Result{Outcome: callgate.OutcomeUnknown, Err: reduced(leaky)}, redirect: leakyRebuilt, absent: []error{callgate.ErrOutcomeUnknown, canary}},
		{name: "unknown_held_boxed", r: callgate.Result{Outcome: callgate.OutcomeUnknown, Err: boxed{held, nil}}, matches: []error{callgate.ErrOutcomeUnknown, callgate.ErrHeld}},
		{name: "unknown_as_gives_a_nil_refusal", r: callgate.Result{Outcome: callgate.OutcomeUnknown, Err: nilAs{}}, matches: []error{callgate.ErrOutcomeUnknown}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.r.Error()
			if leaky.Err != canary { //nolint:errorlint // the cause itself
				t.Errorf("Error() rewrote the refusal it read: Err = %v", leaky.Err)
			}
			if tc.same == nil && tc.redirect == nil && tc.matches == nil && got != nil {
				t.Errorf("Error() = %v, want nil", got)
			}
			if tc.same != nil && got != tc.same {
				t.Errorf("Error() = %v, want %v itself", got, tc.same)
			}
			if w := tc.redirect; w != nil {
				re, ok := got.(*callgate.RefusedError) //nolint:errorlint // the refusal alone
				if !ok {
					t.Fatalf("Error() = %#v, want a *callgate.RefusedError alone", got)
				}
				if re.Code != w.Code || re.Service != w.Service || !re.Until.Equal(w.Until) || re.Err != callgate.ErrWriteRedirect { //nolint:errorlint // the sentinel itself
					t.Errorf("Error() = %#v, want a refusal with %+v and ErrWriteRedirect itself as Err", got, *w)
				}
			}
			for _, want := range tc.matches {
				if !errors.Is(got, want) {
					t.Errorf("errors.Is(%v, %v) = false, want true", got, want)
				}
			}
			for _, not := range tc.absent {
				if errors.Is(got, not) {
					t.Errorf("errors.Is(%v, %v) = true, want false", got, not)
				}
			}
		})
	}
}

func TestCooldownLetsOneThrough(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := callgate.NewCooldowns(map[string]time.Duration{"rescan": 2 * time.Minute, "search": 10 * time.Minute})
		var lock sync.Mutex
		var passed, refused int
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() {
				lock.Lock()
				defer lock.Unlock()
				if err := c.Check("rescan", "item-1"); err != nil {
					refused++
					return
				}
				passed++
				c.Start("rescan", "item-1", callgate.OutcomeOK)
			})
		}
		wg.Wait()
		if passed != 1 || refused != 1 {
			t.Errorf("two requests under the item lock: %d passed, %d refused; want 1 and 1", passed, refused)
		}
	})
}

func TestCooldownRules(t *testing.T) {
	d := map[string]time.Duration{"rescan": 2 * time.Minute, "search": 10 * time.Minute}
	inBubble(t, "refusal_until", func(t *testing.T) {
		c := callgate.NewCooldowns(d)
		start := time.Now()
		c.Start("rescan", "item-1", callgate.OutcomeOK)
		re, ok := errors.AsType[*callgate.RefusedError](c.Check("rescan", "item-1"))
		if !ok || re.Code != "cooldown_active" || !re.Until.Equal(start.Add(2*time.Minute)) {
			t.Errorf("Check inside the cooldown = %v, want cooldown_active until 2m", re)
		}
		time.Sleep(2 * time.Minute)
		if err := c.Check("rescan", "item-1"); err != nil {
			t.Errorf("Check at the deadline: %v; want it passed", err)
		}
	})
	inBubble(t, "unknown_starts", func(t *testing.T) {
		c := callgate.NewCooldowns(d)
		c.Start("search", "item-1", callgate.OutcomeUnknown)
		if err := c.Check("search", "item-1"); err == nil {
			t.Error("a write that may have run started no cooldown")
		}
	})
	inBubble(t, "refused_starts_none", func(t *testing.T) {
		c := callgate.NewCooldowns(d)
		c.Start("search", "item-1", callgate.OutcomeRefused)
		if err := c.Check("search", "item-1"); err != nil {
			t.Errorf("a refused write started a cooldown: %v", err)
		}
	})
	inBubble(t, "separate_keys", func(t *testing.T) {
		c := callgate.NewCooldowns(d)
		c.Start("rescan", "item-1", callgate.OutcomeOK)
		if err := c.Check("search", "item-1"); err != nil {
			t.Errorf("a rescan delayed a search on the same item: %v", err)
		}
		if err := c.Check("rescan", "item-2"); err != nil {
			t.Errorf("a rescan of one item delayed another's: %v", err)
		}
	})
	inBubble(t, "action_without_duration", func(t *testing.T) {
		c := callgate.NewCooldowns(d)
		c.Start("grab", "item-1", callgate.OutcomeOK)
		if err := c.Check("grab", "item-1"); err != nil {
			t.Errorf("an action with no duration cooled down: %v", err)
		}
	})
}

func TestCooldownClear(t *testing.T) {
	d := map[string]time.Duration{"rescan": 2 * time.Minute, "search": 10 * time.Minute}
	inBubble(t, "clears_key", func(t *testing.T) {
		c := callgate.NewCooldowns(d)
		c.Start("rescan", "item-1", callgate.OutcomeOK)
		c.Clear("rescan", "item-1")
		if err := c.Check("rescan", "item-1"); err != nil {
			t.Errorf("Check after Clear: %v; want it passed", err)
		}
		c.Start("rescan", "item-1", callgate.OutcomeOK)
		if err := c.Check("rescan", "item-1"); err == nil {
			t.Error("a Start after Clear started no cooldown")
		}
	})
	inBubble(t, "keeps_other_keys", func(t *testing.T) {
		c := callgate.NewCooldowns(d)
		for _, k := range [][2]string{{"rescan", "item-1"}, {"search", "item-1"}, {"rescan", "item-2"}} {
			c.Start(k[0], k[1], callgate.OutcomeOK)
		}
		c.Clear("rescan", "item-1")
		for _, k := range [][2]string{{"search", "item-1"}, {"rescan", "item-2"}} {
			if err := c.Check(k[0], k[1]); err == nil {
				t.Errorf("Clear of rescan item-1 ended %s %s's cooldown", k[0], k[1])
			}
		}
	})
	inBubble(t, "no_cooldown", func(t *testing.T) {
		c := callgate.NewCooldowns(d)
		c.Clear("rescan", "item-1")
		c.Clear("grab", "item-1")
		if err := c.Check("rescan", "item-1"); err != nil {
			t.Errorf("Check after a Clear with no cooldown: %v", err)
		}
	})
	inBubble(t, "all", func(t *testing.T) {
		c := callgate.NewCooldowns(d)
		keys := [][2]string{{"rescan", "item-1"}, {"search", "item-1"}, {"rescan", "item-2"}}
		for _, k := range keys {
			c.Start(k[0], k[1], callgate.OutcomeOK)
		}
		c.ClearAll()
		for _, k := range keys {
			if err := c.Check(k[0], k[1]); err != nil {
				t.Errorf("Check of %s %s after ClearAll: %v; want it passed", k[0], k[1], err)
			}
		}
		c.Start("rescan", "item-1", callgate.OutcomeOK)
		if err := c.Check("rescan", "item-1"); err == nil {
			t.Error("a Start after ClearAll started no cooldown")
		}
	})
}

// TestActWriteThenRefusedRead: a read refused after the write leaves the
// write's outcome to what the gate saw of it, and a 2xx, whose verdict was
// fn's to read, may have run.
func TestActWriteThenRefusedRead(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write roundTripFunc
		want  callgate.Outcome
	}{
		{"accepted", status(http.StatusOK), callgate.OutcomeUnknown},
		{"conflict", status(http.StatusConflict), callgate.OutcomeRefused},
		{"rate_limited", status(http.StatusTooManyRequests), callgate.OutcomeRefused},
		{"unavailable", status(http.StatusServiceUnavailable), callgate.OutcomeUnknown},
		{"cut", cut, callgate.OutcomeUnknown},
		{"no_dial", httpclient.WitnessSend(&http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
		}}).RoundTrip, callgate.OutcomeRefused},
	} {
		inBubble(t, tc.name, func(t *testing.T) {
			g := newGate(t, newStore(), writesBy, func(c *callgate.Config) { c.PoolOf = poolOf })
			b := g.Bind(t.Context(), secret("key-a"))
			rt := g.Wrap(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPost {
					return tc.write(r)
				}
				return status(http.StatusOK)(r)
			}))
			_ = b.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{Pool: "core", Reset: time.Now().Add(20 * time.Minute)})))
			res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error {
				_ = sendAs(ctx, rt, http.MethodPost, "graphql", "write", nil)
				return send(ctx, rt, http.MethodGet, "core", nil)
			})
			if res.Outcome != tc.want {
				t.Errorf("Act = %+v, want outcome %d", res, tc.want)
			}
			if s := g.State(); s.Code == callgate.StateUnreachable {
				t.Errorf("State = %+v, want no cooldown from one action", s)
			}
		})
	}
}

// TestActUnsureAfterWrite: a classifier's Unsure for fn's own error makes
// the outcome unknown after a write, whether a read followed it or not.
func TestActUnsureAfterWrite(t *testing.T) {
	unsure := answer(callgate.Answer{Kind: callgate.OK, Unsure: true})
	sure := answer(callgate.Answer{Kind: callgate.OK})
	for _, tc := range []struct {
		name   string
		write  int
		reads  int
		err    error
		want   callgate.Outcome
		unsure bool
	}{
		{"write_last", http.StatusAccepted, 0, unsure, callgate.OutcomeUnknown, true},
		{"read_after_a_refused_write", http.StatusConflict, 1, unsure, callgate.OutcomeUnknown, true},
		{"read_after_a_refused_write_beside_a_nil_refusal", http.StatusConflict, 1, errors.Join(unsure, nilAs{}), callgate.OutcomeUnknown, true},
		{"read_after_a_refused_write_sure", http.StatusConflict, 1, sure, callgate.OutcomeRefused, false},
	} {
		inBubble(t, tc.name, func(t *testing.T) {
			g := newGate(t, newStore(), writesBy)
			b := g.Bind(t.Context(), secret("key-a"))
			rt := g.Wrap(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPost {
					return status(tc.write)(r)
				}
				return status(http.StatusOK)(r)
			}))
			res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error {
				if err := sendAs(ctx, rt, http.MethodPost, "", "write", nil); err != nil {
					return err
				}
				for range tc.reads {
					if err := send(ctx, rt, http.MethodGet, "", nil); err != nil {
						return err
					}
				}
				return tc.err
			})
			if res.Outcome != tc.want || res.Err != tc.err || res.Answer.Unsure != tc.unsure { //nolint:errorlint // fn's error itself
				t.Errorf("Act = %+v, want outcome %d with fn's error and Answer.Unsure %v", res, tc.want, tc.unsure)
			}
		})
	}
}

// TestActWriteByWriteOf: Act tells a write by WriteOf, whatever the WriteCap
// counts, and an answered read-back never hides a write that may have run.
func TestActWriteByWriteOf(t *testing.T) {
	notFound := okErr(http.StatusNotFound)
	for _, tc := range []struct {
		put       roundTripFunc
		back      roundTripFunc
		then      error
		name      string
		want      callgate.Outcome
		uncounted bool
	}{
		{name: "cut_put_uncounted", put: cut, want: callgate.OutcomeUnknown, uncounted: true},
		{name: "cut_put_then_answered_post", put: cut, back: status(http.StatusOK), then: notFound, want: callgate.OutcomeUnknown},
		{name: "accepted_put_then_refused_post", put: status(http.StatusOK), back: status(http.StatusNotFound), then: notFound, want: callgate.OutcomeUnknown},
	} {
		inBubble(t, tc.name, func(t *testing.T) {
			g := newGate(t, newStore(), writesBy, func(c *callgate.Config) {
				if tc.uncounted {
					c.WriteCap = &callgate.WriteCap{Store: &writeStore{}, Windows: []callgate.WriteWindow{{Limit: 10, Window: time.Hour}}, Mutates: func(*http.Request) bool { return false }}
				}
			})
			b := g.Bind(t.Context(), secret("key-a"))
			rt := g.Wrap(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPut {
					return tc.put(r)
				}
				return tc.back(r)
			}))
			res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error {
				err := sendAs(ctx, rt, http.MethodPut, "", "write", nil)
				if tc.back == nil {
					return err
				}
				_ = sendAs(ctx, rt, http.MethodPost, "", "read", nil)
				return tc.then
			})
			if res.Outcome != tc.want {
				t.Errorf("Act = %+v, want outcome %d", res, tc.want)
			}
		})
	}
}

// TestActReadsOnly: an action whose fn sent only reads through Wrap wrote
// nothing, whatever those reads met.
func TestActReadsOnly(t *testing.T) {
	inBubble(t, "read_cut", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(t.Context(), secret("key-a"))
		rt := g.Wrap(roundTripFunc(cut))
		res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error {
			return send(ctx, rt, http.MethodGet, "", nil)
		})
		if res.Outcome != callgate.OutcomeRefused || res.Err == nil {
			t.Errorf("Act = %+v, want OutcomeRefused for a cut read and no write", res)
		}
	})
	inBubble(t, "read_cut_then_held", func(t *testing.T) {
		g := newGate(t, newStore(), writesBy, func(c *callgate.Config) { c.PoolOf = poolOf })
		b := g.Bind(t.Context(), secret("key-a"))
		rt := g.Wrap(roundTripFunc(cut))
		_ = b.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{Pool: "core", Reset: time.Now().Add(20 * time.Minute)})))
		res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error {
			_ = send(ctx, rt, http.MethodGet, "graphql", nil)
			return sendAs(ctx, rt, http.MethodPost, "core", "write", nil)
		})
		if res.Outcome != callgate.OutcomeRefused {
			t.Errorf("Act = %+v, want OutcomeRefused: the write was refused before it was sent", res)
		}
		refusal(t, res.Err, "upstream_held")
	})
}

// TestActWriteOf: inside Act the write fact is WriteOf's answer per
// attempt, a safe method is never the write, and an attempt whose method is
// not safe and whose fact is unknown is refused before it is sent.
func TestActWriteOf(t *testing.T) {
	conflict := okErr(http.StatusConflict)
	inBubble(t, "token_mints_then_conflict", func(t *testing.T) {
		g := newGate(t, newStore(), writesBy)
		b := g.Bind(t.Context(), secret("key-a"))
		sends := 0
		rt := g.Wrap(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			sends++
			if r.Header.Get("X-Write") == "read" {
				return status(http.StatusCreated)(r)
			}
			return status(http.StatusConflict)(r)
		}))
		res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error {
			for range 3 {
				if err := sendAs(ctx, rt, http.MethodPost, "", "read", nil); err != nil {
					return err
				}
			}
			return sendAs(ctx, rt, http.MethodPost, "", "write", conflict)
		})
		if res.Outcome != callgate.OutcomeRefused || !errors.Is(res.Err, conflict) || sends != 4 {
			t.Errorf("Act = %+v after %d sends, want OutcomeRefused with fn's error after 4: the write was answered 409", res, sends)
		}
	})
	for _, code := range []int{http.StatusOK, http.StatusServiceUnavailable} {
		inBubble(t, fmt.Sprintf("detection_get_%d", code), func(t *testing.T) {
			g := newGate(t, newStore(), func(c *callgate.Config) {
				c.WriteOf = func(*http.Request) (bool, bool) { return true, true }
			})
			b := g.Bind(t.Context(), secret("key-a"))
			rt := g.Wrap(status(code))
			res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error {
				return sendAs(ctx, rt, http.MethodGet, "", "write", conflict)
			})
			if res.Outcome != callgate.OutcomeRefused || !errors.Is(res.Err, conflict) {
				t.Errorf("Act = %+v, want OutcomeRefused with fn's error: only a GET was sent", res)
			}
		})
	}
	inBubble(t, "post_read", func(t *testing.T) {
		g := newGate(t, newStore(), writesBy)
		b := g.Bind(t.Context(), secret("key-a"))
		u := &upstream{}
		rt := g.Wrap(u)
		res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error {
			return sendAs(ctx, rt, http.MethodPost, "graphql", "read", conflict)
		})
		if res.Outcome != callgate.OutcomeRefused || !errors.Is(res.Err, conflict) || len(u.sends()) != 1 {
			t.Errorf("Act = %+v after %d sends, want OutcomeRefused with fn's error after 1: the answered POST was a read", res, len(u.sends()))
		}
	})
	inBubble(t, "post_write", func(t *testing.T) {
		g := newGate(t, newStore(), writesBy)
		b := g.Bind(t.Context(), secret("key-a"))
		rt := g.Wrap(status(http.StatusCreated))
		res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error {
			return sendAs(ctx, rt, http.MethodPost, "", "write", okErr(http.StatusCreated))
		})
		if res.Outcome != callgate.OutcomeRefused || res.Err == nil {
			t.Errorf("Act = %+v, want OutcomeRefused with fn's error: fn read the 2xx as refused", res)
		}
	})
	inBubble(t, "still_on_its_way", func(t *testing.T) {
		g := newGate(t, newStore(), writesBy)
		b := g.Bind(t.Context(), secret("key-a"))
		landed := make(chan struct{})
		rt := g.Wrap(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodPost {
				<-landed
			}
			return status(http.StatusOK)(r)
		}))
		res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error {
			if err := sendAs(ctx, rt, http.MethodGet, "", "read", nil); err != nil {
				t.Error(err)
			}
			go func() { _ = sendAs(ctx, rt, http.MethodPost, "", "write", nil) }()
			synctest.Wait()
			return errors.New("gave up waiting")
		})
		close(landed)
		if res.Outcome != callgate.OutcomeUnknown {
			t.Errorf("Act = %+v, want OutcomeUnknown: the write is on its way", res)
		}
	})
	for _, tc := range []struct {
		mod  func(*callgate.Config)
		name string
	}{
		{name: "post_unknown", mod: writesBy},
		{name: "post_nil_writeof", mod: func(*callgate.Config) {}},
	} {
		inBubble(t, tc.name, func(t *testing.T) {
			logs, buf := logTo()
			g := newGate(t, newStore(), logs, tc.mod)
			b := g.Bind(t.Context(), secret("key-a"))
			u := &upstream{}
			rt := g.Wrap(u)
			res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error {
				return send(ctx, rt, http.MethodPost, "", nil)
			})
			if res.Outcome != callgate.OutcomeRefused || !errors.Is(res.Err, callgate.ErrWriteUnclassified) {
				t.Errorf("Act = %+v, want OutcomeRefused with ErrWriteUnclassified", res)
			}
			refusal(t, res.Err, "write_unclassified")
			if n := len(u.sends()); n != 0 {
				t.Errorf("a POST with no write fact reached the transport %d times, want 0", n)
			}
			if !strings.Contains(buf.String(), "level=ERROR") {
				t.Errorf("logs = %q, want the refusal at ERROR", buf.String())
			}
		})
	}
	inBubble(t, "get_nil_writeof", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(t.Context(), secret("key-a"))
		u := &upstream{}
		rt := g.Wrap(u)
		res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error {
			return send(ctx, rt, http.MethodGet, "", conflict)
		})
		if res.Outcome != callgate.OutcomeRefused || len(u.sends()) != 1 {
			t.Errorf("Act = %+v after %d sends, want a GET sent as a read and OutcomeRefused", res, len(u.sends()))
		}
	})
	inBubble(t, "call_needs_none", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(t.Context(), secret("key-a"))
		u := &upstream{}
		rt := g.Wrap(u)
		err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			return send(ctx, rt, http.MethodPost, "", nil)
		})
		if err != nil || len(u.sends()) != 1 {
			t.Errorf("Call = %v after %d sends, want a POST with no write fact outside Act sent", err, len(u.sends()))
		}
	})
}

// TestActCallerReadsTwoHundred: after a write answered 2xx, the outcome is
// fn's reading of the answer, and the gate learns nothing from it.
func TestActCallerReadsTwoHundred(t *testing.T) {
	gqlErrors := answer(callgate.Answer{Kind: callgate.OK, Status: http.StatusOK})
	noVerdict := answer(callgate.Answer{Kind: callgate.OK, Status: http.StatusOK, Unsure: true})
	for _, tc := range []struct {
		then  error
		name  string
		want  callgate.Outcome
		reads int
	}{
		{name: "accepted", want: callgate.OutcomeOK},
		{name: "graphql_errors", then: gqlErrors, want: callgate.OutcomeRefused},
		{name: "no_verdict_yet", then: noVerdict, want: callgate.OutcomeUnknown},
		{name: "refused_after_a_read", then: gqlErrors, reads: 1, want: callgate.OutcomeUnknown},
	} {
		inBubble(t, tc.name, func(t *testing.T) {
			st := newStore()
			g := newGate(t, st, writesBy)
			b := g.Bind(t.Context(), secret("key-a"))
			rt := g.Wrap(status(http.StatusOK))
			res := b.Act(t.Context(), callgate.Person, func(ctx context.Context) error {
				if err := sendAs(ctx, rt, http.MethodPost, "graphql", "write", nil); err != nil {
					return err
				}
				for range tc.reads {
					if err := send(ctx, rt, http.MethodGet, "", nil); err != nil {
						return err
					}
				}
				return tc.then
			})
			if res.Outcome != tc.want || !errors.Is(res.Err, tc.then) || (tc.then == nil) != (res.Err == nil) {
				t.Errorf("Act = %+v, want outcome %d with fn's error %v", res, tc.want, tc.then)
			}
			if s := g.State(); s.Health != callgate.HealthOK || s.Code != "" {
				t.Errorf("State = %+v, want OK: a 2xx teaches the gate nothing", s)
			}
			if _, found := st.record(t); found {
				t.Error("a 2xx fn read as refused disabled the credential")
			}
		})
	}
}
