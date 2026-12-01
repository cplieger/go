package callgate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"
)

// Cache maps keys to fetched values and coalesces concurrent fetches of one
// key; NewCache makes one, and its owner ends it with Close. A fetch that
// calls an upstream runs through its gate like any call, so the cache saves
// calls and never bypasses a rule.
type Cache[T any] struct {
	found   func(T) bool
	entries map[string]*entry[T]
	flights map[string]*flight[T]
	idle    chan struct{} // made by a Close that waits; closed when running reaches 0
	opts    cacheOptions
	mu      sync.Mutex
	used    uint64 // the use clock entries' last uses read
	running int    // fetch goroutines not yet returned, listed or not
	closed  bool
}

type entry[T any] struct {
	expires time.Time
	value   T
	used    uint64
}

// flight is one fetch of a key and the callers waiting on it. value, err and
// panicked are set before done closes and never after.
type flight[T any] struct {
	done     chan struct{}
	cancel   context.CancelFunc
	panicked *panicError
	value    T
	err      error
	waiters  int
}

// panicError is fn's panic value and the fetch goroutine's stack, which
// every waiting caller re-panics with.
type panicError struct {
	value any
	stack []byte
}

func (p *panicError) Error() string { return fmt.Sprintf("%v\n\n%s", p.value, p.stack) }

var (
	errCacheClosed = errors.New("callgate: the cache is closed")
	errFetchExited = errors.New("callgate: the fetch exited without returning")
)

const (
	defaultMaxEntries = 4096
	defaultHitTTL     = 6 * time.Hour
	defaultEmptyTTL   = 15 * time.Minute // short, so a title an upstream lacks today is asked again soon
)

// CacheOption sets one of a cache's bounds; a value not above 0, or a nil
// logger, keeps the default.
type CacheOption func(*cacheOptions)

type cacheOptions struct {
	logger     *slog.Logger
	maxEntries int
	hitTTL     time.Duration
	emptyTTL   time.Duration
}

// WithMaxEntries bounds the entries a cache keeps, 4,096 by default.
func WithMaxEntries(n int) CacheOption { return func(o *cacheOptions) { o.maxEntries = n } }

// WithHitTTL sets how long a found value is kept, 6 hours by default.
func WithHitTTL(d time.Duration) CacheOption { return func(o *cacheOptions) { o.hitTTL = d } }

// WithEmptyTTL sets how long an empty answer is kept, 15 minutes by default.
func WithEmptyTTL(d time.Duration) CacheOption { return func(o *cacheOptions) { o.emptyTTL = d } }

// WithCacheLogger sets where a fetch's panic no caller saw is logged,
// slog.Default() by default.
func WithCacheLogger(l *slog.Logger) CacheOption { return func(o *cacheOptions) { o.logger = l } }

// NewCache makes a cache; found tells a hit from an empty answer.
func NewCache[T any](found func(T) bool, opts ...CacheOption) *Cache[T] {
	var o cacheOptions
	for _, opt := range opts {
		opt(&o)
	}
	if o.maxEntries <= 0 {
		o.maxEntries = defaultMaxEntries
	}
	if o.hitTTL <= 0 {
		o.hitTTL = defaultHitTTL
	}
	if o.emptyTTL <= 0 {
		o.emptyTTL = defaultEmptyTTL
	}
	if o.logger == nil {
		o.logger = slog.Default()
	}
	return &Cache[T]{found: found, entries: map[string]*entry[T]{}, flights: map[string]*flight[T]{}, opts: o}
}

// NonEmpty is NewCache's found for a slice: a hit holds at least one element.
func NonEmpty[E any](s []E) bool { return len(s) > 0 }

// GetOrFetch returns key's live value, else fn's, which it keeps when fn
// succeeds; an error is never kept. Concurrent calls for one key share one fn,
// run with the first caller's context values. A caller whose ctx ends first
// gets ctx's error while the others keep waiting; fn's context ends at Close
// or when every caller waiting on it has left, a later call then starting
// afresh. After Close it answers an error and starts nothing. A panic in fn
// is kept nowhere: every caller still waiting re-panics with an error
// carrying fn's panic value and stack, and with none left it is logged.
func (c *Cache[T]) GetOrFetch(ctx context.Context, key string, fn func(context.Context) (T, error)) (T, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		var zero T
		return zero, errCacheClosed
	}
	if v, ok := c.live(key); ok {
		c.mu.Unlock()
		return v, nil
	}
	f, ok := c.flights[key]
	if !ok {
		fctx, cancel := context.WithCancel(context.WithoutCancel(ctx)) //nolint:gosec // G118: fetch's defer, the last leave and Close call f.cancel
		f = &flight[T]{done: make(chan struct{}), cancel: cancel}
		c.flights[key] = f
		c.running++
		go c.fetch(fctx, key, f, fn)
	}
	f.waiters++
	c.mu.Unlock()

	select {
	case <-f.done:
		return f.result()
	case <-ctx.Done():
		if c.leave(key, f) {
			return f.result()
		}
		var zero T
		return zero, ctx.Err()
	}
}

