package measure

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
)

// sources is a collector over several independently read sources: each run
// emits a read source fresh and keeps a failed one with EmitLast.
type sources struct {
	g, s     *Desc
	vals     map[string]float64
	failed   map[string]bool
	state    string
	answered map[string]bool
	mu       sync.Mutex
}

func newSources() *sources {
	return &sources{
		g:        NewGaugeDesc("newest_timestamp_seconds", "h", UnitSeconds, []string{"db"}),
		s:        NewStateSetDesc("db_state", "h", []string{"db", "state"}, []string{"ok", "stale"}),
		vals:     map[string]float64{},
		failed:   map[string]bool{},
		answered: map[string]bool{},
		state:    "ok",
	}
}

func (k *sources) set(db string, v float64, failed bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.vals[db], k.failed[db] = v, failed
}

func (k *sources) collect(_ context.Context, e *Emitter) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, db := range slices.Sorted(maps.Keys(k.vals)) {
		if k.failed[db] {
			k.answered[db] = e.EmitLast(k.g, db)
			e.EmitLast(k.s, db)
			continue
		}
		e.Emit(k.g, k.vals[db], db)
		e.EmitState(k.s, k.state, db)
	}
	return nil
}

func sampleOf(t *testing.T, r *Registry, name string, labels ...string) (float64, bool) {
	t.Helper()
	fams, _ := r.Gather(t.Context())
	f := findFamily(t, fams, name)
	s, ok := f.Sample(labels...)
	return s.Value, ok
}

func TestEmitLastKeepsOnlyTheFailedSource(t *testing.T) {
	captureDebugLogs(t)
	k := newSources()
	r := NewRegistry("")
	r.MustRegister(NewCollector(k.collect, k.g, k.s))

	k.set("a", 100, false)
	k.set("b", 200, false)
	if _, err := r.Gather(t.Context()); err != nil {
		t.Fatalf("first Gather = %v", err)
	}
	k.set("a", 101, false)
	k.set("b", 999, true)
	for run := range 2 {
		fams, err := r.Gather(t.Context())
		if err != nil {
			t.Fatalf("run %d: Gather = %v, want nil for a run that returned nil", run, err)
		}
		g := findFamily(t, fams, "newest_timestamp_seconds")
		if s, ok := g.Sample("a"); !ok || s.Value != 101 {
			t.Errorf("run %d: the read source serves %v (present %v), want its fresh 101", run, s.Value, ok)
		}
		if s, ok := g.Sample("b"); !ok || s.Value != 200 {
			t.Errorf("run %d: the failed source serves %v (present %v), want its last good 200", run, s.Value, ok)
		}
		if !k.answered["b"] {
			t.Errorf("run %d: EmitLast for a series the last good run held answered false", run)
		}
	}
}

func TestEmitLastKeepsAWholeStateSet(t *testing.T) {
	captureDebugLogs(t)
	k := newSources()
	r := NewRegistry("")
	r.MustRegister(NewCollector(k.collect, k.g, k.s))
	k.state = "stale"
	k.set("a", 1, false)
	r.Gather(t.Context())
	k.state = "ok"
	k.set("a", 2, true)
	for state, want := range map[string]float64{"stale": 1, "ok": 0} {
		if v, ok := sampleOf(t, r, "db_state", "a", state); !ok || v != want {
			t.Errorf("kept state set's %q = %v (present %v), want %v from the last good run", state, v, ok, want)
		}
	}
}

func TestEmitLastHoldsNothingForASeriesTheLastRunLacked(t *testing.T) {
	captureDebugLogs(t)
	k := newSources()
	r := NewRegistry("")
	r.MustRegister(NewCollector(k.collect, k.g, k.s))
	k.set("b", 1, true)
	r.Gather(t.Context())
	if k.answered["b"] {
		t.Error("EmitLast before any successful run answered true")
	}
	k.set("a", 5, false)
	r.Gather(t.Context())
	if k.answered["b"] {
		t.Error("EmitLast for a series no successful run held answered true")
	}
	if _, ok := sampleOf(t, r, "newest_timestamp_seconds", "b"); ok {
		t.Error("a series no successful run held is served, want it absent")
	}
}

