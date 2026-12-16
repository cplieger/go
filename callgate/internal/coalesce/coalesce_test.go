package coalesce

import (
	"context"
	"errors"
	"log/slog"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// orphans records the panics a group hands its orphan hook.
type orphans struct {
	keys   []string
	panics []*PanicError
	mu     sync.Mutex
}

func (o *orphans) hook(_ context.Context, key string, p *PanicError) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.keys = append(o.keys, key)
	o.panics = append(o.panics, p)
}

func (o *orphans) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.panics)
}

func newGroup(o *orphans) *Group[string, int] {
	if o == nil {
		o = &orphans{}
	}
	return New[string, int](o.hook, nil)
}

// result is what one Do caller saw; panicked is the *PanicError it re-raised.
type result struct {
	panicked *PanicError
	err      error
	value    int
}

func doRecovering(ctx context.Context, g *Group[string, int], key string, fn func(context.Context) (int, error)) (r result) {
	defer func() {
		if p := recover(); p != nil {
			pe, ok := p.(*PanicError)
			if !ok {
				panic(p)
			}
			r.panicked = pe
		}
	}()
	r.value, r.err = g.Do(ctx, key, fn)
	return r
}

func TestDoSharesOneRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGroup(nil)
		var runs atomic.Int32
		release := make(chan struct{})
		fn := func(context.Context) (int, error) {
			runs.Add(1)
			<-release
			return 7, nil
		}
		got := make([]result, 8)
		var wg sync.WaitGroup
		for i := range got {
			wg.Go(func() { got[i] = doRecovering(t.Context(), g, "k", fn) })
		}
		synctest.Wait()
		close(release)
		wg.Wait()
		if n := runs.Load(); n != 1 {
			t.Errorf("eight callers ran fn %d times, want 1", n)
		}
		for i, r := range got {
			if r.value != 7 || r.err != nil || r.panicked != nil {
				t.Errorf("caller %d = %+v; want the shared 7", i, r)
			}
		}
	})
}

func TestDoKeysApart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGroup(nil)
		release := make(chan struct{})
		var runs atomic.Int32
		fn := func(v int) func(context.Context) (int, error) {
			return func(context.Context) (int, error) {
				runs.Add(1)
				<-release
				return v, nil
			}
		}
		var a, b result
		var wg sync.WaitGroup
		wg.Go(func() { a = doRecovering(t.Context(), g, "a", fn(1)) })
		wg.Go(func() { b = doRecovering(t.Context(), g, "b", fn(2)) })
		synctest.Wait()
		close(release)
		wg.Wait()
		if n := runs.Load(); n != 2 || a.value != 1 || b.value != 2 {
			t.Errorf("two keys: %d runs, a=%+v b=%+v; want 2 runs answering 1 and 2", n, a, b)
		}
	})
}

// TestDoRunsOnFirstCallersValues: fn sees the first caller's values but
// neither its deadline nor its cancel.
func TestDoRunsOnFirstCallersValues(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGroup(nil)
		type key struct{}
		var value any
		var hadDeadline bool
		release := make(chan struct{})
		var fnErr error
		fn := func(ctx context.Context) (int, error) {
			value = ctx.Value(key{})
			_, hadDeadline = ctx.Deadline()
			<-release
			fnErr = ctx.Err()
			return 1, nil
		}
		first, cancel := context.WithTimeout(context.WithValue(t.Context(), key{}, "first"), time.Hour)
		defer cancel()
		var wg sync.WaitGroup
		var stayed result
		wg.Go(func() { _ = doRecovering(first, g, "k", fn) })
		synctest.Wait()
		wg.Go(func() {
			stayed = doRecovering(context.WithValue(t.Context(), key{}, "second"), g, "k", fn)
		})
		synctest.Wait()
		cancel()
		synctest.Wait()
		close(release)
		wg.Wait()
		if value != "first" || hadDeadline {
			t.Errorf("fn saw value %v and a deadline %v; want the first caller's value and no deadline", value, hadDeadline)
		}
		if fnErr != nil || stayed.value != 1 {
			t.Errorf("after the first caller left, fn's ctx err %v and the staying caller %+v; want nil and 1", fnErr, stayed)
		}
	})
}

func TestDoLeavingCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGroup(nil)
		release := make(chan struct{})
		var ended atomic.Bool
		fn := func(ctx context.Context) (int, error) {
			select {
			case <-release:
				return 5, nil
			case <-ctx.Done():
				ended.Store(true)
				return 0, ctx.Err()
			}
		}
		leaving, leave := context.WithCancel(t.Context())
		var left, stayed result
		var wg sync.WaitGroup
		wg.Go(func() { left = doRecovering(leaving, g, "k", fn) })
		synctest.Wait()
		wg.Go(func() { stayed = doRecovering(t.Context(), g, "k", fn) })
		synctest.Wait()
		leave()
		synctest.Wait()
		if !errors.Is(left.err, context.Canceled) || left.panicked != nil {
			t.Errorf("the leaving caller = %+v; want its context's error", left)
		}
		if ended.Load() {
			t.Error("a leaving caller ended the run another caller still waits on")
		}
		close(release)
		wg.Wait()
		if stayed.value != 5 || stayed.err != nil {
			t.Errorf("the staying caller = %+v; want the run's 5", stayed)
		}
	})
}

// TestDoLastLeaveCancels: the run's context ends when its last caller
// leaves, and a call after that starts a run of its own rather than joining
// the ending one.
func TestDoLastLeaveCancels(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGroup(nil)
		release := make(chan struct{})
		var sawEnd atomic.Bool
		ctx, leave := context.WithCancel(t.Context())
		var left result
		var wg sync.WaitGroup
		wg.Go(func() {
			left = doRecovering(ctx, g, "k", func(ctx context.Context) (int, error) {
				<-ctx.Done()
				sawEnd.Store(true)
				<-release
				return 0, ctx.Err()
			})
		})
		synctest.Wait()
		leave()
		synctest.Wait()
		if !errors.Is(left.err, context.Canceled) || !sawEnd.Load() {
			t.Errorf("caller %+v, run saw its end %v; want context.Canceled, true", left, sawEnd.Load())
		}
		later := doRecovering(t.Context(), g, "k", func(context.Context) (int, error) { return 2, nil })
		close(release)
		wg.Wait()
		if later.value != 2 || later.err != nil {
			t.Errorf("a call after the last caller left = %+v; want its own run's 2", later)
		}
	})
}

// TestDoKeepsNothing: a later call after a run ended starts afresh, whether
// the run answered a value or an error.
func TestDoKeepsNothing(t *testing.T) {
	boom := errors.New("boom")
	answers := []struct {
		name string
		err  error
	}{{name: "value"}, {name: "error", err: boom}}
	for _, a := range answers {
		t.Run(a.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := newGroup(nil)
				var runs atomic.Int32
				fn := func(context.Context) (int, error) { return int(runs.Add(1)), a.err }
				first := doRecovering(t.Context(), g, "k", fn)
				second := doRecovering(t.Context(), g, "k", fn)
				if !errors.Is(first.err, a.err) || !errors.Is(second.err, a.err) {
					t.Errorf("errors %v, %v; want %v from each run", first.err, second.err, a.err)
				}
				if first.value != 1 || second.value != 2 {
					t.Errorf("values %d, %d; want each call its own run, 1 then 2", first.value, second.value)
				}
			})
		})
	}
}

// published records what a group hands its publish hook.
type published struct {
	got []string
	mu  sync.Mutex
}

func (p *published) hook(key string, v int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.got = append(p.got, key+"="+strconv.Itoa(v))
}

func (p *published) list() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.got)
}

