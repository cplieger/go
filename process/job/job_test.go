package job

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// memory is a store that remembers every save, so a test sees what a restart
// would find.
type memory struct {
	recs   map[string]Job
	log    []string
	refuse error
	slow   time.Duration
	mu     sync.Mutex
}

func (m *memory) Load(context.Context) ([]Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var all []Job
	for _, r := range m.recs {
		all = append(all, r)
	}
	return all, nil
}

func (m *memory) Save(ctx context.Context, r Job, drop []string) error {
	time.Sleep(m.slow)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refuse != nil {
		return m.refuse
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.recs == nil {
		m.recs = map[string]Job{}
	}
	if old, ok := m.recs[r.ID]; ok && old.State.Ended() && drop == nil {
		return fmt.Errorf("the end of %s is written twice", r.Kind)
	}
	m.recs[r.ID] = r
	for _, id := range drop {
		delete(m.recs, id)
	}
	m.log = append(m.log, r.Target+" "+string(r.State))
	return nil
}

// state is how job id is stored now.
func (m *memory) state(id string) JobState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.recs[id].State
}

// begin builds a runner and runs it until the test ends.
func begin(t *testing.T, cfg Config) *Runner {
	t.Helper()
	cfg.Log = cmp.Or(cfg.Log, slog.New(slog.DiscardHandler))
	r, err := New(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	over := make(chan struct{})
	go func() { r.Run(ctx); close(over) }()
	t.Cleanup(func() { stop(); <-over })
	synctest.Wait()
	return r
}

func start(t *testing.T, r *Runner, kind, target, by string, want HowStarted) Job {
	t.Helper()
	rec, how, err := r.Start(t.Context(), kind, target, by, nil)
	if err != nil || how != want {
		t.Fatalf("Start(%s, %s, %s) = %s, %v; want %s", kind, target, by, how, err, want)
	}
	synctest.Wait()
	return rec
}

func state(t *testing.T, r *Runner, id string) JobState {
	t.Helper()
	synctest.Wait()
	rec, ok := r.Get(id)
	if !ok {
		t.Fatalf("no job %s", id)
	}
	return rec.State
}

// sleep is work that takes d and heeds its context.
func sleep(d time.Duration) func(context.Context, *Run) error {
	return func(ctx context.Context, _ *Run) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d):
			return nil
		}
	}
}

// subflux: one lane per source, a second start joins, each asker can leave.
func TestLanesAndJoining(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		lane := func(target string) string { source, _, _ := strings.Cut(target, ":"); return source }
		r := begin(t, Config{Kinds: []Kind{{Name: "scan", Work: sleep(time.Hour), Lane: lane}}})
		a := start(t, r, "scan", "sonarr", "ann", Started)
		b := start(t, r, "scan", "radarr", "ann", Started)
		c := start(t, r, "scan", "sonarr:7", "ann", Queued)
		if again := start(t, r, "scan", "sonarr", "bob", Joined); again.ID != a.ID || !slices.Equal(again.By, []string{"ann", "bob"}) {
			t.Errorf("joined %+v, want job %s asked by ann and bob", again, a.ID)
		}
		if err := r.Leave(a.ID, "ann"); err != nil {
			t.Fatal(err)
		}
		if got := state(t, r, a.ID); got != Running {
			t.Errorf("after ann left: %s, want it to run on for bob", got)
		}
		if err := r.Leave(a.ID, "bob"); err != nil {
			t.Fatal(err)
		}
		if got := state(t, r, a.ID); got != Cancelled {
			t.Errorf("after both left: %s, want cancelled", got)
		}
		if got := state(t, r, c.ID); got != Running {
			t.Errorf("the next of the lane is %s, want running", got)
		}
		if err := r.Leave(a.ID, "bob"); !errors.Is(err, ErrEnded) {
			t.Errorf("Leave of an ended job = %v, want ErrEnded", err)
		}
		time.Sleep(time.Hour)
		if x, y := state(t, r, b.ID), state(t, r, c.ID); x != Done || y != Done {
			t.Errorf("ends = %s, %s; want both done", x, y)
		}
	})
}

