package memstore_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/scheduler/v3"
	"github.com/cplieger/go/scheduler/v3/internal/memstore"
)

func id(n int) scheduler.ID { return scheduler.ID(fmt.Sprintf("%032x", n)) }

func insert(t *testing.T, s *memstore.Store, n int) scheduler.Record {
	t.Helper()
	r, _, err := s.Insert(t.Context(), scheduler.Record{ID: id(n), Kind: "scan", State: scheduler.StateQueued, Rev: 1}, nil)
	if err != nil {
		t.Fatalf("Insert(%d) = %v", n, err)
	}
	return r
}

func start(t *testing.T, s *memstore.Store, r scheduler.Record, lines ...scheduler.Line) scheduler.Record {
	t.Helper()
	r.State, r.StartedAt, r.Lines = scheduler.StateRunning, time.Now(), lines
	if err := s.Put(t.Context(), r); err != nil {
		t.Fatalf("Put = %v", err)
	}
	return r
}

func TestCrashAndReopen(t *testing.T) {
	s := memstore.New()
	queued := insert(t, s, 1)
	running := start(t, s, insert(t, s, 2),
		scheduler.Line{State: scheduler.LineDone},
		scheduler.Line{State: scheduler.LineRunning},
		scheduler.Line{State: scheduler.LineQueued},
		scheduler.Line{State: scheduler.LineSkipped, Reason: "nothing_found"},
	)
	ended := start(t, s, insert(t, s, 3))
	if _, err := s.End(t.Context(), ended.ID, scheduler.End{Result: scheduler.ResultOK}); err != nil {
		t.Fatalf("End = %v", err)
	}

	c := s.Crash()
	c.Reopen()

	for name, rid := range map[string]scheduler.ID{"queued": queued.ID, "running": running.ID} {
		got, ok, err := c.Get(t.Context(), rid)
		if err != nil || !ok || got.State != scheduler.StateEnded || got.End == nil || got.End.Result != scheduler.ResultInterrupted {
			t.Errorf("the %s record after Reopen = state %q end %+v; want ended interrupted", name, got.State, got.End)
		}
	}
	got, _, _ := c.Get(t.Context(), running.ID)
	want := []scheduler.Line{
		{State: scheduler.LineDone},
		{State: scheduler.LineReview, Reason: scheduler.ReasonInterrupted},
		{State: scheduler.LineReview, Reason: scheduler.ReasonInterrupted},
		{State: scheduler.LineSkipped, Reason: "nothing_found"},
	}
	if len(got.Lines) != len(want) {
		t.Fatalf("lines after Reopen = %+v, want %+v", got.Lines, want)
	}
	for i := range want {
		if got.Lines[i].State != want[i].State || got.Lines[i].Reason != want[i].Reason {
			t.Errorf("line %d after Reopen = %+v, want %+v", i, got.Lines[i], want[i])
		}
	}
	if got, _, _ := c.Get(t.Context(), ended.ID); got.End == nil || got.End.Result != scheduler.ResultOK {
		t.Errorf("the ended record after Reopen = %+v, want its own ok end", got.End)
	}
	if got, _, _ := s.Get(t.Context(), running.ID); got.State != scheduler.StateRunning {
		t.Errorf("the store Crash copied = state %q, want it still running", got.State)
	}
}

func TestCapacity(t *testing.T) {
	s := memstore.New()
	s.Capacity(1)
	insert(t, s, 1)
	if _, _, err := s.Insert(t.Context(), scheduler.Record{ID: id(2), State: scheduler.StateQueued}, nil); !errors.Is(err, scheduler.ErrCapacity) {
		t.Errorf("Insert at the bound = %v, want ErrCapacity", err)
	}
	if n := len(s.All()); n != 1 {
		t.Errorf("records at the bound = %d, want 1", n)
	}
	s.Capacity(0)
	insert(t, s, 3)
	if n := len(s.All()); n != 2 {
		t.Errorf("records with the bound lifted = %d, want 2", n)
	}
}

