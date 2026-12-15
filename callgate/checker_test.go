package callgate_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/httpclient/v2"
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

func TestCheckerErrorReachesEveryWaiter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fail := errors.New("source unreachable")
		var runs atomic.Int32
		release := make(chan struct{})
		c := callgate.NewChecker(func(ctx context.Context, key int) (string, error) {
			if runs.Add(1) > 1 {
				return "fresh", nil
			}
			<-release
			return "", fail
		})
		errs := make([]error, 3)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() { _, errs[i] = c.Check(t.Context(), 7) })
		}
		synctest.Wait()
		close(release)
		wg.Wait()
		for i, err := range errs {
			if !errors.Is(err, fail) {
				t.Errorf("caller %d got %v, want the check's error", i, err)
			}
		}
		if v, err := c.Check(t.Context(), 7); err != nil || v != "fresh" {
			t.Errorf("a call after a failed check = %q, %v; want a fresh check, the error kept nowhere", v, err)
		}
	})
}

func TestCheckerAfterEndStartsAfresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var runs atomic.Int32
		c := callgate.NewChecker(func(ctx context.Context, key int) (int32, error) { return runs.Add(1), nil })
		for want := range int32(2) {
			if v, err := c.Check(t.Context(), 7); err != nil || v != want+1 {
				t.Errorf("call %d = %d, %v; want check %d", want+1, v, err, want+1)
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

// checkRecovering answers what one Check caller saw, the text of a
// re-raised panic included.
func checkRecovering(ctx context.Context, c *callgate.Checker[string, string]) (panicked string, err error) {
	defer func() {
		if r := recover(); r != nil {
			panicked = fmt.Sprint(r)
		}
	}()
	_, err = c.Check(ctx, "entry-1")
	return "", err
}

func TestCheckerPanicReachesEveryWaiter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var runs atomic.Int32
		release := make(chan struct{})
		c := callgate.NewChecker(func(ctx context.Context, key string) (string, error) {
			if runs.Add(1) > 1 {
				return "fresh", nil
			}
			<-release
			panic("source parse failed")
		})
		panics := make([]string, 2)
		var wg sync.WaitGroup
		for i := range panics {
			wg.Go(func() { panics[i], _ = checkRecovering(t.Context(), c) })
		}
		synctest.Wait()
		close(release)
		wg.Wait()
		for i, p := range panics {
			if !strings.Contains(p, "source parse failed") || !strings.Contains(p, "TestCheckerPanicReachesEveryWaiter") {
				t.Errorf("caller %d re-panicked with %q; want the check's panic value and stack", i, p)
			}
		}
		if v, err := c.Check(t.Context(), "entry-1"); err != nil || v != "fresh" {
			t.Errorf("a call after a panicking check = %q, %v; want a fresh check", v, err)
		}
	})
}

// TestCheckerUnseenPanicLogged: a check that panics after every caller left
// is logged on the checker's logger, and the process lives on.
func TestCheckerUnseenPanicLogged(t *testing.T) {
	var logs bytes.Buffer
	var mu sync.Mutex
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		l := slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
			mu.Lock()
			defer mu.Unlock()
			return logs.Write(p)
		}), nil))
		c := callgate.NewChecker(func(ctx context.Context, key string) (string, error) {
			<-release
			panic("source parse failed")
		}, callgate.WithCheckerLogger(l))
		ctx, leave := context.WithCancel(t.Context())
		var err error
		var wg sync.WaitGroup
		wg.Go(func() { _, err = checkRecovering(ctx, c) })
		synctest.Wait()
		leave()
		wg.Wait()
		close(release)
		synctest.Wait()
		if !errors.Is(err, context.Canceled) {
			t.Errorf("the leaving caller got %v, want its context's error", err)
		}
	})
	mu.Lock()
	defer mu.Unlock()
	got := logs.String()
	for _, want := range []string{"level=ERROR", "after every caller left", "key=entry-1", "panic_type=string", "TestCheckerUnseenPanicLogged"} {
		if !strings.Contains(got, want) {
			t.Errorf("log %q lacks %q", got, want)
		}
	}
	if strings.Contains(got, "source parse failed") {
		t.Errorf("log %q holds the panic's value", got)
	}
}

