package callgate_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/httpclient"
	"github.com/cplieger/go/httpwire"
)

func TestCheckerJoinsOneCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var runs atomic.Int32
		release := make(chan struct{})
		c := callgate.NewChecker(func(ctx context.Context, key int) (string, error) {
			runs.Add(1)
			<-release
			return "checked", nil
		})
		got := make([]string, 10)
		var wg sync.WaitGroup
		for i := range 10 {
			wg.Go(func() {
				v, err := c.Check(t.Context(), 7)
				if err != nil {
					t.Errorf("caller %d: %v", i, err)
				}
				got[i] = v
			})
		}
		synctest.Wait()
		close(release)
		wg.Wait()
		if n := runs.Load(); n != 1 {
			t.Errorf("ten callers ran %d checks, want 1", n)
		}
		for i, v := range got {
			if v != "checked" {
				t.Errorf("caller %d got %q, want the shared answer", i, v)
			}
		}
	})
}

func TestCheckerKeysApart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var runs atomic.Int32
		c := callgate.NewChecker(func(ctx context.Context, key int) (int, error) { runs.Add(1); return key * 2, nil })
		for _, k := range []int{1, 2} {
			if v, err := c.Check(t.Context(), k); err != nil || v != k*2 {
				t.Errorf("Check(%d) = %d, %v", k, v, err)
			}
		}
		if n := runs.Load(); n != 2 {
			t.Errorf("two keys ran %d checks, want 2", n)
		}
	})
}

func TestCheckerLeaveNeverEndsJoinedCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var ended atomic.Bool
		c := callgate.NewChecker(func(ctx context.Context, key string) (string, error) {
			select {
			case <-release:
				return "done", nil
			case <-ctx.Done():
				ended.Store(true)
				return "", ctx.Err()
			}
		})
		firstCtx, leave := context.WithCancel(t.Context())
		var first, second error
		var secondGot string
		var wg sync.WaitGroup
		wg.Go(func() { _, first = c.Check(firstCtx, "entry-1") })
		synctest.Wait()
		wg.Go(func() { secondGot, second = c.Check(t.Context(), "entry-1") })
		synctest.Wait()
		leave()
		synctest.Wait()
		if !errors.Is(first, context.Canceled) {
			t.Errorf("the leaving caller got %v, want its context's error", first)
		}
		if ended.Load() {
			t.Error("a leaving caller ended the check another caller joined")
		}
		close(release)
		wg.Wait()
		if second != nil || secondGot != "done" {
			t.Errorf("the staying caller got %q, %v; want the check's answer", secondGot, second)
		}
	})
}

func TestCheckerLastLeaveCancels(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var runs atomic.Int32
		ended := make(chan struct{})
		c := callgate.NewChecker(func(ctx context.Context, key string) (string, error) {
			if runs.Add(1) > 1 {
				return "fresh", nil
			}
			<-ctx.Done()
			close(ended)
			return "", ctx.Err()
		})
		ctx, leave := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		wg.Go(func() { _, _ = c.Check(ctx, "entry-1") })
		synctest.Wait()
		leave()
		select {
		case <-ended:
		case <-time.After(time.Minute):
			t.Fatal("the last caller left and the check ran on")
		}
		wg.Wait()
		if v, err := c.Check(t.Context(), "entry-1"); err != nil || v != "fresh" {
			t.Errorf("a call after the last leave = %q, %v; want a fresh check", v, err)
		}
	})
}

func TestCheckerDetachedFromCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		type key struct{}
		var sawValue bool
		var hadDeadline bool
		c := callgate.NewChecker(func(ctx context.Context, k string) (string, error) {
			sawValue = ctx.Value(key{}) == "tab"
			_, hadDeadline = ctx.Deadline()
			return "ok", nil
		})
		ctx, cancel := context.WithTimeout(context.WithValue(t.Context(), key{}, "tab"), time.Hour)
		defer cancel()
		if _, err := c.Check(ctx, "entry-1"); err != nil {
			t.Fatal(err)
		}
		if !sawValue || hadDeadline {
			t.Errorf("the check saw its starter's values %v and deadline %v; want the values and no deadline", sawValue, hadDeadline)
		}
	})
}