func TestFail(t *testing.T) {
	boom := errors.New("boom")
	s := memstore.New()
	r := insert(t, s, 1)
	// Each call writes nothing when it succeeds, so the store must end as it began.
	for op, call := range map[memstore.Op]func() error{
		memstore.OpInsert: func() error {
			_, _, err := s.Insert(t.Context(), scheduler.Record{ID: r.ID}, nil)
			return err
		},
		memstore.OpPut: func() error { return s.Put(t.Context(), scheduler.Record{ID: id(99)}) },
		memstore.OpEnd: func() error {
			_, err := s.End(t.Context(), id(99), scheduler.End{Result: scheduler.ResultOK})
			return err
		},
		memstore.OpGet: func() error {
			_, _, err := s.Get(t.Context(), r.ID)
			return err
		},
		memstore.OpByKey: func() error {
			_, _, err := s.ByKey(t.Context(), "c", "r", "k")
			return err
		},
		memstore.OpDismiss: func() error { return s.Dismiss(t.Context(), r.ID, 0) },
		memstore.OpLive: func() error {
			_, err := s.Live(t.Context(), time.Now())
			return err
		},
		memstore.OpHistory: func() error {
			_, err := s.History(t.Context(), "", scheduler.Page{Limit: 1})
			return err
		},
		memstore.OpLastEnds: func() error {
			_, err := s.LastEnds(t.Context())
			return err
		},
	} {
		s.Fail(op, boom)
		if err := call(); !errors.Is(err, boom) {
			t.Errorf("%s with a failure set = %v, want it", op, err)
		}
		s.Fail(op, nil)
		before := s.Count(op)
		_ = call()
		if s.Count(op) != before+1 {
			t.Errorf("Count(%s) did not move on a call", op)
		}
	}
	if got := s.All(); len(got) != 1 || got[0].State != scheduler.StateQueued {
		t.Errorf("after the calls the store holds %+v, want the one queued record", got)
	}
}

// cutEnd is an end CloseEnd cuts: one reason past the 32 it keeps.
func cutEnd() scheduler.End {
	e := scheduler.End{Result: scheduler.ResultFailed}
	for i := range 33 {
		e.Reasons = append(e.Reasons, scheduler.Reason{Code: fmt.Sprintf("reason_%02d", i)})
	}
	return e
}

// capture is a slog.Handler holding every record written to it.
type capture struct {
	mu   sync.Mutex
	recs []slog.Record
}

func (c *capture) Enabled(context.Context, slog.Level) bool { return true }

func (c *capture) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.recs = append(c.recs, r.Clone())
	return nil
}

func (c *capture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *capture) WithGroup(string) slog.Handler      { return c }

// lines answers each held record's message and attributes.
func (c *capture) lines() []map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]map[string]string, 0, len(c.recs))
	for _, r := range c.recs {
		line := map[string]string{"msg": r.Message}
		r.Attrs(func(a slog.Attr) bool {
			line[a.Key] = a.Value.String()
			return true
		})
		out = append(out, line)
	}
	return out
}

func TestDuplicateInsertOmitsTheID(t *testing.T) {
	s := memstore.New()
	r := insert(t, s, 1)
	_, _, err := s.Insert(t.Context(), scheduler.Record{ID: r.ID, Kind: "scan", State: scheduler.StateQueued}, nil)
	const want = "memstore: duplicate id"
	if err == nil || err.Error() != want {
		t.Errorf("a second Insert of %s = %v, want the fixed %q", r.ID, err, want)
	}
}

func TestCutLogOmitsTheID(t *testing.T) {
	c := &capture{}
	s := memstore.New()
	s.Logger(slog.New(c))
	running := start(t, s, insert(t, s, 1))
	if err := s.EndIn(running.ID, cutEnd()); err != nil {
		t.Fatalf("EndIn = %v", err)
	}
	lines := c.lines()
	if len(lines) != 1 {
		t.Fatalf("the cut wrote %d log lines, want the one ERROR line: %v", len(lines), lines)
	}
	line := lines[0]
	if line["msg"] != "job end cut to its bounds" || line["reasons_dropped"] != "1" || line["facts_bytes"] != "0" {
		t.Errorf("the cut line = %v, want the cut message with reasons_dropped 1 and facts_bytes 0", line)
	}
	for key, value := range line {
		if strings.Contains(value, string(running.ID)) {
			t.Errorf("the cut line's %s attribute = %q, which publishes the record's id", key, value)
		}
	}
}

