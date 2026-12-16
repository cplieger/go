package health

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// gatedHandler is a slog.Handler that holds record number n (from 1) while
// gates[n] is open, after closing entered[n], and keeps every record. With
// holdEnabled it also holds its first Enabled call. It holds no lock while a
// call waits, so other records pass a held one.
type gatedHandler struct {
	gates      map[int]chan struct{}
	entered    map[int]chan struct{}
	enabled    chan struct{} // closed when the first Enabled call waits
	release    chan struct{} // ends that wait; nil holds no Enabled call
	mu         *sync.Mutex
	recs       *[]slog.Record
	n, enCalls *int
}

func newGatedHandler(ns ...int) gatedHandler {
	h := gatedHandler{
		gates:   map[int]chan struct{}{},
		entered: map[int]chan struct{}{},
		mu:      &sync.Mutex{},
		recs:    &[]slog.Record{},
		n:       new(int),
		enCalls: new(int),
	}
	for _, n := range ns {
		h.gates[n], h.entered[n] = make(chan struct{}), make(chan struct{})
	}
	return h
}

// holdEnabled makes h hold its first Enabled call until release is closed.
func (h gatedHandler) holdEnabled() gatedHandler {
	h.enabled, h.release = make(chan struct{}), make(chan struct{})
	return h
}

// openAll releases every wait still held, for cleanup.
func (h gatedHandler) openAll() {
	gates := slices.Collect(maps.Values(h.gates))
	if h.release != nil {
		gates = append(gates, h.release)
	}
	for _, g := range gates {
		select {
		case <-g:
		default:
			close(g)
		}
	}
}

func (h gatedHandler) Enabled(context.Context, slog.Level) bool {
	if h.release == nil {
		return true
	}
	h.mu.Lock()
	*h.enCalls++
	first := *h.enCalls == 1
	h.mu.Unlock()
	if first {
		close(h.enabled)
		<-h.release
	}
	return true
}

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

func notClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
		t.Fatal(what)
	default:
	}
}

// TestOverlappingWritesLogTheirOwnLines pins that each call writes its own
// lines and waits for them only: while Set(true)'s line is held in the
// handler, BeginDrain turns the verdict unhealthy and its own line reaches
// the handler. Neither call returns before its own line is written, and each
// line carries the time of its change.
func TestOverlappingWritesLogTheirOwnLines(t *testing.T) {
	c := useClock(t)
	h := newGatedHandler(1, 2)
	st := NewStatus(WithLogger(slog.New(h)))
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait) // after the gates open: cleanups run last first
	t.Cleanup(h.openAll)
	setDone, drainDone := make(chan struct{}), make(chan struct{})
	wg.Go(func() {
		st.Set(true)
		close(setDone)
	})
	waitClosed(t, h.entered[1], "Set(true) wrote no line")
	c.advance(time.Second)
	wg.Go(func() {
		st.BeginDrain()
		close(drainDone)
	})
	waitClosed(t, h.entered[2], "BeginDrain's line waited behind Set(true)'s")
	if st.Healthy() {
		t.Error("BeginDrain wrote its line before the verdict turned unhealthy")
	}
	if code, _ := reasons(t, CheckHandler(Check{Signal: st, Reason: "draining"})); code != http.StatusServiceUnavailable {
		t.Errorf("CheckHandler while both lines are held = %d, want 503", code)
	}
	notClosed(t, setDone, "Set(true) returned before its own line was written")
	notClosed(t, drainDone, "BeginDrain returned before its own line was written")
	close(h.gates[2])
	waitClosed(t, drainDone, "BeginDrain did not return once its own line was written")
	notClosed(t, setDone, "Set(true) returned with its own line still held")
	close(h.gates[1])
	waitClosed(t, setDone, "Set(true) did not return once its own line was written")
	got := h.kept()
	if len(got) != 2 || attr(got[0], "draining") != true || attr(got[1], "healthy") != true {
		t.Fatalf("records %v, want BeginDrain's line, then Set(true)'s", got)
	}
	if !got[1].Time.Equal(epoch) || !got[0].Time.Equal(epoch.Add(time.Second)) {
		t.Errorf("healthy line at %v, drain line at %v, want %v and a second later: the time of each change", got[1].Time, got[0].Time, epoch)
	}
}

