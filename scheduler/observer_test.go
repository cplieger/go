package scheduler_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/scheduler/v3"
	"github.com/cplieger/go/scheduler/v3/internal/memstore"
)

// step is one Transition without its job's identity.
type step struct {
	at     time.Duration // since the test's start
	phase  scheduler.Phase
	result scheduler.Result
}

// steps answers id's transitions as steps since t0, failing the test when
// one names another kind or scope.
func steps(t *testing.T, seen *transitions, id scheduler.ID, kind scheduler.Kind, scope string, t0 time.Time) []step {
	t.Helper()
	var out []step
	for _, tr := range seen.of(id) {
		if tr.Kind != kind || tr.Scope != scope {
			t.Errorf("transition %+v, want kind %s scope %q", tr, kind, scope)
		}
		out = append(out, step{tr.At.Sub(t0), tr.Phase, tr.Result})
	}
	return out
}

func TestObserverTransitionsInOrder(t *testing.T) {
	t.Run("queued, started, each phase, committing and the end", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			t0 := time.Now()
			full := spec("full", "passes")
			full.Phases = []scheduler.Phase{"fetched", "judged"}
			full.Run = func(_ context.Context, run *scheduler.Run[payload]) scheduler.End {
				run.Reached("fetched")
				time.Sleep(time.Second)
				run.Reached("judged")
				run.Reached("judged")
				time.Sleep(time.Second)
				run.Commit()
				time.Sleep(time.Second)
				return scheduler.End{Result: scheduler.ResultOK}
			}
			blocker := spec("quick", "passes")
			blocker.Run = func(context.Context, *scheduler.Run[payload]) scheduler.End {
				time.Sleep(5 * time.Second)
				return scheduler.End{Result: scheduler.ResultOK}
			}
			seen := &transitions{}
			r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{full, blocker}, Observer: seen.observer()})
			r.start(t, timer("quick", "", payload{}))
			synctest.Wait()
			s := r.start(t, api("full", "source:a", "alice", payload{}))
			if again := r.start(t, api("full", "source:a", "bob", payload{})); !again.Joined || again.Job != s.Job {
				t.Fatalf("a second request = %+v, want it joined to %s", again, s.Job)
			}
			time.Sleep(time.Minute)
			want := []step{
				{0, scheduler.PhaseQueued, ""},
				{5 * time.Second, scheduler.PhaseStarted, ""},
				{5 * time.Second, "fetched", ""},
				{6 * time.Second, "judged", ""},
				{7 * time.Second, scheduler.PhaseCommitting, ""},
				{8 * time.Second, scheduler.PhaseCommitting, scheduler.ResultOK},
			}
			if got := steps(t, seen, s.Job, "full", "source:a", t0); !slices.Equal(got, want) {
				t.Errorf("transitions %v, want %v", got, want)
			}
		})
	})

	t.Run("a queued job cancelled", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			t0 := time.Now()
			seen := &transitions{}
			r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{spec("scan", "heavy")}, Observer: seen.observer()})
			gate := make(chan struct{})
			r.start(t, api("scan", "a", "alice", payload{Gate: gate}))
			synctest.Wait()
			s := r.start(t, api("scan", "b", "alice", payload{}))
			time.Sleep(time.Second)
			if _, err := r.ex.Cancel(t.Context(), s.Job); err != nil {
				t.Fatalf("Cancel = %v", err)
			}
			synctest.Wait()
			want := []step{{0, scheduler.PhaseQueued, ""}, {time.Second, scheduler.PhaseQueued, scheduler.ResultCancelled}}
			if got := steps(t, seen, s.Job, "scan", "b", t0); !slices.Equal(got, want) {
				t.Errorf("transitions %v, want %v", got, want)
			}
			close(gate)
		})
	})

	t.Run("concurrent starts each observe their steps once and in order", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			t0 := time.Now()
			k := spec("step", "")
			k.Phases = []scheduler.Phase{"a", "b"}
			k.Run = func(_ context.Context, run *scheduler.Run[payload]) scheduler.End {
				run.Reached("a")
				run.Reached("b")
				run.Commit()
				return scheduler.End{Result: scheduler.ResultOK}
			}
			seen := &transitions{}
			r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{k}, Observer: seen.observer(), MaxQueued: 32})
			synctest.Wait()
			ids := make([]scheduler.ID, 20)
			var wg sync.WaitGroup
			for i := range ids {
				wg.Go(func() {
					s, err := r.ex.Start(t.Context(), timer("step", fmt.Sprintf("s:%d", i), payload{}))
					if err != nil {
						t.Errorf("Start(step \"s:%d\") = %v, want nil", i, err)
					}
					ids[i] = s.Job
				})
			}
			wg.Wait()
			synctest.Wait()
			want := []step{
				{0, scheduler.PhaseQueued, ""},
				{0, scheduler.PhaseStarted, ""},
				{0, "a", ""},
				{0, "b", ""},
				{0, scheduler.PhaseCommitting, ""},
				{0, scheduler.PhaseCommitting, scheduler.ResultOK},
			}
			for i, id := range ids {
				if got := steps(t, seen, id, "step", fmt.Sprintf("s:%d", i), t0); !slices.Equal(got, want) {
					t.Errorf("job %d transitions %v, want %v", i, got, want)
				}
			}
		})
	})

	t.Run("jobs queued one after another are observed in that order", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			seen := &transitions{}
			r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{spec("scan", "passes")}, Observer: seen.observer()})
			gate := make(chan struct{})
			blocker := r.start(t, timer("scan", "blocker", payload{Gate: gate}))
			synctest.Wait()
			var want []scheduler.ID
			for i := range 5 {
				want = append(want, r.start(t, timer("scan", fmt.Sprintf("s:%d", i), payload{})).Job)
			}
			synctest.Wait()
			var got []scheduler.ID
			seen.mu.Lock()
			for _, tr := range seen.all {
				if tr.Phase == scheduler.PhaseQueued && tr.Result == "" && tr.Job != blocker.Job {
					got = append(got, tr.Job)
				}
			}
			seen.mu.Unlock()
			if !slices.Equal(got, want) {
				t.Errorf("queued transitions observed for %v, want %v in Start order", got, want)
			}
			close(gate)
		})
	})

	t.Run("a job started before Run is observed once Run starts", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			t0 := time.Now()
			sweep := spec("sweep", "")
			sweep.Kept = 0
			sweep.Run = func(context.Context, *scheduler.Run[payload]) scheduler.End {
				return scheduler.End{Result: scheduler.ResultOK}
			}
			seen := &transitions{}
			ex, err := scheduler.NewExecutor(scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{sweep}, Observer: seen.observer()})
			if err != nil {
				t.Fatalf("NewExecutor = %v, want nil", err)
			}
			s, err := ex.Start(t.Context(), timer("sweep", "", payload{}))
			if err != nil {
				t.Fatalf("Start before Run = %v, want nil", err)
			}
			synctest.Wait()
			if got := seen.of(s.Job); len(got) != 0 {
				t.Errorf("transitions %v before Run, want none", got)
			}
			if n := ex.Undelivered(); n != 1 {
				t.Errorf("%d calls queued before Run, want 1, the queued transition", n)
			}
			ctx, cancel := context.WithCancel(t.Context())
			ran := make(chan struct{})
			go func() {
				defer close(ran)
				_ = ex.Run(ctx)
			}()
			t.Cleanup(func() {
				cancel()
				<-ran
			})
			synctest.Wait()
			want := []step{
				{0, scheduler.PhaseQueued, ""},
				{0, scheduler.PhaseStarted, ""},
				{0, scheduler.PhaseStarted, scheduler.ResultOK},
			}
			if got := steps(t, seen, s.Job, "sweep", "", t0); !slices.Equal(got, want) {
				t.Errorf("transitions %v, want %v", got, want)
			}
		})
	})

	t.Run("a kind that keeps no record is observed alike", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			t0 := time.Now()
			sweep := spec("sweep", "")
			sweep.Kept = 0
			seen := &transitions{}
			r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{sweep}, Observer: seen.observer()})
			s := r.start(t, timer("sweep", "", payload{}))
			synctest.Wait()
			want := []step{
				{0, scheduler.PhaseQueued, ""},
				{0, scheduler.PhaseStarted, ""},
				{0, scheduler.PhaseStarted, scheduler.ResultOK},
			}
			if got := steps(t, seen, s.Job, "sweep", "", t0); !slices.Equal(got, want) {
				t.Errorf("transitions %v, want %v", got, want)
			}
		})
	})
}