// seadex-scout: one lane for all, a second start is refused, too late to
// cancel once it publishes, the end stands in the same save as the result.
func TestRefuseSaveAndTooLate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &memory{}
		work := func(ctx context.Context, w *Run) error {
			if err := sleep(time.Minute)(ctx, w); err != nil {
				return err
			}
			save, err := w.Saving(ctx)
			if err != nil {
				return err
			}
			time.Sleep(time.Minute)
			return store.Save(save, w.End(Partly, "one_source_missing"), nil)
		}
		one := func(string) string { return "all" }
		r := begin(t, Config{Store: store, Kinds: []Kind{{Name: "full", Work: work, Lane: one, Second: Refuse}, {Name: "entry", Work: sleep(time.Second), Lane: one}}})
		full := start(t, r, "full", "", "ann", Started)
		entry := start(t, r, "entry", "7", "ann", Queued)
		if _, _, err := r.Start(t.Context(), "full", "", "bob", nil); !errors.Is(err, ErrRunning) {
			t.Errorf("second full = %v, want ErrRunning", err)
		}
		time.Sleep(90 * time.Second)
		if err := r.Cancel(full.ID); !errors.Is(err, ErrTooLate) {
			t.Errorf("Cancel while saving = %v, want ErrTooLate", err)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if rec, _ := r.Get(full.ID); rec.State != Partly || rec.Code != "one_source_missing" || store.state(full.ID) != Partly {
			t.Errorf("full ended %+v, stored %+v; want partly in both", rec, store.recs[full.ID])
		}
		if want := []string{" waiting", "7 waiting", " partly", "7 done"}; !slices.Equal(store.log, want) || state(t, r, entry.ID) != Done {
			t.Errorf("saves %q, want %q", store.log, want)
		}
	})
}

// toolbelt: no store, a time limit, others wait, a full row refuses.
func TestLimitWaitAndFull(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := begin(t, Config{Waiting: 2, Kinds: []Kind{{Name: "install", Work: sleep(time.Hour), Second: Wait, Limit: 30 * time.Minute}}})
		first := start(t, r, "install", "node", "ann", Started)
		second := start(t, r, "install", "node", "ann", Queued)
		third := start(t, r, "install", "go", "ann", Queued)
		if _, _, err := r.Start(t.Context(), "install", "uv", "ann", nil); !errors.Is(err, ErrFull) {
			t.Errorf("fourth = %v, want ErrFull", err)
		}
		if err := r.Cancel(second.ID); err != nil || state(t, r, second.ID) != Cancelled {
			t.Errorf("Cancel of a waiting job = %v, %s", err, state(t, r, second.ID))
		}
		rec, err := r.Wait(t.Context(), first.ID)
		if err != nil || rec.State != Failed || rec.Code != CodeTimeLimit {
			t.Errorf("Wait = %+v, %v; want failed by the time limit", rec, err)
		}
		if got := state(t, r, third.ID); got != Running {
			t.Errorf("the next is %s, want running", got)
		}
	})
}

// said is a log that is written and read at once.
type said struct {
	mu   sync.Mutex
	text strings.Builder
}

func (s *said) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.text.Write(p)
}

func (s *said) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.text.String()
}

// Work that does not hear of its time limit, as on a disk that is gone: the
// log says so once, and the app is no longer well until it ends.
func TestStuck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out said
		disk := make(chan struct{})
		r := begin(t, Config{Log: slog.New(slog.NewTextHandler(&out, nil)), Kinds: []Kind{
			{Name: "copy", Limit: time.Hour, Work: func(context.Context, *Run) error { <-disk; return nil }},
			{Name: "quick", Limit: time.Minute, Work: sleep(time.Second)},
			{Name: "long", Work: sleep(9 * time.Hour)},
			{Name: "longest", Limit: math.MaxInt64, Work: sleep(9 * time.Hour)},
		}})
		for _, kind := range []string{"copy", "quick", "long", "longest"} {
			start(t, r, kind, "", "ann", Started)
		}
		time.Sleep(time.Hour + patience - time.Second)
		synctest.Wait()
		if !r.OK() || out.String() != "" {
			t.Errorf("before its time: OK %v, log %s", r.OK(), out.String())
		}
		time.Sleep(3 * time.Hour)
		synctest.Wait()
		if r.OK() || strings.Count(out.String(), "does not end") != 1 || !strings.Contains(out.String(), "kind=copy") {
			t.Errorf("it hangs: OK %v, log %s", r.OK(), out.String())
		}
		close(disk)
		synctest.Wait()
		if !r.OK() {
			t.Error("it has ended, and the app is still not well")
		}
	})
}

