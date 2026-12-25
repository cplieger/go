// Package keylock is a lock for each of many things, such as one for each
// title: work on the same thing waits, work on others does not.
package keylock

import (
	"cmp"
	"context"
	"slices"
	"sync"
)

// Set holds the locks. Its zero value is ready, and a lock nobody holds or
// waits for takes no memory.
type Set[K cmp.Ordered] struct {
	mu sync.Mutex
	m  map[K]*entry
}

type entry struct {
	turn chan struct{} // holds one value while the lock is held
	want int           // who holds it or waits
}

// Lock waits for the locks of all keys and returns what frees them. Many at
// once cannot wait for each other in a circle, since they are taken in order;
// that holds only if nobody asks for more while holding some.
func (s *Set[K]) Lock(ctx context.Context, keys ...K) (unlock func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	keys = slices.Compact(slices.Sorted(slices.Values(keys)))
	for i, k := range keys {
		select {
		case s.entry(k).turn <- struct{}{}:
			if err := ctx.Err(); err != nil { // both came at once: who gave up starts nothing
				s.free(keys[:i+1])
				return nil, err
			}
		case <-ctx.Done():
			s.leave(k)
			s.free(keys[:i])
			return nil, ctx.Err()
		}
	}
	return sync.OnceFunc(func() { s.free(keys) }), nil
}

func (s *Set[K]) entry(k K) *entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[K]*entry{}
	}
	e := s.m[k]
	if e == nil {
		e = &entry{turn: make(chan struct{}, 1)}
		s.m[k] = e
	}
	e.want++
	return e
}

func (s *Set[K]) free(keys []K) {
	for _, k := range keys {
		<-s.leave(k).turn
	}
}

func (s *Set[K]) leave(k K) *entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.m[k]
	e.want--
	if e.want == 0 {
		delete(s.m, k)
	}
	return e
}
