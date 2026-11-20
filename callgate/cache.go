package callgate

import (
	"context"
	"errors"
	"time"
)

// Cache maps keys to fetched values and coalesces concurrent fetches of one
// key; NewCache makes one, and its owner ends it with Close.
type Cache[T any] struct {
	found func(T) bool
}

// CacheOption sets one of a cache's bounds.
type CacheOption func(*cacheOptions)

type cacheOptions struct {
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

// NewCache makes a cache; found tells a hit from an empty answer.
func NewCache[T any](found func(T) bool, opts ...CacheOption) *Cache[T] {
	return &Cache[T]{found: found}
}

// NonEmpty is NewCache's found for a slice.
func NonEmpty[E any](s []E) bool { return false }

// GetOrFetch returns key's live value, else fn's.
func (c *Cache[T]) GetOrFetch(ctx context.Context, key string, fn func(context.Context) (T, error)) (T, error) {
	var zero T
	return zero, errors.New("callgate: not built")
}

// Close ends every fetch in flight and waits for them.
func (c *Cache[T]) Close(ctx context.Context) error { return nil }
