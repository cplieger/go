package health

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// lockedLog is jsonLog for a logger that Run writes from its own goroutine.
type lockedLog struct {
	buf bytes.Buffer
	mu  sync.Mutex
}

func (b *lockedLog) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// msgs returns the records whose message is msg.
func (b *lockedLog) msgs(t *testing.T, msg string) []map[string]any {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	return withMsg(t, &b.buf, msg)
}

func newLockedLog() (*slog.Logger, *lockedLog) {
	b := &lockedLog{}
	return slog.New(slog.NewJSONHandler(b, nil)), b
}

func TestNewLoopsMisuse(t *testing.T) {
	st := NewStatus(WithLogger(discard))
	cases := []struct {
		status *Status
		name   string
		o      LoopsOptions
	}{
		{name: "nil Status"},
		{name: "negative Tick", status: st, o: LoopsOptions{Tick: -time.Second}},
		{name: "nil Also entry", status: st, o: LoopsOptions{Also: []Signal{st, nil}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l, err := NewLoops(c.status, c.o)
			if err == nil || l != nil {
				t.Errorf("NewLoops = %v, %v; want nil and an error", l, err)
			}
		})
	}
}

func TestLoopsAddMisuse(t *testing.T) {
	newLoops := func(t *testing.T) *Loops {
		t.Helper()
		l, err := NewLoops(NewStatus(WithLogger(discard)), LoopsOptions{Logger: discard, Tick: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	ok := Lease{Interval: time.Second, Cycles: 3}
	cases := []struct {
		name  string
		id    string
		lease Lease
	}{
		{name: "empty id", lease: ok},
		{name: "id outside the grammar", id: "Sweep-1", lease: ok},
		{name: "zero lease", id: "sweep"},
		{name: "lease no longer than its Interval", id: "sweep", lease: Lease{Interval: 10 * time.Second, Floor: 5 * time.Second}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			lp, err := newLoops(t).Add(c.id, c.lease)
			if err == nil || lp != nil {
				t.Errorf("Add = %v, %v; want nil and an error", lp, err)
			}
			sameRefusal(t, err, newLoops(t), LoopSpec{ID: c.id, Lease: c.lease})
		})
	}
	t.Run("id taken", func(t *testing.T) {
		l := newLoops(t)
		if _, err := l.Add("sweep_2", ok); err != nil {
			t.Fatal(err)
		}
		_, err := l.Add("sweep_2", ok)
		if err == nil {
			t.Error("a second Add of one id was accepted")
		}
		sameRefusal(t, err, l, LoopSpec{ID: "sweep_2", Lease: ok})
	})
	t.Run("after Run and a second Run", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			l := newLoops(t)
			lp, err := l.Add("early", ok)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- l.Run(ctx) }()
			synctest.Wait()
			_, err = l.Add("late", ok)
			if err == nil {
				t.Error("an Add after Run was accepted")
			}
			sameRefusal(t, err, l, LoopSpec{ID: "late", Lease: ok})
			if _, err := l.AddAll(); err == nil {
				t.Error("an AddAll of zero specs after Run was accepted")
			}
			if err := l.Run(ctx); err == nil || errors.Is(err, context.Canceled) {
				t.Errorf("second Run = %v, want its refusal", err)
			}
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Errorf("Run = %v, want context.Canceled", err)
			}
			time.Sleep(10 * time.Second)
			select {
			case <-lp.C():
				t.Error("C delivered after Run returned")
			default:
			}
		})
	})
}

// sameRefusal checks that AddAll of the one spec on l refuses it with Add's
// error, addErr.
func sameRefusal(t *testing.T, addErr error, l *Loops, sp LoopSpec) {
	t.Helper()
	loops, err := l.AddAll(sp)
	if err == nil || loops != nil {
		t.Errorf("AddAll = %v, %v; want nil and an error", loops, err)
		return
	}
	if addErr == nil || err.Error() != addErr.Error() {
		t.Errorf("AddAll refused with %q, Add with %v; want the same error", err, addErr)
	}
}