func TestReadSource(t *testing.T) {
	type row struct{ Title string }
	inBubble(t, "found", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(secret("key-a"))
		got, answer, err := callgate.ReadSource(t.Context(), 10*time.Second, b, func(context.Context) (row, bool, error) {
			return row{Title: "Show"}, true, nil
		})
		if err != nil || answer != httpwire.CheckUpdated || got.Title != "Show" {
			t.Errorf("ReadSource of a found item = %+v, %q, %v; want the row as updated for the app to compare", got, answer, err)
		}
	})
	inBubble(t, "gone", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(secret("key-a"))
		got, answer, err := callgate.ReadSource(t.Context(), 10*time.Second, b, func(context.Context) (row, bool, error) {
			return row{Title: "stale"}, false, nil
		})
		if err != nil || answer != httpwire.CheckGone || got != (row{}) {
			t.Errorf("ReadSource of a missing item = %+v, %q, %v; want gone and no row", got, answer, err)
		}
	})
	inBubble(t, "error", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(secret("key-a"))
		fail := okErr(500)
		_, answer, err := callgate.ReadSource(t.Context(), 10*time.Second, b, func(context.Context) (row, bool, error) {
			return row{}, false, fail
		})
		if answer != httpwire.CheckError || !errors.Is(err, fail) {
			t.Errorf("ReadSource of a failing read = %q, %v; want error with the read's error", answer, err)
		}
	})
	inBubble(t, "deadline", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(secret("key-a"))
		start := time.Now()
		_, answer, err := callgate.ReadSource(t.Context(), 10*time.Second, b, func(ctx context.Context) (row, bool, error) {
			<-ctx.Done()
			return row{}, false, ctx.Err()
		})
		if took := time.Since(start); took != 10*time.Second {
			t.Errorf("the read ran %v, want its 10s deadline", took)
		}
		if answer != httpwire.CheckError || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a read past its deadline = %q, %v; want error with the deadline", answer, err)
		}
	})
	inBubble(t, "person_through_cooldown", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(secret("key-a"))
		cool(t, b)
		_, answer, err := callgate.ReadSource(t.Context(), 10*time.Second, b, func(context.Context) (row, bool, error) {
			return row{Title: "Show"}, true, nil
		})
		if err != nil || answer != httpwire.CheckUpdated {
			t.Errorf("ReadSource during a cooldown = %q, %v; want it read as a Person call", answer, err)
		}
	})
	inBubble(t, "gate_refusal", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(secret("key-a"))
		_ = b.Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{RetryAfter: time.Minute})))
		called := false
		_, answer, err := callgate.ReadSource(t.Context(), 10*time.Second, b, func(context.Context) (row, bool, error) {
			called = true
			return row{}, true, nil
		})
		if called || answer != httpwire.CheckError {
			t.Errorf("ReadSource during a hold: read %v, answer %q", called, answer)
		}
		refusal(t, err, "upstream_held")
	})
	inBubble(t, "no_deadline", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(secret("key-a"))
		called := false
		_, answer, err := callgate.ReadSource(t.Context(), 0, b, func(context.Context) (row, bool, error) {
			called = true
			return row{}, true, nil
		})
		if called || answer != "" || err == nil {
			t.Errorf("ReadSource with no deadline: read %v, %q, %v; want no read, no answer and an error", called, answer, err)
		}
	})
	inBubble(t, "caller_left", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(secret("key-a"))
		ctx, cancel := context.WithCancel(t.Context())
		_, answer, err := callgate.ReadSource(ctx, 10*time.Second, b, func(context.Context) (row, bool, error) {
			cancel()
			return row{}, false, transient(httpclient.CauseReset)
		})
		if answer != "" || !errors.Is(err, context.Canceled) {
			t.Errorf("ReadSource whose caller left = %q, %v; want no answer and the context's error", answer, err)
		}
	})
}
