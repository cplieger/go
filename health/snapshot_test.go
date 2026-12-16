package health

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestCheckHandler_readsOneSnapshot pins that one response reads one
// snapshot: a Set that lands between a Status's check and its Fresh's, or a
// clock that moves between two loops' checks, changes no part of the answer.
func TestCheckHandler_readsOneSnapshot(t *testing.T) {
	t.Run("a Status and its Fresh read one verdict", func(t *testing.T) {
		c := useClock(t)
		st := NewStatus(WithLogger(discard))
		st.Set(true)
		c.advance(2 * time.Second) // stale under a 1 s lease
		h := CheckHandler(
			Check{Signal: st, Reason: "the service reports a fault"},
			Check{Signal: SignalFunc(func() bool { st.Set(false); return true }), Reason: "between"},
			Check{Signal: st.Fresh(time.Second), Reason: "the work loop has stopped"},
		)
		code, got := reasons(t, h)
		if want := []string{"the work loop has stopped"}; code != http.StatusServiceUnavailable || !slices.Equal(got, want) {
			t.Errorf("%d %q, want 503 %q: the stale healthy verdict the response began with", code, got, want)
		}
	})
	t.Run("every lease is read at one time", func(t *testing.T) {
		c := useClock(t)
		l, err := NewLoops(NewStatus(WithLogger(discard)), LoopsOptions{Logger: discard})
		if err != nil {
			t.Fatal(err)
		}
		lease := Lease{Interval: time.Second, Cycles: 3}
		loops, err := l.AddAll(LoopSpec{ID: "first", Lease: lease}, LoopSpec{ID: "second", Lease: lease})
		if err != nil {
			t.Fatal(err)
		}
		for _, lp := range loops {
			t.Cleanup(lp.ticker.Stop)
			lp.Beat()
		}
		h := CheckHandler(
			Check{Signal: loops[0], Reason: "the first loop stopped"},
			Check{Signal: SignalFunc(func() bool { c.advance(time.Minute); return true }), Reason: "between"},
			Check{Signal: loops[1], Reason: "the second loop stopped"},
		)
		if code, got := reasons(t, h); code != http.StatusOK {
			t.Errorf("%d %q, want 200: both loops beat at the time the response began", code, got)
		}
		if code, got := reasons(t, h); code != http.StatusServiceUnavailable || len(got) != 2 {
			t.Errorf("%d %q, want 503 naming both loops a minute on", code, got)
		}
	})
	t.Run("a beat after the snapshot does not count", func(t *testing.T) {
		c := useClock(t)
		l, err := NewLoops(NewStatus(WithLogger(discard)), LoopsOptions{Logger: discard})
		if err != nil {
			t.Fatal(err)
		}
		lease := Lease{Interval: time.Second, Cycles: 3}
		loops, err := l.AddAll(LoopSpec{ID: "first", Lease: lease}, LoopSpec{ID: "second", Lease: lease})
		if err != nil {
			t.Fatal(err)
		}
		for _, lp := range loops {
			t.Cleanup(lp.ticker.Stop)
		}
		loops[1].Beat()
		c.advance(time.Minute)
		loops[0].Beat() // the first holds its lease, the second has lost it
		h := CheckHandler(
			Check{Signal: loops[0], Reason: "the first loop stopped"},
			Check{Signal: SignalFunc(func() bool { loops[1].Beat(); return true }), Reason: "between"},
			Check{Signal: loops[1], Reason: "the second loop stopped"},
			Check{Signal: loops[1], Reason: "the second loop, listed twice"},
		)
		code, got := reasons(t, h)
		if want := []string{"the second loop stopped", "the second loop, listed twice"}; code != http.StatusServiceUnavailable || !slices.Equal(got, want) {
			t.Errorf("%d %q, want 503 %q: the second loop had lost its lease when the response began", code, got, want)
		}
	})
}

