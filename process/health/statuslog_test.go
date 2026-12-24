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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// gatedHandler is a slog.Handler that keeps every record. A record an arm
// call gated closes its gate's entered channel in Handle, then waits until
// the gate opens; holdEnabled gates the next Enabled call the same way. It
// holds no lock while a call waits, so other records pass a held one. Tests
// arm gates after their setup, so a line the setup writes never reaches one.
type gatedHandler struct {
	held    map[int]gate // by record number, counted from 1
	enabled *gate        // the next Enabled call waits on it
	gates   []gate       // every gate made, for openAll
	recs    []slog.Record
	mu      sync.Mutex
	n       int
}

// gate holds one call: entered closes when the call reaches it, which then
// waits for open, and with panics set panics with errHandlerPanic after.
type gate struct {
	entered, open chan struct{}
	panics        bool
}

// errHandlerPanic is the value a panicking gate panics with.
var errHandlerPanic = errors.New("handler panic")

func newGatedHandler() *gatedHandler { return &gatedHandler{held: map[int]gate{}} }

// arm holds the first record after those h has received or already holds.
func (h *gatedHandler) arm() gate { return h.hold(false) }

// armPanic is arm, with a Handle that panics once the gate opens.
func (h *gatedHandler) armPanic() gate { return h.hold(true) }

func (h *gatedHandler) hold(panics bool) gate {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := h.n + 1
	for h.held[n].open != nil {
		n++
	}
	h.held[n] = h.newGate(panics)
	return h.held[n]
}

// holdEnabled holds the next Enabled call.
func (h *gatedHandler) holdEnabled() gate {
	h.mu.Lock()
	defer h.mu.Unlock()
	g := h.newGate(false)
	h.enabled = &g
	return g
}

// newGate makes a gate openAll releases. Caller holds mu.
func (h *gatedHandler) newGate(panics bool) gate {
	g := gate{entered: make(chan struct{}), open: make(chan struct{}), panics: panics}
	h.gates = append(h.gates, g)
	return g
}

// openAll releases every wait still held, for cleanup.
func (h *gatedHandler) openAll() {
	h.mu.Lock()
	gates := slices.Clone(h.gates)
	h.mu.Unlock()
	for _, g := range gates {
		select {
		case <-g.open:
		default:
			close(g.open)
		}
	}
}

// wait runs g's hold: it signals entered, waits for open, then panics if g
// says so.
func (g gate) wait() {
	close(g.entered)
	<-g.open
	if g.panics {
		panic(errHandlerPanic)
	}
}

func (h *gatedHandler) Enabled(context.Context, slog.Level) bool {
	h.mu.Lock()
	g := h.enabled
	h.enabled = nil
	h.mu.Unlock()
	if g != nil {
		g.wait()
	}
	return true
}

func (h *gatedHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.n++
	g, held := h.held[h.n]
	h.mu.Unlock()
	if held {
		g.wait()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recs = append(h.recs, r.Clone())
	return nil
}

func (h *gatedHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *gatedHandler) WithGroup(string) slog.Handler      { return h }

// kept returns the records h has kept so far.
func (h *gatedHandler) kept() []slog.Record {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.recs)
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
	h := newGatedHandler()
	st := NewStatus(WithLogger(slog.New(h)))
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait) // after the gates open: cleanups run last first
	t.Cleanup(h.openAll)
	setLine, drainLine := h.arm(), h.arm()
	setDone, drainDone := make(chan struct{}), make(chan struct{})
	wg.Go(func() {
		st.Set(true)
		close(setDone)
	})
	waitClosed(t, setLine.entered, "Set(true) wrote no line")
	c.advance(time.Second)
	wg.Go(func() {
		st.BeginDrain()
		close(drainDone)
	})
	waitClosed(t, drainLine.entered, "BeginDrain's line waited behind Set(true)'s")
	if st.Healthy() {
		t.Error("BeginDrain wrote its line before the verdict turned unhealthy")
	}
	if code, _ := reasons(t, CheckHandler(Check{Signal: st, Reason: "draining"})); code != http.StatusServiceUnavailable {
		t.Errorf("CheckHandler while both lines are held = %d, want 503", code)
	}
	notClosed(t, setDone, "Set(true) returned before its own line was written")
	notClosed(t, drainDone, "BeginDrain returned before its own line was written")
	close(drainLine.open)
	waitClosed(t, drainDone, "BeginDrain did not return once its own line was written")
	notClosed(t, setDone, "Set(true) returned with its own line still held")
	close(setLine.open)
	waitClosed(t, setDone, "Set(true) did not return once its own line was written")
	got := h.kept()
	if len(got) != 2 || attr(got[0], "draining") != true || attr(got[1], "healthy") != true {
		t.Fatalf("records %v, want BeginDrain's line, then Set(true)'s", got)
	}
	if !got[1].Time.Equal(epoch) || !got[0].Time.Equal(epoch.Add(time.Second)) {
		t.Errorf("healthy line at %v, drain line at %v, want %v and a second later: the time of each change", got[1].Time, got[0].Time, epoch)
	}
}

