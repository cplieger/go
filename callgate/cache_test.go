package callgate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

	"github.com/cplieger/go/callgate/internal/coalesce"
)

// fetch is GetOrFetch of v for key, reporting whether fn ran.
func fetch(t *testing.T, c *Cache[[]int], key string, v []int) (got []int, called bool) {
	t.Helper()
	got, err := c.GetOrFetch(t.Context(), key, func(context.Context) ([]int, error) { called = true; return v, nil })
	if err != nil {
		t.Fatal(err)
	}
	return got, called
}

func TestCacheTTLsDefault(t *testing.T) {
	cases := []struct {
		name  string
		value []int
		ttl   time.Duration
	}{
		{name: "hit", value: []int{7}, ttl: 6 * time.Hour},
		{name: "empty", value: nil, ttl: 15 * time.Minute},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := NewCache(NonEmpty[int])
				fetch(t, c, "k", tc.value)
				time.Sleep(tc.ttl - time.Second)
				if _, called := fetch(t, c, "k", tc.value); called {
					t.Errorf("fetched again before %v", tc.ttl)
				}
				time.Sleep(time.Second)
				if _, called := fetch(t, c, "k", tc.value); !called {
					t.Errorf("still kept at %v", tc.ttl)
				}
			})
		})
	}
}

func TestCacheBound(t *testing.T) {
	t.Run("expired_first", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := NewCache(NonEmpty[int])
			for i := range defaultMaxEntries {
				v := []int{i}
				if i%2 == 0 {
					v = nil
				}
				fetch(t, c, strconv.Itoa(i), v)
			}
			time.Sleep(defaultEmptyTTL)
			fetch(t, c, "new", []int{1})
			if got, want := len(c.entries), defaultMaxEntries/2+1; got != want {
				t.Errorf("entries = %d, want %d (the expired half dropped, no hit)", got, want)
			}
			if _, called := fetch(t, c, "1", []int{1}); called {
				t.Error("a live hit went with the expired entries")
			}
		})
	})
	t.Run("least_recently_used", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := NewCache(NonEmpty[int])
			for i := range defaultMaxEntries {
				fetch(t, c, strconv.Itoa(i), []int{i})
			}
			fetch(t, c, "0", nil)
			fetch(t, c, "new", []int{1})
			if got := len(c.entries); got != defaultMaxEntries {
				t.Errorf("entries = %d, want %d", got, defaultMaxEntries)
			}
			if _, called := fetch(t, c, "0", []int{0}); called {
				t.Error("the just-used oldest key was dropped")
			}
			if _, called := fetch(t, c, "1", []int{1}); !called {
				t.Error("the least recently used key was kept")
			}
			if got := len(c.entries); got > defaultMaxEntries {
				t.Errorf("entries = %d, over %d", got, defaultMaxEntries)
			}
		})
	})
	t.Run("hit_is_newest", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := NewCache(NonEmpty[int], WithMaxEntries(2))
			fetch(t, c, "a", []int{1})
			fetch(t, c, "b", []int{2})
			fetch(t, c, "a", nil)
			fetch(t, c, "c", []int{3})
			if _, called := fetch(t, c, "a", []int{1}); called {
				t.Error("the key hit after b was dropped before b")
			}
			if _, called := fetch(t, c, "b", []int{2}); !called {
				t.Error("b, used before a's hit, was kept")
			}
		})
	})
}

// TestGetOrFetchNilInterface: an interface-typed cache answers a nil value
// as the zero value, kept as an empty answer.
func TestGetOrFetchNilInterface(t *testing.T) {
	c := NewCache(func(v error) bool { return v != nil })
	for range 2 {
		got, err := c.GetOrFetch(t.Context(), "k", func(context.Context) (error, error) { return nil, nil })
		if got != nil || err != nil {
			t.Errorf("GetOrFetch = %v, %v; want nil, nil", got, err)
		}
	}
}

func TestGetOrFetchCoalesces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := NewCache(NonEmpty[int])
		var calls atomic.Int32
		release := make(chan struct{})
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				_, _ = c.GetOrFetch(t.Context(), "k", func(context.Context) ([]int, error) {
					calls.Add(1)
					<-release
					return []int{1}, nil
				})
			})
		}
		synctest.Wait()
		close(release)
		wg.Wait()
		if n := calls.Load(); n != 1 {
			t.Errorf("fn ran %d times, want 1", n)
		}
	})
}

