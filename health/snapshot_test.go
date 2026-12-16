package health

import (
	"bytes"
	"log/slog"
	"net/http"
	"slices"
	"sync"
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
}

// TestCheckHandler_snapshotUnderRace serves while a writer turns the verdict
// healthy, lets it go stale and turns it unhealthy, over and over. The
// Status's reason and its Fresh's never show together: Fresh passes an
// unhealthy verdict, so only a response that read two verdicts could fail
// both. Run it with -race.
func TestCheckHandler_snapshotUnderRace(t *testing.T) {
	c := useClock(t)
	st := NewStatus(WithLogger(discard))
	h := CheckHandler(
		Check{Signal: st, Reason: "fault"},
		Check{Signal: st.Fresh(time.Second), Reason: "stale"},
	)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			st.Set(true)
			c.advance(2 * time.Second)
			st.Set(false)
			c.advance(2 * time.Second)
		}
	})
	defer wg.Wait()
	defer close(stop)
	for range 5000 {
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

// TestBeginDrainProceedsPastABlockedLogWrite pins that a log write that
// blocks holds no lock a write of the verdict needs: while Set(true)'s line
// is stuck in the writer, BeginDrain turns the verdict unhealthy and the
// handler says so. Once the writer resumes, the lines come in the order of
// the changes.
func TestBeginDrainProceedsPastABlockedLogWrite(t *testing.T) {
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