// TestEachCallReturnsAfterItsOwnLine pins, for one writer, that Set and
// BeginDrain publish the verdict before their line reaches the handler and
// return only once that line is written. synctest.Wait shows the call still
// blocked while its line is held, so a call that wrote its line on another
// goroutine fails here.
func TestEachCallReturnsAfterItsOwnLine(t *testing.T) {
	for _, tc := range []struct {
		setup   func(*Status)
		call    func(*Status)
		name    string
		healthy bool
	}{
		{name: "Set", setup: func(*Status) {}, call: func(s *Status) { s.Set(true) }, healthy: true},
		{name: "BeginDrain", setup: func(s *Status) { s.Set(true) }, call: (*Status).BeginDrain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newGatedHandler()
				t.Cleanup(h.openAll)
				st := NewStatus(WithLogger(slog.New(h)))
				tc.setup(st)
				line := h.arm()
				done := make(chan struct{})
				go func() {
					tc.call(st)
					close(done)
				}()
				synctest.Wait()
				notClosed(t, done, "the call returned before its own line was written")
				select {
				case <-line.entered:
				default:
					t.Fatal("the call wrote no line")
				}
				if st.Healthy() != tc.healthy {
					t.Errorf("Healthy() = %v while the line is held, want %v: the verdict lands first", st.Healthy(), tc.healthy)
				}
				close(line.open)
				synctest.Wait()
				select {
				case <-done:
				default:
					t.Error("the call did not return once its own line was written")
				}
			})
		})
	}
}

// TestEnabledRunsOutsideTheLock pins that the handler's Enabled is called
// after the verdict lands and the write's lock is released: while
// Set(true)'s Enabled call is held, the verdict reads healthy, and
// BeginDrain lands and returns.
func TestEnabledRunsOutsideTheLock(t *testing.T) {
	h := newGatedHandler()
	st := NewStatus(WithLogger(slog.New(h)))
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	t.Cleanup(h.openAll)
	enabled := h.holdEnabled()
	wg.Go(func() { st.Set(true) })
	waitClosed(t, enabled.entered, "Set(true) never asked the handler")
	if !st.Healthy() {
		t.Error("Set(true) asked the handler before its verdict landed")
	}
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
	statusH, loopH := newGatedHandler(), newGatedHandler()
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
	stall := loopH.arm()
	done := make(chan struct{})
	wg.Go(func() {
		l.set([]*Loop{lp}, make([]time.Time, 1))
		close(done)
	})
	waitClosed(t, stall.entered, "the owner wrote no stall line")
	c.advance(5 * time.Second)
	close(stall.open)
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
	h := newGatedHandler()
	st := NewStatus(WithLogger(slog.New(h)), WithMarker(path))
	st.Set(true)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("marker after Set(true): %v", err)
	}
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	t.Cleanup(h.openAll)
	line := h.arm()
	wg.Go(st.BeginDrain)
	waitClosed(t, line.entered, "BeginDrain wrote no line")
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

// recovered runs f and returns what it panicked with.
func recovered(f func()) (v any) {
	defer func() { v = recover() }()
	f()
	return nil
}

