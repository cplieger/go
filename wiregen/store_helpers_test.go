package wiregen_test

import (
	"bytes"
	"context"
	"sync"
	"time"

	"github.com/cplieger/go/httpwire"
)

// memStore is an in-memory IdempotencyStore for the fixture's Keyed rows:
// each slot's record kept until its end (Expires plus httpwire.SlotGrace)
// and its holder beside it, judged by the time each call is handed. New
// binds one store value for the process's life, so every New takes its own.
type memStore struct {
	records map[[32]byte]httpwire.KeptAnswer
	holders map[[32]byte]holder
	mark    time.Time
	mu      sync.Mutex
}

type holder struct {
	end  time.Time
	slot [32]byte
}

var _ httpwire.IdempotencyStore = (*memStore)(nil)

func newMemStore() *memStore {
	return &memStore{records: map[[32]byte]httpwire.KeptAnswer{}, holders: map[[32]byte]holder{}}
}

func slotEnd(a *httpwire.KeptAnswer) time.Time { return a.Expires.Add(httpwire.SlotGrace) }

func (s *memStore) live(k httpwire.IdempotencyKey, now time.Time) (httpwire.KeptAnswer, bool) {
	a, ok := s.records[k.Sum()]
	if !ok || !now.Before(slotEnd(&a)) {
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

func (s *memStore) Holder(_ context.Context, row, key string, now time.Time) ([32]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.holders[httpwire.HolderSum(row, key)]
	if !ok || !now.Before(h.end) {
		return [32]byte{}, false, nil
	}
	return h.slot, true, nil
}

// Confirm writes a only where the insert rule allows: no live record in
// the slot and no other slot holding (row, key).
func (s *memStore) Confirm(_ context.Context, k httpwire.IdempotencyKey, a httpwire.KeptAnswer, insert bool, now time.Time) (httpwire.KeptAnswer, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.live(k, now); ok || !insert {
		return old, ok, nil
	}
	hs, sum := httpwire.HolderSum(k.Row, k.Key), k.Sum()
	if h, ok := s.holders[hs]; (ok && now.Before(h.end) && h.slot != sum) || !now.Before(slotEnd(&a)) {
		return httpwire.KeptAnswer{}, false, nil
	}
	a.Body = bytes.Clone(a.Body)
	s.records[sum] = a
	s.holders[hs] = holder{slot: sum, end: slotEnd(&a)}
	if now.After(s.mark) {
		s.mark = now
	}
	return a, true, nil
}

func (s *memStore) Sweep(_ context.Context, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for sum, a := range s.records {
		if !now.Before(slotEnd(&a)) {
			delete(s.records, sum)
		}
	}
	for hs, h := range s.holders {
		if !now.Before(h.end) {
			delete(s.holders, hs)
		}
	}
	if now.After(s.mark) {
		s.mark = now
	}
	return nil
}

func (s *memStore) Mark(context.Context) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mark, nil
}

func (s *memStore) LatestExpiry(context.Context) (time.Time, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var latest time.Time
	for _, a := range s.records {
		if a.Expires.After(latest) {
			latest = a.Expires
		}
	}
	return latest, len(s.records) > 0, nil
}
