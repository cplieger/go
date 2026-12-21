// Package coalesce lets the callers who ask for one key at once share one
// run of its fn.
package coalesce

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/cplieger/go/slogx"
)

// Group runs at most one fn per key for the callers waiting on it; New
// makes one, and its owner may end it with Close.
type Group[K comparable, V any] struct {
	orphan  func(ctx context.Context, key K, p *PanicError)
	publish func(key K, v V)
	runs    map[K]*run[V]
	live    map[*run[V]]struct{} // runs whose goroutine has not returned, listed or not
	idle    chan struct{}        // made by a Close that waits; closed when live empties
	mu      sync.Mutex
	closed  bool
}

// run is one fn run and the callers waiting on it. value, err and panicked
// are set before done closes and never after.
type run[V any] struct {
	done     chan struct{}
	cancel   context.CancelFunc
	panicked *PanicError
	value    V
	err      error
	waiters  int
}

// PanicError is fn's panic value and slogx.PanicAttrs of it, taken in the
// run goroutine's recovering defer, which every waiting caller re-panics
// with. Attrs is what a log line about the panic carries.
type PanicError struct {
	Value any
	Attrs []slog.Attr
}

func (p *PanicError) Error() string { return fmt.Sprintf("%v\n\n%s", p.Value, p.Stack()) }

// Stack is the "stack" attribute of Attrs: the run goroutine's frames.
func (p *PanicError) Stack() string {
	for _, a := range p.Attrs {
		if a.Key == "stack" {
			return a.Value.String()
		}
	}
	return ""
}

var (
	// ErrClosed answers a Do after Close.
	ErrClosed = errors.New("callgate: closed")
	// ErrExited answers the callers of a fn that exited without returning.
	ErrExited = errors.New("callgate: the call exited without returning")
)

// New makes a group; orphan, which must not be nil, gets a panic no caller
// was left to see, after the run's callers were answered. publish, when not
// nil, gets the value of a run whose fn returned a nil error while the run
// was still key's listed one, so a run every caller left publishes nothing
// and never overwrites a newer run's value. It is called under the group's
// lock before any caller is answered, and must not call the group.
func New[K comparable, V any](orphan func(ctx context.Context, key K, p *PanicError), publish func(key K, v V)) *Group[K, V] {
	return &Group[K, V]{orphan: orphan, publish: publish, runs: map[K]*run[V]{}, live: map[*run[V]]struct{}{}}
}

// Do joins key's running fn or starts one, and answers its result. fn runs
// on ctx's values with no cancel or deadline of the starter's, and its
// context ends at Close or when every caller waiting on it has left, a
// later call then starting afresh. A caller whose ctx ends gets ctx's error
// unless the run ended before the caller left it (callgate's shared-run
// rule), and one whose ctx has already ended starts no run. Nothing is kept once the run ends. A panic in fn re-panics
// in every caller still waiting, with a *PanicError, and a Goexit answers
// ErrExited. After Close it answers ErrClosed.
func (g *Group[K, V]) Do(ctx context.Context, key K, fn func(context.Context) (V, error)) (V, error) {
	r, err := g.join(ctx, key, fn)
	if err != nil {
		var zero V
		return zero, err
	}
	select {
	case <-r.done:
		return r.result()
	case <-ctx.Done():
		if g.leave(key, r) {
			return r.result()
		}
		var zero V
		return zero, ctx.Err()
	}
}

func (g *Group[K, V]) join(ctx context.Context, key K, fn func(context.Context) (V, error)) (*run[V], error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return nil, ErrClosed
	}
	r, ok := g.runs[key]
	if !ok {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rctx, cancel := context.WithCancel(context.WithoutCancel(ctx)) //nolint:gosec // G118: the run's finish, the last leave and Close call r.cancel
		r = &run[V]{done: make(chan struct{}), cancel: cancel}
		g.runs[key] = r
		g.live[r] = struct{}{}
		go g.run(rctx, key, r, fn)
	}
	r.waiters++
	return r, nil
}