// TestCheckHandler_loadsBeforeTheClock pins the order of a response's reads:
// a beat that lands as the clock is read comes after every state was
// loaded, so the loop that had lost its lease still reads stale.
func TestCheckHandler_loadsBeforeTheClock(t *testing.T) {
	c := useClock(t)
	l, err := NewLoops(NewStatus(WithLogger(discard)), LoopsOptions{Logger: discard})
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
	var hook func()
	now = func() time.Time {
		if h := hook; h != nil {
			hook = nil
			h()
		}
		return c.now()
	}
	hook = lp.Beat
	if code, got := reasons(t, CheckHandler(Check{Signal: lp, Reason: "the worker stopped"})); code != http.StatusServiceUnavailable {
		t.Errorf("%d %q, want 503: the beat came after the state was loaded", code, got)
	}
}

// TestCheckHandler_nilAndZeroBuiltIns pins the snapshot reads of nil and
// zero values of the package's own signals.
func TestCheckHandler_nilAndZeroBuiltIns(t *testing.T) {
	for name, tc := range map[string]struct {
		sig  Signal
		code int
	}{
		"nil Status":       {(*Status)(nil), http.StatusServiceUnavailable},
		"nil Status Fresh": {(*Status)(nil).Fresh(time.Second), http.StatusOK},
		"nil Loop":         {(*Loop)(nil), http.StatusServiceUnavailable},
		"zero Loop":        {&Loop{}, http.StatusServiceUnavailable},
		"zero Status":      {&Status{}, http.StatusServiceUnavailable},
	} {
		if code, got := reasons(t, CheckHandler(Check{Signal: tc.sig, Reason: name})); code != tc.code {
			t.Errorf("%s: %d %q, want %d", name, code, got, tc.code)
		}
	}
}

// TestCheckHandler_snapshotConcurrent serves while a writer turns the
// verdict healthy, lets it go stale and turns it unhealthy, over and over.
// The Status's reason and its Fresh's never show together: Fresh passes an
// unhealthy verdict, so only a response that read two verdicts could fail
// both. Run it with -race.
func TestCheckHandler_snapshotConcurrent(t *testing.T) {
	c := useClock(t)
	st := NewStatus(WithLogger(discard))
	h := CheckHandler(
		Check{Signal: st, Reason: "fault"},
		Check{Signal: st.Fresh(time.Second), Reason: "stale"},
	)
	stop, started := make(chan struct{}), make(chan struct{})
	var cycles atomic.Int64
	var wg sync.WaitGroup
	wg.Go(func() {
		for n := 0; ; n++ {
			select {
			case <-stop:
				return
			default:
			}
			st.Set(true)
			c.advance(2 * time.Second)
			st.Set(false)
			c.advance(2 * time.Second)
			if n == 0 {
				close(started)
			}
			cycles.Add(1)
		}
	})
	defer wg.Wait()
	defer close(stop)
	<-started
	from := cycles.Load()
	deadline := time.Now().Add(10 * time.Second)
	for i := 0; i < 5000 || cycles.Load() < from+100; i++ {
		if time.Now().After(deadline) {
			t.Fatalf("the writer ran %d cycles during %d responses, want 100", cycles.Load()-from, i)
		}
		if _, got := reasons(t, h); len(got) > 1 {
			t.Fatalf("reasons %q: one response read two verdicts", got)
		}
	}
}

// blockingWriter holds its first Write until release is closed, and keeps
// every line.
type blockingWriter struct {
	entered chan struct{}
	release chan struct{}
	buf     bytes.Buffer
	once    sync.Once
	mu      sync.Mutex
}

