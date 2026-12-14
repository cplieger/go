package scheduler_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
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
	"github.com/cplieger/go/slogx"
)

var panicked = scheduler.Reason{Code: scheduler.ReasonRunPanicked}

// scopeMarker is the scope a panicking job runs in: a valid scope whose own
// word no line may render.
const scopeMarker = "tenant/secret42"

// wantPanicLogged fails the test unless exactly one ERROR line was logged, it
// carries the job's id and slogx.PanicAttrs's keys and no other, its stack
// holds each of frames, and it renders neither a panic attribute nor value,
// the panic's own text, which can hold a payload. The line names no scope, and
// no frame's argument words, which can hold a numeric credential.
func wantPanicLogged(t *testing.T, lines *logLines, value string, frames ...string) {
	t.Helper()
	got := lines.text(slog.LevelError)
	if len(got) != 1 {
		t.Fatalf("ERROR lines %q, want exactly 1", got)
	}
	want := []string{"job"}
	for _, a := range slogx.PanicAttrs(nil) {
		want = append(want, a.Key)
	}
	if keys := lines.keys(slog.LevelError)[0]; !slices.Equal(keys, want) {
		t.Errorf("ERROR line keys %q, want %q", keys, want)
	}
	if strings.Contains(got[0], "panic=") || strings.Contains(got[0], value) {
		t.Errorf("ERROR line %q, must not render the panic value %q", got[0], value)
	}
	if strings.Contains(got[0], "scope=") || strings.Contains(got[0], scopeMarker) {
		t.Errorf("ERROR line %q, must not render the scope", got[0])
	}
	if strings.Contains(got[0], "0x") {
		t.Errorf("ERROR line %q, must not render a frame's argument words", got[0])
	}
	for _, w := range frames {
		if !strings.Contains(got[0], w) {
			t.Errorf("ERROR line %q, want it to hold %q", got[0], w)
		}
	}
}

// catchPanic wraps run so the panic it raises is read before the executor
// recovers it: no string in absent may appear in the panic's text, and every
// string in present must.
func catchPanic(t *testing.T, run func(context.Context, *scheduler.Run[payload]) scheduler.End,
	absent, present []string,
) func(context.Context, *scheduler.Run[payload]) scheduler.End {
	t.Helper()
	return func(ctx context.Context, r *scheduler.Run[payload]) scheduler.End {
		defer func() {
			v := recover()
			if v == nil {
				t.Error("the run returned, want the library's panic")
				return
			}
			text := fmt.Sprint(v)
			for _, s := range absent {
				if strings.Contains(text, s) {
					t.Errorf("panic %q, must not render %q", text, s)
				}
			}
			for _, s := range present {
				if !strings.Contains(text, s) {
					t.Errorf("panic %q, want it to hold %q", text, s)
				}
			}
			panic(v)
		}()
		return run(ctx, r)
	}
}

// panicRig runs kinds plus a "next" kind in slot "passes", and answers the
// rig, its ERROR log and its transitions.
func panicRig(t *testing.T, kinds ...scheduler.KindSpec[payload]) (*rig, *logLines, *transitions) {
	t.Helper()
	lines, seen := &logLines{}, &transitions{}
	kinds = append(kinds, spec("next", "passes"))
	r := newRig(t, scheduler.Config[payload]{Kinds: kinds, Logger: slog.New(lines), Observer: seen.observer()})
	return r, lines, seen
}

// wantSlotFreed fails the test unless a job of kind next, started now in the
// slot the panicked job held, runs.
func (r *rig) wantSlotFreed(t *testing.T) {
	t.Helper()
	s := r.start(t, api("next", "", "bob", payload{}))
	synctest.Wait()
	if !r.log.ran(s.Job) {
		t.Error("the next job in the slot did not run: the panicked job kept it")
	}
	r.wantEnd(t, s.Job, scheduler.ResultOK)
}

func wantLastResult(t *testing.T, seen *transitions, id scheduler.ID, want scheduler.Result) {
	t.Helper()
	trs := seen.of(id)
	if len(trs) == 0 || trs[len(trs)-1].Result != want {
		t.Errorf("transitions %v, want the last to report %s", trs, want)
	}
}

