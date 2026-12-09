package health

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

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
			if !errors.Is(err, ErrMisuse) || l != nil {
				t.Errorf("NewLoops = %v, %v; want nil, ErrMisuse", l, err)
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
		{name: "lease no longer than the Tick", id: "sweep", lease: Lease{Interval: 100 * time.Millisecond, Floor: time.Second}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			lp, err := newLoops(t).Add(c.id, c.lease)
			if !errors.Is(err, ErrMisuse) || lp != nil {
				t.Errorf("Add = %v, %v; want nil, ErrMisuse", lp, err)
			}
		})
	}
	t.Run("id taken", func(t *testing.T) {
		l := newLoops(t)
		if _, err := l.Add("sweep_2", ok); err != nil {
			t.Fatal(err)
		}
		if _, err := l.Add("sweep_2", ok); !errors.Is(err, ErrMisuse) {
			t.Errorf("second Add = %v, want ErrMisuse", err)
		}
	})
	t.Run("after Run and a second Run", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			l := newLoops(t)
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- l.Run(ctx) }()
			synctest.Wait()
			if _, err := l.Add("late", ok); !errors.Is(err, ErrMisuse) {
				t.Errorf("Add after Run = %v, want ErrMisuse", err)
			}
			if err := l.Run(ctx); !errors.Is(err, ErrMisuse) {
				t.Errorf("second Run = %v, want ErrMisuse", err)
			}
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Errorf("Run = %v, want context.Canceled", err)
			}
		})
	})
}

func TestLoopsVerdict(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		log, buf := jsonLog()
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
		stalled := withMsg(t, buf, eventLoopStalled)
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
		resumed := withMsg(t, buf, eventLoopResumed)
		if len(resumed) != 1 {
			t.Fatalf("resumed lines = %d, want 1", len(resumed))
		}
		if resumed[0]["level"] != "INFO" || resumed[0]["loop_id"] != "events" || resumed[0]["duration"] == nil {
			t.Errorf("resumed line = %v", resumed[0])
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
}