func (w *blockingWriter) Write(p []byte) (int, error) {
	first := false
	w.once.Do(func() { first = true })
	if first {
		close(w.entered)
		<-w.release
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

// TestBeginDrainVerdictPassesABlockedLogWrite pins that a log write that
// blocks holds no lock a write of the verdict needs: while Set(true)'s line
// is stuck in the writer, BeginDrain turns the verdict unhealthy and the
// handler says so. BeginDrain itself returns once its own line is written.
// Once the writer resumes, the lines come in the order of the changes.
func TestBeginDrainVerdictPassesABlockedLogWrite(t *testing.T) {
	w := &blockingWriter{entered: make(chan struct{}), release: make(chan struct{})}
	st := NewStatus(WithLogger(slog.New(slog.NewJSONHandler(w, nil))))
	var wg sync.WaitGroup
	release := sync.OnceFunc(func() { close(w.release) })
	t.Cleanup(func() {
		release()
		wg.Wait()
	})
	wg.Go(func() { st.Set(true) })
	select {
	case <-w.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("Set(true) wrote no line")
	}
	wg.Go(st.BeginDrain)
	deadline := time.Now().Add(10 * time.Second)
	for st.Healthy() {
		if time.Now().After(deadline) {
			t.Fatal("BeginDrain did not turn the verdict unhealthy while a log write blocked")
		}
		time.Sleep(time.Millisecond)
	}
	if code, _ := reasons(t, CheckHandler(Check{Signal: st, Reason: "draining"})); code != http.StatusServiceUnavailable {
		t.Errorf("CheckHandler during the blocked write = %d, want 503", code)
	}
	release()
	wg.Wait()
	w.mu.Lock()
	defer w.mu.Unlock()
	got := records(t, &w.buf)
	if len(got) != 2 || got[0]["healthy"] != true || got[1]["healthy"] != false || got[1]["draining"] != true {
		t.Errorf("lines %v, want healthy=true, then healthy=false draining=true", got)
	}
}

// panicOnce is a slog.Handler that panics on its first record and keeps the
// rest.
type panicOnce struct {
	recs *[]slog.Record
	mu   *sync.Mutex
	hit  *bool
}

func (h panicOnce) Enabled(context.Context, slog.Level) bool { return true }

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

// TestFlushKeepsLinesPastARecoveredPanic pins that a handler's panic, once
// the app recovers it, loses only the line being written: a Set that queued
// a marker warning and its change of verdict in one batch keeps the change,
// and the next write delivers it first, before its own lines.
func TestFlushKeepsLinesPastARecoveredPanic(t *testing.T) {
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
	st.Set(false)
	var got []string
	for _, r := range recs {
		got = append(got, r.Message)
	}
	want := []string{"health state changed", "failed to remove health marker", "health state changed"}
	if !slices.Equal(got, want) {
		t.Errorf("messages %q, want %q: the change Set(true) queued, then Set(false)'s marker warning and change", got, want)
	}
}

// TestLoopsSetsTheVerdictBeforeItLogs pins that the owner publishes a tick's
// verdict before it writes that tick's stall lines, so a log write that
// blocks never holds an unhealthy verdict back.
func TestLoopsSetsTheVerdictBeforeItLogs(t *testing.T) {
	c := useClock(t)
	w := &blockingWriter{entered: make(chan struct{}), release: make(chan struct{})}
	st := NewStatus(WithLogger(discard))
	st.Set(true)
	l, err := NewLoops(st, LoopsOptions{Logger: slog.New(slog.NewJSONHandler(w, nil))})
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
	var wg sync.WaitGroup
	release := sync.OnceFunc(func() { close(w.release) })
	t.Cleanup(func() {
		release()
		wg.Wait()
	})
	wg.Go(func() { l.set([]*Loop{lp}, make([]time.Time, 1)) })
	select {
	case <-w.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the owner wrote no stall line")
	}
	if st.Healthy() {
		t.Error("the verdict is still healthy while the stall line is blocked")
	}
}

// gatedWriter holds Write number n (from 1) while gates[n] is open, after
// closing entered[n], and keeps every line.
type gatedWriter struct {
	gates   map[int]chan struct{}
	entered map[int]chan struct{}
	buf     bytes.Buffer
	mu      sync.Mutex
	n       int
}

func newGatedWriter(ns ...int) *gatedWriter {
	w := &gatedWriter{gates: map[int]chan struct{}{}, entered: map[int]chan struct{}{}}
	for _, n := range ns {
		w.gates[n], w.entered[n] = make(chan struct{}), make(chan struct{})
	}
	return w
}

func (w *gatedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.n++
	n := w.n
	w.mu.Unlock()
	if g, ok := w.gates[n]; ok {
		close(w.entered[n])
		<-g
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

// open releases every gate once, for cleanup.
func (w *gatedWriter) open(t *testing.T) {
	t.Cleanup(func() {
		for n, g := range w.gates {
			select {
			case <-g:
			default:
				close(w.gates[n])
			}
		}
	})
}

func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatal(what)
	}
}

// TestSetReturnsOnceItsOwnLineIsWritten pins that a write that logs waits
// for its own lines only: once Set(true)'s line is written it returns, while
// BeginDrain's later line is still held in the writer.
func TestSetReturnsOnceItsOwnLineIsWritten(t *testing.T) {
	w := newGatedWriter(1, 2)
	st := NewStatus(WithLogger(slog.New(slog.NewJSONHandler(w, nil))))
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait) // after the gates open: cleanups run last first
	w.open(t)
	setDone := make(chan struct{})
	wg.Go(func() {
		st.Set(true)
		close(setDone)
	})
	waitClosed(t, w.entered[1], "Set(true) wrote no line")
	wg.Go(st.BeginDrain)
	deadline := time.Now().Add(10 * time.Second)
	for st.Healthy() {
		if time.Now().After(deadline) {
			t.Fatal("BeginDrain did not turn the verdict unhealthy")
		}
		time.Sleep(time.Millisecond)
	}
	close(w.gates[1])
	waitClosed(t, w.entered[2], "BeginDrain's line was never written")
	waitClosed(t, setDone, "Set(true) did not return while BeginDrain's later line was held")
	close(w.gates[2])
}

// TestLoopsLogsPastABlockedStatusLogger pins that the owner's loop events
// reach their own logger while the Status's logger is blocked on the same
// tick's change of verdict.
func TestLoopsLogsPastABlockedStatusLogger(t *testing.T) {
	c := useClock(t)
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait) // after the gates open: cleanups run last first
	w := newGatedWriter(2)
	w.open(t)
	st := NewStatus(WithLogger(slog.New(slog.NewJSONHandler(w, nil))))
	st.Set(true)
	loopLog, buf := jsonLog()
	var mu sync.Mutex
	l, err := NewLoops(st, LoopsOptions{Logger: slog.New(lockedHandler{h: loopLog.Handler(), mu: &mu})})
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
	wg.Go(func() { l.set([]*Loop{lp}, make([]time.Time, 1)) })
	waitClosed(t, w.entered[2], "the Status wrote no change line")
	mu.Lock()
	got := withMsg(t, buf, eventLoopStalled)
	mu.Unlock()
	if len(got) != 1 {
		t.Errorf("%d %s lines while the Status logger is blocked, want 1", len(got), eventLoopStalled)
	}
}

// lockedHandler serializes h, so a test can read its buffer while the
// owner may still write.
type lockedHandler struct {
	h  slog.Handler
	mu *sync.Mutex
}

func (l lockedHandler) Enabled(ctx context.Context, lv slog.Level) bool { return l.h.Enabled(ctx, lv) }

func (l lockedHandler) Handle(ctx context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.h.Handle(ctx, r)
}

func (l lockedHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return lockedHandler{h: l.h.WithAttrs(as), mu: l.mu}
}

func (l lockedHandler) WithGroup(g string) slog.Handler {
	return lockedHandler{h: l.h.WithGroup(g), mu: l.mu}
}