// TestDoPublishesListedRuns: only a run that returned a nil error while it
// was still its key's listed run is published, and before its caller is
// answered.
func TestDoPublishesListedRuns(t *testing.T) {
	boom := errors.New("boom")
	t.Run("value", func(t *testing.T) {
		pub := &published{}
		g := New[string, int]((&orphans{}).hook, pub.hook)
		_, _ = g.Do(t.Context(), "k", func(context.Context) (int, error) { return 1, nil })
		if seen := pub.list(); !slices.Equal(seen, []string{"k=1"}) {
			t.Errorf("published %v when Do returned; want [k=1]", seen)
		}
	})
	t.Run("error_or_panic", func(t *testing.T) {
		pub := &published{}
		g := New[string, int]((&orphans{}).hook, pub.hook)
		_, _ = g.Do(t.Context(), "k", func(context.Context) (int, error) { return 1, boom })
		_ = doRecovering(t.Context(), g, "k", func(context.Context) (int, error) { panic("p") })
		if got := pub.list(); len(got) != 0 {
			t.Errorf("published %v; want nothing for an error or a panic", got)
		}
	})
	t.Run("left_then_replaced", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			pub := &published{}
			g := New[string, int]((&orphans{}).hook, pub.hook)
			releaseA, releaseB := make(chan struct{}), make(chan struct{})
			left, leave := context.WithCancel(t.Context())
			var wg sync.WaitGroup
			wg.Go(func() {
				_ = doRecovering(left, g, "k", func(context.Context) (int, error) { <-releaseA; return 1, nil })
			})
			synctest.Wait()
			leave()
			synctest.Wait()
			wg.Go(func() {
				_ = doRecovering(t.Context(), g, "k", func(context.Context) (int, error) { <-releaseB; return 2, nil })
			})
			synctest.Wait()
			close(releaseB)
			synctest.Wait()
			close(releaseA)
			wg.Wait()
			if got := pub.list(); !slices.Equal(got, []string{"k=2"}) {
				t.Errorf("published %v; want only the listed run's [k=2]", got)
			}
		})
	})
}

func TestDoErrorReachesEveryWaiter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGroup(nil)
		boom := errors.New("boom")
		release := make(chan struct{})
		fn := func(context.Context) (int, error) { <-release; return 0, boom }
		got := make([]result, 3)
		var wg sync.WaitGroup
		for i := range got {
			wg.Go(func() { got[i] = doRecovering(t.Context(), g, "k", fn) })
		}
		synctest.Wait()
		close(release)
		wg.Wait()
		for i, r := range got {
			if !errors.Is(r.err, boom) {
				t.Errorf("caller %d = %+v; want the run's error", i, r)
			}
		}
	})
}

// TestDoPanic: a panic in fn re-panics in every caller still waiting, with
// fn's value and the run's stack, a caller that left first gets its
// context's error, and a panic no caller saw goes to the orphan hook.
func TestDoPanic(t *testing.T) {
	cases := []struct {
		name    string
		leave   int // callers that leave before the panic, of two
		orphans int
	}{
		{name: "every_caller_waiting"},
		{name: "one_caller_left", leave: 1},
		{name: "every_caller_left", leave: 2, orphans: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				o := &orphans{}
				g := newGroup(o)
				release := make(chan struct{})
				var runs atomic.Int32
				fn := func(context.Context) (int, error) {
					runs.Add(1)
					<-release
					panic("fetch failed")
				}
				ctxs := make([]context.Context, 2)
				cancels := make([]context.CancelFunc, 2)
				for i := range ctxs {
					ctxs[i], cancels[i] = context.WithCancel(t.Context())
					defer cancels[i]()
				}
				got := make([]result, 2)
				var wg sync.WaitGroup
				for i := range got {
					wg.Go(func() { got[i] = doRecovering(ctxs[i], g, "k", fn) })
					synctest.Wait()
				}
				for i := range tc.leave {
					cancels[i]()
				}
				synctest.Wait()
				close(release)
				wg.Wait()
				synctest.Wait()
				for i, r := range got {
					if i < tc.leave {
						if !errors.Is(r.err, context.Canceled) || r.panicked != nil {
							t.Errorf("leaving caller %d = %+v; want its context's error", i, r)
						}
						continue
					}
					if r.panicked == nil || r.panicked.Value != "fetch failed" || !strings.Contains(r.panicked.Stack(), "TestDoPanic") {
						t.Errorf("waiting caller %d = %+v; want a re-panic with fn's value and stack", i, r)
					}
				}
				if n := o.count(); n != tc.orphans {
					t.Errorf("orphan hook called %d times, want %d", n, tc.orphans)
				} else if n > 0 && (o.keys[0] != "k" || o.panics[0].Value != "fetch failed" || !strings.Contains(o.panics[0].Stack(), "TestDoPanic")) {
					t.Errorf("orphan hook got key %q, panic %v; want k and fn's panic with its stack", o.keys[0], o.panics[0].Value)
				}
				if n := runs.Load(); n != 1 {
					t.Errorf("fn ran %d times, want 1", n)
				}
				if later := doRecovering(t.Context(), g, "k", func(context.Context) (int, error) { return 3, nil }); later.value != 3 {
					t.Errorf("a call after the panic = %+v; want a fresh run", later)
				}
			})
		})
	}
}