// TestEnabledRunsOutsideTheLock pins that the handler's Enabled is called
// after the write's lock is released: while Set(true)'s Enabled call is
// held, BeginDrain lands and returns.
func TestEnabledRunsOutsideTheLock(t *testing.T) {
	h := newGatedHandler().holdEnabled()
	st := NewStatus(WithLogger(slog.New(h)))
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	t.Cleanup(h.openAll)
	wg.Go(func() { st.Set(true) })
	waitClosed(t, h.enabled, "Set(true) never asked the handler")
	drainDone := make(chan struct{})
	wg.Go(func() {
		st.BeginDrain()
		close(drainDone)
	})
	waitClosed(t, drainDone, "BeginDrain waited for another call's Enabled")
	if st.Healthy() {
		t.Error("the verdict is healthy after BeginDrain")
	}
}

// TestStatusLinesKeepTheTimeOfTheirChange pins that a line is stamped when
// its change is recorded, not when it is written: the owner's stall line
// holds the tick's Status line back while the clock moves, and the Status
// line still carries the tick's time.
func TestStatusLinesKeepTheTimeOfTheirChange(t *testing.T) {
	c := useClock(t)
	statusH, loopH := newGatedHandler(), newGatedHandler(1)
	st := NewStatus(WithLogger(slog.New(statusH)))
	st.Set(true)
	l, err := NewLoops(st, LoopsOptions{Logger: slog.New(loopH)})
	if err != nil {
		t.Fatal(err)
	}
	lp, err := l.Add("worker", Lease{Interval: time.Second, Cycles: 3})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lp.ticker.Stop)
	lp.Beat()
	c.advance(time.Minute)
	tick := c.now()
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	t.Cleanup(loopH.openAll)
	done := make(chan struct{})
	wg.Go(func() {
		l.set([]*Loop{lp}, make([]time.Time, 1))
		close(done)
	})
	waitClosed(t, loopH.entered[1], "the owner wrote no stall line")
	c.advance(5 * time.Second)
	close(loopH.gates[1])
	waitClosed(t, done, "the tick did not finish")
	got := statusH.kept()
	if len(got) != 2 || attr(got[1], "healthy") != false || !got[1].Time.Equal(tick) {
		t.Fatalf("Status records %v, want the tick's unhealthy line stamped %v", got, tick)
	}
}

// TestBeginDrainRemovesTheMarkerBeforeItLogs pins that the marker removal is
// tried before BeginDrain writes its line: while that line is held, the
// marker is already gone.
func TestBeginDrainRemovesTheMarkerBeforeItLogs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.healthy")
	h := newGatedHandler(2)
	st := NewStatus(WithLogger(slog.New(h)), WithMarker(path))
	st.Set(true)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("marker after Set(true): %v", err)
	}
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	t.Cleanup(h.openAll)
	wg.Go(st.BeginDrain)
	waitClosed(t, h.entered[2], "BeginDrain wrote no line")
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("marker while BeginDrain's line is held: %v, want it removed", err)
	}
}

// TestHandlerMayWriteItsOwnStatus pins that a handler can call back into
// the Status whose line it is handling: no lock is held while a line is
// written. A regression parks the worker; the test still fails at its
// deadline.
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
	waitClosed(t, done, "a handler that calls BeginDrain on its own Status deadlocked")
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

// errHandlerPanic is the value panicOnce panics with.
var errHandlerPanic = errors.New("handler panic")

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
		panic(errHandlerPanic)
	}
	*h.recs = append(*h.recs, r)
	return nil
}

func (h panicOnce) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h panicOnce) WithGroup(string) slog.Handler      { return h }

