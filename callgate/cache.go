package callgate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// errNotBuilt answers what the outcome, the open check and the cache do
// until they are built.
var errNotBuilt = errors.New("callgate: not built")

// Cache maps keys to fetched values and coalesces concurrent fetches of one
// key; NewCache makes one, and its owner ends it with Close.
type Cache[T any] struct {
	found   func(T) bool
	entries map[string]*entry[T]
	flights map[string]*flight[T]
	opts    cacheOptions
}

type entry[T any] struct {
	expires time.Time
	value   T
	used    uint64
}

type flight[T any] struct {
	done     chan struct{}
	cancel   context.CancelFunc
	panicked *panicError
	value    T
	err      error
	waiters  int
}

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
	defaultEmptyTTL   = 15 * time.Minute
)

// CacheOption sets one of a cache's bounds.
type CacheOption func(*cacheOptions)

type cacheOptions struct {
	logger     *slog.Logger
	maxEntries int
	hitTTL     time.Duration
	emptyTTL   time.Duration
}

// WithMaxEntries bounds the entries a cache keeps.
func WithMaxEntries(n int) CacheOption { return func(o *cacheOptions) { o.maxEntries = n } }

// WithHitTTL sets how long a found value is kept.
func WithHitTTL(d time.Duration) CacheOption { return func(o *cacheOptions) { o.hitTTL = d } }

// WithEmptyTTL sets how long an empty answer is kept.
func WithEmptyTTL(d time.Duration) CacheOption { return func(o *cacheOptions) { o.emptyTTL = d } }

// WithCacheLogger sets where a fetch's panic no caller saw is logged.
func WithCacheLogger(l *slog.Logger) CacheOption { return func(o *cacheOptions) { o.logger = l } }

// NewCache makes a cache; found tells a hit from an empty answer.
func NewCache[T any](found func(T) bool, opts ...CacheOption) *Cache[T] {
	return &Cache[T]{found: found, entries: map[string]*entry[T]{}, flights: map[string]*flight[T]{}}
}

// NonEmpty is NewCache's found for a slice.
func NonEmpty[E any](s []E) bool { return false }

// GetOrFetch returns key's live value, else fn's.
func (c *Cache[T]) GetOrFetch(ctx context.Context, key string, fn func(context.Context) (T, error)) (T, error) {
	var zero T
	return zero, errNotBuilt
}

// Close ends every fetch in flight and waits for them.
func (c *Cache[T]) Close(ctx context.Context) error { return nil }
