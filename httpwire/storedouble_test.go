package httpwire_test

import (
	"bytes"
	"context"
	"sync"
	"time"

	"github.com/cplieger/go/httpwire"
)

// memStore is an in-memory IdempotencyStore for tests: the insert rule,
// holders, tombstones until the slot's end and the mark, judged by the
// time each call is handed. Load and Confirm count their calls and keep
// the last time each was handed. Two memStores from again share one
// state, as two releases over one file do.
type memStore struct{ *storeState }

type storeState struct {
	records  map[[32]byte]httpwire.KeptAnswer
	holders  map[[32]byte]holderEntry
	mark     time.Time
	loadAt   time.Time
	confirms []httpwire.KeptAnswer
	sweeps   []time.Time
	mu       sync.Mutex
	loads    int
}

type holderEntry struct {
	end  time.Time
	slot [32]byte
}

var _ httpwire.IdempotencyStore = (*memStore)(nil)

func newMemStore() *memStore {
	return &memStore{&storeState{records: map[[32]byte]httpwire.KeptAnswer{}, holders: map[[32]byte]holderEntry{}}}
}

// again is another store value over s's state.
func (s *memStore) again() *memStore { return &memStore{s.storeState} }

func slotEnd(a *httpwire.KeptAnswer) time.Time { return a.Expires.Add(httpwire.SlotGrace) }

func owned(a httpwire.KeptAnswer) httpwire.KeptAnswer {
	a.Body = bytes.Clone(a.Body)
	return a
}

func (s *memStore) raise(now time.Time) {
	if now.After(s.mark) {
		s.mark = now
	}
}

func (s *memStore) Load(_ context.Context, k httpwire.IdempotencyKey, now time.Time) (httpwire.KeptAnswer, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loads++
	s.loadAt = now
	a, ok := s.records[k.Sum()]
	if !ok || !now.Before(slotEnd(&a)) {
		return httpwire.KeptAnswer{}, false, nil
	}
	return owned(a), true, nil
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

// insert writes a for k under the insert rule, reporting whether it wrote.
func (s *memStore) insert(k httpwire.IdempotencyKey, a httpwire.KeptAnswer, now time.Time) bool {
	hs, sum := httpwire.HolderSum(k.Row, k.Key), k.Sum()
	if h, ok := s.holders[hs]; ok && now.Before(h.end) && h.slot != sum {
		return false
	}
	if old, ok := s.records[sum]; ok && now.Before(slotEnd(&old)) {
		return false
	}
	if !now.Before(a.Expires) {
		return false
	}
	s.records[sum] = owned(a)
	s.holders[hs] = holderEntry{slot: sum, end: slotEnd(&a)}
	s.raise(now)
	return true
}

// commit is a handler's write in its effect's transaction.
func (s *memStore) commit(c httpwire.IdempotencyCall, a httpwire.KeptAnswer) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.insert(c.Key, a, c.Now)
}

func (s *memStore) Confirm(_ context.Context, k httpwire.IdempotencyKey, a httpwire.KeptAnswer, insert bool, now time.Time) (httpwire.KeptAnswer, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.confirms = append(s.confirms, owned(a))
	if old, ok := s.records[k.Sum()]; ok && now.Before(slotEnd(&old)) {
		return owned(old), true, nil
	}
	if !insert || !s.insert(k, a, now) {
		return httpwire.KeptAnswer{}, false, nil
	}
	return owned(a), true, nil
}

func (s *memStore) Sweep(_ context.Context, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweeps = append(s.sweeps, now)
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
	s.raise(now)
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

func (s *memStore) lastConfirm() (httpwire.KeptAnswer, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.confirms) == 0 {
		return httpwire.KeptAnswer{}, false
	}
	return s.confirms[len(s.confirms)-1], true
}

// put stores a under k as a handler's transaction would have.
func (s *memStore) put(k httpwire.IdempotencyKey, a httpwire.KeptAnswer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records[k.Sum()] = owned(a)
}

// faultStore is a memStore whose calls answer the errors set.
type faultStore struct {
	*memStore
	load, confirm, mark, sweep error
}

func (s *faultStore) Load(ctx context.Context, k httpwire.IdempotencyKey, now time.Time) (httpwire.KeptAnswer, bool, error) {
	if s.load != nil {
		return httpwire.KeptAnswer{}, false, s.load
	}
	return s.memStore.Load(ctx, k, now)
}

func (s *faultStore) Confirm(ctx context.Context, k httpwire.IdempotencyKey, a httpwire.KeptAnswer, insert bool, now time.Time) (httpwire.KeptAnswer, bool, error) {
	if s.confirm != nil {
		return httpwire.KeptAnswer{}, false, s.confirm
	}
	return s.memStore.Confirm(ctx, k, a, insert, now)
}

func (s *faultStore) Mark(ctx context.Context) (time.Time, error) {
	if s.mark != nil {
		return time.Time{}, s.mark
	}
	return s.memStore.Mark(ctx)
}

func (s *faultStore) Sweep(ctx context.Context, now time.Time) error {
	if s.sweep != nil {
		return s.sweep
	}
	return s.memStore.Sweep(ctx, now)
}
