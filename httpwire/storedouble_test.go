package httpwire_test

import (
	"bytes"
	"context"
	"sync"
	"time"

	"github.com/cplieger/go/httpwire"
)

// memStore is an in-memory IdempotencyStore for tests: one record per
// (row, key), each answered until its Expires by the wall clock, and the
// insert rule. Load and Confirm count their calls; onLoad, when set, runs
// first in each Load, outside its lock. Two memStores from again share
// one state, as two releases over one file do.
type memStore struct{ *storeState }

type storeState struct {
	records  map[[32]byte]httpwire.KeptAnswer
	onLoad   func(ctx context.Context, key string)
	confirms []httpwire.KeptAnswer
	mu       sync.Mutex
	loads    int
}

var _ httpwire.IdempotencyStore = (*memStore)(nil)

func newMemStore() *memStore {
	return &memStore{&storeState{records: map[[32]byte]httpwire.KeptAnswer{}}}
}

// again is another store value over s's state.
func (s *memStore) again() *memStore { return &memStore{s.storeState} }

func owned(a httpwire.KeptAnswer) httpwire.KeptAnswer {
	a.Body = bytes.Clone(a.Body)
	return a
}

func (s *memStore) setHook(onLoad func(context.Context, string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onLoad = onLoad
}

func (s *memStore) loadCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loads
}

// live answers k's record before its Expires; the caller holds s.mu.
func (s *memStore) live(k httpwire.IdempotencyKey) (httpwire.KeptAnswer, bool) {
	a, ok := s.records[k.Sum()]
	if !ok || !time.Now().Before(a.Expires) {
		return httpwire.KeptAnswer{}, false
	}
	return owned(a), true
}

func (s *memStore) Load(ctx context.Context, k httpwire.IdempotencyKey) (httpwire.KeptAnswer, bool, error) {
	s.mu.Lock()
	h := s.onLoad
	s.mu.Unlock()
	if h != nil {
		h(ctx, k.Key)
	}
	if err := ctx.Err(); err != nil {
		return httpwire.KeptAnswer{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loads++
	a, ok := s.live(k)
	return a, ok, nil
}

// insert writes a for k under the insert rule, reporting whether it wrote;
// the caller holds s.mu.
func (s *memStore) insert(k httpwire.IdempotencyKey, a httpwire.KeptAnswer) bool {
	if _, ok := s.live(k); ok || !time.Now().Before(a.Expires) {
		return false
	}
	s.records[k.Sum()] = owned(a)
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
	return s.insert(c.Key, a)
}

func (s *memStore) Confirm(_ context.Context, k httpwire.IdempotencyKey, a httpwire.KeptAnswer, insert bool) (httpwire.KeptAnswer, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.confirms = append(s.confirms, owned(a))
	if old, ok := s.live(k); ok {
		return old, true, nil
	}
	if !insert || !s.insert(k, a) {
		return httpwire.KeptAnswer{}, false, nil
	}
	return owned(a), true, nil
}

func (s *memStore) lastConfirm() (httpwire.KeptAnswer, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.confirms) == 0 {
		return httpwire.KeptAnswer{}, false
	}
	return s.confirms[len(s.confirms)-1], true
}

// put stores a under k as a handler's transaction would have, whatever
// the insert rule says, with the digest of a session of k's credential
// when a carries none.
func (s *memStore) put(k httpwire.IdempotencyKey, a httpwire.KeptAnswer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a.Credential == ([32]byte{}) {
		a.Credential = sessionSum(k.Credential)
	}
	s.records[k.Sum()] = owned(a)
}

// faultStore is a memStore whose calls answer the errors set.
type faultStore struct {
	*memStore
	load, confirm error
}

// Load runs the memStore's call, its hook included, then answers the load
// error when set.
func (s *faultStore) Load(ctx context.Context, k httpwire.IdempotencyKey) (httpwire.KeptAnswer, bool, error) {
	a, found, err := s.memStore.Load(ctx, k)
	if s.load != nil {
		return httpwire.KeptAnswer{}, false, s.load
	}
	return a, found, err
}

func (s *faultStore) Confirm(ctx context.Context, k httpwire.IdempotencyKey, a httpwire.KeptAnswer, insert bool) (httpwire.KeptAnswer, bool, error) {
	if s.confirm != nil {
		return httpwire.KeptAnswer{}, false, s.confirm
	}
	return s.memStore.Confirm(ctx, k, a, insert)
}