// outcome is what one GetOrFetch caller observed; panicked and stack come
// from the panic it re-raised.
type outcome struct {
	panicked any
	err      error
	got      []int
	stack    string
}

func callRecovering(ctx context.Context, c *Cache[[]int], fn func(context.Context) ([]int, error)) (o outcome) {
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		o.panicked = r
		if p, ok := r.(*coalesce.PanicError); ok {
			o.panicked, o.stack = p.Value, p.Stack()
		}
	}()
	o.got, o.err = c.GetOrFetch(ctx, "k", fn)
	return o
}

func (o outcome) String() string {
	return fmt.Sprintf("{panicked %v (stack %d bytes), err %v, got %v}", o.panicked, len(o.stack), o.err, o.got)
}

func (o outcome) matches(want outcome) bool {
	if want.panicked != nil {
		return o.panicked == want.panicked && strings.Contains(o.stack, "TestFlightLifecycle") && o.err == nil
	}
	return o.panicked == nil && errors.Is(o.err, want.err) && slices.Equal(o.got, want.got)
}

// lockedBuffer is a log sink the fetch goroutine writes while the test reads.
type lockedBuffer struct {
	buf bytes.Buffer
	mu  sync.Mutex
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestFlightLifecycle: two callers share one fetch, the first optionally
// leaving before it ends, or both leaving before an fn that ignores its
// context panics. Each caller sees the fetch's end its own way, a panic no
// caller saw is logged, and a later call fetches again unless a value was
// kept.
func TestFlightLifecycle(t *testing.T) {
	boom := errors.New("boom")
	const panicValue = "fetch failed"
	succeed := func(context.Context) ([]int, error) { return []int{1}, nil }
	panics := func(context.Context) ([]int, error) { panic(panicValue) }
	cases := []struct {
		name          string
		fn            func(context.Context) ([]int, error)
		first, second outcome
		cancelFirst   bool
		allLeave      bool
		kept          bool
	}{
		{name: "success", fn: succeed, first: outcome{got: []int{1}}, second: outcome{got: []int{1}}, kept: true},
		{
			name:  "error",
			fn:    func(context.Context) ([]int, error) { return nil, boom },
			first: outcome{err: boom}, second: outcome{err: boom},
		},
		{name: "panic", fn: panics, first: outcome{panicked: panicValue}, second: outcome{panicked: panicValue}},
		{
			name:  "goexit",
			fn:    func(context.Context) ([]int, error) { runtime.Goexit(); return nil, nil },
			first: outcome{err: coalesce.ErrExited}, second: outcome{err: coalesce.ErrExited},
		},
		{
			name: "cancel_while_another_waits", fn: succeed, cancelFirst: true,
			first: outcome{err: context.Canceled}, second: outcome{got: []int{1}}, kept: true,
		},
		{
			name: "cancel_before_a_panic", fn: panics, cancelFirst: true,
			first: outcome{err: context.Canceled}, second: outcome{panicked: panicValue},
		},
		{
			name: "every_caller_left_before_a_panic", fn: panics, allLeave: true,
			first: outcome{err: context.Canceled}, second: outcome{err: context.Canceled},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logs := &lockedBuffer{}
			synctest.Test(t, func(t *testing.T) {
				c := NewCache(NonEmpty[int], WithCacheLogger(slog.New(slog.NewJSONHandler(logs, nil))))
				release := make(chan struct{})
				var runs atomic.Int32
				fn := func(ctx context.Context) ([]int, error) {
					runs.Add(1)
					if tc.allLeave {
						<-release
						return tc.fn(ctx)
					}
					select {
					case <-release:
						return tc.fn(ctx)
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				firstCtx, cancel := context.WithCancel(t.Context())
				defer cancel()
				secondCtx, cancelSecond := context.WithCancel(t.Context())
				defer cancelSecond()
				var first, second outcome
				var wg sync.WaitGroup
				wg.Go(func() { first = callRecovering(firstCtx, c, fn) })
				synctest.Wait()
				wg.Go(func() { second = callRecovering(secondCtx, c, fn) })
				synctest.Wait()
				if tc.allLeave {
					cancel()
					cancelSecond()
					wg.Wait()
				}
				if tc.cancelFirst {
					cancel()
					synctest.Wait()
					if !first.matches(tc.first) {
						t.Errorf("first caller before the fetch ended = %v; want %v", first, tc.first)
					}
				}
				close(release)
				wg.Wait()
				synctest.Wait()
				logged := logs.String()
				if got := strings.Contains(logged, "callgate: a cache fetch panicked after every caller left"); got != tc.allLeave {
					t.Errorf("unseen-panic log line written = %v; want %v (log %q)", got, tc.allLeave, logged)
				}
				if tc.allLeave {
					var rec struct {
						PanicType string `json:"panic_type"`
						Stack     string `json:"stack"`
					}
					if err := json.Unmarshal([]byte(logged), &rec); err != nil {
						t.Fatalf("log %q is not one JSON record: %v", logged, err)
					}
					if rec.PanicType != "string" || !strings.Contains(rec.Stack, "TestFlightLifecycle") || strings.Contains(logged, "fetch failed") {
						t.Errorf("unseen-panic log = %q; want panic_type string and a stack naming the fetch, never the value", logged)
					}
				}
				if !first.matches(tc.first) {
					t.Errorf("first caller = %v; want %v", first, tc.first)
				}
				if !second.matches(tc.second) {
					t.Errorf("second caller = %v; want %v", second, tc.second)
				}
				if n := runs.Load(); n != 1 {
					t.Errorf("fn ran %d times, want 1", n)
				}
				if _, called := fetch(t, c, "k", []int{2}); called == tc.kept {
					t.Errorf("a later call fetched again = %v; want %v", called, !tc.kept)
				}
			})
		})
	}
}

// TestGetOrFetchLastCallerEndsFetch: the fetch's context ends once its only
// caller has left, and a call after that starts a fetch of its own rather
// than joining the ending one.
func TestGetOrFetchLastCallerEndsFetch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := NewCache(NonEmpty[int])
		release := make(chan struct{})
		var sawEnd atomic.Bool
		ctx, cancel := context.WithCancel(t.Context())
		var first error
		var wg sync.WaitGroup
		wg.Go(func() {
			_, first = c.GetOrFetch(ctx, "k", func(ctx context.Context) ([]int, error) {
				<-ctx.Done()
				sawEnd.Store(true)
				<-release
				return nil, ctx.Err()
			})
		})
		synctest.Wait()
		cancel()
		synctest.Wait()
		if !errors.Is(first, context.Canceled) || !sawEnd.Load() {
			t.Errorf("caller err = %v, fetch saw its end %v; want context.Canceled, true", first, sawEnd.Load())
		}
		got, called := fetch(t, c, "k", []int{2})
		close(release)
		wg.Wait()
		if !called || len(got) != 1 || got[0] != 2 {
			t.Errorf("call after the last caller left: %v, fetched %v; want its own [2]", got, called)
		}
	})
}

