package callgate

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/cplieger/go/callgate/internal/coalesce"
)

// Checker runs one check per key, which concurrent callers join, so a page
// opened in ten tabs costs one read per source.
type Checker[K comparable, R any] struct {
	check func(ctx context.Context, key K) (R, error)
	runs  *coalesce.Group[K, R]
}

var errNoDeadline = errors.New("callgate: ReadSource needs a deadline above 0")

// CheckerOption sets one of a checker's options; a nil logger keeps the
// default.
type CheckerOption func(*checkerOptions)

type checkerOptions struct {
	logger *slog.Logger
}

// WithCheckerLogger sets where a check's panic no caller saw is logged, its
// value's type and stack and never the value, slog.Default() by default.
func WithCheckerLogger(l *slog.Logger) CheckerOption {
	return func(o *checkerOptions) { o.logger = l }
}

// NewChecker builds a checker over check.
func NewChecker[K comparable, R any](check func(ctx context.Context, key K) (R, error), opts ...CheckerOption) *Checker[K, R] {
	var o checkerOptions
	for _, opt := range opts {
		opt(&o)
	}
	if o.logger == nil {
		o.logger = slog.Default()
	}
	unseen := func(ctx context.Context, key K, p *coalesce.PanicError) {
		o.logger.LogAttrs(ctx, slog.LevelError, "callgate: a check panicked after every caller left", append([]slog.Attr{slog.Any("key", key)}, p.Attrs...)...)
	}
	return &Checker[K, R]{check: check, runs: coalesce.New[K, R](unseen, nil)}
}

// Check joins a running check of key or starts one, and answers its result.
// The check runs on ctx's values with no cancel or deadline of the starter's,
// and it ends only when every caller waiting on it has left, a later call
// then starting afresh. A caller whose ctx ends first gets ctx's error, and
// one whose ctx has already ended starts no check. A
// panic in the check re-panics in every caller still waiting, and with none
// left it is logged.
func (c *Checker[K, R]) Check(ctx context.Context, key K) (R, error) {
	return c.runs.Do(ctx, key, func(ctx context.Context) (R, error) { return c.check(ctx, key) })
}

// ReadSource reads one source of an open check as a Person call through b,
// the read itself bounded by deadline, so a read past it is learned as
// Transient while the wait for a slot is bounded by ctx. It answers the row
// and whether the item was found, or the read's error or the gate's refusal;
// when ctx ended it answers ctx's error, and a deadline not above 0 is an
// error with no read.
func ReadSource[T any](ctx context.Context, deadline time.Duration, b *Binding, read func(context.Context) (T, bool, error)) (row T, found bool, err error) {
	var zero T
	if deadline <= 0 {
		return zero, false, errNoDeadline
	}
	err = b.Call(ctx, Person, func(ctx context.Context) error {
		rctx, cancel := context.WithTimeout(ctx, deadline)
		defer cancel()
		var rerr error
		row, found, rerr = read(rctx)
		return rerr
	})
	switch {
	case ctx.Err() != nil:
		return zero, false, ctx.Err()
	case err != nil:
		return zero, false, err
	case !found:
		return zero, false, nil
	}
	return row, true, nil
}