// TestObserverHoldsNoLock runs on the real clock: a goroutine waiting on a
// held mutex is not durably blocked, so inside a synctest bubble a lock held
// across the Observer would hang the test instead of failing it.
func TestObserverHoldsNoLock(t *testing.T) {
	var (
		ex      *scheduler.Executor[payload]
		mu      sync.Mutex
		blocked []string
		n       int
	)
	ended := make(chan struct{})
	// call runs Start, Cancel and Deadline on another goroutine and waits for
	// them, as an Observer that waits on another part of the app would.
	call := func(where string) {
		mu.Lock()
		n++
		scope := fmt.Sprintf("side:%d", n)
		mu.Unlock()
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = ex.Start(t.Context(), api("side", scope, "bob", payload{}))
			_, _ = ex.Cancel(t.Context(), "unknown")
			_ = ex.Deadline("full", "")
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			mu.Lock()
			blocked = append(blocked, where)
			mu.Unlock()
		}
	}
	obs := scheduler.Observer{
		Transition: func(tr scheduler.Transition) {
			if tr.Kind != "full" {
				return
			}
			call(fmt.Sprintf("transition %s %s", tr.Phase, tr.Result))
			if tr.Result != "" {
				close(ended)
			}
		},
		SlotWait: func(slot string, _ scheduler.Class, _ time.Duration) {
			if slot == "passes" {
				call("slot wait")
			}
		},
	}
	full := spec("full", "passes")
	full.Phases = []scheduler.Phase{"fetched"}
	full.Run = func(_ context.Context, run *scheduler.Run[payload]) scheduler.End {
		run.Reached("fetched")
		run.Commit()
		return scheduler.End{Result: scheduler.ResultOK}
	}
	r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{full, spec("side", "")}, Observer: obs})
	ex = r.ex
	r.start(t, api("full", "", "alice", payload{}))
	select {
	case <-ended:
	case <-time.After(30 * time.Second):
		t.Fatal("the job's end was not observed within 30 seconds")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(blocked) != 0 {
		t.Errorf("calls into the executor from the Observer blocked at %q, want none", blocked)
	}
	if n != 6 {
		t.Errorf("the Observer was called %d times for the job, want queued, started, fetched, committing, the end and its slot wait", n)
	}
}

func TestSlotWaitNamedSlotOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		type wait struct {
			slot   string
			class  scheduler.Class
			waited time.Duration
		}
		var (
			mu    sync.Mutex
			waits []wait
		)
		obs := scheduler.Observer{SlotWait: func(slot string, c scheduler.Class, waited time.Duration) {
			mu.Lock()
			defer mu.Unlock()
			waits = append(waits, wait{slot, c, waited})
		}}
		align := spec("align", "heavy")
		align.Run = func(context.Context, *scheduler.Run[payload]) scheduler.End {
			time.Sleep(10 * time.Second)
			return scheduler.End{Result: scheduler.ResultOK}
		}
		resync := grab(done)
		resync.Kind, resync.Slot = "resync", "heavy"
		refresh := spec("refresh", "")
		r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{align, resync, refresh}, Observer: obs})

		r.start(t, api("align", "a", "alice", payload{}))
		r.start(t, timer("align", "b", payload{}))
		time.Sleep(25 * time.Second)
		r.start(t, api("resync", "", "alice", payload{N: 2}))
		r.start(t, api("refresh", "", "alice", payload{}))
		r.start(t, timer("refresh", "x", payload{}))
		synctest.Wait()

		want := []wait{
			{"heavy", scheduler.Interactive, 0},
			{"heavy", scheduler.Automatic, 10 * time.Second},
			{"heavy", scheduler.Batch, 0},
			{"heavy", scheduler.Batch, 0},
		}
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(waits, want) {
			t.Errorf("slot waits %v, want %v: one per take of a named slot, none for slot \"\"", waits, want)
		}
	})
}

// className names a class in a test's expected log.
var className = map[scheduler.Class]string{
	scheduler.Interactive: "Interactive", scheduler.Automatic: "Automatic", scheduler.Batch: "Batch",
}

// orderLog is one log of a kind's transitions and of every slot wait, in the
// order the Observer was told of them.
type orderLog struct {
	kind    scheduler.Kind
	entries []string
	mu      sync.Mutex
}

func (l *orderLog) observer() scheduler.Observer {
	add := func(s string) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.entries = append(l.entries, s)
	}
	return scheduler.Observer{
		Transition: func(tr scheduler.Transition) {
			if tr.Kind == l.kind {
				add(fmt.Sprintf("%s %s %s", tr.Kind, tr.Phase, tr.Result))
			}
		},
		SlotWait: func(_ string, c scheduler.Class, waited time.Duration) {
			add(fmt.Sprintf("wait %s %v", className[c], waited))
		},
	}
}

func (l *orderLog) list() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.entries)
}