func TestEnds(t *testing.T) {
	tests := []struct {
		name  string
		work  func(context.Context, *Run) error
		state JobState
		code  string
	}{
		{"done", func(context.Context, *Run) error { return nil }, Done, ""},
		{"own code", func(context.Context, *Run) error { return Fail("no_space", errors.New("disk")) }, Failed, "no_space"},
		{"a part missing", func(context.Context, *Run) error { return fmt.Errorf("wrapped: %w", Miss("two_left", nil)) }, Partly, "two_left"},
		{"any error", func(context.Context, *Run) error { return errors.New("x") }, Failed, CodeFailed},
		{"crash", func(context.Context, *Run) error { panic("boom") }, Failed, CodeCrashed},
		{"its own save fails", func(_ context.Context, w *Run) error { w.End(Done, ""); return errors.New("full disk") }, Failed, CodeFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store := &memory{}
				r := begin(t, Config{Store: store, Kinds: []Kind{{Name: "k", Work: tt.work}}})
				rec, _, err := r.Start(t.Context(), "k", "", "ann", nil)
				if err != nil {
					t.Fatal(err)
				}
				got, err := r.Wait(t.Context(), rec.ID)
				if err != nil || got.State != tt.state || got.Code != tt.code || store.state(rec.ID) != tt.state {
					t.Errorf("ended %+v (%v), stored %s; want %s %q", got, err, store.state(rec.ID), tt.state, tt.code)
				}
			})
		})
	}
}

// A job the app left unfinished is interrupted at the next start, and the
// history is cut to what a kind keeps, in the store too.
func TestRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		store := &memory{recs: map[string]Job{
			"a": {ID: "a", Kind: "k", State: Running, Asked: now.Add(-time.Hour)},
			"b": {ID: "b", Kind: "k", State: Done, Asked: now.Add(-3 * time.Hour), Ended: now.Add(-2 * time.Hour)},
			"c": {ID: "c", Kind: "k", State: Done, Asked: now.Add(-9 * time.Hour), Ended: now.Add(-8 * time.Hour)},
		}}
		r := begin(t, Config{Store: store, Kinds: []Kind{{Name: "k", Work: sleep(0), Keep: 2}}})
		if got := state(t, r, "a"); got != Interrupted || store.state("a") != Interrupted {
			t.Errorf("a is %s, stored %s; want interrupted", got, store.state("a"))
		}
		d := start(t, r, "k", "", "ann", Started)
		synctest.Wait()
		if _, err := r.Wait(t.Context(), d.ID); err != nil {
			t.Fatal(err)
		}
		if len(store.recs) != 2 || len(r.List()) != 2 {
			t.Errorf("kept %d in the store, %d in the list; want 2", len(store.recs), len(r.List()))
		}
	})
}

