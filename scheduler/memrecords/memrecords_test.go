package memrecords_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/cplieger/go/scheduler/v3"
	"github.com/cplieger/go/scheduler/v3/memrecords"
	"github.com/cplieger/go/scheduler/v3/schedulertest"
)

func TestRecordsContract(t *testing.T) {
	schedulertest.Records(t, func() scheduler.Records { return memrecords.New() }, nil)
}

func TestEndInContract(t *testing.T) {
	schedulertest.EndIn(t, func() (scheduler.Records, schedulertest.EndInFunc) {
		s := memrecords.New()
		s.Logger(slog.New(slog.DiscardHandler))
		return s, func(_ context.Context, id scheduler.ID, e scheduler.End) error { return s.EndIn(id, e) }
	})
}

func id(n int) scheduler.ID { return scheduler.ID(fmt.Sprintf("%032x", n)) }

func insert(t *testing.T, s *memrecords.Store, n int) scheduler.Record {
	t.Helper()
	r, _, err := s.Insert(t.Context(), scheduler.Record{ID: id(n), Kind: "scan", State: scheduler.StateQueued, Rev: 1}, nil)
	if err != nil {
		t.Fatalf("Insert(%d) = %v", n, err)
	}
	return r
}

func start(t *testing.T, s *memrecords.Store, r scheduler.Record, lines ...scheduler.Line) scheduler.Record {
	t.Helper()
	r.State, r.StartedAt, r.Lines = scheduler.StateRunning, time.Now(), lines
	if err := s.Put(t.Context(), r); err != nil {
		t.Fatalf("Put = %v", err)
	}
	return r
}

func TestEndIn(t *testing.T) {
	s := memrecords.New()
	queued := insert(t, s, 1)
	if err := s.EndIn(queued.ID, scheduler.End{Result: scheduler.ResultOK}); !errors.Is(err, memrecords.ErrNotRunning) {
		t.Errorf("EndIn(a queued record) = %v, want ErrNotRunning", err)
	}
	if err := s.EndIn(id(99), scheduler.End{Result: scheduler.ResultOK}); !errors.Is(err, memrecords.ErrNotRunning) {
		t.Errorf("EndIn(an unknown id) = %v, want ErrNotRunning", err)
	}

	running := start(t, s, insert(t, s, 2))
	if err := s.EndIn(running.ID, scheduler.End{Result: scheduler.ResultOK}); err != nil {
		t.Fatalf("EndIn(a running record) = %v", err)
	}
	got, err := s.End(t.Context(), running.ID, scheduler.End{Result: scheduler.ResultFailed})
	if err != nil || got.End == nil || got.End.Result != scheduler.ResultOK {
		t.Errorf("End after EndIn = %+v, %v; want the end written in the commit, ok", got.End, err)
	}
	if err := s.EndIn(running.ID, scheduler.End{Result: scheduler.ResultFailed}); !errors.Is(err, memrecords.ErrNotRunning) {
		t.Errorf("EndIn(an ended record) = %v, want ErrNotRunning", err)
	}
	if got, _, _ := s.Get(t.Context(), queued.ID); got.State != scheduler.StateQueued || got.End != nil {
		t.Errorf("the refused record = state %q end %+v; want it queued, unended", got.State, got.End)
	}
}

func TestCapacity(t *testing.T) {
	s := memrecords.New()
	s.Capacity(1)
	key := &scheduler.Key{Credential: "c", Row: "r", Key: "k"}
	first, _, err := s.Insert(t.Context(), scheduler.Record{ID: id(1), State: scheduler.StateQueued}, key)
	if err != nil {
		t.Fatalf("Insert under the bound = %v", err)
	}
	if _, _, err := s.Insert(t.Context(), scheduler.Record{ID: id(2), State: scheduler.StateQueued}, nil); !errors.Is(err, scheduler.ErrCapacity) {
		t.Errorf("Insert at the bound = %v, want ErrCapacity", err)
	}
	if got, replayed, err := s.Insert(t.Context(), scheduler.Record{ID: id(3)}, key); err != nil || !replayed || got.ID != first.ID {
		t.Errorf("a keyed resend at the bound = %s replayed %v, %v; want the stored record", got.ID, replayed, err)
	}
	s.Capacity(0)
	insert(t, s, 4)
}

// TestStaleAnchorIsRefused sends a cursor the store answered with its anchor
// replaced by an id the store never held, every other field as answered, so
// only the anchor lookup can refuse it.
func TestStaleAnchorIsRefused(t *testing.T) {
	s := memrecords.New()
	for n := 1; n <= 2; n++ {
		running := start(t, s, insert(t, s, n))
		if err := s.EndIn(running.ID, scheduler.End{Result: scheduler.ResultOK}); err != nil {
			t.Fatalf("EndIn(%d) = %v", n, err)
		}
	}
	l, err := s.History(t.Context(), nil, scheduler.Page{Limit: 1})
	if err != nil || l.NextCursor == "" {
		t.Fatalf("History(Limit 1) = next cursor %q, %v; want one", l.NextCursor, err)
	}
	stale := l.NextCursor[:len(l.NextCursor)-32] + string(id(999))
	if _, err := s.History(t.Context(), nil, scheduler.Page{Cursor: stale, Limit: 1}); !errors.Is(err, scheduler.ErrCursorInvalid) {
		t.Errorf("History(a cursor anchored at an id the store never held) = %v, want an error matching ErrCursorInvalid", err)
	}
}

func TestPutUnknownAndCursor(t *testing.T) {
	s := memrecords.New()
	if err := s.Put(t.Context(), scheduler.Record{ID: id(1)}); !errors.Is(err, scheduler.ErrUnknownJob) {
		t.Errorf("Put(an unknown id) = %v, want ErrUnknownJob", err)
	}
	if _, err := s.History(t.Context(), nil, scheduler.Page{Cursor: "nope", Limit: 1}); !errors.Is(err, scheduler.ErrCursorInvalid) {
		t.Errorf("History(an unknown cursor) = %v, want ErrCursorInvalid", err)
	}
	first := start(t, s, insert(t, s, 2))
	if err := s.EndIn(first.ID, scheduler.End{Result: scheduler.ResultOK}); err != nil {
		t.Fatalf("EndIn = %v", err)
	}
	second := start(t, s, insert(t, s, 3))
	if err := s.EndIn(second.ID, scheduler.End{Result: scheduler.ResultOK}); err != nil {
		t.Fatalf("EndIn = %v", err)
	}
	l, err := s.History(t.Context(), nil, scheduler.Page{Limit: 1})
	if err != nil || l.NextCursor == "" {
		t.Fatalf("History(Limit 1) = next cursor %q, %v; want one", l.NextCursor, err)
	}
	oldest := l.NextCursor[:len(l.NextCursor)-32] + string(first.ID)
	if _, err := s.History(t.Context(), nil, scheduler.Page{Cursor: oldest, Limit: 1}); !errors.Is(err, scheduler.ErrCursorInvalid) {
		t.Errorf("History(a next cursor naming the oldest ended record) = %v, want ErrCursorInvalid", err)
	}
	if _, err := s.History(t.Context(), nil, scheduler.Page{}); !errors.Is(err, memrecords.ErrLimit) {
		t.Errorf("History(Limit 0) = %v, want ErrLimit", err)
	}
}
