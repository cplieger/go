package jobhttp_test

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/cplieger/go/scheduler/v3"
	"github.com/cplieger/go/scheduler/v3/memrecords"
)

// op names a Records method faultStore can fail.
type op string

const (
	opInsert   op = "insert"
	opGet      op = "get"
	opDismiss  op = "dismiss"
	opLive     op = "live"
	opHistory  op = "history"
	opLastEnds op = "last_ends"
)

// faultStore is a memrecords.Store whose calls fail on demand and which
// lists every record it inserted.
type faultStore struct {
	*memrecords.Store
	mu     sync.Mutex
	fails  map[op]error
	passes map[op]int
	ids    []scheduler.ID
}

func newFaultStore() *faultStore {
	return &faultStore{Store: memrecords.New(), fails: map[op]error{}, passes: map[op]int{}}
}

// Fail makes every later call of o answer err; a nil err ends the fault.
func (s *faultStore) Fail(o op, err error) { s.FailAfter(o, 0, err) }

// FailAfter makes the calls of o after its next n answer err, as Fail.
func (s *faultStore) FailAfter(o op, n int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		delete(s.fails, o)
		delete(s.passes, o)
		return
	}
	s.fails[o], s.passes[o] = err, n
}

func (s *faultStore) fault(o op) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.passes[o] > 0 {
		s.passes[o]--
		return nil
	}
	return s.fails[o]
}

// All answers every record the store inserted, in insertion order.
func (s *faultStore) All() []scheduler.Record {
	s.mu.Lock()
	ids := slices.Clone(s.ids)
	s.mu.Unlock()
	out := make([]scheduler.Record, 0, len(ids))
	for _, id := range ids {
		if rec, ok, err := s.Store.Get(context.Background(), id); err == nil && ok {
			out = append(out, rec)
		}
	}
	return out
}

func (s *faultStore) Insert(ctx context.Context, r scheduler.Record, key *scheduler.Key) (scheduler.Record, bool, error) {
	if err := s.fault(opInsert); err != nil {
		return scheduler.Record{}, false, err
	}
	rec, held, err := s.Store.Insert(ctx, r, key)
	if err == nil && !held {
		s.mu.Lock()
		s.ids = append(s.ids, rec.ID)
		s.mu.Unlock()
	}
	return rec, held, err
}

func (s *faultStore) Get(ctx context.Context, id scheduler.ID) (scheduler.Record, bool, error) {
	if err := s.fault(opGet); err != nil {
		return scheduler.Record{}, false, err
	}
	return s.Store.Get(ctx, id)
}

func (s *faultStore) Dismiss(ctx context.Context, id scheduler.ID, line int) error {
	if err := s.fault(opDismiss); err != nil {
		return err
	}
	return s.Store.Dismiss(ctx, id, line)
}

func (s *faultStore) Live(ctx context.Context, now time.Time) ([]scheduler.Record, error) {
	if err := s.fault(opLive); err != nil {
		return nil, err
	}
	return s.Store.Live(ctx, now)
}

func (s *faultStore) LastEnds(ctx context.Context) (map[scheduler.ScheduledScope]scheduler.LastEnd, error) {
	if err := s.fault(opLastEnds); err != nil {
		return nil, err
	}
	return s.Store.LastEnds(ctx)
}

func (s *faultStore) History(ctx context.Context, kinds []scheduler.Kind, page scheduler.Page) (scheduler.List[scheduler.Record], error) {
	if err := s.fault(opHistory); err != nil {
		return scheduler.List[scheduler.Record]{}, err
	}
	return s.Store.History(ctx, kinds, page)
}
