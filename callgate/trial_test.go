package callgate_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/httpclient"
)

// entering starts a call of class c on b whose fn counts itself in entered,
// then waits for release and answers then.
func entering(t *testing.T, b *callgate.Binding, c callgate.Class, entered *atomic.Int32, release <-chan struct{}, then error) <-chan error {
	t.Helper()
	got := make(chan error, 1)
	go func() {
		got <- b.Call(t.Context(), c, func(context.Context) error {
			entered.Add(1)
			<-release
			return then
		})
	}()
	return got
}

// curveHeld holds b's gate once on the curve, with no stated end, and waits
// the hold out.
func curveHeld(t *testing.T, b *callgate.Binding) {
	t.Helper()
	_ = b.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{})))
	time.Sleep(time.Minute)
}

func TestHalfOpenRead(t *testing.T) {
	inBubble(t, "rest_wait_then_run", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(secret("key-a"))
		curveHeld(t, b)
		var entered atomic.Int32
		release := make(chan struct{})
		trial := entering(t, b, callgate.Background, &entered, release, nil)
		synctest.Wait()
		rest := []<-chan error{
			entering(t, b, callgate.Person, &entered, release, nil),
			entering(t, b, callgate.Background, &entered, release, nil),
			entering(t, b, callgate.Held, &entered, release, nil),
		}
		synctest.Wait()
		if n := entered.Load(); n != 1 {
			t.Errorf("%d calls ran while the trial read had not answered, want the trial alone", n)
		}
		close(release)
		for i, ch := range append(rest, trial) {
			if err := <-ch; err != nil {
				t.Errorf("call %d: %v, want it run once the trial passed", i, err)
			}
		}
		if n := entered.Load(); n != 4 {
			t.Errorf("%d calls ran, want 4", n)
		}
	})
	inBubble(t, "limit_holds_on_next_step", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(secret("key-a"))
		curveHeld(t, b)
		var entered atomic.Int32
		release := make(chan struct{})
		trial := entering(t, b, callgate.Background, &entered, release, limited(callgate.Answer{}))
		synctest.Wait()
		waiter := entering(t, b, callgate.Person, &entered, release, nil)
		synctest.Wait()
		start := time.Now()
		close(release)
		<-trial
		refusedUntil(t, <-waiter, "upstream_held", start.Add(2*time.Minute))
		if n := entered.Load(); n != 1 {
			t.Errorf("%d calls ran, want the trial alone", n)
		}
	})
	inBubble(t, "no_answer_hands_trial_on", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(secret("key-a"))
		curveHeld(t, b)
		var entered atomic.Int32
		first, second := make(chan struct{}), make(chan struct{})
		trial := entering(t, b, callgate.Background, &entered, first, transient(httpclient.CauseReset))
		synctest.Wait()
		rest := []<-chan error{
			entering(t, b, callgate.Person, &entered, second, nil),
			entering(t, b, callgate.Person, &entered, second, nil),
		}
		synctest.Wait()
		close(first)
		<-trial
		synctest.Wait()
		if n := entered.Load(); n != 2 {
			t.Errorf("%d calls ran after a trial with no answer, want the next one alone as the new trial", n)
		}
		close(second)
		for i, ch := range rest {
			if err := <-ch; err != nil {
				t.Errorf("call %d: %v", i, err)
			}
		}
	})
	inBubble(t, "panicking_trial_hands_on", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(secret("key-a"))
		curveHeld(t, b)
		panicked := make(chan any, 1)
		release := make(chan struct{})
		go func() {
			defer func() { panicked <- recover() }()
			_ = b.Call(t.Context(), callgate.Background, func(context.Context) error {
				<-release
				panic("fn broke")
			})
		}()
		synctest.Wait()
		var entered atomic.Int32
		open := make(chan struct{})
		close(open)
		waiter := entering(t, b, callgate.Person, &entered, open, nil)
		close(release)
		if p := <-panicked; p == nil {
			t.Fatal("the trial's panic did not reach its caller")
		}
		if err := <-waiter; err != nil || entered.Load() != 1 {
			t.Errorf("the next call after a panicking trial: err %v, ran %d; want it run", err, entered.Load())
		}
	})
	inBubble(t, "stated_end_owes_none", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(secret("key-a"))
		_ = b.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{RetryAfter: time.Minute})))
		time.Sleep(time.Minute)
		var entered atomic.Int32
		release := make(chan struct{})
		calls := []<-chan error{
			entering(t, b, callgate.Background, &entered, release, nil),
			entering(t, b, callgate.Person, &entered, release, nil),
		}
		synctest.Wait()
		if n := entered.Load(); n != 2 {
			t.Errorf("%d calls ran after a stated end, want both", n)
		}
		close(release)
		for _, ch := range calls {
			<-ch
		}
	})
	inBubble(t, "stated_limit_ends_trial", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(secret("key-a"))
		curveHeld(t, b)
		_ = b.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{RetryAfter: 30 * time.Second})))
		time.Sleep(30 * time.Second)
		var entered atomic.Int32
		release := make(chan struct{})
		calls := []<-chan error{
			entering(t, b, callgate.Background, &entered, release, nil),
			entering(t, b, callgate.Person, &entered, release, nil),
		}
		synctest.Wait()
		if n := entered.Load(); n != 2 {
			t.Errorf("%d calls ran after a trial answered with a stated end, want both", n)
		}
		close(release)
		for _, ch := range calls {
			<-ch
		}
	})
	inBubble(t, "group_stated_limit_ends_trial", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		_, b1 := add(t, &s, st, "installation:1", nil, callgate.InGroup("app:1"))
		_, b2 := add(t, &s, st, "installation:2", nil, callgate.InGroup("app:1"))
		_ = b1.Call(t.Context(), callgate.Background, returns(groupLimit(callgate.Answer{})))
		time.Sleep(time.Minute)
		_ = b1.Call(t.Context(), callgate.Background, returns(groupLimit(callgate.Answer{RetryAfter: 30 * time.Second})))
		time.Sleep(30 * time.Second)
		var entered atomic.Int32
		release := make(chan struct{})
		calls := []<-chan error{
			entering(t, b1, callgate.Background, &entered, release, nil),
			entering(t, b2, callgate.Background, &entered, release, nil),
		}
		synctest.Wait()
		if n := entered.Load(); n != 2 {
			t.Errorf("%d calls ran across the group after its trial answered with a stated end, want both", n)
		}
		close(release)
		for _, ch := range calls {
			<-ch
		}
	})
	inBubble(t, "group", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		_, b1 := add(t, &s, st, "installation:1", nil, callgate.InGroup("app:1"))
		_, b2 := add(t, &s, st, "installation:2", nil, callgate.InGroup("app:1"))
		_ = b1.Call(t.Context(), callgate.Background, returns(groupLimit(callgate.Answer{})))
		time.Sleep(time.Minute)
		var entered atomic.Int32
		release := make(chan struct{})
		trial := entering(t, b1, callgate.Background, &entered, release, nil)
		synctest.Wait()
		waiter := entering(t, b2, callgate.Background, &entered, release, nil)
		synctest.Wait()
		if n := entered.Load(); n != 1 {
			t.Errorf("%d calls ran across the group before its trial answered, want 1", n)
		}
		close(release)
		if err := <-trial; err != nil {
			t.Errorf("the trial: %v", err)
		}
		if err := <-waiter; err != nil {
			t.Errorf("the other member's call: %v, want it run once the trial passed", err)
		}
	})
	inBubble(t, "group_limit_holds_group_on_next_step", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		_, b1 := add(t, &s, st, "installation:1", nil, callgate.InGroup("app:1"))
		_, b2 := add(t, &s, st, "installation:2", nil, callgate.InGroup("app:1"))
		_ = b1.Call(t.Context(), callgate.Background, returns(groupLimit(callgate.Answer{})))
		time.Sleep(time.Minute)
		var entered atomic.Int32
		release := make(chan struct{})
		trial := entering(t, b1, callgate.Background, &entered, release, secondary())
		synctest.Wait()
		waiter := entering(t, b2, callgate.Background, &entered, release, nil)
		synctest.Wait()
		start := time.Now()
		close(release)
		<-trial
		refusedUntil(t, <-waiter, "upstream_held", start.Add(2*time.Minute))
	})
	inBubble(t, "wait_ends_with_its_caller", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(secret("key-a"))
		curveHeld(t, b)
		release := make(chan struct{})
		defer close(release)
		var entered atomic.Int32
		_ = entering(t, b, callgate.Background, &entered, release, nil)
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		got := make(chan error, 1)
		go func() { got <- b.Call(ctx, callgate.Person, returns(nil)) }()
		synctest.Wait()
		cancel()
		if err := <-got; !errors.Is(err, context.Canceled) {
			t.Errorf("a waiter whose caller left answered %v, want its context's error", err)
		}
	})
	inBubble(t, "wait_ends_at_remove", func(t *testing.T) {
		var s callgate.Set
		_, b := add(t, &s, newStore(), "installation:1", nil)
		curveHeld(t, b)
		release := make(chan struct{})
		defer close(release)
		var entered atomic.Int32
		_ = entering(t, b, callgate.Background, &entered, release, nil)
		synctest.Wait()
		got := make(chan error, 1)
		go func() { got <- b.Call(t.Context(), callgate.Person, returns(nil)) }()
		synctest.Wait()
		s.Remove("installation:1")
		if err := <-got; !errors.Is(err, callgate.ErrRemoved) {
			t.Errorf("a waiter at Remove answered %v, want ErrRemoved", err)
		}
	})
}