// result is the ended run's answer; it re-panics fn's panic.
func (r *run[V]) result() (V, error) {
	if r.panicked != nil {
		panic(r.panicked)
	}
	return r.value, r.err
}

// run's goroutine has no caller's recover above it, so the deferred finish
// turns a panic or a Goexit into the run's result; done closes on every
// path, or the waiters would hang until their contexts end.
func (g *Group[K, V]) run(ctx context.Context, key K, r *run[V], fn func(context.Context) (V, error)) {
	var (
		v        V
		err      error
		returned bool
	)
	defer func() {
		var p *PanicError
		if !returned {
			if rec := recover(); rec != nil {
				p = &PanicError{Value: rec, Attrs: slogx.PanicAttrs(rec)}
			} else {
				err = ErrExited
			}
		}
		g.finish(ctx, key, r, v, err, p)
	}()
	// The last leave or Close can end ctx before this goroutine starts.
	if err = ctx.Err(); err == nil {
		v, err = fn(ctx)
	}
	returned = true
}

// finish publishes a listed run's value, answers r's callers, hands a panic
// none of them saw to the orphan hook outside the lock, and only then
// uncounts the goroutine, so a Close that returned saw every hook call end.
func (g *Group[K, V]) finish(ctx context.Context, key K, r *run[V], v V, err error, p *PanicError) {
	r.cancel()
	g.mu.Lock()
	if g.runs[key] == r && err == nil && p == nil && g.publish != nil {
		g.publish(key, v)
	}
	g.forget(key, r)
	r.value, r.err, r.panicked = v, err, p
	close(r.done)
	unseen := p != nil && r.waiters == 0
	g.mu.Unlock()
	if unseen {
		g.orphan(ctx, key, p)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.live, r)
	if len(g.live) == 0 && g.idle != nil {
		close(g.idle)
		g.idle = nil
	}
}

// leave uncounts a caller that stopped waiting; the last one cancels the
// run and forgets it, so no later caller joins a run that is ending. It
// reports instead that the run already ended, whose result the caller then
// takes: under g.mu, finish either counts this caller or has closed done,
// so a panic always reaches a caller or the orphan hook.
func (g *Group[K, V]) leave(key K, r *run[V]) (ended bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	select {
	case <-r.done:
		return true
	default:
	}
	r.waiters--
	if r.waiters == 0 {
		r.cancel()
		g.forget(key, r)
	}
	return false
}

// forget drops r unless a newer run of key took its place; g.mu is held.
func (g *Group[K, V]) forget(key K, r *run[V]) {
	if g.runs[key] == r {
		delete(g.runs, key)
	}
}

// Forget unlists the runs whose key match reports: their callers still get
// their results, publish never sees them, and the next Do of such a key
// starts afresh. drop, when not nil, then runs under the group's lock, so no
// unlisted run publishes after it; it must not call the group.
func (g *Group[K, V]) Forget(match func(K) bool, drop func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for key := range g.runs {
		if match(key) {
			delete(g.runs, key)
		}
	}
	if drop != nil {
		drop()
	}
}

// Close ends every run, including one every caller has left, and waits for
// their goroutines to return, or for ctx's end, whose error it returns. A
// caller still waiting gets what its ended run returned.
func (g *Group[K, V]) Close(ctx context.Context) error {
	g.mu.Lock()
	g.closed = true
	for r := range g.live {
		r.cancel()
	}
	if len(g.live) == 0 {
		g.mu.Unlock()
		return nil
	}
	if g.idle == nil {
		g.idle = make(chan struct{})
	}
	idle := g.idle
	g.mu.Unlock()
	select {
	case <-idle:
	case <-ctx.Done():
	}
	// Both can be ready at once, and a select picks at random.
	return ctx.Err()
}