func TestLoopsAddAll(t *testing.T) {
	l, err := NewLoops(NewStatus(WithLogger(discard)), LoopsOptions{Logger: discard})
	if err != nil {
		t.Fatal(err)
	}
	none, err := l.AddAll()
	if err != nil || len(none) != 0 {
		t.Errorf("AddAll() = %v, %v; want no loops and no error", none, err)
	}
	first, err := l.Add("first", Lease{Interval: time.Second, Cycles: 3})
	if err != nil {
		t.Fatal(err)
	}
	loops, err := l.AddAll(
		LoopSpec{ID: "sync", Lease: Lease{Interval: time.Second, Cycles: 3}},
		LoopSpec{ID: "import", Lease: Lease{Interval: time.Second, Floor: time.Minute}},
		LoopSpec{ID: "sweep", Lease: Lease{Interval: 2 * time.Second, Cycles: 2}},
	)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		id    string
		lease time.Duration
	}{{"sync", 3 * time.Second}, {"import", time.Minute}, {"sweep", 4 * time.Second}}
	if len(loops) != len(want) {
		t.Fatalf("AddAll returned %d loops, want %d", len(loops), len(want))
	}
	for i, w := range want {
		if loops[i].id != w.id || loops[i].lease != w.lease {
			t.Errorf("loop %d = %s with lease %v, want %s with %v", i, loops[i].id, loops[i].lease, w.id, w.lease)
		}
	}
	if got := append([]*Loop{first}, loops...); !slices.Equal(l.loops, got) {
		t.Errorf("registered loops = %v, want Add's then AddAll's in spec order", l.loops)
	}
}

func TestLoopsAddAllRefusesTheWholeBatch(t *testing.T) {
	ok := Lease{Interval: time.Second, Cycles: 3}
	cases := []struct {
		name  string
		specs []LoopSpec
	}{
		{name: "an id already taken", specs: []LoopSpec{{ID: "a", Lease: ok}, {ID: "held", Lease: ok}, {ID: "b", Lease: ok}}},
		{name: "an id repeated in the batch", specs: []LoopSpec{{ID: "a", Lease: ok}, {ID: "b", Lease: ok}, {ID: "a", Lease: ok}}},
		{name: "an id outside the grammar", specs: []LoopSpec{{ID: "a", Lease: ok}, {ID: "Bad-id", Lease: ok}, {ID: "b", Lease: ok}}},
		{name: "a lease Add refuses", specs: []LoopSpec{{ID: "a", Lease: ok}, {ID: "b", Lease: ok}, {ID: "c"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l, err := NewLoops(NewStatus(WithLogger(discard)), LoopsOptions{Logger: discard})
			if err != nil {
				t.Fatal(err)
			}
			held, err := l.Add("held", ok)
			if err != nil {
				t.Fatal(err)
			}
			if loops, err := l.AddAll(c.specs...); err == nil || loops != nil {
				t.Errorf("AddAll = %v, %v; want nil and an error", loops, err)
			}
			if len(l.loops) != 1 || l.loops[0] != held || len(l.ids) != 1 {
				t.Errorf("after the refusal: loops %v, ids %v; want only held", l.loops, l.ids)
			}
			for _, id := range []string{"a", "b"} {
				if _, err := l.Add(id, ok); err != nil {
					t.Errorf("Add(%s) after the refused batch = %v, want it free", id, err)
				}
			}
		})
	}
}

func TestLoopsVerdict(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		log, buf := newLockedLog()
		st := NewStatus(WithLogger(discard))
		l, err := NewLoops(st, LoopsOptions{Logger: log, Tick: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		// 30 s lease, beat every 10 s.
		events, err := l.Add("events", Lease{Interval: 10 * time.Second, Cycles: 3})
		if err != nil {
			t.Fatal(err)
		}
		if events.Healthy() {
			t.Error("a loop reads healthy before Run")
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- l.Run(ctx) }()
		stop := make(chan struct{})
		go func() {
			for {
				select {
				case <-events.C():
				case <-stop:
					return
				case <-ctx.Done():
					return
				}
				events.Beat()
			}
		}()
		synctest.Wait()
		if !st.Healthy() {
			t.Error("Run did not set the Status healthy at its start")
		}

		time.Sleep(65 * time.Second)
		synctest.Wait()
		if !st.Healthy() || !events.Healthy() {
			t.Errorf("an idle loop beating on C: Status %v, loop %v; want both healthy", st.Healthy(), events.Healthy())
		}

		close(stop) // last beat at 60 s, stale past 90 s
		time.Sleep(30 * time.Second)
		synctest.Wait()
		if st.Healthy() || events.Healthy() {
			t.Errorf("a stopped loop: Status %v, loop %v; want both unhealthy", st.Healthy(), events.Healthy())
		}
		stalled := buf.msgs(t, eventLoopStalled)
		if len(stalled) != 1 {
			t.Fatalf("stalled lines = %d, want 1 across the stale ticks", len(stalled))
		}
		if stalled[0]["level"] != "WARN" || stalled[0]["loop_id"] != "events" || stalled[0]["code"] != codeLoopStalled {
			t.Errorf("stalled line = %v", stalled[0])
		}

		events.Beat()
		time.Sleep(time.Second)
		synctest.Wait()
		if !st.Healthy() {
			t.Error("a loop that beat again left the Status unhealthy")
		}
		resumed := buf.msgs(t, eventLoopResumed)
		if len(resumed) != 1 {
			t.Fatalf("resumed lines = %d, want 1", len(resumed))
		}
		// Last beat 60 s, first stale read at the 91 s tick, Beat at 95 s,
		// read at the 96 s tick.
		if resumed[0]["level"] != "INFO" || resumed[0]["loop_id"] != "events" || resumed[0]["duration"] != float64(5*time.Second) {
			t.Errorf("resumed line = %v", resumed[0])
		}

		time.Sleep(5 * time.Second)
		synctest.Wait()
		if n := len(buf.msgs(t, eventLoopResumed)); n != 1 {
			t.Errorf("resumed lines after more healthy ticks = %d, want 1", n)
		}
		time.Sleep(31 * time.Second) // the beating goroutine is gone
		synctest.Wait()
		if n := len(buf.msgs(t, eventLoopStalled)); n != 2 {
			t.Errorf("stalled lines after a second stall = %d, want 2", n)
		}

		st.BeginDrain()
		events.Beat()
		time.Sleep(time.Second)
		synctest.Wait()
		if st.Healthy() {
			t.Error("the owner set a draining Status healthy")
		}

		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v, want context.Canceled", err)
		}
	})
}