// A kind whose work is a file knows better what became of it.
func TestSettle(t *testing.T) {
	for _, tt := range []struct {
		settle func(context.Context, Job) (JobState, string, error)
		state  JobState
		code   string
	}{
		{func(context.Context, Job) (JobState, string, error) { return Done, "", nil }, Done, ""},
		{func(context.Context, Job) (JobState, string, error) { return Failed, "half_written", nil }, Failed, "half_written"},
		{func(context.Context, Job) (JobState, string, error) { return Done, "x", errors.New("disk away") }, Interrupted, ""},
		{func(context.Context, Job) (JobState, string, error) { return Running, "x", nil }, Interrupted, ""},
		{func(context.Context, Job) (JobState, string, error) { return "", "x", nil }, Interrupted, ""},
	} {
		store := &memory{recs: map[string]Job{"a": {ID: "a", Kind: "k", State: Saving, Asked: time.Now()}}}
		r, err := New(t.Context(), Config{Store: store, Log: slog.New(slog.DiscardHandler), Kinds: []Kind{{Name: "k", Work: sleep(0), Settle: tt.settle}}})
		if err != nil {
			t.Fatal(err)
		}
		if rec, _ := r.Get("a"); rec.State != tt.state || rec.Code != tt.code || store.state("a") != tt.state {
			t.Errorf("a is %s %q, stored %s; want %s %q", rec.State, rec.Code, store.state("a"), tt.state, tt.code)
		}
	}
}

// What the store does not take does not run, for everybody who asked.
func TestStoreRefuses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &memory{refuse: errors.New("disk full"), slow: time.Second}
		ran := false
		r := begin(t, Config{Store: store, Kinds: []Kind{{Name: "k", Work: func(context.Context, *Run) error { ran = true; return nil }}}})
		errs := make(chan error, 2)
		for _, by := range []string{"ann", "bob"} {
			go func() { _, _, err := r.Start(t.Context(), "k", "", by, nil); errs <- err }()
		}
		for range 2 {
			if err := <-errs; !errors.Is(err, store.refuse) {
				t.Errorf("Start = %v, want the store's refusal", err)
			}
		}
		if ran || len(r.List()) != 0 {
			t.Errorf("ran %t, list %v; want nothing", ran, r.List())
		}
	})
}

// By time: at once when it never ran, then from its last end, over a restart,
// and a last end in the future does not hold it back.
func TestTimedStarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &memory{}
		var runs []time.Time
		began := time.Now()
		kind := Kind{Name: "copy", Cadence: Every(time.Hour), Work: func(ctx context.Context, w *Run) error {
			runs = append(runs, time.Now())
			return sleep(time.Minute)(ctx, w)
		}}
		ctx, stop := context.WithCancel(t.Context())
		r, err := New(ctx, Config{Store: store, Kinds: []Kind{kind}, Log: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatal(err)
		}
		go r.Run(ctx)
		time.Sleep(90 * time.Minute)
		if at, ok := r.Next("copy", ""); !ok || !at.Equal(began.Add(122*time.Minute)) {
			t.Errorf("Next = %s, %t; want an hour after the second end", at.Sub(began), ok)
		}
		stop()
		synctest.Wait()
		begin(t, Config{Store: store, Kinds: []Kind{kind}})
		time.Sleep(time.Hour)
		synctest.Wait()
		var after []time.Duration
		for _, at := range runs {
			after = append(after, at.Sub(began))
		}
		if want := []time.Duration{0, 61 * time.Minute, 122 * time.Minute}; !slices.Equal(after, want) {
			t.Errorf("ran after %v, want %v", after, want)
		}
	})
	// A last end in the future, from a clock that stood wrong.
	synctest.Test(t, func(t *testing.T) {
		ahead := time.Now().Add(1000 * time.Hour)
		store := &memory{recs: map[string]Job{"a": {ID: "a", Kind: "copy", State: Done, Asked: ahead, Ended: ahead}}}
		runs := 0
		work := func(context.Context, *Run) error { runs++; return nil }
		begin(t, Config{Store: store, Kinds: []Kind{{Name: "copy", Cadence: Every(time.Hour), Work: work}}})
		time.Sleep(150 * time.Minute)
		synctest.Wait()
		if runs != 2 {
			t.Errorf("ran %d times in two and a half hours, want 2", runs)
		}
	})
	// More timed targets than kept records: each still counts from its own end.
	synctest.Test(t, func(t *testing.T) {
		store := &memory{}
		runs := 0
		kind := Kind{
			Name: "scan", Keep: 1, Cadence: Every(time.Hour), Targets: func() []string { return []string{"a", "b", "c"} },
			Work: func(context.Context, *Run) error { runs++; return nil },
		}
		begin(t, Config{Store: store, Kinds: []Kind{kind}})
		time.Sleep(time.Minute)
		begin(t, Config{Store: store, Kinds: []Kind{kind}})
		if runs != 3 {
			t.Errorf("ran %d times over a restart, want once per target", runs)
		}
	})
}