func TestSlotWaitInJobOrder(t *testing.T) {
	t.Run("a job queued behind a running one", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			blocker := spec("block", "passes")
			blocker.Run = func(context.Context, *scheduler.Run[payload]) scheduler.End {
				time.Sleep(10 * time.Second)
				return scheduler.End{Result: scheduler.ResultOK}
			}
			l := &orderLog{kind: "job"}
			r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{blocker, spec("job", "passes")}, Observer: l.observer()})
			r.start(t, api("block", "", "alice", payload{}))
			synctest.Wait()
			r.start(t, api("job", "", "alice", payload{}))
			time.Sleep(time.Minute)
			synctest.Wait()
			want := []string{"wait Interactive 0s", "job queued ", "wait Interactive 10s", "job started ", "job started ok"}
			if got := l.list(); !slices.Equal(got, want) {
				t.Errorf("observed %q, want %q", got, want)
			}
		})
	})

	t.Run("a yield taking its slot back", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			nap := spec("nap", "passes")
			nap.Run = func(ctx context.Context, run *scheduler.Run[payload]) scheduler.End {
				_ = run.Yield(ctx, time.Now().Add(time.Minute))
				return scheduler.End{Result: scheduler.ResultOK}
			}
			l := &orderLog{kind: "nap"}
			r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{nap}, Observer: l.observer()})
			r.start(t, api("nap", "", "alice", payload{}))
			time.Sleep(2 * time.Minute)
			synctest.Wait()
			want := []string{"nap queued ", "wait Interactive 0s", "nap started ", "wait Interactive 0s", "nap started ok"}
			if got := l.list(); !slices.Equal(got, want) {
				t.Errorf("observed %q, want %q", got, want)
			}
		})
	})

	t.Run("a batch of two items on a named slot", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			k := grab(done)
			k.Slot = "passes"
			l := &orderLog{kind: "grab"}
			r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{k}, Observer: l.observer()})
			r.start(t, api("grab", "", "alice", payload{N: 2}))
			synctest.Wait()
			want := []string{"grab queued ", "grab started ", "wait Batch 0s", "wait Batch 0s", "grab started ok"}
			if got := l.list(); !slices.Equal(got, want) {
				t.Errorf("observed %q, want %q", got, want)
			}
		})
	})
}

// goid answers the calling goroutine's id, read from its stack header
// "goroutine N [".
func goid(t *testing.T) uint64 {
	t.Helper()
	buf := make([]byte, 64)
	buf = buf[:runtime.Stack(buf, false)]
	field := strings.Fields(strings.TrimPrefix(string(buf), "goroutine "))
	if len(field) == 0 {
		t.Errorf("stack header %q, want \"goroutine N [\"", buf)
		return 0
	}
	id, err := strconv.ParseUint(field[0], 10, 64)
	if err != nil {
		t.Errorf("stack header %q: %v", buf, err)
	}
	return id
}

// goids is a set of goroutine ids.
type goids struct {
	ids map[uint64]bool
	mu  sync.Mutex
}

func (g *goids) add(id uint64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ids == nil {
		g.ids = map[uint64]bool{}
	}
	g.ids[id] = true
}

func (g *goids) list() []uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Sorted(maps.Keys(g.ids))
}

