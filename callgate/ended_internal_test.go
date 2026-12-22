package callgate

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/httpclient/v2"
	"github.com/cplieger/go/masked"
)

func TestSlots_anEndedContextTakesNoFreeSlot(t *testing.T) {
	for _, first := range []bool{true, false} {
		s := &slots{stop: make(chan struct{}), free: 1}
		ended, cancel := context.WithCancel(t.Context())
		cancel()
		if err := s.acquire(ended, first); !errors.Is(err, context.Canceled) {
			t.Errorf("acquire(first=%v) on an ended context = %v, want context.Canceled", first, err)
		}
		if s.free != 1 {
			t.Errorf("free slots after acquire(first=%v) refused = %d, want 1", first, s.free)
		}
	}
}

func TestWaitFor_anEndAlwaysWinsOverReady(t *testing.T) {
	ready := make(chan struct{})
	close(ready)
	stopped := make(chan struct{})
	close(stopped)
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	for range 64 {
		if err := waitFor(ended, ready, make(chan struct{})); !errors.Is(err, context.Canceled) {
			t.Fatalf("waitFor with ready and an ended context = %v, want context.Canceled", err)
		}
		if err := waitFor(t.Context(), ready, stopped); !errors.Is(err, errLeft) {
			t.Fatalf("waitFor with ready and the gate stopped = %v, want errLeft", err)
		}
	}
	if err := waitFor(t.Context(), ready, make(chan struct{})); err != nil {
		t.Errorf("waitFor with only ready = %v, want nil", err)
	}
}

func TestLockRecords_anEndedContextLeavesTheLockFree(t *testing.T) {
	g := endedTestGate(t)
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	for range 64 {
		if err := g.lockRecords(ended); !errors.Is(err, context.Canceled) {
			t.Fatalf("lockRecords on an ended context = %v, want context.Canceled", err)
		}
		if n := len(g.records); n != 0 {
			t.Fatalf("records lock held (%d) after a refused lockRecords", n)
		}
	}
}

func TestWaitFor_theContextOutranksAStop(t *testing.T) {
	ready, stopped := make(chan struct{}), make(chan struct{})
	close(ready)
	close(stopped)
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	for range 64 {
		if err := waitFor(ended, ready, stopped); !errors.Is(err, context.Canceled) {
			t.Fatalf("waitFor with an ended context, a stop and ready = %v, want context.Canceled", err)
		}
	}
	if err := waitFor(t.Context(), ready, nil); err != nil {
		t.Errorf("waitFor with ready and a nil stop = %v, want nil", err)
	}
}

func TestSlots_anEndedWaiterPassesAHandedSlotOn(t *testing.T) {
	for range 64 {
		synctest.Test(t, func(t *testing.T) {
			s := &slots{stop: make(chan struct{})}
			ctx := newBarrier(t)
			endedErr, liveErr := make(chan error, 1), make(chan error, 1)
			go func() { endedErr <- s.acquire(ctx, false) }()
			<-ctx.entered
			go func() { liveErr <- s.acquire(t.Context(), false) }()
			synctest.Wait()
			s.release()
			ctx.end()
			if err := <-endedErr; !errors.Is(err, context.Canceled) {
				t.Fatalf("the ended waiter's acquire = %v, want context.Canceled", err)
			}
			if err := <-liveErr; err != nil {
				t.Fatalf("the live waiter's acquire = %v, want the handed slot", err)
			}
			if s.free != 0 {
				t.Fatalf("free slots = %d, want 0 (the one slot is the live waiter's)", s.free)
			}
		})
	}
}

func TestLockRecords_aWaiterEndedAsTheLockFreesLeavesItFree(t *testing.T) {
	for range 64 {
		synctest.Test(t, func(t *testing.T) {
			g := endedTestGate(t)
			g.records <- struct{}{}
			ctx := newBarrier(t)
			res := make(chan error, 1)
			go func() { res <- g.lockRecords(ctx) }()
			<-ctx.entered
			g.unlockRecords()
			ctx.end()
			if err := <-res; !errors.Is(err, context.Canceled) {
				t.Fatalf("lockRecords ended as the lock freed = %v, want context.Canceled", err)
			}
			if n := len(g.records); n != 0 {
				t.Fatalf("records lock held (%d) after the ended waiter", n)
			}
		})
	}
}

func TestGrant_anEndedAttemptLosesNoTieToAFinishedClassification(t *testing.T) {
	for range 64 {
		synctest.Test(t, func(t *testing.T) {
			g := endedTestGate(t)
			g.mu.Lock()
			g.classifying = 1
			g.mu.Unlock()
			ctx := newBarrier(t)
			res := make(chan error, 1)
			go func() { res <- g.grant(ctx, nil, "") }()
			<-ctx.entered
			g.mu.Lock()
			g.classifying = 0
			close(g.classified)
			g.classified = make(chan struct{})
			g.mu.Unlock()
			ctx.end()
			if err := <-res; !errors.Is(err, context.Canceled) {
				t.Fatalf("grant ended as the classification finished = %v, want context.Canceled", err)
			}
		})
	}
}