func TestHoldCapLogged(t *testing.T) {
	inBubble(t, "gate", func(t *testing.T) {
		logs, buf := logTo()
		b := newGate(t, newStore(), logs).Bind(secret("key-a"))
		_ = b.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{RetryAfter: 10 * 24 * time.Hour})))
		if out := buf.String(); !strings.Contains(out, "cut to 24 hours") || !strings.Contains(out, "gate="+service) {
			t.Errorf("log %q, want the cut named with its gate", out)
		}
	})
	inBubble(t, "group", func(t *testing.T) {
		logs, buf := logTo()
		var s callgate.Set
		_, b := add(t, &s, newStore(), "installation:1", []func(*callgate.Config){logs}, callgate.InGroup("app:1"))
		_ = b.Call(t.Context(), callgate.Background, returns(groupLimit(callgate.Answer{RetryAfter: 10 * 24 * time.Hour})))
		if out := buf.String(); !strings.Contains(out, "cut to 24 hours") || !strings.Contains(out, "gate=installation:1") {
			t.Errorf("log %q, want the cut named with its gate", out)
		}
	})
	inBubble(t, "within_a_day_silent", func(t *testing.T) {
		logs, buf := logTo()
		b := newGate(t, newStore(), logs).Bind(secret("key-a"))
		_ = b.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{RetryAfter: 24 * time.Hour})))
		if out := buf.String(); out != "" {
			t.Errorf("log %q for a hold of exactly a day, want none", out)
		}
	})
}