// The end of the app: waiting ones and running ones end as interrupted, one
// that does not listen is given up after Grace, and nothing starts anymore.
func TestStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &memory{}
		deaf := func(context.Context, *Run) error { time.Sleep(time.Hour); return nil }
		r, err := New(t.Context(), Config{Store: store, Grace: 5 * time.Second, Log: slog.New(slog.DiscardHandler), Kinds: []Kind{{Name: "deaf", Work: deaf}, {Name: "good", Work: sleep(time.Hour)}}})
		if err != nil {
			t.Fatal(err)
		}
		early := start(t, r, "good", "early", "ann", Queued) // before Run nothing runs
		ctx, stop := context.WithCancel(t.Context())
		over := make(chan struct{})
		go func() { r.Run(ctx); close(over) }()
		synctest.Wait()
		waits := start(t, r, "good", "late", "ann", Queued)
		hangs := start(t, r, "deaf", "", "ann", Started)
		began := time.Now()
		stop()
		<-over
		if took := time.Since(began); took != 5*time.Second {
			t.Errorf("Run returned after %s, want the grace", took)
		}
		for _, id := range []string{early.ID, waits.ID, hangs.ID} {
			if store.state(id) != Interrupted {
				t.Errorf("%s is stored as %s, want interrupted", store.recs[id].Target, store.state(id))
			}
		}
		if _, _, err := r.Start(t.Context(), "good", "", "ann", nil); !errors.Is(err, ErrStopped) {
			t.Errorf("Start after the end = %v, want ErrStopped", err)
		}
		time.Sleep(2 * time.Hour) // the deaf work returns; its end stays
		if store.state(hangs.ID) != Interrupted {
			t.Errorf("the deaf job is now %s", store.state(hangs.ID))
		}
	})
}

// A stop in the middle of the work's own save: the store alone says how the
// job ended.
func TestStopWhileSaving(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &memory{}
		work := func(ctx context.Context, w *Run) error {
			save, err := w.Saving(ctx)
			if err != nil {
				return err
			}
			end := w.End(Done, "")
			time.Sleep(time.Minute)
			return store.Save(save, end, nil)
		}
		r, err := New(t.Context(), Config{Store: store, Grace: time.Second, Log: slog.New(slog.DiscardHandler), Kinds: []Kind{{Name: "k", Work: work}}})
		if err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithCancel(t.Context())
		over := make(chan struct{})
		go func() { r.Run(ctx); close(over) }()
		synctest.Wait()
		rec := start(t, r, "k", "", "ann", Started)
		stop()
		<-over
		time.Sleep(2 * time.Minute)
		if got := store.state(rec.ID); got != Done {
			t.Errorf("stored as %s, want done: the work's own save went through", got)
		}
	})
}

// An end the store did not take is written with the next one.
func TestOwedEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &memory{}
		full := errors.New("disk full")
		work := func(_ context.Context, w *Run) error {
			store.mu.Lock()
			store.refuse = nil
			if w.Input() != nil {
				store.refuse = full
			}
			store.mu.Unlock()
			return nil
		}
		r := begin(t, Config{Store: store, Kinds: []Kind{{Name: "k", Work: work}}})
		first, _, err := r.Start(t.Context(), "k", "", "ann", "fill the disk")
		if err != nil {
			t.Fatal(err)
		}
		if got, err := r.Wait(t.Context(), first.ID); err != nil || got.State != Done || store.state(first.ID) != Waiting {
			t.Fatalf("ended %+v, %v, stored %s", got, err, store.state(first.ID))
		}
		store.mu.Lock()
		store.refuse = nil
		store.mu.Unlock()
		second := start(t, r, "k", "", "ann", Started)
		if _, err := r.Wait(t.Context(), second.ID); err != nil || store.state(first.ID) != Done {
			t.Errorf("the first is stored as %s, want done", store.state(first.ID))
		}
	})
}

