package keylock

import (
	"context"
	"reflect"
	"slices"
	"sync"
)

// Set holds one lock per key and is safe for concurrent use. Construct it
// with [New]: on the zero value Lock panics, and so does LockAll given a key.
// A Set must not be copied after first use. Lock and LockAll panic, holding
// nothing, on a key that is not equal to itself: a floating-point NaN, or an
// interface value whose dynamic type is not comparable. Each panic is this
// package's own fixed text, and names no part of the key.
type Set[K comparable] struct {
	m   map[K]*entry
	cmp func(a, b K) int
	mu  sync.Mutex
	// dynamic is set when a K can hold a value whose comparability its
	// static type does not settle, so only such a Set pays for the check.
	dynamic bool
}

// entry is one key's lock: holding it is holding the token in ch.
type entry struct {
	ch chan struct{}
	// refs counts holders and waiters; the entry leaves the map at zero.
	refs int
}

// held is a key LockAll took, kept with its entry so a release never looks
// the key up again.
type held[K comparable] struct {
	e *entry
	k K
}

// New returns an empty Set whose [Set.LockAll] orders keys by cmp. cmp must
// be a strict total order consistent with ==: cmp(a, b) == 0 exactly when
// a == b. New panics on a nil cmp.
func New[K comparable](cmp func(a, b K) int) *Set[K] {
	if cmp == nil {
		panic("keylock: New with a nil cmp")
	}
	return &Set[K]{m: make(map[K]*entry), cmp: cmp, dynamic: hidesUncomparable(reflect.TypeFor[K]())}
}

// Lock blocks until k is free or ctx is done. On success the caller holds k
// until it calls unlock, which is safe to call more than once. On failure it
// returns ctx.Err() and holds nothing; a ctx already done never takes k, even
// a free one. It panics, holding nothing, on a k not equal to itself (see
// [Set]).
func (s *Set[K]) Lock(ctx context.Context, k K) (unlock func(), err error) {
	s.mustUsableKey(k)
	e, err := s.acquire(ctx, k)
	if err != nil {
		return nil, err
	}
	return sync.OnceFunc(func() { s.release(k, e) }), nil
}

// LockAll takes every key in keys or none of them. It takes each distinct key
// once, in the Set's order, so callers naming the same keys in any order never
// deadlock, and it leaves keys unmodified. On failure it returns ctx.Err()
// with every key it took released. unlock releases them all and is safe to
// call more than once; with no keys there is nothing to take and LockAll
// succeeds. LockAll panics when the order calls two distinct keys equal,
// because it could not order them the same way for every caller, and on any
// key not equal to itself (see [Set]); it checks every key before it takes
// one, so either panic leaves nothing held.
func (s *Set[K]) LockAll(ctx context.Context, keys []K) (unlock func(), err error) {
	ordered := s.order(keys)
	taken := make([]held[K], 0, len(ordered))
	for _, k := range ordered {
		e, err := s.acquire(ctx, k)
		if err != nil {
			s.releaseAll(taken)
			return nil, err
		}
		taken = append(taken, held[K]{e: e, k: k})
	}
	return sync.OnceFunc(func() { s.releaseAll(taken) }), nil
}

func (s *Set[K]) order(keys []K) []K {
	for _, k := range keys {
		s.mustUsableKey(k)
	}
	ordered := slices.SortedFunc(slices.Values(keys), s.cmp)
	return slices.CompactFunc(ordered, func(a, b K) bool {
		if s.cmp(a, b) != 0 {
			return false
		}
		if a != b {
			panic("keylock: the Set's order function is not a strict weak ordering over its keys: it calls two distinct keys equal")
		}
		return true
	})
}

// mustUsableKey runs before s.mu or any token is taken: s.m[k] on a key that
// is not equal to itself either never finds its entry again (NaN) or panics
// with s.mu held. The comparability check comes first because == on such a
// key is itself the panic, and the runtime builds that panic's text out of
// the dynamic type, struct tags included (runtime alg.go, nilinterhash), so
// only an explicit check can keep a key's own text out of a crash log.
func (s *Set[K]) mustUsableKey(k K) {
	if s.m == nil {
		panic("keylock: a Set that New did not make")
	}
	if s.dynamic && !comparableValue(reflect.ValueOf(&k).Elem()) {
		panic("keylock: a key's dynamic type cannot be compared, such as an any holding a struct with a slice, map or function field")
	}
	if !same(k, k) {
		panic("keylock: a key is not equal to itself, such as a key with a NaN field")
	}
}

func same[K comparable](a, b K) bool { return a == b }

// hidesUncomparable reports whether a value of type t can hold a value whose
// comparability t does not settle. Only an interface can: a struct or array
// of slices, maps or functions does not satisfy comparable in the first
// place, so an uncomparable value reaches a Set through an interface or not
// at all.
func hidesUncomparable(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Interface:
		return true
	case reflect.Array:
		return hidesUncomparable(t.Elem())
	case reflect.Struct:
		for f := range t.Fields() {
			if hidesUncomparable(f.Type) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// comparableValue reports whether v can be compared with == without panicking,
// descending into a composite key: a comparable struct holding an interface
// field panics on == when that field holds a slice, so the type's own
// Comparable is not the answer.
func comparableValue(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Invalid:
		// A nil interface's element: nil compares with ==.
		return true
	case reflect.Interface:
		return v.IsNil() || comparableValue(v.Elem())
	case reflect.Array:
		return v.Type().Comparable() && allComparable(v.Len(), v.Index)
	case reflect.Struct:
		return v.Type().Comparable() && allComparable(v.NumField(), v.Field)
	default:
		return v.Type().Comparable()
	}
}

// allComparable reports whether every one of the n values at reports is
// comparable.
func allComparable(n int, at func(int) reflect.Value) bool {
	for i := range n {
		if !comparableValue(at(i)) {
			return false
		}
	}
	return true
}

func (s *Set[K]) acquire(ctx context.Context, k K) (*entry, error) {
	s.mu.Lock()
	e := s.m[k]
	if e == nil {
		e = &entry{ch: make(chan struct{}, 1)}
		s.m[k] = e
	}
	e.refs++
	s.mu.Unlock()
	select {
	case e.ch <- struct{}{}:
		// select picks at random among ready cases
		// (https://go.dev/ref/spec#Select_statements), so a ctx that ended
		// before the key came free can still lose to the send.
		if err := ctx.Err(); err != nil {
			s.release(k, e)
			return nil, err
		}
		return e, nil
	case <-ctx.Done():
		s.leave(k, e)
		return nil, ctx.Err()
	}
}

func (s *Set[K]) release(k K, e *entry) {
	<-e.ch
	s.leave(k, e)
}

func (s *Set[K]) releaseAll(taken []held[K]) {
	for _, h := range slices.Backward(taken) {
		s.release(h.k, h.e)
	}
}

func (s *Set[K]) leave(k K, e *entry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e.refs--
	if e.refs == 0 {
		delete(s.m, k)
	}
}