// TestHandlerPanicStaysWithItsCall pins that a handler's panic reaches the
// call whose line it was writing and ends that call's lines only, while
// calls overlap: Set(true)'s first line is held, Set(false) writes its own
// lines and returns, then the held line panics. Only Set(true) recovers the
// panic, and its marker warning is never written.
func TestHandlerPanicStaysWithItsCall(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.healthy")
	h := newGatedHandler()
	st := NewStatus(WithLogger(slog.New(h)), WithMarker(path))
	blockMarker(t, path)
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	t.Cleanup(h.openAll)
	held := h.armPanic()
	first, second := make(chan any, 1), make(chan any, 1)
	wg.Go(func() { first <- recovered(func() { st.Set(true) }) })
	waitClosed(t, held.entered, "Set(true) wrote no line")
	wg.Go(func() { second <- recovered(func() { st.Set(false) }) })
	if v := waitValue(t, second, "Set(false) waited behind Set(true)'s held line"); v != nil {
		t.Fatalf("Set(false) panicked with %v, want no panic", v)
	}
	close(held.open)
	if v := waitValue(t, first, "Set(true) did not return once its line panicked"); v != errHandlerPanic {
		t.Fatalf("Set(true) panicked with %v, want the handler's panic", v)
	}
	got := h.kept()
	if len(got) != 2 || got[0].Message != "health state changed" || attr(got[0], "healthy") != false ||
		got[1].Message != "failed to remove health marker" {
		t.Errorf("records %v, want Set(false)'s own change (healthy=false) and marker warning only", got)
	}
}

// waitValue returns the value ch delivers, failing the test with what if
// none arrives in time.
func waitValue(t *testing.T, ch <-chan any, what string) any {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatal(what)
		return nil
	}
}

// errLockedPanic is the value the clock panics with under the Status's lock.
var errLockedPanic = errors.New("panic under the lock")

// TestPanicUnderTheLockDropsItsCallsLines pins the policy for a panic in a
// call under the Status's lock: it reaches the call, releases the lock and
// drops the lines the call noted, so the next call logs only its own. A
// blocked Set(false) starts a marker failure streak. The clock panics on its
// first read after Set(true) creates the marker, the one that measures the
// streak's recovery after the change was noted. It replaces a package global,
// so no t.Parallel.
func TestPanicUnderTheLockDropsItsCallsLines(t *testing.T) {
	h := newGatedHandler()
	path := filepath.Join(t.TempDir(), "app.healthy")
	st := NewStatus(WithLogger(slog.New(h)), WithMarker(path))
	blockMarker(t, path)
	st.Set(false)
	unblockMarker(t, path)
	before := len(h.kept())
	prev, fired := now, false
	t.Cleanup(func() { now = prev })
	now = func() time.Time {
		if info, err := os.Lstat(path); !fired && err == nil && info.Mode().IsRegular() {
			fired = true
			panic(errLockedPanic)
		}
		return prev()
	}
	if v := recovered(func() { st.Set(true) }); v != errLockedPanic {
		t.Fatalf("Set(true) panicked with %v, want the clock's panic", v)
	}
	if !st.Healthy() {
		t.Error("the verdict did not land before the marker write")
	}
	if !st.mu.TryLock() {
		t.Fatal("the lock was not released after the panic")
	}
	st.mu.Unlock()
	if got := h.kept()[before:]; len(got) != 0 {
		t.Errorf("the panicking Set(true) wrote %v, want no record", got)
	}
	st.Set(false)
	got := h.kept()[before:]
	if len(got) == 0 || len(got) > 2 || got[0].Message != "health state changed" ||
		attr(got[0], "healthy") != false {
		t.Fatalf("records %v, want Set(false)'s change (healthy=false) first", got)
	}
	for _, r := range got[1:] {
		if r.Message != "health marker write recovered" || attr(r, "healthy") != false {
			t.Errorf("record %v after the change, want only Set(false)'s marker recovery (healthy=false)", r)
		}
	}
}

// TestBeginDrainLogsItsMarkerWarning pins BeginDrain's lines when the marker
// cannot be removed: from an unhealthy verdict only the removal warning, from
// a healthy one the change of verdict first, then the warning.
func TestBeginDrainLogsItsMarkerWarning(t *testing.T) {
	t.Run("from unhealthy", func(t *testing.T) {
		h := newGatedHandler()
		path := filepath.Join(t.TempDir(), "app.healthy")
		st := NewStatus(WithLogger(slog.New(h)), WithMarker(path))
		blockMarker(t, path)
		before := len(h.kept())
		st.BeginDrain()
		got := h.kept()[before:]
		if len(got) != 1 || got[0].Message != "failed to remove health marker" {
			t.Errorf("records %v, want the marker warning only", got)
		}
	})
	t.Run("from healthy", func(t *testing.T) {
		h := newGatedHandler()
		path := filepath.Join(t.TempDir(), "app.healthy")
		st := NewStatus(WithLogger(slog.New(h)), WithMarker(path))
		st.Set(true)
		blockMarker(t, path)
		before := len(h.kept())
		st.BeginDrain()
		got := h.kept()[before:]
		if len(got) != 2 || got[0].Message != "health state changed" || attr(got[0], "draining") != true ||
			got[1].Message != "failed to remove health marker" {
			t.Errorf("records %v, want the change (draining=true) and then the marker warning", got)
		}
	})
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
	if first[0].Message != "health state changed" || second[0].Message != "failed to create health marker" {
		t.Errorf("messages %q then %q, want the change of verdict, then the marker warning",
			first[0].Message, second[0].Message)
	}
}

