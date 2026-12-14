package wiregen_test

import (
	"bytes"
	"context"
	"sync"
	"time"

	"github.com/cplieger/go/httpwire"
)

// memStore is an in-memory IdempotencyStore for the fixture's Keyed rows:
// one record per IdempotencyKey.Sum, live until its Expires by the store's
// own wall clock, with Body copied in and out. New binds one store for the
// process's life, so every New takes its own.
type memStore struct {
	records map[[32]byte]httpwire.KeptAnswer
	mu      sync.Mutex
}

var _ httpwire.IdempotencyStore = (*memStore)(nil)

func newMemStore() *memStore {
	return &memStore{records: map[[32]byte]httpwire.KeptAnswer{}}
}

// live answers k's record and drops one at or past its Expires.
func (s *memStore) live(k httpwire.IdempotencyKey) (httpwire.KeptAnswer, bool) {
	sum := k.Sum()
	a, ok := s.records[sum]
	if !ok {
		return httpwire.KeptAnswer{}, false
	}
	if !time.Now().Before(a.Expires) {
		delete(s.records, sum)
		return httpwire.KeptAnswer{}, false
	}
	a.Body = bytes.Clone(a.Body)
	return a, true
}

func (s *memStore) Load(_ context.Context, k httpwire.IdempotencyKey) (httpwire.KeptAnswer, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.live(k)
	return a, ok, nil
}

// Confirm writes a only with insert set and no live record for k.
func (s *memStore) Confirm(_ context.Context, k httpwire.IdempotencyKey, a httpwire.KeptAnswer, insert bool) (httpwire.KeptAnswer, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.live(k); ok || !insert {
		return old, ok, nil
	}
	a.Body = bytes.Clone(a.Body)
	s.records[k.Sum()] = a
	a.Body = bytes.Clone(a.Body)
	return a, true, nil
}

// keep commits a Keyed handler's success resp to s, as the handler's effect
// transaction would; httpwire answers outcome_unknown for a success no
// record holds.
func (s *memStore) keep(ctx context.Context, resp any) error {
	c, ok := httpwire.Idempotency(ctx)
	if !ok {
		return nil
	}
	ans, kept, err := httpwire.KeepAnswer(ctx, resp, nil)
	if err != nil || !kept {
		return err
	}
	_, _, err = s.Confirm(ctx, c.Key, ans, true)
	return err
}