func TestObserverCallsOnOneGoroutine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var observers, runs goids
		seen := &transitions{}
		record := seen.observer().Transition
		var waits atomic.Int32
		obs := scheduler.Observer{
			Transition: func(tr scheduler.Transition) {
				observers.add(goid(t))
				record(tr)
			},
			SlotWait: func(string, scheduler.Class, time.Duration) {
				observers.add(goid(t))
				waits.Add(1)
			},
		}
		full := spec("full", "passes")
		full.Phases = []scheduler.Phase{"fetched"}
		full.Run = func(_ context.Context, run *scheduler.Run[payload]) scheduler.End {
			run.Reached("fetched")
			run.Commit()
			return scheduler.End{Result: scheduler.ResultOK}
		}
		nap := spec("nap", "passes")
		nap.Run = func(ctx context.Context, run *scheduler.Run[payload]) scheduler.End {
			_ = run.Yield(ctx, time.Now().Add(time.Hour))
			return scheduler.End{Result: scheduler.ResultOK}
		}
		batch := grab(done)
		batch.Slot = "passes"
		hold := spec("hold", "passes")
		hold.Run = work(&runLog{})
		proxy := spec("proxy", "passes")
		proxy.OnBehalf = true
		proxy.Run = hold.Run
		kinds := []scheduler.KindSpec[payload]{full, nap, batch, hold, proxy}
		for i := range kinds {
			run := kinds[i].Run
			kinds[i].Run = func(ctx context.Context, r *scheduler.Run[payload]) scheduler.End {
				runs.add(goid(t))
				return run(ctx, r)
			}
		}
		r := newRig(t, scheduler.Config[payload]{Kinds: kinds, Observer: obs})
		ex := r.ex
		caller := goid(t)
		var ids []scheduler.ID
		start := func(j scheduler.Job[payload]) scheduler.ID {
			s := r.start(t, j)
			ids = append(ids, s.Job)
			return s.Job
		}

		start(api("full", "", "alice", payload{}))
		synctest.Wait()
		napped := start(api("nap", "", "alice", payload{}))
		synctest.Wait()
		if !ex.Wake(napped) {
			t.Errorf("Wake(%s) = false, want the yielded job woken", napped)
		}
		synctest.Wait()
		start(api("grab", "", "alice", payload{N: 2}))
		synctest.Wait()
		gate := make(chan struct{})
		start(api("hold", "a", "alice", payload{Gate: gate}))
		synctest.Wait()
		cancelled := start(api("hold", "b", "alice", payload{}))
		if _, err := ex.Cancel(t.Context(), cancelled); err != nil {
			t.Errorf("Cancel(%s) = %v, want nil", cancelled, err)
		}
		start(api("proxy", "", "bob", payload{}))
		ex.CredentialEnded("bob")
		start(api("hold", "c", "alice", payload{}))
		resume, err := ex.Hold(t.Context(), true)
		if err != nil {
			t.Fatalf("Hold(all) = %v, want nil", err)
		}
		resume()
		synctest.Wait()
		close(gate)
		synctest.Wait()

		got := observers.list()
		if len(got) != 1 {
			t.Fatalf("Observer called on goroutines %v, want exactly one", got)
		}
		if got[0] == caller {
			t.Errorf("Observer called on goroutine %d, the caller's", caller)
		}
		if slices.Contains(runs.list(), got[0]) {
			t.Errorf("Observer called on goroutine %d, a job's", got[0])
		}
		if waits.Load() == 0 {
			t.Error("no SlotWait observed, want one per take of slot passes")
		}
		for _, id := range ids {
			if len(seen.of(id)) == 0 {
				t.Errorf("no transition of job %s observed", id)
			}
		}
	})
}

func TestObserverToldBeforeRunReturns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obsGate := make(chan struct{})
		release := sync.OnceFunc(func() { close(obsGate) })
		var first sync.Once
		seen := &transitions{}
		record := seen.observer().Transition
		obs := scheduler.Observer{Transition: func(tr scheduler.Transition) {
			first.Do(func() { <-obsGate })
			record(tr)
		}}
		// slow returns a second after its ctx ends, so its end is posted after
		// every record write Run waits on.
		slow := spec("slow", "passes")
		slow.Run = func(ctx context.Context, _ *scheduler.Run[payload]) scheduler.End {
			<-ctx.Done()
			time.Sleep(time.Second)
			return scheduler.End{Result: scheduler.ResultOK}
		}
		s := newGatedStore()
		ctx, cancel := context.WithCancel(t.Context())
		r, done := (&rig{store: s.Store, log: &runLog{}}).run(t, ctx, scheduler.Config[payload]{
			Kinds: []scheduler.KindSpec[payload]{slow, spec("scan", "passes")}, Records: s, Observer: obs,
		})
		t.Cleanup(func() {
			cancel()
			release()
			<-done
		})
		running := r.start(t, api("slow", "", "alice", payload{}))
		synctest.Wait()
		queued := r.start(t, api("scan", "b", "alice", payload{}))
		g := s.gate(memstore.OpInsert)
		admitting := make(chan scheduler.Started, 1)
		go func() {
			st, err := r.ex.Start(t.Context(), api("scan", "c", "bob", payload{}))
			if err != nil {
				t.Errorf("Start(scan \"c\") written across the shutdown = %v, want nil", err)
			}
			admitting <- st
		}()
		<-g.entered

		cancel()
		close(g.release)
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("Run returned while the Observer was still in its first call")
		default:
		}
		release()
		<-done

		for name, id := range map[string]scheduler.ID{"running": running.Job, "queued": queued.Job} {
			if trs := seen.of(id); len(trs) == 0 || trs[len(trs)-1].Result != scheduler.ResultInterrupted {
				t.Errorf("the %s job's transitions %v, want the last interrupted", name, trs)
			}
		}
		st := <-admitting
		var got []scheduler.Result
		for _, tr := range seen.of(st.Job) {
			got = append(got, tr.Result)
		}
		if want := []scheduler.Result{"", scheduler.ResultInterrupted}; !slices.Equal(got, want) {
			t.Errorf("the admitting job's transition results %q, want %q: queued, then interrupted", got, want)
		}
		if n := r.ex.Undelivered(); n != 0 {
			t.Errorf("%d Observer calls left queued once Run returned, want 0", n)
		}
	})
}

