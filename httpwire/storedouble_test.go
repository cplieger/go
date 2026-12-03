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
// the last time each was handed; onHolder and onLoad, when set, run first
// in each call, outside its lock. Two memStores from again share one
// state, as two releases over one file do.
type memStore struct{ *storeState }

type storeState struct {
	records  map[[32]byte]httpwire.KeptAnswer
	holders  map[[32]byte]holderEntry
	onHolder func(ctx context.Context, key string)
	onLoad   func(ctx context.Context, key string)
	mark     time.Time
	loadAt   time.Time
	confirms []httpwire.KeptAnswer
	sweeps   []time.Time
	mu       sync.Mutex
	loads    int
	lookups  int // Holder calls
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

// hook runs f, when set, on ctx and key outside s's lock.
func (s *memStore) hook(f *func(context.Context, string), ctx context.Context, key string) {
	s.mu.Lock()
	h := *f
	s.mu.Unlock()
	if h != nil {
		h(ctx, key)
	}
}

func (s *memStore) setHooks(onHolder, onLoad func(context.Context, string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onHolder, s.onLoad = onHolder, onLoad
}

func (s *memStore) counts() (lookups, loads int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lookups, s.loads
}

func (s *memStore) Load(ctx context.Context, k httpwire.IdempotencyKey, now time.Time) (httpwire.KeptAnswer, bool, error) {
	s.hook(&s.onLoad, ctx, k.Key)
	if err := ctx.Err(); err != nil {
		return httpwire.KeptAnswer{}, false, err
	}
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

func (s *memStore) Holder(ctx context.Context, row, key string, now time.Time) ([32]byte, bool, error) {
	s.hook(&s.onHolder, ctx, key)
	if err := ctx.Err(); err != nil {
		return [32]byte{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lookups++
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
	if !now.Before(slotEnd(&a)) {
		return false
	}
	s.records[sum] = owned(a)
	s.holders[hs] = holderEntry{slot: sum, end: slotEnd(&a)}
	s.raise(now)
	return true
}

// committer is a store a Keyed handler's transaction writes its record to.
type committer interface {
	commit(c httpwire.IdempotencyCall, a httpwire.KeptAnswer) bool
}

// keepJSON commits a Keyed JSON handler's success as its effect's
// transaction would, then returns it; a nil s commits nothing.
func keepJSON[R any](ctx context.Context, s committer, resp R, err error) (R, error) {
	if err != nil || s == nil {
		return resp, err
	}
	if c, ok := httpwire.Idempotency(ctx); ok {
		if ans, kept, _ := httpwire.KeepAnswer(ctx, resp, nil); kept {
			s.commit(c, ans)
		}
	}
	return resp, nil
}

// keepRefusal commits err's kept answer as a handler's effect's
// transaction would, then returns it; a nil err or s commits nothing.
func keepRefusal(ctx context.Context, s committer, err error) error {
	if err == nil || s == nil {
		return err
	}
	if c, ok := httpwire.Idempotency(ctx); ok {
		if ans, kept, _ := httpwire.KeepAnswer(ctx, nil, err); kept {
			s.commit(c, ans)
		}
	}
	return err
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

// put stores a and its holder under k as a handler's transaction would
// have, whatever the insert rule says.
func (s *memStore) put(k httpwire.IdempotencyKey, a httpwire.KeptAnswer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records[k.Sum()] = owned(a)
	s.holders[httpwire.HolderSum(k.Row, k.Key)] = holderEntry{slot: k.Sum(), end: slotEnd(&a)}
}

// faultStore is a memStore whose calls answer the errors set.
type faultStore struct {
	*memStore
	holder, load, confirm, mark, sweep error
}

// Holder runs the memStore's call, its hook included, then answers the
// holder error when set.
func (s *faultStore) Holder(ctx context.Context, row, key string, now time.Time) ([32]byte, bool, error) {
	slot, found, err := s.memStore.Holder(ctx, row, key, now)
	if s.holder != nil {
		return [32]byte{}, false, s.holder
	}
	return slot, found, err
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