func TestEmitLastRefusals(t *testing.T) {
	captureDebugLogs(t)
	g := NewGaugeDesc("g", "h", UnitNone, []string{"k"})
	other := NewGaugeDesc("other", "h", UnitNone, nil)
	var answers []bool
	var late *Emitter
	fail := false
	r := NewRegistry("")
	r.MustRegister(NewCollector(func(_ context.Context, e *Emitter) error {
		if !fail {
			e.Emit(g, 1, "x")
			e.EmitLast(other)
			return nil
		}
		late = e
		answers = []bool{
			e.EmitLast(other),
			e.EmitLast(g),
			e.EmitLast(g, "x", "extra"),
			e.EmitLast(nil, "x"),
		}
		e.Emit(g, 2, "x")
		answers = append(answers, e.EmitLast(g, "x"))
		return nil
	}, g))
	r.MustRegister(NewCollector(func(context.Context, *Emitter) error { return nil }, other))
	if _, err := r.Gather(t.Context()); err == nil {
		t.Error("first Gather = nil, want EmitLast's refusal before any successful run reported as a drop")
	}
	fail = true
	_, err := r.Gather(t.Context())
	if !slices.Equal(answers, []bool{false, false, false, false, false}) {
		t.Errorf("EmitLast answers for another collector's desc, too few labels, too many, nil and a series emitted this run = %v, want all false", answers)
	}
	if err == nil || !strings.Contains(err.Error(), "dropped") {
		t.Errorf("Gather = %v, want the refused calls reported as drops", err)
	}
	if v, _ := sampleOf(t, r, "g", "x"); v != 2 {
		t.Errorf("the series emitted this run serves %v, want 2: EmitLast does not replace it", v)
	}
	if late.EmitLast(g, "x") {
		t.Error("EmitLast after collect returned answered true")
	}
}

func TestEmitLastKeepsAHistogram(t *testing.T) {
	captureDebugLogs(t)
	h := NewHistogramDesc("lat_seconds", "h", UnitSeconds, []string{"k"}, []float64{1})
	fail := false
	r := NewRegistry("")
	r.MustRegister(NewCollector(func(_ context.Context, e *Emitter) error {
		if fail {
			e.EmitLast(h, "x")
			return nil
		}
		e.EmitHistogram(h, []uint64{2}, 3, 4, "x")
		return nil
	}, h))
	r.Gather(t.Context())
	fail = true
	fams, err := r.Gather(t.Context())
	if err != nil {
		t.Fatalf("Gather = %v", err)
	}
	got := findFamily(t, fams, "lat_seconds").Samples[0].Histogram
	if got == nil || got.Count != 3 || got.Sum != 4 || len(got.Buckets) != 1 || got.Buckets[0].Count != 2 {
		t.Errorf("kept histogram = %+v, want count 3, sum 4 and bucket count 2 from the last good run", got)
	}
}

func TestEmitLastDuplicateIsADrop(t *testing.T) {
	captureDebugLogs(t)
	g := NewGaugeDesc("g", "h", UnitNone, []string{"k"})
	first := true
	r := NewRegistry("")
	r.MustRegister(NewCollector(func(_ context.Context, e *Emitter) error {
		e.Emit(g, 1, "x")
		if !first {
			e.EmitLast(g, "x")
		}
		first = false
		return nil
	}, g))
	r.Gather(t.Context())
	if _, err := r.Gather(t.Context()); err == nil || !strings.Contains(err.Error(), problemDuplicate.String()) {
		t.Errorf("Gather after EmitLast of a series emitted this run = %v, want its duplicate reported", err)
	}
}

func TestEmitLastMatchesAndCountsRepairedLabels(t *testing.T) {
	logs := captureDebugLogs(t)
	g := NewGaugeDesc("g", "h", UnitNone, []string{"k"})
	keep := false
	var answered bool
	r := NewRegistry("")
	r.MustRegister(NewCollector(func(_ context.Context, e *Emitter) error {
		if keep {
			answered = e.EmitLast(g, "a\xff")
			return nil
		}
		e.Emit(g, 1, "a\xff")
		return nil
	}, g))
	r.Gather(t.Context())
	keep = true
	r.Gather(t.Context())
	if !answered {
		t.Error("EmitLast with the raw invalid label the last run repaired answered false, want it matched")
	}
	if strings.Contains(logs.String(), "level=INFO") {
		t.Errorf("keeping a repaired label logs the repair cleared:\n%s", logs)
	}
}

func TestEmitLastKeptHistogramSurvivesAReaderEditingIt(t *testing.T) {
	captureDebugLogs(t)
	h := NewHistogramDesc("lat_seconds", "h", UnitSeconds, []string{"k"}, []float64{1})
	started, release := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	step := 0
	r := NewRegistry("")
	r.MustRegister(NewCollector(func(_ context.Context, e *Emitter) error {
		mu.Lock()
		step++
		n := step
		mu.Unlock()
		switch n {
		case 1:
			e.EmitHistogram(h, []uint64{2}, 3, 4, "x")
		case 2:
			close(started)
			<-release
			e.EmitLast(h, "x")
		case 3:
			e.EmitHistogram(h, []uint64{5}, 6, 7, "x")
		default:
			e.EmitLast(h, "x")
		}
		return nil
	}, h))
	r.Gather(t.Context())
	var unstored []Family
	slow := make(chan struct{})
	go func() {
		defer close(slow)
		unstored, _ = r.Gather(t.Context())
	}()
	<-started
	r.Gather(t.Context())
	close(release)
	<-slow
	findFamily(t, unstored, "lat_seconds").Samples[0].Histogram.Buckets[0].Count = 99
	fams, _ := r.Gather(t.Context())
	if got := findFamily(t, fams, "lat_seconds").Samples[0].Histogram.Buckets[0].Count; got != 5 {
		t.Errorf("kept bucket after a reader edited an unstored run's copy = %d, want the stored run's 5", got)
	}
}