func TestRunPanicEndsJobFailed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		full := spec("full", "passes")
		full.Run = func(context.Context, *scheduler.Run[payload]) scheduler.End {
			panic("api-key-s3cr3t")
		}
		r, lines, seen := panicRig(t, full)
		s := r.start(t, timer("full", scopeMarker, payload{}))
		synctest.Wait()
		r.wantEnd(t, s.Job, scheduler.ResultFailed, panicked)
		if rec := r.rec(t, s.Job); rec.EndedAt.IsZero() {
			t.Error("EndedAt is zero, want the panic's time")
		}
		wantPanicLogged(t, lines, "api-key-s3cr3t", "TestRunPanicEndsJobFailed")
		if got := lines.text(slog.LevelError); len(got) == 1 && !strings.Contains(got[0], "job="+string(s.Job)) {
			t.Errorf("ERROR line %q, want it to correlate the job by its id %q", got[0], s.Job)
		}
		if got := lines.text(slog.LevelError); len(got) == 1 && !strings.Contains(got[0], "panic_type=string") {
			t.Errorf("ERROR line %q, want the recovered value's type", got[0])
		}
		wantLastResult(t, seen, s.Job, scheduler.ResultFailed)
		r.wantSlotFreed(t)
	})
}

// numericCredential is a credential in the shape that only a frame's argument
// words leak: debug.Stack rendered a non-inlined helper's int64 argument in
// hexadecimal beside its function name.
const numericCredential int64 = 1234567890123456

//go:noinline
func panicTakingCredential(int64) {
	panic("fetch failed")
}

// TestRunPanicOmitsAHelpersNumericArgument pins the panic line against
// debug.Stack's leak: a credential a panicking helper took as an argument, in
// either base.
func TestRunPanicOmitsAHelpersNumericArgument(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		full := spec("full", "passes")
		full.Run = func(context.Context, *scheduler.Run[payload]) scheduler.End {
			panicTakingCredential(numericCredential)
			return scheduler.End{Result: scheduler.ResultOK}
		}
		r, lines, seen := panicRig(t, full)
		s := r.start(t, timer("full", scopeMarker, payload{}))
		synctest.Wait()
		r.wantEnd(t, s.Job, scheduler.ResultFailed, panicked)
		wantPanicLogged(t, lines, "fetch failed", "panicTakingCredential")
		got := lines.text(slog.LevelError)
		for _, base := range []int{10, 16} {
			form := strconv.FormatInt(numericCredential, base)
			if len(got) == 1 && strings.Contains(got[0], form) {
				t.Errorf("ERROR line %q, must not render the credential %q its helper took", got[0], form)
			}
		}
		wantLastResult(t, seen, s.Job, scheduler.ResultFailed)
		r.wantSlotFreed(t)
	})
}

func TestItemPanicEndsBatch(t *testing.T) {
	for _, tc := range []struct {
		lineOf  func(int) scheduler.Line
		name    string
		value   string
		frames  []string
		absent  []string
		present []string
	}{
		{
			name: "a panic in an item's fn",
			lineOf: func(i int) scheduler.Line {
				if i == 1 {
					panic("offer without a title")
				}
				return scheduler.Line{State: scheduler.LineDone}
			},
			value: "offer without a title", frames: []string{"TestItemPanicEndsBatch"},
		},
		{
			name: "an item's fn answering a line that is not an end",
			lineOf: func(i int) scheduler.Line {
				if i == 1 {
					return scheduler.Line{State: scheduler.LineRunning}
				}
				return scheduler.Line{State: scheduler.LineDone}
			},
			value: "answered a line state", frames: []string{"batch.go"},
			absent: []string{string(scheduler.LineRunning)}, present: []string{"item 1"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var ranAfter atomic.Bool
				k := grab(func(_ context.Context, i int) scheduler.Line {
					if i == 2 {
						ranAfter.Store(true)
					}
					return tc.lineOf(i)
				})
				k.Slot = "passes"
				if len(tc.absent)+len(tc.present) > 0 {
					k.Run = catchPanic(t, k.Run, tc.absent, tc.present)
				}
				r, lines, seen := panicRig(t, k)
				s := r.start(t, api("grab", "", "alice", payload{N: 3}))
				synctest.Wait()
				r.wantEnd(t, s.Job, scheduler.ResultFailed, panicked)
				if ranAfter.Load() {
					t.Error("item 2 ran after item 1 failed, want the batch ended")
				}
				rec := r.rec(t, s.Job)
				if len(rec.Lines) != 3 {
					t.Fatalf("lines %v, want 3", rec.Lines)
				}
				if rec.Lines[0].State != scheduler.LineDone {
					t.Errorf("line 0 = %v, want done", rec.Lines[0])
				}
				for i, l := range rec.Lines {
					if l.State == scheduler.LineQueued || l.State == scheduler.LineRunning {
						t.Errorf("line %d = %v on an ended batch, want an end state", i, l)
					}
				}
				if l := rec.Lines[1]; l.State != scheduler.LineReview || l.Reason != scheduler.ReasonRunPanicked {
					t.Errorf("line 1 = %v, want review run_panicked: the item that broke", l)
				}
				if l := rec.Lines[2]; l.State != scheduler.LineReview || l.Reason != scheduler.ReasonNotRun {
					t.Errorf("line 2 = %v, want review not_run", l)
				}
				wantPanicLogged(t, lines, tc.value, tc.frames...)
				// The stack renders the goroutine's own state bare, so a leaked
				// line state is the quoted one.
				state := `"` + string(scheduler.LineRunning) + `"`
				if got := lines.text(slog.LevelError); len(got) == 1 && strings.Contains(got[0], state) {
					t.Errorf("ERROR line %q, must not render the line state", got[0])
				}
				wantLastResult(t, seen, s.Job, scheduler.ResultFailed)
				r.wantSlotFreed(t)
			})
		})
	}
}