// TestOlderFetchNeverOverwritesNewer: fetch A's only caller leaves, fetch
// B starts and ends, and A, which ignores its context, ends after it; the
// cache keeps B's value.
func TestOlderFetchNeverOverwritesNewer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := NewCache(NonEmpty[int])
		releaseA, releaseB := make(chan struct{}), make(chan struct{})
		left, leave := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		wg.Go(func() {
			_, _ = c.GetOrFetch(left, "k", func(context.Context) ([]int, error) { <-releaseA; return []int{1}, nil })
		})
		synctest.Wait()
		leave()
		synctest.Wait()
		var b []int
		wg.Go(func() {
			b, _ = c.GetOrFetch(t.Context(), "k", func(context.Context) ([]int, error) { <-releaseB; return []int{2}, nil })
		})
		synctest.Wait()
		close(releaseB)
		synctest.Wait()
		close(releaseA)
		wg.Wait()
		synctest.Wait()
		if !slices.Equal(b, []int{2}) {
			t.Errorf("fetch B's caller got %v, want [2]", b)
		}
		if got, called := fetch(t, c, "k", []int{3}); called || !slices.Equal(got, []int{2}) {
			t.Errorf("after A ended last: %v, fetched %v; want B's kept [2]", got, called)
		}
	})
}

// TestLeftFetchKeepsNothing: a fetch every caller left keeps no value when
// it ends, so the next call fetches.
func TestLeftFetchKeepsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := NewCache(NonEmpty[int])
		release := make(chan struct{})
		left, leave := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		wg.Go(func() {
			_, _ = c.GetOrFetch(left, "k", func(context.Context) ([]int, error) { <-release; return []int{1}, nil })
		})
		synctest.Wait()
		leave()
		wg.Wait()
		close(release)
		synctest.Wait()
		if got, called := fetch(t, c, "k", []int{2}); !called || !slices.Equal(got, []int{2}) {
			t.Errorf("after a left fetch ended: %v, fetched %v; want a fetch of its own, [2]", got, called)
		}
	})
}