// TestObserverToldOfTheEndWhenRunStopsAtOnce runs on the real clock: with
// Run's ctx ended before it starts, the job's last transition is often posted
// just before Run stops the delivery goroutine, while that goroutine has not
// yet taken the post's kick. 200 runs reach that window many times.
func TestObserverToldOfTheEndWhenRunStopsAtOnce(t *testing.T) {
	sweep := spec("sweep", "")
	sweep.Kept = 0
	sweep.Run = func(context.Context, *scheduler.Run[payload]) scheduler.End {
		return scheduler.End{Result: scheduler.ResultOK}
	}
	for i := range 200 {
		seen := &transitions{}
		ex, err := scheduler.NewExecutor(scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{sweep}, Observer: seen.observer()})
		if err != nil {
			t.Fatalf("NewExecutor = %v, want nil", err)
		}
		s, err := ex.Start(t.Context(), timer("sweep", "", payload{}))
		if err != nil {
			t.Fatalf("Start = %v, want nil", err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_ = ex.Run(ctx)
		trs := seen.of(s.Job)
		if n := ex.Undelivered(); n != 0 || len(trs) == 0 || trs[len(trs)-1].Result == "" {
			t.Fatalf("run %d: transitions %v and %d calls queued once Run returned, want the end observed and none queued", i, trs, n)
		}
	}
}

func TestObserverAfterRunReturns(t *testing.T) {
	t.Run("calls on the executor", testObserverAfterRunReturnsExecutor)
	t.Run("a Run handle kept past its job's Run", testObserverAfterRunReturnsHandle)
	t.Run("a Yield in flight when its job's Run returns gives back the slot it retakes", testObserverAfterRunReturnsYield)
	t.Run("an Item waiting for its slot when its job's Run returns runs nothing", testObserverAfterRunReturnsItem)
}

func testObserverAfterRunReturnsExecutor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		obs := scheduler.Observer{
			Transition: func(scheduler.Transition) { calls.Add(1) },
			SlotWait:   func(string, scheduler.Class, time.Duration) { calls.Add(1) },
		}
		proxy := spec("proxy", "passes")
		proxy.OnBehalf = true
		r, stop := (&rig{store: memstore.New(), log: &runLog{}}).openUntil(t, scheduler.Config[payload]{
			Kinds: []scheduler.KindSpec[payload]{proxy}, Observer: obs,
		})
		first := r.start(t, api("proxy", "a", "alice", payload{}))
		synctest.Wait()
		stop()
		told := calls.Load()
		stored := len(r.store.All())

		t0 := time.Now()
		if _, err := r.ex.Start(t.Context(), api("proxy", "b", "alice", payload{})); !errors.Is(err, scheduler.ErrQueueFull) {
			t.Errorf("Start after Run returned = %v, want ErrQueueFull", err)
		}
		_, _ = r.ex.Cancel(t.Context(), first.Job)
		r.ex.CredentialEnded("alice")
		if resume, err := r.ex.Hold(t.Context(), true); err != nil {
			t.Errorf("Hold(all) after Run returned = %v, want nil", err)
		} else {
			resume()
		}
		synctest.Wait()
		if d := time.Since(t0); d != 0 {
			t.Errorf("the calls after Run returned took %v, want them answered at once", d)
		}
		if n := len(r.store.All()); n != stored {
			t.Errorf("%d records after the calls, want %d: Start writes none once Run returned", n, stored)
		}
		if n := calls.Load(); n != told {
			t.Errorf("Observer called %d times after Run returned, want none", n-told)
		}
		if n := r.ex.Undelivered(); n != 0 {
			t.Errorf("%d Observer calls queued after Run returned, want 0", n)
		}
	})
}