func TestReachedUnknownPhaseEndsJob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var past atomic.Bool
		full := spec("full", "passes")
		full.Phases = []scheduler.Phase{"fetched", "published"}
		full.Run = catchPanic(t, func(_ context.Context, run *scheduler.Run[payload]) scheduler.End {
			run.Reached("fetched")
			run.Reached("judged")
			past.Store(true)
			return scheduler.End{Result: scheduler.ResultOK}
		}, []string{"judged", "full"}, nil)
		r, lines, seen := panicRig(t, full)
		s := r.start(t, timer("full", "", payload{}))
		synctest.Wait()
		if past.Load() {
			t.Error("Run went on past Reached of an unknown phase, want a panic there")
		}
		r.wantEnd(t, s.Job, scheduler.ResultFailed, panicked)
		if rec := r.rec(t, s.Job); rec.Phase != "fetched" {
			t.Errorf("record at phase %q, want the last listed phase reached, fetched", rec.Phase)
		}
		wantPanicLogged(t, lines, "judged", "TestReachedUnknownPhaseEndsJob")
		wantLastResult(t, seen, s.Job, scheduler.ResultFailed)
		r.wantSlotFreed(t)
	})
}

// observerPanicCase names the case TestObserverPanicChild runs.
const observerPanicCase = "SCHEDULER_OBSERVER_PANIC_CASE"

// The markers a child prints when an Observer panic did not end it.
const (
	panicReachedStart = "PANIC REACHED START"
	childSurvived     = "CHILD SURVIVED"
)

// TestObserverPanicEndsProcess pins that a panic in Transition or SlotWait
// ends the process: it is raised on the executor's own goroutine, so it
// reaches neither the Start caller nor a job's Run, which would recover it.
func TestObserverPanicEndsProcess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, value string }{
		{"a transition of a phase Run reached", "transition gauge"},
		{"a transition Start posted", "queued gauge"},
		{"a batch item's slot wait", "slot wait gauge"},
		{"the slot wait of a yield taking its slot back", "slot wait gauge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestObserverPanicChild$", "-test.v") // #nosec G204 -- re-executes this test binary
			cmd.Env = append(os.Environ(), observerPanicCase+"="+tc.name, scheduler.ChildGORACE())
			out, err := cmd.CombinedOutput()
			if ctx.Err() != nil {
				t.Fatalf("case %q: the child did not exit within 2 minutes, output:\n%s", tc.name, out)
			}
			if _, ok := errors.AsType[*exec.ExitError](err); !ok {
				t.Errorf("case %q: the child exited with %v, want the panic to end it, output:\n%s", tc.name, err, out)
			}
			if !strings.Contains(string(out), "panic: "+tc.value) {
				t.Errorf("case %q: output holds no \"panic: %s\", output:\n%s", tc.name, tc.value, out)
			}
			for _, marker := range []string{panicReachedStart, childSurvived} {
				if strings.Contains(string(out), marker) {
					t.Errorf("case %q: output holds %q, want the process ended first, output:\n%s", tc.name, marker, out)
				}
			}
		})
	}
}