func TestInsertRefusesAnIDOutsideTheGrammar(t *testing.T) {
	s := memstore.New()
	for name, bad := range map[string]scheduler.ID{
		"an empty id":          "",
		"31 hex digits":        scheduler.ID(strings.Repeat("a", 31)),
		"33 hex digits":        scheduler.ID(strings.Repeat("a", 33)),
		"uppercase hex":        scheduler.ID(strings.ToUpper(string(id(255)))),
		"a 1,024-byte id":      scheduler.ID(strings.Repeat("b", 1024)),
		"32 bytes outside hex": scheduler.ID(strings.Repeat("z", 32)),
	} {
		_, _, err := s.Insert(t.Context(), scheduler.Record{ID: bad, Kind: "scan", State: scheduler.StateQueued}, nil)
		if !errors.Is(err, memstore.ErrID) {
			t.Errorf("Insert(%s) = %v, want an error matching ErrID", name, err)
		}
		if bad != "" && err != nil && strings.Contains(err.Error(), string(bad)) {
			t.Errorf("Insert(%s) = %q, which publishes the id it refused", name, err)
		}
	}
	if n := len(s.All()); n != 0 {
		t.Errorf("after the refusals the store holds %d records, want none", n)
	}
}

func TestKeyWindowExpires(t *testing.T) {
	t.Run("a one-minute window stops replaying after the minute", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) { keyWindow(t, time.Minute, 2*time.Minute, false) })
	})
	t.Run("a zero window still replays after an hour", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) { keyWindow(t, 0, time.Hour, true) })
	})
}

// keyWindow inserts and ends a job under a key of window, waits, and wants
// the key to replay only while its window holds.
func keyWindow(t *testing.T, window, wait time.Duration, replay bool) {
	t.Helper()
	s := memstore.New()
	key := &scheduler.Key{Credential: "c", Row: "scan.start", Key: "k1", Window: window}
	first, _, err := s.Insert(t.Context(), scheduler.Record{ID: id(1), Kind: "scan", State: scheduler.StateQueued}, key)
	if err != nil {
		t.Fatalf("Insert = %v", err)
	}
	running := start(t, s, first)
	if _, err := s.End(t.Context(), running.ID, scheduler.End{Result: scheduler.ResultOK}); err != nil {
		t.Fatalf("End = %v", err)
	}

	time.Sleep(wait)
	if _, found, err := s.ByKey(t.Context(), "c", "scan.start", "k1"); found != replay || err != nil {
		t.Errorf("ByKey %v into a %v window = found %v, %v; want found %v", wait, window, found, err, replay)
	}
	got, replayed, err := s.Insert(t.Context(), scheduler.Record{ID: id(2), Kind: "scan", State: scheduler.StateQueued}, key)
	if err != nil {
		t.Fatalf("Insert %v into a %v window = %v", wait, window, err)
	}
	want := id(2)
	if replay {
		want = first.ID
	}
	if replayed != replay || got.ID != want {
		t.Errorf("Insert %v into a %v window = id %s replayed %v; want id %s, %v", wait, window, got.ID, replayed, want, replay)
	}
}

// reentrant is a slog.Handler that reads the store it logs for, so it
// deadlocks on any lock EndIn still holds when it logs.
type reentrant struct {
	s    *memstore.Store
	id   scheduler.ID
	read bool
}

func (h *reentrant) Enabled(context.Context, slog.Level) bool { return true }

func (h *reentrant) Handle(context.Context, slog.Record) error {
	h.s.Count(memstore.OpGet)
	_, _, err := h.s.Get(context.Background(), h.id)
	h.read = err == nil
	return nil
}

func (h *reentrant) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *reentrant) WithGroup(string) slog.Handler      { return h }

func TestEndInLogsOffTheMutex(t *testing.T) {
	s := memstore.New()
	running := start(t, s, insert(t, s, 1))
	h := &reentrant{s: s, id: running.ID}
	s.Logger(slog.New(h))

	done := make(chan error, 1)
	go func() { done <- s.EndIn(running.ID, cutEnd()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("EndIn = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("EndIn logged while holding the store mutex")
	}
	if !h.read {
		t.Error("the logger did not read the cut record, so the case proves nothing")
	}
}

func TestLoggerNilFallsBack(t *testing.T) {
	c := &capture{}
	held := slog.Default()
	slog.SetDefault(slog.New(c))
	t.Cleanup(func() { slog.SetDefault(held) })

	s := memstore.New()
	s.Logger(nil)
	running := start(t, s, insert(t, s, 1))
	if err := s.EndIn(running.ID, cutEnd()); err != nil {
		t.Fatalf("EndIn after Logger(nil) = %v", err)
	}
	lines := c.lines()
	if len(lines) != 1 || lines[0]["msg"] != "job end cut to its bounds" {
		t.Errorf("Logger(nil) then a cut wrote %v, want the cut line through slog.Default", lines)
	}
}