// result is the ended flight's answer; it re-panics fn's panic.
func (f *flight[T]) result() (T, error) {
	if f.panicked != nil {
		panic(f.panicked)
	}
	return f.value, f.err
}

// fetch's goroutine has no caller's recover above it, so the deferred
// finish turns a panic or a Goexit into the flight's result; done closes on
// every path, or the waiters would hang until their contexts end.
func (c *Cache[T]) fetch(ctx context.Context, key string, f *flight[T], fn func(context.Context) (T, error)) {
	var (
		v        T
		err      error
		returned bool
	)
	defer func() {
		var p *panicError
		if !returned {
			if r := recover(); r != nil {
				p = &panicError{value: r, stack: debug.Stack()}
			} else {
				err = errFetchExited
			}
		}
		f.cancel()
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.flights[key] == f {
			delete(c.flights, key)
		}
		f.value, f.err, f.panicked = v, err, p
		close(f.done)
		c.running--
		if c.running == 0 && c.idle != nil {
			close(c.idle)
			c.idle = nil
		}
		if p != nil && f.waiters == 0 {
			c.opts.logger.ErrorContext(ctx, "callgate: a cache fetch panicked after every caller left", "key", key, "panic", p.value, "stack", string(p.stack))
		}
	}()
	v, err = fn(ctx)
	if err == nil {
		c.set(key, v)
	}
	returned = true
}

// Close ends every fetch in flight, including one every caller has left,
// and waits for their goroutines to return, or for ctx's end, whose error it
// returns. A caller still waiting gets what its ended fetch returned.
func (c *Cache[T]) Close(ctx context.Context) error {
	c.mu.Lock()
	c.closed = true
	for _, f := range c.flights {
		f.cancel()
	}
	if c.running == 0 {
		c.mu.Unlock()
		return nil
	}
	if c.idle == nil {
		c.idle = make(chan struct{})
	}
	idle := c.idle
	c.mu.Unlock()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// leave drops a waiter that stopped waiting; the last one ends the fetch and
// unlists it, so no later caller joins a cancelled fetch. It reports instead
// that the fetch already ended, whose result the caller then takes: under
// c.mu, fetch's finish either counts this waiter or has closed done, so a
// panic always reaches a caller or the log.
func (c *Cache[T]) leave(key string, f *flight[T]) (ended bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-f.done:
		return true
	default:
	}
	f.waiters--
	if f.waiters > 0 {
		return false
	}
	f.cancel()
	if c.flights[key] == f {
		delete(c.flights, key)
	}
	return false
}

// live returns key's unexpired value; the caller holds c.mu.
func (c *Cache[T]) live(key string) (T, bool) {
	e, ok := c.entries[key]
	if !ok || !time.Now().Before(e.expires) {
		var zero T
		return zero, false
	}
	c.used++
	e.used = c.used
	return e.value, true
}

// set keeps value, first dropping every expired entry and then the least
// recently used ones while a new key would pass the entry bound.
func (c *Cache[T]) set(key string, value T) {
	now := time.Now()
	ttl := c.opts.emptyTTL
	if c.found(value) {
		ttl = c.opts.hitTTL
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries[key]; !ok && len(c.entries) >= c.opts.maxEntries {
		for k, e := range c.entries {
			if !now.Before(e.expires) {
				delete(c.entries, k)
			}
		}
		for len(c.entries) >= c.opts.maxEntries {
			c.dropOldest()
		}
	}
	c.used++
	c.entries[key] = &entry[T]{value: value, expires: now.Add(ttl), used: c.used}
}

func (c *Cache[T]) dropOldest() {
	var oldest string
	least := ^uint64(0)
	for k, e := range c.entries {
		if e.used < least {
			oldest, least = k, e.used
		}
	}
	delete(c.entries, oldest)
}