// TestObserverPanicChild is the child half of TestObserverPanicEndsProcess.
// It runs the case its env names on the real clock and prints a marker only
// when the case's Observer panic did not end the process.
func TestObserverPanicChild(t *testing.T) {
	name := os.Getenv(observerPanicCase)
	if name == "" {
		t.Skip("helper process for TestObserverPanicEndsProcess")
	}
	await := func(ch <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(time.Minute):
			t.Fatalf("CHILD TIMEOUT waiting for %s", what)
		}
	}
	var (
		ended   = make(chan struct{})
		endOnce sync.Once
	)
	endOf := func(kind scheduler.Kind, tr scheduler.Transition) {
		if tr.Kind == kind && tr.Result != "" {
			endOnce.Do(func() { close(ended) })
		}
	}
	blocking, blockerGate := make(chan struct{}), make(chan struct{})
	blocker := spec("blocker", "passes")
	blocker.Run = func(ctx context.Context, _ *scheduler.Run[payload]) scheduler.End {
		close(blocking)
		select {
		case <-blockerGate:
		case <-ctx.Done():
		}
		return scheduler.End{Result: scheduler.ResultOK}
	}
	full := spec("full", "passes")
	var (
		kinds []scheduler.KindSpec[payload]
		obs   scheduler.Observer
		job   scheduler.Job[payload]
		act   func() // run once job's Start is under way
		// blocked holds slot passes with a blocker job before job starts, so
		// job stays queued until act closes blockerGate.
		blocked bool
	)
	switch name {
	case "a transition of a phase Run reached":
		inQueued, release, reached := make(chan struct{}), make(chan struct{}), make(chan struct{})
		full.Phases = []scheduler.Phase{"fetched"}
		full.Run = func(_ context.Context, run *scheduler.Run[payload]) scheduler.End {
			run.Reached("fetched")
			close(reached)
			return scheduler.End{Result: scheduler.ResultOK}
		}
		obs.Transition = func(tr scheduler.Transition) {
			endOf("full", tr)
			switch {
			case tr.Kind == "full" && tr.Phase == scheduler.PhaseQueued && tr.Result == "":
				close(inQueued)
				select {
				case <-release:
				case <-t.Context().Done():
				}
			case tr.Kind == "full" && tr.Phase == "fetched" && tr.Result == "":
				panic("transition gauge")
			}
		}
		kinds, job = []scheduler.KindSpec[payload]{blocker, full}, api("full", "", "alice", payload{})
		blocked = true
		act = func() {
			await(inQueued, "the queued transition")
			close(blockerGate)
			await(reached, "the job's Reached")
			close(release)
		}
	case "a transition Start posted":
		obs.Transition = func(tr scheduler.Transition) {
			if tr.Kind == "full" && tr.Phase == scheduler.PhaseQueued && tr.Result == "" {
				panic("queued gauge")
			}
		}
		blocked = true
		kinds, job = []scheduler.KindSpec[payload]{blocker, full}, api("full", "", "alice", payload{})
	case "a batch item's slot wait":
		k := grab(done)
		k.Slot = "passes"
		obs.Transition = func(tr scheduler.Transition) { endOf("grab", tr) }
		obs.SlotWait = func(_ string, c scheduler.Class, _ time.Duration) {
			if c == scheduler.Batch {
				panic("slot wait gauge")
			}
		}
		kinds, job = []scheduler.KindSpec[payload]{k}, api("grab", "", "alice", payload{N: 2})
	case "the slot wait of a yield taking its slot back":
		full.Run = func(ctx context.Context, run *scheduler.Run[payload]) scheduler.End {
			_ = run.Yield(ctx, time.Now())
			return scheduler.End{Result: scheduler.ResultOK}
		}
		var calls atomic.Int32
		obs.Transition = func(tr scheduler.Transition) { endOf("full", tr) }
		obs.SlotWait = func(string, scheduler.Class, time.Duration) {
			if calls.Add(1) == 2 {
				panic("slot wait gauge")
			}
		}
		kinds, job = []scheduler.KindSpec[payload]{full}, api("full", "", "alice", payload{})
	default:
		t.Fatalf("unknown case %q", name)
	}
	r := newRig(t, scheduler.Config[payload]{Kinds: kinds, Observer: obs})
	if blocked {
		r.start(t, timer("blocker", "", payload{}))
		await(blocking, "the blocker to hold the slot")
	}
	started := make(chan any, 1)
	go func() {
		defer func() { started <- recover() }()
		_, _ = r.ex.Start(t.Context(), job)
	}()
	if act != nil {
		act()
	}
	select {
	case v := <-started:
		if v != nil {
			fmt.Println(panicReachedStart, v)
			return
		}
	case <-time.After(time.Minute):
		t.Fatal("CHILD TIMEOUT waiting for Start")
	}
	await(ended, "the job's end")
	fmt.Println(childSurvived)
}

