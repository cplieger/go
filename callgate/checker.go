package callgate

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/cplieger/go/httpwire"
)

// Checker runs one check per key, which concurrent callers join, so a page
// opened in ten tabs costs one read per source.
type Checker[K comparable, R any] struct {
	check   func(ctx context.Context, key K) (R, error)
	running map[K]*checkRun[R]
	mu      sync.Mutex
}

// checkRun is one running check and its callers. value and err are set
// before done closes and never after.
type checkRun[R any] struct {
	done    chan struct{}
	cancel  context.CancelFunc
	value   R
	err     error
	waiters int
}

var (
	errCheckExited = errors.New("callgate: the check exited without returning")
	errNoDeadline  = errors.New("callgate: ReadSource needs a deadline above 0")
)

// NewChecker builds a checker over check.
func NewChecker[K comparable, R any](check func(ctx context.Context, key K) (R, error)) *Checker[K, R] {
	return &Checker[K, R]{check: check, running: map[K]*checkRun[R]{}}
}

// Check joins a running check of key or starts one, and answers its result.
// The check runs on ctx's values with no cancel or deadline of the starter's,
// and it ends only when every caller waiting on it has left, a later call
// then starting afresh. A caller whose ctx ends first gets ctx's error.
func (c *Checker[K, R]) Check(ctx context.Context, key K) (R, error) {
	run := c.join(ctx, key)
	select {
	case <-run.done:
		return run.value, run.err
	case <-ctx.Done():
		if c.leave(key, run) {
			return run.value, run.err
		}
		var zero R
		return zero, ctx.Err()
	}
}

func (c *Checker[K, R]) join(ctx context.Context, key K) *checkRun[R] {
	c.mu.Lock()
	defer c.mu.Unlock()
	if run, ok := c.running[key]; ok {
		run.waiters++
		return run
	}
	cctx, cancel := context.WithCancel(context.WithoutCancel(ctx)) //nolint:gosec // G118: the run's defer and the last leave call cancel
	run := &checkRun[R]{done: make(chan struct{}), cancel: cancel, waiters: 1}
	c.running[key] = run
	go c.run(cctx, key, run)
	return run
}

// run's deferred finish closes done on every path, a Goexit in check
// included, or the waiters would hang until their contexts end.
func (c *Checker[K, R]) run(ctx context.Context, key K, run *checkRun[R]) {
	var (
		v        R
		err      error
		returned bool
	)
	defer func() {
		if !returned {
			err = errCheckExited
		}
		run.cancel()
		c.mu.Lock()
		defer c.mu.Unlock()
		c.forget(key, run)
		run.value, run.err = v, err
		close(run.done)
	}()
	v, err = c.check(ctx, key)
	returned = true
}

// leave uncounts a caller that stopped waiting; the last one cancels the
// check and forgets it, so no later call joins a check that is ending. It
// reports instead that the check already ended, whose result the caller
// then takes.
func (c *Checker[K, R]) leave(key K, run *checkRun[R]) (ended bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-run.done:
		return true
	default:
	}
	run.waiters--
	if run.waiters == 0 {
		run.cancel()
		c.forget(key, run)
	}
	return false
}

// forget drops run unless a newer check of key took its place; c.mu is held.
func (c *Checker[K, R]) forget(key K, run *checkRun[R]) {
	if c.running[key] == run {
		delete(c.running, key)
	}
}

// ReadSource reads one source of an open check as a Person call through b,
// the read itself bounded by deadline, so a read past it is learned as
// Transient while the wait for a slot is bounded by ctx. A found item
// answers CheckUpdated with its row, which the app's comparison turns into
// CheckSame when nothing changed; not found answers CheckGone; a failed read
// or a gate refusal answers CheckError with the error. When ctx ended it
// answers no CheckAnswer and ctx's error, as for a deadline not above 0.
func ReadSource[T any](ctx context.Context, deadline time.Duration, b *Binding, read func(context.Context) (T, bool, error)) (T, httpwire.CheckAnswer, error) {
	var zero T
	if deadline <= 0 {
		return zero, "", errNoDeadline
	}
	var (
		row   T
		found bool
	)
	err := b.Call(ctx, Person, func(ctx context.Context) error {
		rctx, cancel := context.WithTimeout(ctx, deadline)
		defer cancel()
		var err error
		row, found, err = read(rctx)
		return err
	})
	switch {
	case ctx.Err() != nil:
		return zero, "", ctx.Err()
	case err != nil:
		return zero, httpwire.CheckError, err
	case !found:
		return zero, httpwire.CheckGone, nil
	}
	return row, httpwire.CheckUpdated, nil
}
