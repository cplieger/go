package callgate

import (
	"context"
	"time"

	"github.com/cplieger/go/httpwire"
)

// Checker runs one check per key, which callers join.
type Checker[K comparable, R any] struct {
	check func(ctx context.Context, key K) (R, error)
}

// NewChecker builds a checker over check.
func NewChecker[K comparable, R any](check func(ctx context.Context, key K) (R, error)) *Checker[K, R] {
	return &Checker[K, R]{check: check}
}

// Check joins a running check of key or starts one.
func (c *Checker[K, R]) Check(ctx context.Context, key K) (R, error) {
	var zero R
	return zero, errNotBuilt
}

// ReadSource reads one source as a Person call through b under deadline.
func ReadSource[T any](ctx context.Context, deadline time.Duration, b *Binding, read func(context.Context) (T, bool, error)) (T, httpwire.CheckAnswer, error) {
	var zero T
	return zero, "", errNotBuilt
}