func TestAdmit_anEndedCallLosesNoTieToAFinishedTrial(t *testing.T) {
	for range 64 {
		synctest.Test(t, func(t *testing.T) {
			g := endedTestGate(t)
			b := g.Bind(t.Context(), masked.Secret{})
			running := make(chan struct{})
			g.mu.Lock()
			g.trial = trial{after: time.Now().Add(-time.Second), running: running}
			g.mu.Unlock()
			ctx := newBarrier(t)
			res := make(chan error, 1)
			go func() {
				_, _, err := b.admit(ctx, Person, true, nil)
				res <- err
			}()
			<-ctx.entered
			g.mu.Lock()
			close(running)
			g.trial = trial{}
			g.mu.Unlock()
			ctx.end()
			if err := <-res; !errors.Is(err, context.Canceled) {
				t.Fatalf("admit ended as the trial it waited on finished = %v, want context.Canceled", err)
			}
		})
	}
}

func TestPace_theContextOutranksTheGateLeaving(t *testing.T) {
	g := endedTestGate(t)
	g.leave(ErrRemoved)
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	for range 64 {
		if err := g.pace(ended, &starter{}); !errors.Is(err, context.Canceled) {
			t.Fatalf("pace on an ended context with the gate gone = %v, want context.Canceled", err)
		}
	}
}

func TestPace_anEndedContextIsNotADueStart(t *testing.T) {
	g := endedTestGate(t)
	s, err := g.queueStart(t.Context(), false)
	if err != nil {
		t.Fatalf("queueStart: %v", err)
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if err := g.pace(ended, s); !errors.Is(err, context.Canceled) {
		t.Errorf("pace of a due start on an ended context = %v, want context.Canceled", err)
	}
}

func TestQueueStart_anEndedContextJoinsNoQueue(t *testing.T) {
	g := endedTestGate(t)
	respaced := g.respaced
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if s, err := g.queueStart(ended, true); s != nil || !errors.Is(err, context.Canceled) {
		t.Errorf("queueStart on an ended context = (%v, %v), want (nil, context.Canceled)", s, err)
	}
	if len(g.starts) != 0 || g.respaced != respaced {
		t.Errorf("start queue %d long, respaced replaced %v; want an empty queue, no wake", len(g.starts), g.respaced != respaced)
	}
}

func TestAct_aQueuedCallWhoseContextEndsIsRefusedUnsent(t *testing.T) {
	for range 64 {
		synctest.Test(t, func(t *testing.T) {
			g := endedTestGate(t)
			b := g.Bind(t.Context(), masked.Secret{})
			holds := [maxInFlight]chan struct{}{}
			var calls sync.WaitGroup
			for i := range holds {
				holds[i] = make(chan struct{})
				calls.Go(func() { _ = b.Call(t.Context(), Person, func(context.Context) error { <-holds[i]; return nil }) })
			}
			synctest.Wait()
			ctx := newBarrier(t)
			called := false
			res := make(chan Result, 1)
			go func() { res <- b.Act(ctx, Person, func(context.Context) error { called = true; return nil }) }()
			<-ctx.entered
			close(holds[0])
			synctest.Wait()
			ctx.end()
			r := <-res
			close(holds[1])
			calls.Wait()
			if r.Outcome != OutcomeRefused || !errors.Is(r.Err, context.Canceled) {
				t.Fatalf("Act ended as a slot was handed to it = %+v, want OutcomeRefused with context.Canceled", r)
			}
			if called {
				t.Fatal("fn ran for an Act whose context ended as a slot was handed to it")
			}
			if g.slots.free != maxInFlight {
				t.Fatalf("free slots = %d, want %d (the handed slot was passed on)", g.slots.free, maxInFlight)
			}
		})
	}
}

// storeCalls counts every call made to it as a WriteStore, a DisableStore
// or a Hasher.
type storeCalls struct{ n int }

func (s *storeCalls) CountSince(context.Context, time.Time) (int, time.Time, error) {
	s.n++
	return 0, time.Time{}, nil
}
func (s *storeCalls) AddWrite(context.Context, time.Time) error    { s.n++; return nil }
func (s *storeCalls) PruneBefore(context.Context, time.Time) error { s.n++; return nil }
func (s *storeCalls) Disables(context.Context, string) ([]Record, error) {
	s.n++
	return nil, nil
}
func (s *storeCalls) PutDisable(context.Context, string, Record) error    { s.n++; return nil }
func (s *storeCalls) DeleteDisable(context.Context, string, string) error { s.n++; return nil }
func (s *storeCalls) Hash(context.Context, masked.Secret) (string, error) { s.n++; return "", nil }
func (s *storeCalls) Verify(context.Context, string, masked.Secret) (bool, error) {
	s.n++
	return false, nil
}

func TestLiveStores_anEndedContextStartsNoStoreCall(t *testing.T) {
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	st := &storeCalls{}
	w, r := liveWrites{st}, liveRecords{s: st, h: st}
	for name, call := range map[string]func() error{
		"CountSince":    func() error { _, _, err := w.CountSince(ended, time.Time{}); return err },
		"AddWrite":      func() error { return w.AddWrite(ended, time.Time{}) },
		"PruneBefore":   func() error { return w.PruneBefore(ended, time.Time{}) },
		"Disables":      func() error { _, err := r.Disables(ended, "svc"); return err },
		"PutDisable":    func() error { return r.PutDisable(ended, "svc", Record{}) },
		"DeleteDisable": func() error { return r.DeleteDisable(ended, "svc", "fp") },
		"Hash":          func() error { _, err := r.Hash(ended, masked.Secret{}); return err },
		"Verify":        func() error { _, err := r.Verify(ended, "fp", masked.Secret{}); return err },
	} {
		if err := call(); !errors.Is(err, context.Canceled) {
			t.Errorf("%s on an ended context = %v, want context.Canceled", name, err)
		}
	}
	if st.n != 0 {
		t.Errorf("store calls started on an ended context = %d, want 0", st.n)
	}
}

// barrierContext pauses its first Done call until end, so a test can make
// the other case of the select that called it ready before the select reads
// either case; end ends the context, then lets Done return.
type barrierContext struct {
	context.Context
	cancel        context.CancelFunc
	entered, pass chan struct{}
	once          sync.Once
}

func newBarrier(t *testing.T) *barrierContext {
	ctx, cancel := context.WithCancel(t.Context())
	return &barrierContext{Context: ctx, cancel: cancel, entered: make(chan struct{}), pass: make(chan struct{})}
}

func (c *barrierContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.entered); <-c.pass })
	return c.Context.Done()
}