func TestPanicErrorText(t *testing.T) {
	p := &PanicError{Value: "fetch failed", Attrs: []slog.Attr{slog.String("panic_type", "string"), slog.String("stack", "main.f\n\tf.go:7\n")}}
	if s := p.Error(); s != "fetch failed\n\nmain.f\n\tf.go:7\n" {
		t.Errorf("Error() = %q; want the panic value and the stack", s)
	}
}

func TestDoGoexit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGroup(nil)
		release := make(chan struct{})
		fn := func(context.Context) (int, error) { <-release; runtime.Goexit(); return 0, nil }
		got := make([]result, 2)
		var wg sync.WaitGroup
		for i := range got {
			wg.Go(func() { got[i] = doRecovering(t.Context(), g, "k", fn) })
		}
		synctest.Wait()
		close(release)
		wg.Wait()
		for i, r := range got {
			if !errors.Is(r.err, ErrExited) {
				t.Errorf("caller %d = %+v; want ErrExited", i, r)
			}
		}
	})
}

// TestDoTakesEndedRun: a caller whose ctx ends as the run finishes takes
// the run's result, since the finish counted it as still waiting. Both
// select arms are ready, so the rounds cover the ctx arm.
func TestDoTakesEndedRun(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for range 64 {
		g := newGroup(nil)
		r := &run[int]{done: make(chan struct{}), cancel: func() {}, value: 3}
		close(r.done)
		g.runs = map[string]*run[int]{"k": r}
		got, err := g.Do(ctx, "k", func(context.Context) (int, error) { return 0, nil })
		if err != nil || got != 3 {
			t.Fatalf("Do on an ended run = %d, %v; want 3, nil", got, err)
		}
	}
}

// TestCloseJoinsRuns: Close ends every run, the one a caller still waits
// on and the one every caller left, and returns only once both goroutines
// have returned; a Do after Close runs nothing.
func TestCloseJoinsRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGroup(nil)
		var exited atomic.Int32
		windDown := func(d time.Duration) func(context.Context) (int, error) {
			return func(ctx context.Context) (int, error) {
				<-ctx.Done()
				time.Sleep(d)
				exited.Add(1)
				return 0, ctx.Err()
			}
		}
		var waited result
		var wg sync.WaitGroup
		wg.Go(func() { waited = doRecovering(t.Context(), g, "held", windDown(time.Second)) })
		left, leave := context.WithCancel(t.Context())
		wg.Go(func() { _ = doRecovering(left, g, "left", windDown(2*time.Second)) })
		synctest.Wait()
		leave()
		synctest.Wait()
		start := time.Now()
		if err := g.Close(t.Context()); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if n, took := exited.Load(), time.Since(start); n != 2 || took != 2*time.Second {
			t.Errorf("Close returned after %v with %d runs returned; want both, after the slower one's 2s", took, n)
		}
		wg.Wait()
		if !errors.Is(waited.err, context.Canceled) {
			t.Errorf("the waiting caller = %+v; want its ended run's context.Canceled", waited)
		}
		called := false
		if after := doRecovering(t.Context(), g, "after", func(context.Context) (int, error) { called = true; return 1, nil }); !errors.Is(after.err, ErrClosed) || called {
			t.Errorf("Do after Close = %+v, ran fn %v; want ErrClosed and no run", after, called)
		}
		if err := g.Close(t.Context()); err != nil {
			t.Errorf("a second Close: %v", err)
		}
	})
}

func TestCloseWithNothingRunning(t *testing.T) {
	g := newGroup(nil)
	if err := g.Close(t.Context()); err != nil {
		t.Errorf("Close of an idle group: %v", err)
	}
}

