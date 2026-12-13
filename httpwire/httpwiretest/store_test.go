package httpwiretest_test

import (
	"bytes"
	"context"
	"sync"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/internal/wirelink"
)

// memStore is an in-memory IdempotencyStore keeping each (row, key)'s
// record until its Expires, for fixtures that need a Keyed row.
type memStore struct {
	records map[[32]byte]httpwire.KeptAnswer
	mu      sync.Mutex
}

var _ httpwire.IdempotencyStore = (*memStore)(nil)

func newMemStore() *memStore { return &memStore{records: map[[32]byte]httpwire.KeptAnswer{}} }

func (s *memStore) live(k httpwire.IdempotencyKey) (httpwire.KeptAnswer, bool) {
	a, ok := s.records[k.Sum()]
	if !ok || !time.Now().Before(a.Expires) {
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

func (s *memStore) Confirm(_ context.Context, k httpwire.IdempotencyKey, a httpwire.KeptAnswer, insert bool) (httpwire.KeptAnswer, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.live(k); ok || !insert {
		return old, ok, nil
	}
	a.Body = bytes.Clone(a.Body)
	s.records[k.Sum()] = a
	return a, true, nil
}

// keepRefusal commits err's kept answer as a handler's effect's
// transaction would, then returns err.
func (s *memStore) keepRefusal(ctx context.Context, err error) error {
	c, ok := httpwire.Idempotency(ctx)
	if ans, kept, _ := httpwire.KeepAnswer(ctx, nil, err); ok && kept {
		_, _, _ = s.Confirm(ctx, c.Key, ans, true)
	}
	return err
}

// allowKeyed is the option letting New serve the fixtures' Keyed rows,
// which this dev tag refuses an app.
func allowKeyed() httpwire.Option { o, _ := wirelink.AllowKeyed().(httpwire.Option); return o }