// TestCloseJoinsFetches: Close ends every fetch goroutine, the one its
// caller still waits on and the one every caller left, and returns only once
// both have returned; a call after Close, of a kept key too, answers an
// error and starts none.
func TestCloseJoinsFetches(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := NewCache(NonEmpty[int])
		fetch(t, c, "kept", []int{1})
		var exited atomic.Int32
		windDown := func(d time.Duration) func(context.Context) ([]int, error) {
			return func(ctx context.Context) ([]int, error) {
				<-ctx.Done()
				time.Sleep(d)
				exited.Add(1)
				return nil, ctx.Err()
			}
		}
		var waited error
		var wg sync.WaitGroup
		wg.Go(func() { _, waited = c.GetOrFetch(t.Context(), "held", windDown(time.Second)) })
		left, leave := context.WithCancel(t.Context())
		wg.Go(func() { _, _ = c.GetOrFetch(left, "left", windDown(2*time.Second)) })
		synctest.Wait()
		leave()
		synctest.Wait()
		start := time.Now()
		if err := c.Close(t.Context()); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if n, took := exited.Load(), time.Since(start); n != 2 || took != 2*time.Second {
			t.Errorf("Close returned after %v with %d fetches returned; want both, after the slower one's 2s", took, n)
		}
		wg.Wait()
		if !errors.Is(waited, context.Canceled) {
			t.Errorf("the waiting caller got %v, want its ended fetch's context.Canceled", waited)
		}
		called := false
		if _, err := c.GetOrFetch(t.Context(), "after", func(context.Context) ([]int, error) { called = true; return nil, nil }); !errors.Is(err, errCacheClosed) || called {
			t.Errorf("GetOrFetch after Close: %v, fetched %v; want errCacheClosed and no fetch", err, called)
		}
		if got, err := c.GetOrFetch(t.Context(), "kept", func(context.Context) ([]int, error) { return nil, nil }); !errors.Is(err, errCacheClosed) || got != nil {
			t.Errorf("GetOrFetch of a kept key after Close = %v, %v; want errCacheClosed and no value", got, err)
		}
		if err := c.Close(t.Context()); err != nil {
			t.Errorf("a second Close: %v", err)
		}
	})
}

// TestCloseBoundedByContext: a fetch that ignores its end keeps Close
// waiting only until Close's own context ends.
func TestCloseBoundedByContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := NewCache(NonEmpty[int])
		var wg sync.WaitGroup
		wg.Go(func() {
			_, _ = c.GetOrFetch(t.Context(), "k", func(context.Context) ([]int, error) { time.Sleep(time.Minute); return nil, nil })
		})
		synctest.Wait()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := c.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Close: %v, want its context's DeadlineExceeded", err)
		}
		wg.Wait()
	})
}

func BenchmarkGetOrFetch(b *testing.B) {
	c := NewCache(NonEmpty[int])
	fn := func(context.Context) ([]int, error) { return []int{1}, nil }
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			_, _ = c.GetOrFetch(b.Context(), strconv.Itoa(i%64), fn)
			i++
		}
	})
}

func TestCacheOptions(t *testing.T) {
	t.Run("ttls", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := NewCache(NonEmpty[int], WithHitTTL(time.Hour), WithEmptyTTL(time.Minute))
			fetch(t, c, "hit", []int{1})
			fetch(t, c, "empty", nil)
			time.Sleep(time.Minute)
			if _, called := fetch(t, c, "empty", nil); !called {
				t.Error("an empty answer outlived WithEmptyTTL")
			}
			if _, called := fetch(t, c, "hit", []int{1}); called {
				t.Error("a hit went before WithHitTTL")
			}
			time.Sleep(time.Hour)
			if _, called := fetch(t, c, "hit", []int{1}); !called {
				t.Error("a hit outlived WithHitTTL")
			}
		})
	})
	t.Run("max_entries", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := NewCache(NonEmpty[int], WithMaxEntries(2))
			for _, k := range []string{"a", "b", "c"} {
				fetch(t, c, k, []int{1})
			}
			if got := len(c.entries); got != 2 {
				t.Errorf("entries = %d, want WithMaxEntries' 2", got)
			}
			if _, called := fetch(t, c, "a", []int{1}); !called {
				t.Error("the least recently used entry was kept past the bound")
			}
		})
	})
}

