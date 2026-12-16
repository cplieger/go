package health

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// gatedHandler is a slog.Handler that holds record number n (from 1) while
// gates[n] is open, after closing entered[n], and keeps every record. It
// holds no lock while a record waits, so other records pass a held one.
type gatedHandler struct {
	gates   map[int]chan struct{}
	entered map[int]chan struct{}
	mu      *sync.Mutex
	recs    *[]slog.Record
	n       *int
}

func newGatedHandler(ns ...int) gatedHandler {
	h := gatedHandler{
		gates:   map[int]chan struct{}{},
		entered: map[int]chan struct{}{},
		mu:      &sync.Mutex{},
		recs:    &[]slog.Record{},
		n:       new(int),
	}
	for _, n := range ns {
		h.gates[n], h.entered[n] = make(chan struct{}), make(chan struct{})
	}
	return h
}

func (gatedHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h gatedHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	*h.n++
	n := *h.n
	h.mu.Unlock()
	if g, ok := h.gates[n]; ok {
		close(h.entered[n])
		<-g
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	*h.recs = append(*h.recs, r.Clone())
	return nil
}

func (h gatedHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h gatedHandler) WithGroup(string) slog.Handler      { return h }

// kept returns the records h has kept so far.
func (h gatedHandler) kept() []slog.Record {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(*h.recs)
}

func attr(r slog.Record, key string) any {
	var v any
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == key {
			v = a.Value.Any()
			return false
		}
		return true
	})
	return v
}

// TestOverlappingWritesLogTheirOwnLines pins that each call writes its own
// lines and waits for them only: while Set(true)'s line is held in the
// handler, BeginDrain turns the verdict unhealthy, writes its own line and
// returns, and Set(true) has not returned. Once released, Set(true) returns,
// and each line carries the time of its change.
func TestOverlappingWritesLogTheirOwnLines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newGatedHandler(1)
		st := NewStatus(WithLogger(slog.New(h)))
		setDone := make(chan struct{})
		go func() {
			st.Set(true)
			close(setDone)
		}()
		synctest.Wait()
		select {
		case <-h.entered[1]:
		default:
			t.Fatal("Set(true) wrote no line")
		}
		time.Sleep(time.Second) // the drain's change comes a second after the healthy one
		st.BeginDrain()
		if st.Healthy() {
			t.Error("BeginDrain returned with the verdict still healthy")
		}
		if code, _ := reasons(t, CheckHandler(Check{Signal: st, Reason: "draining"})); code != http.StatusServiceUnavailable {
			t.Errorf("CheckHandler while Set(true)'s line is held = %d, want 503", code)
		}
		synctest.Wait()
		select {
		case <-setDone:
			t.Fatal("Set(true) returned before its own line was written")
		default:
		}
		close(h.gates[1])
		<-setDone
		got := h.kept()
		if len(got) != 2 || attr(got[0], "draining") != true || attr(got[1], "healthy") != true {
			t.Fatalf("records %v, want BeginDrain's line, then Set(true)'s", got)
		}
		if !got[0].Time.After(got[1].Time) {
			t.Errorf("drain line at %v, healthy line at %v: each line must carry the time of its change", got[0].Time, got[1].Time)
		}
	})
}

// TestBeginDrainRemovesTheMarkerBeforeItLogs pins that the marker removal is
// tried before BeginDrain writes its line: while that line is held, the
// marker is already gone.
func TestBeginDrainRemovesTheMarkerBeforeItLogs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "app.healthy")
		h := newGatedHandler(2)
		st := NewStatus(WithLogger(slog.New(h)), WithMarker(path))
		st.Set(true)
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("marker after Set(true): %v", err)
		}
		done := make(chan struct{})
		go func() {
			st.BeginDrain()
			close(done)
		}()
		synctest.Wait()
		select {
		case <-h.entered[2]:
		default:
			t.Fatal("BeginDrain wrote no line")
		}
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("marker while BeginDrain's line is held: %v, want it removed", err)
		}
		close(h.gates[2])
		<-done
	})
}