// An end the store did not take is written by itself, without another job.
func TestOwedEndAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &memory{}
		work := func(context.Context, *Run) error {
			store.mu.Lock()
			defer store.mu.Unlock()
			store.refuse = errors.New("disk full")
			return nil
		}
		r := begin(t, Config{Store: store, Kinds: []Kind{{Name: "k", Work: work}}})
		rec := start(t, r, "k", "", "ann", Started)
		if _, err := r.Wait(t.Context(), rec.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(90 * time.Second) // the second try fails too
		if got := store.state(rec.ID); got == Done {
			t.Fatalf("the full disk took the end")
		}
		store.mu.Lock()
		store.refuse = nil
		store.mu.Unlock()
		time.Sleep(time.Minute)
		synctest.Wait()
		if got := store.state(rec.ID); got != Done {
			t.Errorf("stored as %s two minutes later, want done", got)
		}
	})
}

// A timed start looks again whether it is still due: somebody may have run
// the job in the meantime.
func TestNoLongerDue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := begin(t, Config{Kinds: []Kind{{Name: "k", Cadence: Every(time.Hour), Work: sleep(0)}}})
		time.Sleep(30 * time.Minute)
		if _, _, err := r.Start(t.Context(), "k", "", ByTime, nil); !errors.Is(err, ErrRunning) {
			t.Errorf("a timed start half an hour after the last end: %v, want none", err)
		}
	})
}

// Without a store nothing piles up.
func TestNothingPilesUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := begin(t, Config{Kinds: []Kind{{Name: "k", Keep: 2, Work: sleep(0)}}})
		for i := range 50 {
			rec := start(t, r, "k", fmt.Sprint(i), "ann", Started)
			if _, err := r.Wait(t.Context(), rec.ID); err != nil {
				t.Fatal(err)
			}
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if len(r.gone)+len(r.owed)+len(r.last) != 0 || len(r.ended["k"]) != 2 {
			t.Errorf("left: %d to delete, %d owed, %d last, %d kept", len(r.gone), len(r.owed), len(r.last), len(r.ended["k"]))
		}
	})
}

// Progress is told at most once a second, the last word always.
func TestChanged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		told := 0
		work := func(_ context.Context, w *Run) error {
			for i := range 1000 {
				w.Progress(i+1, 1000)
				time.Sleep(10 * time.Millisecond)
			}
			return nil
		}
		r := begin(t, Config{Changed: func(string, string) { mu.Lock(); told++; mu.Unlock() }, Kinds: []Kind{{Name: "k", Work: work}}})
		rec := start(t, r, "k", "", "ann", Started)
		if _, err := r.Wait(t.Context(), rec.ID); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if got, _ := r.Get(rec.ID); got.Done != 1000 || got.Total != 1000 {
			t.Errorf("ended at %d of %d", got.Done, got.Total)
		}
		if told < 10 || told > 14 {
			t.Errorf("told %d times in 10 s, want about once a second", told)
		}
	})
}