func TestCacheOptionsNotAboveZeroKeepDefaults(t *testing.T) {
	want := cacheOptions{logger: slog.Default(), maxEntries: defaultMaxEntries, hitTTL: defaultHitTTL, emptyTTL: defaultEmptyTTL}
	for _, n := range []int{0, -1} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			d := time.Duration(n)
			c := NewCache(NonEmpty[int], WithMaxEntries(n), WithHitTTL(d), WithEmptyTTL(d), WithCacheLogger(nil))
			if c.opts != want {
				t.Errorf("options = %+v, want the defaults %+v", c.opts, want)
			}
		})
	}
}

func TestCacheNonEmpty(t *testing.T) {
	if NonEmpty[int](nil) || NonEmpty([]int{}) || !NonEmpty([]int{0}) {
		t.Error("NonEmpty is not true exactly for a slice with an element")
	}
}

// TestCacheForget: Forget drops a key's kept value and unlists its running
// fetch, whose caller still gets its value while the cache keeps it nowhere;
// ForgetAll does so for every key.
func TestCacheForget(t *testing.T) {
	t.Run("kept", func(t *testing.T) {
		c := NewCache(NonEmpty[int])
		fetch(t, c, "k", []int{1})
		fetch(t, c, "j", []int{5})
		c.Forget("k")
		if got, called := fetch(t, c, "k", []int{2}); !called || !slices.Equal(got, []int{2}) {
			t.Errorf("after Forget: %v, fetched %v; want a new fetch, [2]", got, called)
		}
		if got, called := fetch(t, c, "j", []int{6}); called || !slices.Equal(got, []int{5}) {
			t.Errorf("another key: %v, fetched %v; want its kept [5]", got, called)
		}
		c.Forget("never")
	})
	t.Run("running", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := NewCache(NonEmpty[int])
			release := make(chan struct{})
			var first []int
			var wg sync.WaitGroup
			wg.Go(func() {
				first, _ = c.GetOrFetch(t.Context(), "k", func(context.Context) ([]int, error) { <-release; return []int{1}, nil })
			})
			synctest.Wait()
			c.Forget("k")
			if got, called := fetch(t, c, "k", []int{2}); !called || !slices.Equal(got, []int{2}) {
				t.Errorf("during the forgotten fetch: %v, fetched %v; want a new fetch, [2]", got, called)
			}
			close(release)
			wg.Wait()
			if !slices.Equal(first, []int{1}) {
				t.Errorf("the forgotten fetch's caller got %v, want [1]", first)
			}
			if got, called := fetch(t, c, "k", []int{3}); called || !slices.Equal(got, []int{2}) {
				t.Errorf("after the forgotten fetch ended: %v, fetched %v; want the newer kept [2]", got, called)
			}
		})
	})
	t.Run("running_alone", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := NewCache(NonEmpty[int])
			release := make(chan struct{})
			var wg sync.WaitGroup
			wg.Go(func() {
				_, _ = c.GetOrFetch(t.Context(), "k", func(context.Context) ([]int, error) { <-release; return []int{1}, nil })
			})
			synctest.Wait()
			c.Forget("k")
			close(release)
			wg.Wait()
			if got, called := fetch(t, c, "k", []int{2}); !called || !slices.Equal(got, []int{2}) {
				t.Errorf("after the forgotten fetch ended: %v, fetched %v; want it kept nowhere, a new fetch [2]", got, called)
			}
		})
	})
	t.Run("all", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := NewCache(NonEmpty[int])
			fetch(t, c, "k", []int{1})
			fetch(t, c, "j", []int{5})
			release := make(chan struct{})
			var wg sync.WaitGroup
			wg.Go(func() {
				_, _ = c.GetOrFetch(t.Context(), "m", func(context.Context) ([]int, error) { <-release; return []int{7}, nil })
			})
			synctest.Wait()
			c.ForgetAll()
			close(release)
			wg.Wait()
			for _, key := range []string{"k", "j", "m"} {
				if _, called := fetch(t, c, key, []int{9}); !called {
					t.Errorf("%s after ForgetAll was served without a fetch", key)
				}
			}
		})
	})
	t.Run("after_close", func(t *testing.T) {
		c := NewCache(NonEmpty[int])
		fetch(t, c, "k", []int{1})
		if err := c.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		c.Forget("k")
		c.ForgetAll()
	})
}