func (c *barrierContext) end() {
	c.cancel()
	close(c.pass)
}

// endedTestGate is a plain gate with no records.
func endedTestGate(t *testing.T) *Gate {
	t.Helper()
	dests, _ := ParseDestinations([]string{"http://svc.test/"})
	g, err := New(Config{Service: "svc", Destinations: dests, Classify: func(error) Answer { return Answer{Kind: OK} }, Disables: &noRecords{}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return g
}

// endsUnderLock is a context that is live until it is read while mu is held,
// and canceled from then on: a read made before taking mu sees it live.
type endsUnderLock struct {
	context.Context
	cancel context.CancelFunc
	mu     *sync.Mutex
}

func newEndsUnderLock(t *testing.T, mu *sync.Mutex) *endsUnderLock {
	ctx, cancel := context.WithCancel(t.Context())
	return &endsUnderLock{Context: ctx, cancel: cancel, mu: mu}
}

func (c *endsUnderLock) Err() error {
	if c.Context.Err() == nil {
		if c.mu.TryLock() {
			c.mu.Unlock()
			return nil
		}
		c.cancel()
	}
	return c.Context.Err()
}

func TestTeach_aContextEndedUnderTheLockAppliesNothing(t *testing.T) {
	g := endedTestGate(t)
	b := g.Bind(t.Context(), masked.NewSecret("key-a"))
	for _, a := range []Answer{{Kind: Transient}, {Kind: Transient}, {Kind: Transient}, {Kind: Transient}, {Kind: Transient}, {Kind: Refused}} {
		ctx := newEndsUnderLock(t, &g.mu)
		if g.teach(ctx, b, a) {
			t.Fatalf("teach applied %+v on a context that ended under the lock", a)
		}
	}
	if s := b.State(); s.Health != HealthOK {
		t.Errorf("State after lessons on contexts that ended under the lock = %+v, want ok", s)
	}
}

func TestLearn_aLessonWhoseContextEndsUnderTheLockKeepsFnsVerdict(t *testing.T) {
	refusal := errors.New("401 Unauthorized")
	cfg := Config{Service: "svc", Classify: func(error) Answer { return Answer{Kind: Refused, Attributed: true, Status: 401} }, Disables: &noRecords{}}
	g, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	b := g.Bind(t.Context(), masked.NewSecret("key-a"))
	v, own := g.learn(newEndsUnderLock(t, &g.mu), b, &cfg, refusal, &sent{})
	if v.result != resultCanceled || !errors.Is(v.err, context.Canceled) || v.answer.Kind != Transient {
		t.Errorf("learn's verdict for a context that ended under the lock = %+v, want canceled with context.Canceled and a Transient answer", v)
	}
	if !errors.Is(own.err, refusal) || own.answer.Kind != Refused {
		t.Errorf("learn's own verdict = %+v, want fn's refusal and its Refused answer", own)
	}
	if s := b.State(); s.Health != HealthOK {
		t.Errorf("State after a lesson whose context ended under the lock = %+v, want ok", s)
	}
}

// endsAfterTheLock is a context that ends once it has been read while mu was
// held and is then read with mu free: the read after a locked step sees it
// ended, every read before it live.
type endsAfterTheLock struct {
	context.Context
	cancel context.CancelFunc
	mu     *sync.Mutex
	locked bool
}

func (c *endsAfterTheLock) Err() error {
	if c.Context.Err() == nil {
		if !c.mu.TryLock() {
			c.locked = true
			return nil
		}
		c.mu.Unlock()
		if c.locked {
			c.cancel()
		}
	}
	return c.Context.Err()
}

func TestLearn_aLessonThatAppliesNothingAnswersTheEndedContext(t *testing.T) {
	refusedAnswer := Answer{Kind: Refused, Attributed: true, Status: 401}
	for _, tc := range []struct {
		name              string
		a                 Answer
		credential        string
		release, canceled bool
	}{
		{name: "no_credential", a: refusedAnswer, canceled: true},
		{name: "released_refused", a: refusedAnswer, credential: "key-a", release: true, canceled: true},
		{name: "released_transient", a: Answer{Kind: Transient}, credential: "key-a", release: true, canceled: true},
		{name: "applied", a: refusedAnswer, credential: "key-a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fnErr := errors.New("upstream failed")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cfg := Config{Service: "svc", Classify: func(error) Answer { return tc.a }, Disables: &noRecords{}}
			if !tc.canceled {
				// The applied lesson's own state delivery ends ctx.
				cfg.Observer.State = func(_ string, s State) {
					if s.Health == HealthDisabled {
						cancel()
					}
				}
			}
			g, err := New(cfg)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			var credential masked.Secret
			if tc.credential != "" {
				credential = masked.NewSecret(tc.credential)
			}
			b := g.Bind(t.Context(), credential)
			if tc.release {
				b.Release()
			}
			lctx := context.Context(ctx)
			if tc.canceled {
				lctx = &endsAfterTheLock{Context: ctx, cancel: cancel, mu: &g.mu}
			}
			v, own := g.learn(lctx, b, &cfg, fnErr, &sent{})
			wantAnswer := Answer{Kind: Transient, Cause: httpclient.CauseOf(context.Canceled)}
			if tc.canceled && (v.result != "canceled" || !errors.Is(v.err, context.Canceled) || v.answer != wantAnswer) {
				t.Errorf("learn's verdict = %+v, want canceled with context.Canceled and %+v", v, wantAnswer)
			}
			if !tc.canceled && (v.result != "refused" || !errors.Is(v.err, fnErr) || v.answer != tc.a) {
				t.Errorf("learn's verdict = %+v, want refused with fn's %v and %+v", v, fnErr, tc.a)
			}
			if !errors.Is(own.err, fnErr) || own.answer != tc.a {
				t.Errorf("learn's own verdict = %+v, want fn's error and %+v", own, tc.a)
			}
			if !tc.canceled && (ctx.Err() == nil || b.State().Health != HealthDisabled) {
				t.Errorf("after the applied lesson: ctx %v, State %+v; want ctx ended and the credential disabled", ctx.Err(), b.State())
			}
		})
	}
}

func TestProbe_aCleanupEndedWaitingForTheRecordsLockIsHeardAsCanceled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var heard string
		dests, _ := ParseDestinations([]string{"http://svc.test/"})
		g, err := New(Config{
			Service: "svc", Destinations: dests, Classify: func(error) Answer { return Answer{Kind: OK} }, Disables: &noRecords{},
			Observer: Observer{Call: func(_ string, _ Class, result string, _ time.Duration) { heard = result }},
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		g.records <- struct{}{}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		var ranLive bool
		cleared, err := g.Probe(ctx, masked.NewSecret("key-a"), func(ctx context.Context) error {
			ranLive = ctx.Err() == nil
			return nil
		})
		<-g.records
		if !ranLive {
			t.Error("fn ran on an ended context, want the deadline to pass in the cleanup")
		}
		if cleared || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Probe whose cleanup waited out its deadline for the records lock = %v, %v; want false and context.DeadlineExceeded", cleared, err)
		}
		if heard != "canceled" {
			t.Errorf("Observer.Call heard the cleanup ended at the records lock as %q, want canceled", heard)
		}
	})
}