// recovered runs f and returns what it panicked with.
func recovered(f func()) (v any) {
	defer func() { v = recover() }()
	f()
	return nil
}

// TestHandlerPanicStaysWithItsCall pins that a handler's panic reaches the
// call whose line it was writing and ends that call's lines only: the next
// write logs its own lines, and none of the panicked call's.
func TestHandlerPanicStaysWithItsCall(t *testing.T) {
	var recs []slog.Record
	h := panicOnce{recs: &recs, mu: &sync.Mutex{}, hit: new(bool)}
	path := filepath.Join(t.TempDir(), "app.healthy")
	st := NewStatus(WithLogger(slog.New(h)), WithMarker(path))
	blockMarker(t, path)
	if v := recovered(func() { st.Set(true) }); v != errHandlerPanic {
		t.Fatalf("Set(true) panicked with %v, want the handler's panic", v)
	}
	if !st.Healthy() {
		t.Error("the verdict did not land before the panicking line")
	}
	st.Set(false)
	st.Set(false)
	if len(recs) != 2 || recs[0].Message != "health state changed" || attr(recs[0], "healthy") != false ||
		recs[1].Message != "failed to remove health marker" {
		t.Errorf("records %v, want Set(false)'s own change (healthy=false) and marker warning only", recs)
	}
}

// errMarkerPanic is the value the marker's clock panics with.
var errMarkerPanic = errors.New("marker clock panic")

// TestMarkerPanicDropsItsCallsLines pins the policy for a panic inside the
// marker write: it reaches the call, releases the lock and drops that call's
// lines, so the next call logs only its own.
func TestMarkerPanicDropsItsCallsLines(t *testing.T) {
	c := useClock(t)
	var armed atomic.Bool
	now = func() time.Time {
		if pc, _, _, ok := runtime.Caller(1); ok && strings.Contains(runtime.FuncForPC(pc).Name(), "(*marker)") && armed.CompareAndSwap(true, false) {
			panic(errMarkerPanic)
		}
		return c.now()
	}
	h := newGatedHandler()
	path := filepath.Join(t.TempDir(), "app.healthy")
	st := NewStatus(WithLogger(slog.New(h)), WithMarker(path))
	blockMarker(t, path)
	armed.Store(true)
	if v := recovered(func() { st.Set(true) }); v != errMarkerPanic {
		t.Fatalf("Set(true) panicked with %v, want the marker's panic", v)
	}
	if !st.Healthy() {
		t.Error("the verdict did not land before the marker write")
	}
	done := make(chan struct{})
	go func() {
		st.Set(false)
		close(done)
	}()
	waitClosed(t, done, "the lock was not released after the marker's panic")
	got := h.kept()
	if len(got) != 2 || attr(got[0], "healthy") != false || got[1].Message != "failed to remove health marker" {
		t.Errorf("records %v, want Set(false)'s change (healthy=false) and its marker warning only", got)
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
	if len(first) != 1 || len(second) != 1 {
		t.Fatalf("defaults got %d and %d records, want one each", len(first), len(second))
	}
	got := []string{first[0].Message, second[0].Message}
	slices.Sort(got)
	if want := []string{"failed to create health marker", "health state changed"}; !slices.Equal(got, want) {
		t.Errorf("messages %q, want %q", got, want)
	}
}

// TestStatusLinesCarryTheirSource pins that a handler with AddSource gets a
// source for the Status's lines, inside this package, as Logger.Log gives.
func TestStatusLinesCarryTheirSource(t *testing.T) {
	var buf bytes.Buffer
	st := NewStatus(WithLogger(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{AddSource: true}))))
	st.Set(true)
	var rec struct {
		Source struct {
			Function string `json:"function"`
			File     string `json:"file"`
		} `json:"source"`
	}
	if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
		t.Fatalf("log line %q: %v", buf.String(), err)
	}
	if !strings.Contains(rec.Source.Function, "health") || filepath.Base(rec.Source.File) != "status.go" {
		t.Errorf("source %+v, want a function in status.go of this package", rec.Source)
	}
}
