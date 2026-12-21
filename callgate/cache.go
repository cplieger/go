package callgate

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/cplieger/go/callgate/internal/coalesce"
)

// Cache maps keys to fetched values and coalesces concurrent fetches of one
// key; NewCache makes one, and its owner ends it with Close. A fetch that
// calls an upstream runs through its gate like any call, so the cache saves
// calls and never bypasses a rule.
type Cache[T any] struct {
	found   func(T) bool
	entries map[string]*entry[T]
	flights *coalesce.Group[string, T]
	opts    cacheOptions
	mu      sync.Mutex
	used    uint64 // the use clock entries' last uses read
	closed  bool
}

type entry[T any] struct {
	expires time.Time
	value   T
	used    uint64
}

var errCacheClosed = coalesce.ErrClosed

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

// WithCacheLogger sets where a fetch's panic no caller saw is logged, its
// value's type and stack and never the value, slog.Default() by default.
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
	unseen := func(ctx context.Context, key string, p *coalesce.PanicError) {
		o.logger.LogAttrs(ctx, slog.LevelError, "callgate: a cache fetch panicked after every caller left", append([]slog.Attr{slog.Any("key", key)}, p.Attrs...)...)
	}
	c := &Cache[T]{found: found, entries: map[string]*entry[T]{}, opts: o}
	c.flights = coalesce.New[string, T](unseen, c.set)
	return c
}

// NonEmpty is NewCache's found for a slice: a hit holds at least one element.
func NonEmpty[E any](s []E) bool { return len(s) > 0 }

// GetOrFetch returns key's live value, else fn's, kept when fn succeeds
// while a caller still waits on it, so a fetch every caller left never
// overwrites a newer one's value. Concurrent calls for one key share one fn
// on the first caller's context values; a caller whose ctx ends first gets
// ctx's error, one whose ctx has already ended starts no fetch, and fn's
// context ends at Close or once every caller left. A
// caller missing the kept value as a fetch ends may start one more. After
// Close it answers an error and starts nothing. A panic in fn re-panics in
// every caller still waiting, with its value and stack, else it is logged.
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
	c.mu.Unlock()
	return c.flights.Do(ctx, key, fn)
}

// Close ends every fetch in flight, including one every caller has left,
// and waits for their goroutines to return, or for ctx's end, whose error it
// returns. A caller still waiting gets what its ended fetch returned.
func (c *Cache[T]) Close(ctx context.Context) error {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	return c.flights.Close(ctx)
}

// Forget drops key's kept value and its running fetch, whose waiting callers
// still get its answer while the cache keeps it nowhere, so the next
// GetOrFetch of key fetches anew.
func (c *Cache[T]) Forget(key string) {
	c.flights.Forget(func(k string) bool { return k == key }, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.entries, key)
	})
}

// ForgetAll is Forget of every key.
func (c *Cache[T]) ForgetAll() {
	c.flights.Forget(func(string) bool { return true }, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		clear(c.entries)
	})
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
// recently used ones while a new key would pass the entry bound. The flights
// group calls it under its own lock, so it must not call the group.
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