// TestHandlerMayWriteItsOwnStatus pins that a handler can call back into
// the Status whose line it is handling: no lock is held while a line is
// written.
func TestHandlerMayWriteItsOwnStatus(t *testing.T) {
	var st *Status
	var called atomic.Bool
	st = NewStatus(WithLogger(slog.New(callbackHandler{f: func() {
		if called.CompareAndSwap(false, true) {
			st.BeginDrain()
		}
	}})))
	done := make(chan struct{})
	go func() {
		st.Set(true)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("a handler that calls BeginDrain on its own Status deadlocked")
	}
	if st.Healthy() {
		t.Error("the handler's BeginDrain did not land")
	}
}

// callbackHandler runs f on each record.
type callbackHandler struct{ f func() }

func (callbackHandler) Enabled(context.Context, slog.Level) bool    { return true }
func (h callbackHandler) Handle(context.Context, slog.Record) error { h.f(); return nil }
func (h callbackHandler) WithAttrs([]slog.Attr) slog.Handler        { return h }
func (h callbackHandler) WithGroup(string) slog.Handler             { return h }

// panicOnce is a slog.Handler that panics on its first record and keeps the
// rest.
type panicOnce struct {
	recs *[]slog.Record
	mu   *sync.Mutex
	hit  *bool
}

func (panicOnce) Enabled(context.Context, slog.Level) bool { return true }

func (h panicOnce) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !*h.hit {
		*h.hit = true
		panic("handler")
	}
	*h.recs = append(*h.recs, r)
	return nil
}

func (h panicOnce) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h panicOnce) WithGroup(string) slog.Handler      { return h }

// TestHandlerPanicStaysWithItsCall pins that a handler's panic reaches the
// call whose line it was writing and ends that call's lines only: the next
// write logs its own lines, and none of the panicked call's.
func TestHandlerPanicStaysWithItsCall(t *testing.T) {
	var recs []slog.Record
	h := panicOnce{recs: &recs, mu: &sync.Mutex{}, hit: new(bool)}
	path := filepath.Join(t.TempDir(), "app.healthy")
	st := NewStatus(WithLogger(slog.New(h)), WithMarker(path))
	blockMarker(t, path)
	func() {
		defer func() {
			if recover() == nil {
				t.Error("Set(true) did not panic through the handler")
			}
		}()
		st.Set(true)
	}()
	if !st.Healthy() {
		t.Error("the verdict did not land before the panicking line")
	}
	st.Set(false)
	st.Set(false)
	var got []string
	for _, r := range recs {
		got = append(got, r.Message)
	}
	if want := []string{"health state changed", "failed to remove health marker"}; !slices.Equal(got, want) {
		t.Errorf("messages %q, want %q: Set(false)'s own change and marker warning only", got, want)
	}
}

// switchingHandler keeps each record, then installs next as slog's default.
type switchingHandler struct {
	recs *[]slog.Record
	next *slog.Logger
}

func (switchingHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h switchingHandler) Handle(_ context.Context, r slog.Record) error {
	*h.recs = append(*h.recs, r)
	if h.next != nil {
		slog.SetDefault(h.next)
	}
	return nil
}

func (h switchingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h switchingHandler) WithGroup(string) slog.Handler      { return h }

// TestNoLoggerReadsTheDefaultPerLine pins that a Status without a logger
// writes each line to slog.Default as it is at that line: a call that logs
// two lines sends the second to a default the first installed.
func TestNoLoggerReadsTheDefaultPerLine(t *testing.T) {
	captureLogs(t) // restores slog's default and the log package after the test
	var first, second []slog.Record
	slog.SetDefault(slog.New(switchingHandler{recs: &first, next: slog.New(switchingHandler{recs: &second})}))
	path := filepath.Join(t.TempDir(), "app.healthy")
	st := NewStatus(WithMarker(path))
	blockMarker(t, path)
	st.Set(true)
	if len(first) != 1 || first[0].Message != "health state changed" {
		t.Errorf("first default got %v, want the change line", first)
	}
	if len(second) != 1 || second[0].Message != "failed to create health marker" {
		t.Errorf("second default got %v, want the marker warning", second)
	}
}