// proposalPutPanics is a store whose Put panics once, in the first write of
// a record that names a proposal.
type proposalPutPanics struct {
	*memstore.Store
	fired atomic.Bool
}

func (s *proposalPutPanics) Put(ctx context.Context, rec scheduler.Record) error {
	if rec.Proposal != "" && s.fired.CompareAndSwap(false, true) {
		panic("proposal write")
	}
	return s.Store.Put(ctx, rec)
}

// TestProposeRecordPanicHoldsNoProposal pins that a Records.Put panic in
// Propose holds nothing: the job ends failed with run_panicked, its record
// names no proposal, and a new request of its owner and scope runs instead
// of joining the failed job.
func TestProposeRecordPanicHoldsNoProposal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pipe := spec("pipe", "passes")
		pipe.Proposes = true
		pipe.Run = func(_ context.Context, run *scheduler.Run[payload]) scheduler.End {
			if _, err := run.Propose("plan"); err != nil {
				t.Errorf("Propose = %v, want nil", err)
			}
			return scheduler.End{Result: scheduler.ResultOK}
		}
		seen := &transitions{}
		inner := memstore.New()
		r := (&rig{store: inner, log: &runLog{}}).open(t, scheduler.Config[payload]{
			Kinds:   []scheduler.KindSpec[payload]{pipe},
			Records: &proposalPutPanics{Store: inner}, Observer: seen.observer(),
		})
		s := r.start(t, api("pipe", "p", "alice", payload{}))
		synctest.Wait()
		r.wantEnd(t, s.Job, scheduler.ResultFailed, panicked)
		if rec := r.rec(t, s.Job); rec.Proposal != "" {
			t.Errorf("record names proposal %q, want none", rec.Proposal)
		}
		wantLastResult(t, seen, s.Job, scheduler.ResultFailed)
		again := r.start(t, api("pipe", "p", "alice", payload{}))
		if again.Joined || again.Job == s.Job {
			t.Fatalf("Start of alice's pipe \"p\" again = %+v, want a new job, not the failed one's proposal", again)
		}
		synctest.Wait()
		r.wantEnd(t, again.Job, scheduler.ResultOK)
	})
}

// TestSchedulePanicRetryCountsFromLastEnd pins that a first Schedule retried
// after a recovered Covers panic counts from the scope's last moving end, as
// one that never panicked does.
func TestSchedulePanicRetryCountsFromLastEnd(t *testing.T) {
	deadline := func(t *testing.T, boom bool) (after time.Duration) {
		synctest.Test(t, func(t *testing.T) {
			var armed atomic.Bool
			full := spec("full", "")
			full.Covers = func(_, other scheduler.Job[payload]) bool {
				if armed.CompareAndSwap(true, false) {
					panic("flaky Covers")
				}
				return other.Kind == "part"
			}
			r := newRig(t, scheduler.Config[payload]{Kinds: []scheduler.KindSpec[payload]{spec("part", ""), full}})
			synctest.Wait()
			r.start(t, api("part", "s", "a", payload{}))
			r.start(t, api("full", "x", "a", payload{}))
			synctest.Wait()
			ended := time.Now()
			time.Sleep(23 * time.Hour)
			if boom {
				armed.Store(true)
				func() {
					defer func() {
						if recover() == nil {
							t.Errorf("Schedule(part \"s\") did not panic, want the Covers panic")
						}
					}()
					_ = r.ex.Schedule("part", "s", scheduler.Scheduled(24*time.Hour), time.Time{})
				}()
			}
			r.schedule(t, "part", "s", scheduler.Scheduled(24*time.Hour))
			after = r.ex.Deadline("part", "s").Sub(ended)
		})
		return after
	}
	want := deadline(t, false)
	if got := deadline(t, true); got != want {
		t.Errorf("Deadline(part \"s\") after a retried Schedule = end+%v, want end+%v as with no panic", got, want)
	}
}