func TestLoopsOneStoppedLoopFailsTheVerdict(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		log, buf := newLockedLog()
		st := NewStatus(WithLogger(discard))
		l, err := NewLoops(st, LoopsOptions{Logger: log, Tick: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		lease := Lease{Interval: 10 * time.Second, Cycles: 3}
		stopped, err := l.Add("stopped", lease)
		if err != nil {
			t.Fatal(err)
		}
		live, err := l.Add("live", lease)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() { _ = l.Run(ctx) }()
		stopLive := make(chan struct{})
		go func() {
			for {
				select {
				case <-live.C():
				case <-stopLive:
					return
				case <-ctx.Done():
					return
				}
				live.Beat()
			}
		}()
		time.Sleep(31 * time.Second)
		synctest.Wait()
		if st.Healthy() || stopped.Healthy() || !live.Healthy() {
			t.Errorf("Status %v, stopped %v, live %v; want false, false, true", st.Healthy(), stopped.Healthy(), live.Healthy())
		}
		stalled := buf.msgs(t, eventLoopStalled)
		if len(stalled) != 1 || stalled[0]["loop_id"] != "stopped" {
			t.Errorf("stalled lines = %v, want one for the stopped loop", stalled)
		}

		close(stopLive) // last beat at 30 s, stale past 60 s
		time.Sleep(31 * time.Second)
		synctest.Wait()
		stalled = buf.msgs(t, eventLoopStalled)
		if len(stalled) != 2 || stalled[1]["loop_id"] != "live" {
			t.Errorf("stalled lines = %v, want a second one for the live loop that stopped", stalled)
		}
	})
}

func TestLoopsTickLongerThanLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := NewStatus(WithLogger(discard))
		l, err := NewLoops(st, LoopsOptions{Logger: discard, Tick: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		lease := Lease{Interval: 50 * time.Millisecond, Floor: 200 * time.Millisecond}
		beating, err := l.Add("beating", lease)
		if err != nil {
			t.Fatalf("Add with a lease shorter than the Tick = %v", err)
		}
		idle, err := l.Add("idle", lease)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() { _ = l.Run(ctx) }()
		go func() {
			for {
				select {
				case <-beating.C():
				case <-ctx.Done():
					return
				}
				beating.Beat()
			}
		}()
		time.Sleep(500 * time.Millisecond)
		synctest.Wait()
		if idle.Healthy() || !beating.Healthy() || !st.Healthy() {
			t.Errorf("between ticks: idle %v, beating %v, Status %v; want false, true, true until the next tick",
				idle.Healthy(), beating.Healthy(), st.Healthy())
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if st.Healthy() || !beating.Healthy() {
			t.Errorf("after the tick: Status %v, beating %v; want false, true", st.Healthy(), beating.Healthy())
		}
	})
}

func TestLoopsRunKeepsABeatFromItsStart(t *testing.T) {
	c := useClock(t)
	log, buf := newLockedLog()
	st := NewStatus(WithLogger(discard))
	l, err := NewLoops(st, LoopsOptions{Logger: log, Tick: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	lp, err := l.Add("watch", Lease{Interval: 10 * time.Second, Cycles: 3})
	if err != nil {
		t.Fatal(err)
	}
	// The first now() after this is Run's start: the loop beats a minute
	// later, before Run arms it.
	var hook func()
	hook = func() {
		c.advance(time.Minute)
		lp.Beat()
	}
	now = func() time.Time {
		t0 := c.now()
		if h := hook; h != nil {
			hook = nil
			h()
		}
		return t0
	}
	ctx, cancel := context.WithCancel(t.Context())
	ran := make(chan struct{})
	go func() {
		_ = l.Run(ctx)
		close(ran)
	}()
	t.Cleanup(func() { // before useClock's restores now: cleanups run last first
		cancel()
		waitClosed(t, ran, "Run did not return after its context ended")
	})
	for deadline := time.Now().Add(5 * time.Second); !st.Healthy() && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	if !st.Healthy() || !lp.Healthy() {
		t.Errorf("Status %v, loop %v; want both healthy from the beat Run's start must keep", st.Healthy(), lp.Healthy())
	}
	if n := len(buf.msgs(t, eventLoopStalled)); n != 0 {
		t.Errorf("stalled lines = %d, want 0", n)
	}
}

func TestLoopsLeaseCountsFromRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := NewStatus(WithLogger(discard))
		l, err := NewLoops(st, LoopsOptions{Logger: discard})
		if err != nil {
			t.Fatal(err)
		}
		pass, err := l.Add("pass", Lease{Interval: time.Minute, Cycles: 2})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour) // before Run, the lease does not run
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() { _ = l.Run(ctx) }()
		time.Sleep(119 * time.Second)
		synctest.Wait()
		if !pass.Healthy() || !st.Healthy() {
			t.Error("a loop not yet beaten read stale inside its lease from Run's start")
		}
		time.Sleep(6 * time.Second)
		synctest.Wait()
		if pass.Healthy() || st.Healthy() {
			t.Error("a loop that never beat stayed healthy past its lease")
		}
	})
}

func TestLoopsAlso(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := NewStatus(WithLogger(discard))
		var ping atomic.Bool
		ping.Store(true)
		l, err := NewLoops(st, LoopsOptions{Logger: discard, Also: []Signal{SignalFunc(ping.Load)}})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() { _ = l.Run(ctx) }()
		synctest.Wait()
		if !st.Healthy() {
			t.Error("a healthy Also signal and no loops left the Status unhealthy")
		}
		ping.Store(false)
		time.Sleep(6 * time.Second)
		synctest.Wait()
		if st.Healthy() {
			t.Error("a failed Also signal left the Status healthy")
		}
	})
}

func TestLoopsLease(t *testing.T) {
	l, err := NewLoops(NewStatus(WithLogger(discard)), LoopsOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := l.Lease().Duration(); got != 15*time.Second {
		t.Errorf("Lease().Duration() = %v, want 15s, three default Ticks", got)
	}
	var nilLoop *Loop
	if nilLoop.Healthy() {
		t.Error("a nil *Loop reads healthy")
	}
	var zero Loop
	zero.Beat()
	if zero.Healthy() {
		t.Error("a zero Loop reads healthy after a Beat")
	}
}