func testObserverAfterRunReturnsHandle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var calls []string
		add := func(s string) {
			mu.Lock()
			defer mu.Unlock()
			calls = append(calls, s)
		}
		told := func() []string {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(calls)
		}
		obs := scheduler.Observer{
			Transition: func(tr scheduler.Transition) { add(fmt.Sprintf("%s %s %s", tr.Kind, tr.Phase, tr.Result)) },
			SlotWait:   func(string, scheduler.Class, time.Duration) { add("wait") },
			Moved:      func() { add("moved") },
		}
		handles := make(chan *scheduler.Run[payload], 1)
		keep := spec("keep", "passes")
		keep.Proposes = true
		keep.Phases = []scheduler.Phase{"fetched"}
		keep.Run = func(_ context.Context, run *scheduler.Run[payload]) scheduler.End {
			handles <- run
			return scheduler.End{Result: scheduler.ResultOK}
		}
		r, stop := (&rig{store: memstore.New(), log: &runLog{}}).openUntil(t, scheduler.Config[payload]{
			Kinds: []scheduler.KindSpec[payload]{keep, spec("next", "passes")}, Observer: obs,
		})
		s := r.start(t, api("keep", "", "alice", payload{}))
		run := <-handles
		time.Sleep(2 * time.Second) // past Moved's trailing call
		synctest.Wait()
		ended := told()
		misuse := func(when string) {
			run.Reached("fetched")
			run.Progress(1, 2)
			if run.Commit() {
				t.Errorf("Commit %s = true, want false", when)
			}
			if _, err := run.Propose("v"); !errors.Is(err, context.Canceled) {
				t.Errorf("Propose %s = %v, want context.Canceled", when, err)
			}
			t0 := time.Now()
			if err := run.Yield(t.Context(), time.Now().Add(time.Minute)); !errors.Is(err, context.Canceled) || time.Since(t0) != 0 {
				t.Errorf("Yield %s = %v after %v, want context.Canceled at once", when, err, time.Since(t0))
			}
			time.Sleep(2 * time.Second)
			synctest.Wait()
		}

		misuse("after the job's Run returned")
		if got := told(); !slices.Equal(got, ended) {
			t.Errorf("observed %q after the job's Run returned, want only %q, ending with its end", got, ended)
		}
		if rec := r.rec(t, s.Job); rec.Phase != scheduler.PhaseStarted {
			t.Errorf("record phase %q after the kept handle's calls, want %q", rec.Phase, scheduler.PhaseStarted)
		}
		next := r.start(t, api("next", "", "alice", payload{}))
		synctest.Wait()
		r.wantEnd(t, next.Job, scheduler.ResultOK)
		time.Sleep(2 * time.Second)
		synctest.Wait()

		stop()
		before := told()
		misuse("after the executor's Run returned")
		if got := told(); !slices.Equal(got, before) {
			t.Errorf("observed %q after the executor's Run returned, want none", got[len(before):])
		}
		if n := r.ex.Undelivered(); n != 0 {
			t.Errorf("%d Observer calls queued after the executor's Run returned, want 0", n)
		}
	})
}

func testObserverAfterRunReturnsYield(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &orderLog{kind: "nap"}
		yielded := make(chan error, 1)
		ret := make(chan struct{})
		nap := spec("nap", "passes")
		nap.Run = func(ctx context.Context, run *scheduler.Run[payload]) scheduler.End {
			go func() { yielded <- run.Yield(context.WithoutCancel(ctx), time.Now().Add(time.Minute)) }()
			<-ret
			return scheduler.End{Result: scheduler.ResultOK}
		}
		r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{nap, spec("next", "passes")}, Observer: l.observer()})
		s := r.start(t, api("nap", "", "alice", payload{}))
		synctest.Wait()
		close(ret)
		synctest.Wait()
		r.wantEnd(t, s.Job, scheduler.ResultOK)
		time.Sleep(time.Minute)
		synctest.Wait()
		if err := <-yielded; !errors.Is(err, context.Canceled) {
			t.Errorf("Yield whose job's Run returned meanwhile = %v, want context.Canceled", err)
		}
		next := r.start(t, api("next", "", "alice", payload{}))
		synctest.Wait()
		r.wantEnd(t, next.Job, scheduler.ResultOK)
		want := []string{"nap queued ", "wait Interactive 0s", "nap started ", "nap started ok", "wait Interactive 0s"}
		if got := l.list(); !slices.Equal(got, want) {
			t.Errorf("observed %q, want %q: no slot wait for the yield once its job ended", got, want)
		}
	})
}

func testObserverAfterRunReturnsItem(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &orderLog{kind: "grab"}
		var ran atomic.Bool
		item := make(chan error, 1)
		ret := make(chan struct{})
		k := grab(done)
		k.Slot = "passes"
		k.Run = func(ctx context.Context, run *scheduler.Run[payload]) scheduler.End {
			go func() {
				item <- run.Item(context.WithoutCancel(ctx), 0, func(context.Context) scheduler.Line {
					ran.Store(true)
					return scheduler.Line{State: scheduler.LineDone}
				})
			}()
			<-ret
			return scheduler.End{Result: scheduler.ResultOK}
		}
		r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{k, spec("hold", "passes")}, Observer: l.observer()})
		gate := make(chan struct{})
		r.start(t, api("hold", "", "alice", payload{Gate: gate}))
		synctest.Wait()
		s := r.start(t, api("grab", "", "alice", payload{N: 1}))
		synctest.Wait()
		close(ret)
		synctest.Wait()
		r.wantEnd(t, s.Job, scheduler.ResultPartial)
		close(gate)
		synctest.Wait()
		if err := <-item; !errors.Is(err, context.Canceled) {
			t.Errorf("Item whose job's Run returned while it waited = %v, want context.Canceled", err)
		}
		if ran.Load() {
			t.Error("the item's fn ran after its job's Run returned, want it never run")
		}
		r.wantLines(t, s.Job, line(scheduler.LineReview, scheduler.ReasonNotRun))
		want := []string{"wait Interactive 0s", "grab queued ", "grab started ", "grab started partial"}
		if got := l.list(); !slices.Equal(got, want) {
			t.Errorf("observed %q, want %q: no slot wait for the item once its job ended", got, want)
		}
	})
}

