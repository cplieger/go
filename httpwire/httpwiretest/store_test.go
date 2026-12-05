package httpwiretest_test

import (
	"bytes"
	"context"
	"sync"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/internal/wirelink"
)

// memStore is an in-memory IdempotencyStore keeping each slot's record
// until its end, for fixtures that need a Keyed row.
type memStore struct {
	records map[[32]byte]httpwire.KeptAnswer
	mu      sync.Mutex
}

var _ httpwire.IdempotencyStore = (*memStore)(nil)

func newMemStore() *memStore { return &memStore{records: map[[32]byte]httpwire.KeptAnswer{}} }

func (s *memStore) live(k httpwire.IdempotencyKey, now time.Time) (httpwire.KeptAnswer, bool) {
	a, ok := s.records[k.Sum()]
	if !ok || !now.Before(a.Expires.Add(httpwire.SlotGrace)) {
		return httpwire.KeptAnswer{}, false
	}
	a.Body = bytes.Clone(a.Body)
	return a, true
}

func (s *memStore) Load(_ context.Context, k httpwire.IdempotencyKey, now time.Time) (httpwire.KeptAnswer, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.live(k, now)
	return a, ok, nil
}

func (*memStore) Holder(context.Context, string, string, time.Time) ([32]byte, bool, error) {
	return [32]byte{}, false, nil
}

func (s *memStore) Confirm(_ context.Context, k httpwire.IdempotencyKey, a httpwire.KeptAnswer, insert bool, now time.Time) (httpwire.KeptAnswer, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.live(k, now); ok || !insert {
		return old, ok, nil
	}
	a.Body = bytes.Clone(a.Body)
	s.records[k.Sum()] = a
	return a, true, nil
}

func (*memStore) Sweep(context.Context, time.Time) error  { return nil }
func (*memStore) Mark(context.Context) (time.Time, error) { return time.Time{}, nil }

func (*memStore) LatestExpiry(context.Context) (time.Time, bool, error) {
	return time.Time{}, false, nil
}

// keepRefusal commits err's kept answer as a handler's effect's
// transaction would, then returns err.
func (s *memStore) keepRefusal(ctx context.Context, err error) error {
	c, ok := httpwire.Idempotency(ctx)
	if ans, kept, _ := httpwire.KeepAnswer(ctx, nil, err); ok && kept {
		_, _, _ = s.Confirm(ctx, c.Key, ans, true, c.Now)
	}
	return err
}

// allowKeyed is the option letting New serve the fixtures' Keyed rows,
// which this dev tag refuses an app.
func allowKeyed() httpwire.Option { o, _ := wirelink.AllowKeyed().(httpwire.Option); return o }