// Many askers at once: never two jobs in a lane, every accepted job gets one
// end and the store has it.
func TestCrowd(t *testing.T) {
	store := &memory{}
	var mu sync.Mutex
	busy := map[string]int{}
	work := func(ctx context.Context, w *Run) error {
		lane := w.Job().Target[:1]
		mu.Lock()
		if busy[lane]++; busy[lane] > 1 {
			t.Errorf("two jobs run in lane %s", lane)
		}
		mu.Unlock()
		defer func() { mu.Lock(); busy[lane]--; mu.Unlock() }()
		w.Progress(1, 2)
		if rand.N(3) == 0 {
			if _, err := w.Saving(ctx); err != nil {
				return err
			}
		}
		return sleep(rand.N(300*time.Microsecond))(ctx, w)
	}
	var kinds []Kind
	for i, second := range []Second{Join, Wait, Refuse} {
		kinds = append(kinds, Kind{Name: fmt.Sprint("k", i), Work: work, Second: second, Keep: 1 << 20, Lane: func(target string) string { return target[:1] }})
	}
	r, err := New(t.Context(), Config{Store: store, Kinds: kinds, Waiting: 5, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	over := make(chan struct{})
	go func() { r.Run(ctx); close(over) }()
	var all sync.WaitGroup
	var ids sync.Map
	for n := range 16 {
		all.Go(func() {
			by := fmt.Sprint("p", n)
			for range 300 {
				rec, _, err := r.Start(t.Context(), fmt.Sprint("k", rand.N(3)), fmt.Sprintf("%d%d", rand.N(3), rand.N(3)), by, nil)
				if err != nil {
					if !errors.Is(err, ErrFull) && !errors.Is(err, ErrRunning) {
						t.Errorf("Start = %v", err)
					}
					continue
				}
				ids.Store(rec.ID, true)
				switch rand.N(4) {
				case 0:
					_ = r.Cancel(rec.ID)
				case 1:
					_ = r.Leave(rec.ID, by)
				case 2:
					if got, err := r.Wait(t.Context(), rec.ID); err != nil || !got.State.Ended() {
						t.Errorf("Wait = %+v, %v", got, err)
					}
				}
			}
		})
	}
	all.Wait()
	stop()
	<-over
	n := 0
	ids.Range(func(id, _ any) bool {
		n++
		if rec := store.recs[id.(string)]; !rec.State.Ended() || rec.Ended.IsZero() {
			t.Errorf("job %v is stored as %+v, want an end", id, rec)
		}
		return true
	})
	if n == 0 || n != len(store.recs) {
		t.Errorf("%d jobs accepted, %d stored", n, len(store.recs))
	}
}

// A timetable that is a setting: shorter, off, and on again, always counted
// from the last end.
func TestSetCadence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		begun := time.Now()
		var runs []time.Duration
		r := begin(t, Config{Kinds: []Kind{{Name: "scan", Cadence: Every(time.Hour), Work: func(context.Context, *Run) error {
			runs = append(runs, time.Since(begun))
			return nil
		}}}})
		set := func(c Cadence) {
			t.Helper()
			if err := r.SetCadence("scan", c); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		}
		time.Sleep(10 * time.Minute)
		set(Every(5 * time.Minute)) // overdue: at once, and then at 15
		time.Sleep(6 * time.Minute)
		set(Cadence{}) // at 16
		if len(r.Schedule()) != 0 {
			t.Errorf("Schedule = %v while the timetable is off", r.Schedule())
		}
		time.Sleep(44 * time.Minute)
		start(t, r, "scan", "", "ann", Started) // by hand at 60
		time.Sleep(30 * time.Minute)
		set(Every(time.Hour)) // next at 120
		time.Sleep(31 * time.Minute)
		synctest.Wait()
		want := []time.Duration{0, 10 * time.Minute, 15 * time.Minute, time.Hour, 2 * time.Hour}
		if !slices.Equal(runs, want) {
			t.Errorf("runs at %v, want %v", runs, want)
		}
		if err := r.SetCadence("other", Cadence{}); !errors.Is(err, ErrUnknownKind) {
			t.Errorf("SetCadence of no kind = %v, want ErrUnknownKind", err)
		}
	})
}

// The zero Run lets a test call the work alone.
func TestZeroRun(t *testing.T) {
	w := new(Run)
	w.Progress(1, 2)
	w.Phase("reading")
	if w.Input() != nil || w.Job().ID != "" || w.End(Partly, "one_away").Code != "one_away" {
		t.Error("the zero Run belongs to a job")
	}
	ctx, stop := context.WithCancel(t.Context())
	if save, err := w.Saving(ctx); err != nil || save.Err() != nil {
		t.Errorf("Saving = %v, want nil", err)
	}
	stop()
	if _, err := w.Saving(ctx); err == nil {
		t.Error("Saving after a cancel gave no error")
	}
}