// TestCloseBoundedByContext: a run that ignores its end keeps Close
// waiting only until Close's own context ends.
func TestCloseBoundedByContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGroup(nil)
		var wg sync.WaitGroup
		wg.Go(func() {
			_ = doRecovering(t.Context(), g, "k", func(context.Context) (int, error) { time.Sleep(time.Minute); return 0, nil })
		})
		synctest.Wait()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		start := time.Now()
		if err := g.Close(ctx); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != time.Second {
			t.Errorf("Close: %v after %v, want its context's DeadlineExceeded after 1s", err, time.Since(start))
		}
		wg.Wait()
	})
}

// TestCloseWaitsForOrphanHook: a Close that returned saw the orphan hook
// of a run every caller left end, so the owner's logger outlives no line.
func TestCloseWaitsForOrphanHook(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var hooked atomic.Bool
		g := New[string, int](func(context.Context, string, *PanicError) {
			time.Sleep(time.Second)
			hooked.Store(true)
		}, nil)
		ctx, leave := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		wg.Go(func() {
			_ = doRecovering(ctx, g, "k", func(ctx context.Context) (int, error) { <-ctx.Done(); panic("late") })
		})
		synctest.Wait()
		leave()
		wg.Wait()
		if err := g.Close(t.Context()); err != nil || !hooked.Load() {
			t.Errorf("Close = %v with the hook done %v; want nil once the hook ended", err, hooked.Load())
		}
	})
}

// TestForget: a forgotten run answers its callers and publishes nothing, the
// next Do of its key starts afresh, drop runs once, and a run match leaves
// out stays listed.
func TestForget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pub := &published{}
		g := New[string, int]((&orphans{}).hook, pub.hook)
		releaseK, releaseJ := make(chan struct{}), make(chan struct{})
		var forgotten, j1, j2 result
		var wg sync.WaitGroup
		wg.Go(func() {
			forgotten = doRecovering(t.Context(), g, "k", func(context.Context) (int, error) { <-releaseK; return 1, nil })
		})
		wg.Go(func() {
			j1 = doRecovering(t.Context(), g, "j", func(context.Context) (int, error) { <-releaseJ; return 5, nil })
		})
		synctest.Wait()
		var drops int
		g.Forget(func(key string) bool { return key == "k" }, func() { drops++ })
		if drops != 1 {
			t.Errorf("drop ran %d times, want 1", drops)
		}
		if fresh := doRecovering(t.Context(), g, "k", func(context.Context) (int, error) { return 2, nil }); fresh.value != 2 {
			t.Errorf("Do of the forgotten key = %+v; want a run of its own, 2", fresh)
		}
		joined := false
		wg.Go(func() {
			j2 = doRecovering(t.Context(), g, "j", func(context.Context) (int, error) { joined = true; return 6, nil })
		})
		synctest.Wait()
		close(releaseK)
		close(releaseJ)
		wg.Wait()
		if forgotten.value != 1 || forgotten.err != nil {
			t.Errorf("the forgotten run's caller = %+v; want its run's 1", forgotten)
		}
		if j1.value != 5 || j2.value != 5 || joined {
			t.Errorf("j callers %+v, %+v, second ran fn %v; want both on the listed run's 5", j1, j2, joined)
		}
		if got := pub.list(); !slices.Equal(got, []string{"k=2", "j=5"}) {
			t.Errorf("published %v; want [k=2 j=5], nothing of the forgotten run", got)
		}
		g.Forget(func(string) bool { return true }, nil)
	})
}

// TestCloseEndsForgottenRun: Close ends a run Forget unlisted and waits for
// it, as it does a listed one.
func TestCloseEndsForgottenRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGroup(nil)
		var waited result
		var wg sync.WaitGroup
		wg.Go(func() {
			waited = doRecovering(t.Context(), g, "k", func(ctx context.Context) (int, error) { <-ctx.Done(); return 0, ctx.Err() })
		})
		synctest.Wait()
		g.Forget(func(string) bool { return true }, nil)
		if err := g.Close(t.Context()); err != nil {
			t.Fatalf("Close: %v", err)
		}
		wg.Wait()
		if !errors.Is(waited.err, context.Canceled) {
			t.Errorf("the forgotten run's caller = %+v; want context.Canceled from Close", waited)
		}
	})
}