// TestStatusLinesCarryTheirSource pins the source each kind of line carries
// with AddSource: the function in this package that noted it, as Logger.Log
// called there records, and a line in it. A frame one off either way names
// note itself or that function's caller.
func TestStatusLinesCarryTheirSource(t *testing.T) {
	const (
		change  = "health state changed"
		pkg     = "github.com/cplieger/go/process/health."
		logLine = pkg + "(*Status).logChange"
	)
	for _, tc := range []struct {
		// run makes the lines; the ones before mark is called are dropped.
		run  func(t *testing.T, log *slog.Logger, mark func())
		want map[string]string // message to the function that notes it
		name string
	}{
		{name: "turned healthy", run: func(_ *testing.T, log *slog.Logger, mark func()) {
			st := NewStatus(WithLogger(log))
			mark()
			st.Set(true)
		}, want: map[string]string{change: logLine}},
		{name: "turned unhealthy", run: func(_ *testing.T, log *slog.Logger, mark func()) {
			st := NewStatus(WithLogger(log))
			st.Set(true)
			mark()
			st.Set(false)
		}, want: map[string]string{change: logLine}},
		{name: "drain", run: func(_ *testing.T, log *slog.Logger, mark func()) {
			st := NewStatus(WithLogger(log))
			st.Set(true)
			mark()
			st.BeginDrain()
		}, want: map[string]string{change: logLine}},
		{name: "startup in degraded mode", run: func(t *testing.T, log *slog.Logger, mark func()) {
			mark()
			NewStatus(WithLogger(log), WithMarker(filepath.Join(t.TempDir(), "missing", "app.healthy")))
		}, want: map[string]string{"health marker directory not writable, marker in degraded mode": pkg + "(*marker).open"}},
		{name: "leaving degraded mode", run: func(t *testing.T, log *slog.Logger, mark func()) {
			dir := filepath.Join(t.TempDir(), "missing")
			st := NewStatus(WithLogger(log), WithMarker(filepath.Join(dir, "app.healthy")))
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			mark()
			st.Set(true)
		}, want: map[string]string{
			change: logLine,
			"health marker writable again, leaving degraded mode": pkg + "(*marker).write",
		}},
		{name: "write failure", run: func(t *testing.T, log *slog.Logger, mark func()) {
			path := filepath.Join(t.TempDir(), "app.healthy")
			st := NewStatus(WithLogger(log), WithMarker(path))
			blockMarker(t, path)
			mark()
			st.Set(true)
		}, want: map[string]string{change: logLine, "failed to create health marker": pkg + "(*marker).fail"}},
		{name: "write recovered", run: func(t *testing.T, log *slog.Logger, mark func()) {
			path := filepath.Join(t.TempDir(), "app.healthy")
			st := NewStatus(WithLogger(log), WithMarker(path))
			blockMarker(t, path)
			st.Set(true)
			unblockMarker(t, path)
			mark()
			st.Set(true)
		}, want: map[string]string{"health marker write recovered": pkg + "(*marker).write"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			tc.run(t, slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{AddSource: true})), buf.Reset)
			got := map[string]string{}
			for line := range strings.Lines(buf.String()) {
				var rec struct {
					Msg    string `json:"msg"`
					Source struct {
						Function string `json:"function"`
						Line     int    `json:"line"`
					} `json:"source"`
				}
				if err := json.Unmarshal([]byte(line), &rec); err != nil {
					t.Fatalf("log line %q: %v", line, err)
				}
				if rec.Source.Line <= 0 {
					t.Errorf("%q has source line %d, want a line in %s", rec.Msg, rec.Source.Line, rec.Source.Function)
				}
				got[rec.Msg] = rec.Source.Function
			}
			if !maps.Equal(got, tc.want) {
				t.Errorf("sources %v, want %v", got, tc.want)
			}
		})
	}
}