// TestCheckerUnseenPanicStackNamesFramesByBaseName: the logged stack names
// each frame's function and its file's base name and line, never a build
// path, and holds none of the argument words debug.Stack prints, which can
// hold a pointer, a length or a value's leading bytes. A hex word is their
// signature.
func TestCheckerUnseenPanicStackNamesFramesByBaseName(t *testing.T) {
	_, self, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller found no caller")
	}
	var logs bytes.Buffer
	var mu sync.Mutex
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		l := slog.New(slog.NewJSONHandler(writerFunc(func(p []byte) (int, error) {
			mu.Lock()
			defer mu.Unlock()
			return logs.Write(p)
		}), nil))
		c := callgate.NewChecker(func(ctx context.Context, key string) (string, error) {
			<-release
			panic("source parse failed")
		}, callgate.WithCheckerLogger(l))
		ctx, leave := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		wg.Go(func() { _, _ = checkRecovering(ctx, c) })
		synctest.Wait()
		leave()
		wg.Wait()
		close(release)
		synctest.Wait()
	})
	mu.Lock()
	defer mu.Unlock()
	var line struct {
		Stack string `json:"stack"`
	}
	if err := json.Unmarshal(logs.Bytes(), &line); err != nil || line.Stack == "" {
		t.Fatalf("log %q: stack %q, %v; want one JSON line with a stack", logs.String(), line.Stack, err)
	}
	stack := line.Stack
	for _, want := range []string{
		"TestCheckerUnseenPanicStackNamesFramesByBaseName.func1.2\n\tchecker_test.go:",
		"\n\tcoalesce.go:",
	} {
		if !strings.Contains(stack, want) {
			t.Errorf("stack lacks %q:\n%s", want, stack)
		}
	}
	for l := range strings.Lines(stack) {
		file, isFile := strings.CutPrefix(strings.TrimSuffix(l, "\n"), "\t")
		if i := strings.LastIndexByte(file, ':'); isFile && i >= 0 {
			file = file[:i]
		}
		if isFile && file != filepath.Base(file) {
			t.Errorf("stack frame file %q is not a base name:\n%s", file, stack)
		}
	}
	if strings.Contains(stack, filepath.Dir(self)) {
		t.Errorf("stack holds the module's checkout path %s:\n%s", filepath.Dir(self), stack)
	}
	if strings.Contains(stack, "0x") {
		t.Errorf("stack carries argument words:\n%s", stack)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestReadSource(t *testing.T) {
	type row struct{ Title string }
	inBubble(t, "found", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		got, found, err := callgate.ReadSource(t.Context(), 10*time.Second, b, func(context.Context) (row, bool, error) {
			return row{Title: "Show"}, true, nil
		})
		if err != nil || !found || got.Title != "Show" {
			t.Errorf("ReadSource of a found item = %+v, %v, %v; want the row found", got, found, err)
		}
	})
	inBubble(t, "gone", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		got, found, err := callgate.ReadSource(t.Context(), 10*time.Second, b, func(context.Context) (row, bool, error) {
			return row{Title: "stale"}, false, nil
		})
		if err != nil || found || got != (row{}) {
			t.Errorf("ReadSource of a missing item = %+v, %v, %v; want not found and no row", got, found, err)
		}
	})
	inBubble(t, "error", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		fail := okErr(500)
		got, found, err := callgate.ReadSource(t.Context(), 10*time.Second, b, func(context.Context) (row, bool, error) {
			return row{Title: "partial"}, true, fail
		})
		if found || got != (row{}) || !errors.Is(err, fail) {
			t.Errorf("ReadSource of a failing read = %+v, %v, %v; want no row and the read's error", got, found, err)
		}
	})
	inBubble(t, "deadline", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		start := time.Now()
		_, found, err := callgate.ReadSource(t.Context(), 10*time.Second, b, func(ctx context.Context) (row, bool, error) {
			<-ctx.Done()
			return row{}, false, ctx.Err()
		})
		if took := time.Since(start); took != 10*time.Second {
			t.Errorf("the read ran %v, want its 10s deadline", took)
		}
		if found || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a read past its deadline = %v, %v; want the deadline's error", found, err)
		}
	})
	inBubble(t, "late_error", func(t *testing.T) {
		g := newGate(t, newStore())
		b := g.Bind(t.Context(), secret("key-a"))
		late := attributedRefused()
		_, found, err := callgate.ReadSource(t.Context(), 10*time.Second, b, func(ctx context.Context) (row, bool, error) {
			<-ctx.Done()
			return row{}, false, late
		})
		if found || !errors.Is(err, late) {
			t.Errorf("a read answering past its deadline = %v, %v; want its own error", found, err)
		}
		if s := g.State(); s.Code != callgate.StateCredentialDisabled {
			t.Errorf("State = %+v; a refusal after the deadline was not learned as a refusal", s)
		}
	})
	inBubble(t, "person_through_cooldown", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		cool(t, b)
		_, found, err := callgate.ReadSource(t.Context(), 10*time.Second, b, func(context.Context) (row, bool, error) {
			return row{Title: "Show"}, true, nil
		})
		if err != nil || !found {
			t.Errorf("ReadSource during a cooldown = %v, %v; want it read as a Person call", found, err)
		}
	})
	inBubble(t, "gate_refusal", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		_ = b.Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{RetryAfter: time.Minute})))
		called := false
		_, found, err := callgate.ReadSource(t.Context(), 10*time.Second, b, func(context.Context) (row, bool, error) {
			called = true
			return row{}, true, nil
		})
		if called || found {
			t.Errorf("ReadSource during a hold: read %v, found %v", called, found)
		}
		refusal(t, err, callgate.CodeHeld)
	})
	inBubble(t, "no_deadline", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		called := false
		_, found, err := callgate.ReadSource(t.Context(), 0, b, func(context.Context) (row, bool, error) {
			called = true
			return row{}, true, nil
		})
		if called || found || err == nil {
			t.Errorf("ReadSource with no deadline: read %v, %v, %v; want no read and an error", called, found, err)
		}
	})
	inBubble(t, "caller_left", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		ctx, cancel := context.WithCancel(t.Context())
		_, found, err := callgate.ReadSource(ctx, 10*time.Second, b, func(context.Context) (row, bool, error) {
			cancel()
			return row{}, true, transient(httpclient.CauseReset)
		})
		if found || !errors.Is(err, context.Canceled) {
			t.Errorf("ReadSource whose caller left = %v, %v; want the context's error", found, err)
		}
	})
}