// TestObserverToldOfAnEndBeforeTheNextJobInItsSlot hands a slot from a
// running job to one queued behind it, on the real clock and over many
// executors, since nothing the test controls sits between the first job's
// end and the slot's handoff.
func TestObserverToldOfAnEndBeforeTheNextJobInItsSlot(t *testing.T) {
	for i := range 1000 {
		var mu sync.Mutex
		var calls []string
		ends := 0
		bothEnded := make(chan struct{})
		obs := scheduler.Observer{
			Transition: func(tr scheduler.Transition) {
				mu.Lock()
				defer mu.Unlock()
				calls = append(calls, fmt.Sprintf("%s %s %s", tr.Job, tr.Phase, tr.Result))
				if tr.Result != "" {
					ends++
					if ends == 2 {
						close(bothEnded)
					}
				}
			},
			SlotWait: func(string, scheduler.Class, time.Duration) {
				mu.Lock()
				defer mu.Unlock()
				calls = append(calls, "wait")
			},
		}
		r, stop := (&rig{store: memstore.New(), log: &runLog{}}).openUntil(t, scheduler.Config[payload]{
			Kinds: []scheduler.KindSpec[payload]{spec("scan", "passes")}, Observer: obs,
		})
		gate := make(chan struct{})
		a := r.start(t, api("scan", "a", "alice", payload{Gate: gate}))
		b := r.start(t, api("scan", "b", "alice", payload{}))
		close(gate)
		select {
		case <-bothEnded:
		case <-time.After(30 * time.Second):
			t.Fatalf("executor %d: both ends not observed within 30 seconds", i)
		}
		stop()
		mu.Lock()
		got := slices.Clone(calls)
		mu.Unlock()
		waits := func(calls []string) (n int) {
			for _, c := range calls {
				if c == "wait" {
					n++
				}
			}
			return n
		}
		aEnd := slices.Index(got, fmt.Sprintf("%s started ok", a.Job))
		bStarted := slices.Index(got, fmt.Sprintf("%s started ", b.Job))
		if aEnd < 0 || bStarted < aEnd || waits(got[:aEnd]) != 1 || waits(got[aEnd:bStarted]) != 1 {
			t.Fatalf("executor %d observed %q, want one slot wait before the first job's end and one between it and the second's started", i, got)
		}
	}
}

func TestSlowObserverDelaysNoCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		gate := make(chan struct{})
		seen := &transitions{}
		record := seen.observer().Transition
		obs := scheduler.Observer{Transition: func(tr scheduler.Transition) {
			<-gate
			record(tr)
		}}
		r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{spec("quick", "")}, Observer: obs})
		open := sync.OnceFunc(func() { close(gate) })
		t.Cleanup(open) // before the rig's cleanup, which waits for Run
		synctest.Wait()
		answered := make(chan scheduler.Started, 1)
		go func() {
			s, err := r.ex.Start(t.Context(), api("quick", "", "alice", payload{}))
			if err != nil {
				t.Errorf("Start = %v, want nil", err)
			}
			answered <- s
		}()
		synctest.Wait()
		var s scheduler.Started
		select {
		case s = <-answered:
		default:
			t.Fatal("Start had not answered while the Observer was parked in a call")
		}
		if d := time.Since(t0); d != 0 {
			t.Errorf("Start answered after %v, want at once", d)
		}
		r.wantEnd(t, s.Job, scheduler.ResultOK)
		open()
		synctest.Wait()
		want := []step{
			{0, scheduler.PhaseQueued, ""},
			{0, scheduler.PhaseStarted, ""},
			{0, scheduler.PhaseStarted, scheduler.ResultOK},
		}
		if got := steps(t, seen, s.Job, "quick", "", t0); !slices.Equal(got, want) {
			t.Errorf("transitions %v once the Observer was freed, want %v", got, want)
		}
	})
}
