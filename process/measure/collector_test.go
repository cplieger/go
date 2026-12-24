package measure

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// staticCollector returns a collector that emits the same samples on every run.
func staticCollector(emit func(e *Emitter), descs ...*Desc) *Collector {
	return NewCollector(func(_ context.Context, e *Emitter) error {
		emit(e)
		return nil
	}, descs...)
}

func findFamily(t *testing.T, fams []Family, name string) Family {
	t.Helper()
	i := slices.IndexFunc(fams, func(f Family) bool { return f.Name == name })
	if i < 0 {
		t.Fatalf("Gather has no family %q", name)
	}
	return fams[i]
}

func TestCollectorServesItsFamiliesOnThePage(t *testing.T) {
	r := NewRegistry("app")
	queue := NewGaugeDesc("queue_depth", "Items waiting", UnitNone, []string{"queue"})
	done := NewCounterDesc("jobs_done_total", "Jobs finished", UnitCount, nil)
	r.MustRegister(NewGauge("instrument", "h", UnitNone), staticCollector(func(e *Emitter) {
		e.Emit(queue, 3, "b")
		e.Emit(queue, 1.5, "a")
		e.Emit(done, 42)
	}, queue, done))

	out := body(t, r)
	want := "# HELP app_queue_depth Items waiting\n# TYPE app_queue_depth gauge\n" +
		"app_queue_depth{queue=\"a\"} 1.5\napp_queue_depth{queue=\"b\"} 3\n" +
		"# HELP app_jobs_done_total Jobs finished\n# TYPE app_jobs_done_total counter\napp_jobs_done_total 42\n"
	if !strings.Contains(out, want) {
		t.Errorf("page lacks the collector's families in order:\n%s\nwant:\n%s", out, want)
	}
	if inst, coll, proc := strings.Index(out, "# TYPE app_instrument "), strings.Index(out, "# TYPE app_queue_depth "), strings.Index(out, "# TYPE "+pmGoroutines+" "); inst >= coll || coll >= proc {
		t.Errorf("page order: instrument at %d, collector at %d, process at %d; want instruments, then collectors, then process families", inst, coll, proc)
	}
}

func TestCollectorPageSortsLabelsByNameAndEscapesValues(t *testing.T) {
	r := NewRegistry("")
	d := NewGaugeDesc("g", "h", UnitNone, []string{"zone", "app"})
	r.MustRegister(staticCollector(func(e *Emitter) { e.Emit(d, 1, "a\"b\\c\nd", "x") }, d))
	if out := body(t, r); !strings.Contains(out, "g{app=\"x\",zone=\"a\\\"b\\\\c\\nd\"} 1\n") {
		t.Errorf("page = %q, want labels sorted by name and escaped", out)
	}
}

func TestCollectorTakesAnyNumberOfLabels(t *testing.T) {
	names := labelNames(21)
	vals := make([]string, len(names))
	for i := range vals {
		vals[i] = fmt.Sprintf("v%d", i)
	}
	r := NewRegistry("")
	d := NewGaugeDesc("plays", "Plays", UnitNone, names)
	r.MustRegister(staticCollector(func(e *Emitter) { e.Emit(d, 1, vals...) }, d))
	fams, err := r.Gather(t.Context())
	if err != nil {
		t.Fatalf("Gather = %v", err)
	}
	if f := findFamily(t, fams, "plays"); len(f.Samples) != 1 || len(f.Samples[0].Labels) != 21 {
		t.Fatalf("plays = %+v, want one sample with 21 labels", f)
	}
	if !strings.Contains(body(t, r), "plays{") {
		t.Error("the 21-label family is missing from the page")
	}
	mustRegisterError(t, NewRegistry(""), NewLabeledGauge("wide", "h", UnitNone, labelNames(9)), "more than 8 labels")
}

func TestCollectorConstructionErrorsSurfaceAtRegister(t *testing.T) {
	ok := func() *Desc { return NewGaugeDesc("ok", "h", UnitNone, nil) }
	shared := ok()
	NewCollector(func(context.Context, *Emitter) error { return nil }, shared)
	twice := ok()
	for name, tc := range map[string]struct {
		c    *Collector
		want string
	}{
		"bad name":       {NewCollector(func(context.Context, *Emitter) error { return nil }, NewGaugeDesc("1bad", "h", UnitNone, nil)), "invalid metric name"},
		"bad label":      {NewCollector(func(context.Context, *Emitter) error { return nil }, NewGaugeDesc("g", "h", UnitNone, []string{"__x"})), "reserved"},
		"dup label":      {NewCollector(func(context.Context, *Emitter) error { return nil }, NewCounterDesc("c", "h", UnitCount, []string{"a", "a"})), "duplicate label"},
		"no descs":       {NewCollector(func(context.Context, *Emitter) error { return nil }), "no descs"},
		"nil desc":       {NewCollector(func(context.Context, *Emitter) error { return nil }, nil), "nil desc"},
		"nil collect":    {NewCollector(nil, ok()), "nil collect"},
		"same name":      {NewCollector(func(context.Context, *Emitter) error { return nil }, ok(), ok()), "collector declares one family twice"},
		"shared desc":    {NewCollector(func(context.Context, *Emitter) error { return nil }, shared), "another collector"},
		"desc repeated":  {NewCollector(func(context.Context, *Emitter) error { return nil }, twice, twice), "twice"},
		"zero desc":      {NewCollector(func(context.Context, *Emitter) error { return nil }, &Desc{}), "not built by a NewXDesc constructor"},
		"zero collector": {&Collector{}, "not built with NewCollector"},
	} {
		t.Run(name, func(t *testing.T) {
			r := NewRegistry("")
			mustRegisterError(t, r, tc.c, tc.want)
			if len(r.collectors) != 0 || len(r.names) != len(processFamilyNames)+len(processSummarySeries) {
				t.Error("a refused collector changed the registry")
			}
		})
	}
	mustRegisterError(t, NewRegistry("bad-prefix"), NewCollector(func(context.Context, *Emitter) error { return nil }, ok()), "invalid registry prefix")
}

func TestCollectorNamesCollideWithEveryOtherFamily(t *testing.T) {
	newC := func(name string) *Collector {
		return NewCollector(func(context.Context, *Emitter) error { return nil }, NewGaugeDesc("other", "h", UnitNone, nil), NewGaugeDesc(name, "h", UnitNone, nil))
	}
	t.Run("an instrument holds the name", func(t *testing.T) {
		r := NewRegistry("p")
		r.MustRegister(NewGauge("taken", "h", UnitNone))
		mustRegisterError(t, r, newC("taken"), "collides")
		if _, held := r.names["p_other"]; held {
			t.Error("a refused collector kept the names it reserved before the collision")
		}
	})
	t.Run("a collector holds the name", func(t *testing.T) {
		r := NewRegistry("")
		r.MustRegister(NewCollector(func(context.Context, *Emitter) error { return nil }, NewGaugeDesc("taken", "h", UnitNone, nil)))
		mustRegisterError(t, r, NewCounter("taken", "h", UnitCount), "collides")
		mustRegisterError(t, r, newC("taken"), "collides")
	})
	t.Run("a process family holds the name", func(t *testing.T) {
		mustRegisterError(t, NewRegistry(""), newC(pmGoroutines), "collides")
	})
	t.Run("registered twice", func(t *testing.T) {
		r := NewRegistry("")
		c := newC("x")
		r.MustRegister(c)
		mustRegisterError(t, r, c, "already registered")
		mustRegisterError(t, NewRegistry(""), c, "already registered")
	})
	t.Run("refused, then registered elsewhere", func(t *testing.T) {
		r := NewRegistry("")
		r.MustRegister(NewGauge("taken", "h", UnitNone))
		c := newC("taken")
		mustRegisterError(t, r, c, "collides")
		if err := NewRegistry("").Register(c); err != nil {
			t.Fatalf("a collector refused for a collision must stay registrable: %v", err)
		}
	})
}

func TestCollectorHistogramClaimsItsSeriesNames(t *testing.T) {
	noop := func(context.Context, *Emitter) error { return nil }
	hist := func() *Collector {
		return NewCollector(noop, NewHistogramDesc("wait_seconds", "h", UnitSeconds, nil, []float64{1}))
	}
	for _, suffix := range []string{"_bucket", "_sum", "_count"} {
		t.Run("collector histogram, then a gauge named"+suffix, func(t *testing.T) {
			r := NewRegistry("p")
			r.MustRegister(hist())
			mustRegisterError(t, r, NewGauge("wait_seconds"+suffix, "h", UnitSeconds), "collides")
		})
		t.Run("a gauge named"+suffix+", then a collector histogram", func(t *testing.T) {
			r := NewRegistry("p")
			r.MustRegister(NewGauge("wait_seconds"+suffix, "h", UnitSeconds))
			mustRegisterError(t, r, hist(), "collides")
		})
	}
	t.Run("a histogram desc and its _count desc in one collector", func(t *testing.T) {
		c := NewCollector(noop,
			NewHistogramDesc("wait_seconds", "h", UnitSeconds, nil, []float64{1}),
			NewGaugeDesc("wait_seconds_count", "h", UnitCount, nil))
		mustRegisterError(t, NewRegistry(""), c, "collides")
	})
	t.Run("a refused collector leaves the name table unchanged", func(t *testing.T) {
		r := NewRegistry("")
		r.MustRegister(NewGauge("late", "h", UnitNone))
		before := maps.Clone(r.names)
		c := NewCollector(noop,
			NewHistogramDesc("wait_seconds", "h", UnitSeconds, nil, []float64{1}),
			NewGaugeDesc("depth", "h", UnitCount, nil),
			NewGaugeDesc("late", "h", UnitNone, nil))
		mustRegisterError(t, r, c, "collides")
		if !maps.Equal(r.names, before) {
			t.Errorf("name table after a refused collector = %v, want %v", r.names, before)
		}
		r.MustRegister(NewHistogram("wait_seconds", "h", UnitSeconds), NewGauge("depth", "h", UnitCount))
	})
}

func TestCollectorDropsBadSamplesAndReportsThem(t *testing.T) {
	other := NewGaugeDesc("other", "h", UnitNone, nil)
	NewCollector(func(context.Context, *Emitter) error { return nil }, other)
	for name, tc := range map[string]struct {
		emit func(e *Emitter, g, c *Desc)
		want string
	}{
		"undeclared desc":  {func(e *Emitter, _, _ *Desc) { e.Emit(other, 1) }, "does not declare"},
		"nil desc":         {func(e *Emitter, _, _ *Desc) { e.Emit(nil, 1) }, "does not declare"},
		"label count":      {func(e *Emitter, g, _ *Desc) { e.Emit(g, 1, "a", "b") }, "wrong number of label values"},
		"duplicate labels": {func(e *Emitter, g, _ *Desc) { e.Emit(g, 1, "a"); e.Emit(g, 2, "a") }, "already emitted"},
		"labels equal once repaired": {
			func(e *Emitter, g, _ *Desc) { e.Emit(g, 1, "a\xff"); e.Emit(g, 2, "a\xfe") }, "already emitted",
		},
		"negative counter": {func(e *Emitter, _, c *Desc) { e.Emit(c, -1) }, "negative or NaN"},
		"NaN counter":      {func(e *Emitter, _, c *Desc) { e.Emit(c, math.NaN()) }, "negative or NaN"},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureDebugLogs(t)
			g := NewGaugeDesc("g", "h", UnitNone, []string{"k"})
			c := NewCounterDesc("c_total", "h", UnitCount, nil)
			r := NewRegistry("")
			r.MustRegister(staticCollector(func(e *Emitter) { tc.emit(e, g, c) }, g, c))
			for range 3 {
				w := httptest.NewRecorder()
				r.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
				if w.Code != http.StatusOK {
					t.Fatalf("scrape answered %d, want 200", w.Code)
				}
			}
			fams, err := r.Gather(t.Context())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Gather error = %v, want one naming %q", err, tc.want)
			}
			if name == "duplicate labels" || name == "labels equal once repaired" {
				if f := findFamily(t, fams, "g"); len(f.Samples) != 1 || f.Samples[0].Value != 1 {
					t.Errorf("g = %+v, want the first sample to stand", f.Samples)
				}
			}
			if n := droppedWarnings(logs.String()); n != 1 {
				t.Errorf("%d warnings over four runs with the same problem, want 1:\n%s", n, logs)
			}
		})
	}
}

// droppedWarnings counts the warnings for dropped samples, leaving out the
// warning-only problems (repaired label values, the series threshold).
func droppedWarnings(logs string) int {
	n := 0
	for line := range strings.SplitSeq(logs, "\n") {
		if strings.Contains(line, "level=WARN msg="+eventCollectorProblemFound+" ") &&
			!strings.Contains(line, "invalid UTF-8") && !strings.Contains(line, "or more series") {
			n++
		}
	}
	return n
}

func TestCollectorLogsAProblemOnceAndItsClearingOnce(t *testing.T) {
	logs := captureDebugLogs(t)
	g := NewGaugeDesc("g", "h", UnitNone, []string{"k"})
	var mu sync.Mutex
	bad := true
	r := NewRegistry("")
	r.MustRegister(staticCollector(func(e *Emitter) {
		mu.Lock()
		defer mu.Unlock()
		if bad {
			e.Emit(g, 1)
		}
		e.Emit(g, 2, "a")
	}, g))
	run := func(n int) {
		for range n {
			body(t, r)
		}
	}
	run(3)
	mu.Lock()
	bad = false
	mu.Unlock()
	run(3)
	if w, i := strings.Count(logs.String(), "level=WARN msg="+eventCollectorProblemFound+" "), strings.Count(logs.String(), "level=INFO msg="+eventCollectorProblemCleared+" "); w != 1 || i != 1 {
		t.Errorf("got %d warnings and %d clearings over six scrapes, want 1 and 1:\n%s", w, i, logs)
	}
	if _, err := r.Gather(t.Context()); err != nil {
		t.Errorf("Gather after the problem cleared = %v, want nil", err)
	}
}

func TestCollectorWarnsOnceAtTheSeriesThreshold(t *testing.T) {
	logs := captureDebugLogs(t)
	g := NewGaugeDesc("wide", "h", UnitNone, []string{"k"})
	var mu sync.Mutex
	n := cardinalityWarnThreshold
	r := NewRegistry("")
	r.MustRegister(staticCollector(func(e *Emitter) {
		mu.Lock()
		defer mu.Unlock()
		for i := range n {
			e.Emit(g, 1, fmt.Sprint(i))
		}
	}, g))
	body(t, r)
	body(t, r)
	if _, err := r.Gather(t.Context()); err != nil {
		t.Errorf("Gather over the threshold = %v, want nil: nothing is dropped", err)
	}
	mu.Lock()
	n = 10
	mu.Unlock()
	body(t, r)
	got := logs.String()
	if w, c := strings.Count(got, "or more series"), strings.Count(got, "level=INFO msg="+eventCollectorProblemCleared+" "); w != 2 || c != 1 {
		t.Errorf("got %d threshold lines and %d clearings, want one warning, one clearing:\n%s", w, c, got)
	}
}

// A state set's threshold counts its label sets, as [StateSet] does, never
// its samples: nine states over 112 label sets is 1008 samples and no warning,
// and the warning comes at cardinalityWarnThreshold label sets.
func TestCollectorCountsAStateSetsLabelSets(t *testing.T) {
	states := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"}
	for _, tc := range []struct {
		sets int
		warn bool
	}{{112, false}, {cardinalityWarnThreshold - 1, false}, {cardinalityWarnThreshold, true}} {
		logs := captureDebugLogs(t)
		d := NewStateSetDesc("outcome", "h", []string{"source", "outcome"}, states)
		r := NewRegistry("")
		r.MustRegister(staticCollector(func(e *Emitter) {
			for i := range tc.sets {
				e.EmitState(d, "a", fmt.Sprint(i))
			}
		}, d))
		body(t, r)
		if got := strings.Contains(logs.String(), "or more series"); got != tc.warn {
			t.Errorf("%d label sets (%d samples): warned = %v, want %v:\n%s", tc.sets, tc.sets*len(states), got, tc.warn, logs)
		}
	}
}

func TestCollectorSanitizesLabelValues(t *testing.T) {
	logs := captureDebugLogs(t)
	g := NewGaugeDesc("g", "h", UnitNone, []string{"k"})
	r := NewRegistry("")
	r.MustRegister(staticCollector(func(e *Emitter) { e.Emit(g, 1, "a\xffb") }, g))
	fams, err := r.Gather(t.Context())
	if err != nil {
		t.Fatalf("Gather = %v, want nil: a sanitized value is kept", err)
	}
	if v := findFamily(t, fams, "g").Samples[0].Labels[0].Value; v != "a\uFFFDb" {
		t.Errorf("label value = %q, want U+FFFD in place of the invalid byte", v)
	}
	if !strings.Contains(logs.String(), "invalid UTF-8") {
		t.Errorf("no warning for the sanitized value:\n%s", logs)
	}
}

func TestCollectorReceivesTheRequestContext(t *testing.T) {
	type key struct{}
	g := NewGaugeDesc("g", "h", UnitNone, nil)
	var mu sync.Mutex
	var seen []error
	var tagged []any
	r := NewRegistry("")
	r.MustRegister(NewCollector(func(ctx context.Context, e *Emitter) error {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, ctx.Err())
		tagged = append(tagged, ctx.Value(key{}))
		e.Emit(g, 1)
		return nil
	}, g))

	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), key{}, "scrape"))
	cancel()
	r.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/metrics", nil))
	if _, err := r.Gather(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(seen, []error{context.Canceled, context.Canceled}) || !slices.Equal(tagged, []any{"scrape", "scrape"}) {
		t.Errorf("collect saw errors %v and values %v, want the caller's cancelled context twice", seen, tagged)
	}
}

func TestEmitAfterCollectReturnedRecordsNothing(t *testing.T) {
	g := NewGaugeDesc("g", "h", UnitNone, nil)
	var kept *Emitter
	r := NewRegistry("")
	r.MustRegister(NewCollector(func(_ context.Context, e *Emitter) error {
		kept = e
		return nil
	}, g))
	if _, err := r.Gather(t.Context()); err != nil {
		t.Fatal(err)
	}
	kept.Emit(g, 7)
	if len(kept.samples) != 0 || len(kept.problems) != 0 {
		t.Errorf("a late Emit recorded %v / %v, want nothing", kept.samples, kept.problems)
	}
}

func TestGatherListsDeclaredFamiliesWithNoSamples(t *testing.T) {
	r := NewRegistry("")
	d := NewGaugeDesc("alerts_active", "h", UnitNone, []string{"kind", "id"})
	r.MustRegister(
		NewCollector(func(context.Context, *Emitter) error { return nil }, d),
		NewLabeledCounter("errors_total", "h", UnitCount, []string{"kind"}),
		NewLabeledGauge("lg", "h", UnitNone, []string{"k"}),
		NewLabeledHistogram("lh", "h", UnitNone, []string{"k"}),
	)
	fams, err := r.Gather(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alerts_active", "errors_total", "lg", "lh"} {
		if f := findFamily(t, fams, name); len(f.Samples) != 0 {
			t.Errorf("%s = %+v, want a declared family with no samples", name, f)
		}
	}
	out := body(t, r)
	for _, name := range []string{"alerts_active", "errors_total", "lg", "lh"} {
		if strings.Contains(out, "# TYPE "+name+" ") {
			t.Errorf("the page lists the empty family %s", name)
		}
	}
}

func TestGatherReadsEveryInstrumentAsStructuredValues(t *testing.T) {
	r := NewRegistry("p")
	c := NewCounter("c_total", "C", UnitCount)
	g := NewGauge("g", "G", UnitNone)
	lc := NewLabeledCounter("lc_total", "LC", UnitCount, []string{"b", "a"})
	lg := NewLabeledGauge("lg", "LG", UnitNone, []string{"k"})
	h := NewHistogram("h_seconds", "H", UnitSeconds, WithBuckets([]float64{0.5, 1}))
	lh := NewLabeledHistogram("lh_seconds", "LH", UnitSeconds, []string{"k"}, WithBuckets([]float64{2}))
	r.MustRegister(c, g, lc, lg, h, lh)
	c.Add(5)
	g.Set(-2.5)
	lc.Add(3, "y", "x")
	lc.Add(1, "x", "z")
	lg.Set(9, "k1")
	h.Observe(0.2)
	h.Observe(0.7)
	h.Observe(3)
	lh.Observe(1, "q")

	fams, err := r.Gather(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Family{
		"p_c_total": {Name: "p_c_total", Help: "C", Type: TypeCounter, Samples: []Sample{{Labels: []Label{}, Value: 5}}},
		"p_g":       {Name: "p_g", Help: "G", Type: TypeGauge, Samples: []Sample{{Labels: []Label{}, Value: -2.5}}},
		"p_lc_total": {Name: "p_lc_total", Help: "LC", Type: TypeCounter, Samples: []Sample{
			{Labels: []Label{{"b", "x"}, {"a", "z"}}, Value: 1},
			{Labels: []Label{{"b", "y"}, {"a", "x"}}, Value: 3},
		}},
		"p_lg": {Name: "p_lg", Help: "LG", Type: TypeGauge, Samples: []Sample{{Labels: []Label{{"k", "k1"}}, Value: 9}}},
		"p_h_seconds": {Name: "p_h_seconds", Help: "H", Type: TypeHistogram, Samples: []Sample{{Labels: []Label{}, Histogram: &HistogramValue{
			Buckets: []Bucket{{0.5, 1}, {1, 2}}, Count: 3, Sum: 3.9,
		}}}},
		"p_lh_seconds": {Name: "p_lh_seconds", Help: "LH", Type: TypeHistogram, Samples: []Sample{{Labels: []Label{{"k", "q"}}, Histogram: &HistogramValue{
			Buckets: []Bucket{{2, 1}}, Count: 1, Sum: 1,
		}}}},
	}
	for name, w := range want {
		if got := findFamily(t, fams, name); !familyEqual(got, w) {
			t.Errorf("%s = %s, want %s", name, describeFamily(got), describeFamily(w))
		}
	}
}

func TestGatherListsTheSameFamiliesInThePagesOrder(t *testing.T) {
	r := NewRegistry("")
	lc := NewLabeledCounter("lc_total", "h", UnitCount, []string{"k"})
	lg := NewLabeledGauge("lg", "h", UnitNone, []string{"k"})
	lh := NewLabeledHistogram("lh", "h", UnitNone, []string{"k"})
	d := NewGaugeDesc("coll", "h", UnitNone, nil)
	r.MustRegister(NewCounter("c_total", "h", UnitCount), NewGauge("g", "h", UnitNone), NewHistogram("h", "h", UnitNone), lc, lg, lh,
		staticCollector(func(e *Emitter) { e.Emit(d, 1) }, d))
	lc.Inc("a")
	lg.Set(1, "a")
	lh.Observe(1, "a")
	fams, err := r.Gather(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var gathered []string
	for _, f := range fams {
		gathered = append(gathered, string(f.Type)+" "+f.Name)
	}
	var paged []string
	for line := range strings.SplitSeq(body(t, r), "\n") {
		if rest, ok := strings.CutPrefix(line, "# TYPE "); ok {
			name, typ, _ := strings.Cut(rest, " ")
			paged = append(paged, typ+" "+name)
		}
	}
	if !slices.Equal(gathered, paged) {
		t.Errorf("Gather lists %v, the page %v", gathered, paged)
	}
}

func TestGatherJoinsEveryCollectorsDrops(t *testing.T) {
	a := NewGaugeDesc("alpha_marker", "h", UnitNone, []string{"k"})
	b := NewGaugeDesc("beta_marker", "h", UnitNone, nil)
	r := NewRegistry("")
	r.MustRegister(
		staticCollector(func(e *Emitter) { e.Emit(a, 1) }, a),
		staticCollector(func(e *Emitter) { e.Emit(b, 1, "extra") }, b),
	)
	_, err := r.Gather(t.Context())
	if err == nil {
		t.Fatalf("Gather = nil, want one error per collector")
	}
	if strings.Count(err.Error(), "collector family 0: 1 sample(s) dropped") != 2 {
		t.Fatalf("Gather = %v, want both collectors to report their family by position", err)
	}
	if strings.Contains(err.Error(), "marker") {
		t.Errorf("Gather = %v, renders a registered family name", err)
	}
	var joined interface{ Unwrap() []error }
	if !errors.As(err, &joined) || len(joined.Unwrap()) != 2 {
		t.Errorf("Gather error %v, want one error per collector", err)
	}
}

func TestCollectorRaceWithScrapesAndRecording(t *testing.T) {
	g := NewGaugeDesc("g", "h", UnitNone, []string{"k"})
	lc := NewLabeledCounter("lc_total", "h", UnitCount, []string{"k"})
	r := NewRegistry("")
	var runs atomic.Int32
	r.MustRegister(lc, NewCollector(func(_ context.Context, e *Emitter) error {
		var wg sync.WaitGroup
		for i := range 4 {
			wg.Go(func() { e.Emit(g, float64(i), fmt.Sprint(i)) })
		}
		wg.Wait()
		if runs.Add(1)%2 == 0 {
			e.Emit(g, 0, "0") // every other run has a problem, so problem state flips under concurrent scrapes
		}
		return nil
	}, g))
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for j := range 50 {
				lc.Inc(fmt.Sprint(j % 5))
				if i%2 == 0 {
					body(t, r)
				} else {
					_, _ = r.Gather(t.Context())
				}
			}
		})
	}
	wg.Wait()
}

func familyEqual(a, b Family) bool {
	return a.Name == b.Name && a.Help == b.Help && a.Type == b.Type &&
		slices.EqualFunc(a.Samples, b.Samples, func(x, y Sample) bool {
			return slices.Equal(x.Labels, y.Labels) && x.Value == y.Value &&
				histogramEqual(x.Histogram, y.Histogram) && x.Summary == nil && y.Summary == nil
		})
}

func histogramEqual(a, b *HistogramValue) bool {
	if a == nil || b == nil {
		return a == b
	}
	return slices.Equal(a.Buckets, b.Buckets) && a.Count == b.Count && math.Abs(a.Sum-b.Sum) < 1e-9
}

func describeFamily(f Family) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "{%s %q %s", f.Name, f.Help, f.Type)
	for _, s := range f.Samples {
		fmt.Fprintf(&sb, " %v=%v", s.Labels, s.Value)
		if s.Histogram != nil {
			fmt.Fprintf(&sb, "%+v", *s.Histogram)
		}
	}
	return sb.String() + "}"
}

// gatherOnLog is a slog handler that reads the registry from inside Handle.
type gatherOnLog struct {
	r     *Registry
	calls atomic.Int32
}

func (*gatherOnLog) Enabled(context.Context, slog.Level) bool { return true }
func (h *gatherOnLog) WithAttrs([]slog.Attr) slog.Handler     { return h }
func (h *gatherOnLog) WithGroup(string) slog.Handler          { return h }
func (h *gatherOnLog) Handle(ctx context.Context, _ slog.Record) error {
	if h.calls.Add(1) == 1 {
		_, _ = h.r.Gather(ctx)
	}
	return nil
}

func TestCollectorLogsOutsideItsLock(t *testing.T) {
	captureDebugLogs(t) // restores the default logger after the test
	g := NewGaugeDesc("g", "h", UnitNone, []string{"k"})
	r := NewRegistry("")
	r.MustRegister(staticCollector(func(e *Emitter) { e.Emit(g, 1) }, g))
	slog.SetDefault(slog.New(&gatherOnLog{r: r}))
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = r.Gather(t.Context())
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Gather deadlocked: a log handler that reads the registry blocked on the collector's lock")
	}
}

func TestEmitOfAnotherCollectorsDescRacesNothing(t *testing.T) {
	foreign := NewGaugeDesc("foreign", "h", UnitNone, nil)
	owner := NewCollector(func(context.Context, *Emitter) error { return nil }, foreign)
	g := NewGaugeDesc("g", "h", UnitNone, nil)
	r := NewRegistry("")
	r.MustRegister(staticCollector(func(e *Emitter) { e.Emit(foreign, 1) }, g))
	var wg sync.WaitGroup
	wg.Go(func() { _ = NewRegistry("other").Register(owner) })
	wg.Go(func() { _, _ = r.Gather(t.Context()) })
	wg.Wait()
}

// orderHandler records log messages. Its first Warn parks in Enabled until the
// test releases it, so a run that logs late shows up out of order.
type orderHandler struct {
	parked   chan struct{}
	release  chan struct{}
	msgs     []string
	mu       sync.Mutex
	parkOnce sync.Once
}

func (h *orderHandler) Enabled(_ context.Context, l slog.Level) bool {
	if l == slog.LevelWarn {
		h.parkOnce.Do(func() {
			close(h.parked)
			<-h.release
		})
	}
	return true
}
func (h *orderHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *orderHandler) WithGroup(string) slog.Handler      { return h }
func (h *orderHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.msgs = append(h.msgs, r.Message)
	h.mu.Unlock()
	return nil
}

type badScrape struct{}

// TestCollectorLogsTransitionsInStateOrder: scrape A sees a problem and parks
// before logging it; scrape B then runs to completion without the problem. The
// state ends cleared, so the clearing must be logged after the warning.
func TestCollectorLogsTransitionsInStateOrder(t *testing.T) {
	captureDebugLogs(t) // restores the default logger after the test
	g := NewGaugeDesc("g", "h", UnitNone, []string{"k"})
	r := NewRegistry("")
	r.MustRegister(NewCollector(func(ctx context.Context, e *Emitter) error {
		e.Emit(g, 1, "a")
		if ctx.Value(badScrape{}) != nil {
			e.Emit(g, 2, "a")
		}
		return nil
	}, g))
	h := &orderHandler{parked: make(chan struct{}), release: make(chan struct{})}
	slog.SetDefault(slog.New(h))
	var wg sync.WaitGroup
	wg.Go(func() { _, _ = r.Gather(context.WithValue(t.Context(), badScrape{}, true)) })
	<-h.parked
	_, _ = r.Gather(t.Context())
	close(h.release)
	wg.Wait()
	h.mu.Lock()
	defer h.mu.Unlock()
	if want := []string{eventCollectorProblemFound, eventCollectorProblemCleared}; !slices.Equal(h.msgs, want) {
		t.Errorf("log order %q, want %q", h.msgs, want)
	}
}

// panicOnFirstWarn panics on its first Warn and records every later message.
type panicOnFirstWarn struct {
	msgs     []string
	mu       sync.Mutex
	panicked bool
}

func (*panicOnFirstWarn) Enabled(context.Context, slog.Level) bool { return true }
func (h *panicOnFirstWarn) WithAttrs([]slog.Attr) slog.Handler     { return h }
func (h *panicOnFirstWarn) WithGroup(string) slog.Handler          { return h }
func (h *panicOnFirstWarn) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r.Level == slog.LevelWarn && !h.panicked {
		h.panicked = true
		panic("log handler failed")
	}
	h.msgs = append(h.msgs, r.Message+" "+fmt.Sprint(r.NumAttrs()))
	return nil
}

// TestCollectorRecoversFromAPanickingLogHandler: the panicking entry is lost, the
// rest of its batch is logged by the next run, and the queue is not left owned.
func TestCollectorRecoversFromAPanickingLogHandler(t *testing.T) {
	captureDebugLogs(t)
	g1 := NewGaugeDesc("g1", "h", UnitNone, []string{"k"})
	g2 := NewGaugeDesc("g2", "h", UnitNone, []string{"k"})
	var mu sync.Mutex
	bad := true
	r := NewRegistry("")
	r.MustRegister(staticCollector(func(e *Emitter) {
		mu.Lock()
		defer mu.Unlock()
		for _, d := range []*Desc{g1, g2} {
			e.Emit(d, 1, "a")
			if bad {
				e.Emit(d, 2, "a")
			}
		}
	}, g1, g2))
	h := &panicOnFirstWarn{}
	slog.SetDefault(slog.New(h))
	func() {
		defer func() { _ = recover() }()
		_, _ = r.Gather(t.Context())
	}()
	mu.Lock()
	bad = false
	mu.Unlock()
	_, _ = r.Gather(t.Context())
	h.mu.Lock()
	defer h.mu.Unlock()
	warns, clears := 0, 0
	for _, m := range h.msgs {
		switch {
		case strings.HasPrefix(m, eventCollectorProblemCleared+" "):
			clears++
		case strings.HasPrefix(m, eventCollectorProblemFound+" "):
			warns++
		}
	}
	if warns != 1 || clears != 2 {
		t.Errorf("after a panicking handler: %d warnings and %d clearings logged, want the requeued warning and both clearings: %q", warns, clears, h.msgs)
	}
}

func TestCollect_capacityCollectors(t *testing.T) {
	r := NewRegistry("")
	for i := range 20 {
		d := NewGaugeDesc(fmt.Sprintf("capcoll_%d", i), "h", UnitNone, nil)
		r.MustRegister(staticCollector(func(e *Emitter) { e.Emit(d, 1) }, d))
	}
	fams := r.collect(t.Context())
	if want := 20 + len(processFamilyNames); cap(fams) != want {
		t.Errorf("collect reserved %d families, want %d: the collectors' families are counted", cap(fams), want)
	}
	gathered, err := r.Gather(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if want := 20 + len(processFamilyNames); cap(gathered) != want {
		t.Errorf("Gather reserved %d families, want %d", cap(gathered), want)
	}
}

func TestNewCollectorClaimsADescOnce(t *testing.T) {
	d := NewGaugeDesc("d", "h", UnitNone, nil)
	owner := NewCollector(func(context.Context, *Emitter) error { return nil }, d)
	var wg sync.WaitGroup
	wins := atomic.Int32{}
	for range 8 {
		wg.Go(func() {
			if NewCollector(func(context.Context, *Emitter) error { return nil }, NewGaugeDesc("other", "h", UnitNone, nil), d).err == nil {
				wins.Add(1)
			}
		})
	}
	wg.Go(func() { _ = NewRegistry("p").Register(owner) })
	wg.Wait()
	if wins.Load() != 0 {
		t.Errorf("%d collectors claimed a desc another collector holds", wins.Load())
	}
	a := NewGaugeDesc("a", "h", UnitNone, nil)
	if NewCollector(func(context.Context, *Emitter) error { return nil }, a, d).err == nil {
		t.Fatal("a collector claimed a desc another collector holds")
	}
	if err := NewCollector(func(context.Context, *Emitter) error { return nil }, a).err; err != nil {
		t.Errorf("the refused collector did not release %q: %v", "a", err)
	}
	free := NewGaugeDesc("free", "h", UnitNone, nil)
	for range 8 {
		wg.Go(func() {
			if NewCollector(func(context.Context, *Emitter) error { return nil }, free).err == nil {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Errorf("%d collectors claimed one unowned desc, want exactly 1", wins.Load())
	}
}

// TestRegistryWithLogger_routesCollectorProblems pins that a registry's
// WithLogger receives its collectors' problem lines.
func TestRegistryWithLogger_routesCollectorProblems(t *testing.T) {
	var buf bytes.Buffer
	l := slog.New(slog.NewTextHandler(&buf, nil)).With("reg", "r1")
	d := NewGaugeDesc("widgets", "Widgets.", UnitNone, []string{"kind"})
	c := NewCollector(func(_ context.Context, e *Emitter) error {
		e.Emit(d, 1) // wrong arity: one label declared, none given
		return nil
	}, d)
	r := NewRegistry("", WithLogger(l))
	r.MustRegister(c)
	if _, err := r.Gather(t.Context()); err == nil {
		t.Fatal("Gather = nil error, want the dropped sample reported")
	}
	if out := buf.String(); !strings.Contains(out, "msg="+eventCollectorProblemFound+" ") || !strings.Contains(out, "reg=r1") {
		t.Errorf("registry logger got %q, want the attributed collector problem", out)
	}
}

// redactingError is an application's own redacted error: Error returns the
// text it read, LogValue returns a placeholder, so an application that hands
// slog the object protects itself.
type redactingError struct{ secret string }

func (e redactingError) Error() string { return e.secret }

func (redactingError) LogValue() slog.Value { return slog.StringValue("REDACTED") }

// TestFailedRunCauseNeverLogged pins that a collect function's error reaches
// no attribute of the kept warning under either standard handler: the record
// carries the family, the kind's fixed problem and the cause's fixed class. A
// cause that redacts itself is the case rendering Error() broke, since that
// bypasses the application's own slog.LogValuer.
func TestFailedRunCauseNeverLogged(t *testing.T) {
	const secret = "s3cr3t-store-dsn"
	causes := []struct {
		name  string
		cause error
		class string
	}{
		{"redacting", redactingError{secret: secret}, "other"},
		{"plain", errors.New(secret), "other"},
		{"deadline", fmt.Errorf("read %s: %w", secret, context.DeadlineExceeded), "deadline"},
		{"canceled", fmt.Errorf("read %s: %w", secret, context.Canceled), "canceled"},
		{"not_exist", fmt.Errorf("read %s: %w", secret, fs.ErrNotExist), "not_exist"},
		{"permission", fmt.Errorf("read %s: %w", secret, fs.ErrPermission), "permission"},
		{"os_deadline", fmt.Errorf("read %s: %w", secret, os.ErrDeadlineExceeded), "deadline"},
	}
	handlers := []struct {
		name string
		new  func(w *bytes.Buffer) slog.Handler
		attr func(t *testing.T, line, key string) string
	}{
		{"text", func(w *bytes.Buffer) slog.Handler { return slog.NewTextHandler(w, nil) }, loggedAttr},
		{"json", func(w *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(w, nil) }, jsonAttr},
	}
	for _, c := range causes {
		for _, h := range handlers {
			t.Run(c.name+"_"+h.name, func(t *testing.T) {
				var buf bytes.Buffer
				g := NewGaugeDesc("g", "h", UnitNone, nil)
				r := NewRegistry("", WithLogger(slog.New(h.new(&buf))))
				r.MustRegister(NewCollector(func(context.Context, *Emitter) error { return c.cause }, g))
				if _, err := r.Gather(t.Context()); err != nil {
					t.Fatalf("Gather = %v, want nil", err)
				}
				line := loggedLine(t, buf.String(), eventCollectorReadFailed)
				if strings.Contains(line, secret) || strings.Contains(line, "REDACTED") {
					t.Errorf("kept warning %q renders the collect error, want no text from it", line)
				}
				if got := h.attr(t, line, "error_type"); got != c.class {
					t.Errorf("error_type attribute is %q, want the fixed class %q", got, c.class)
				}
				for _, key := range []string{"reason", "error", "err", "cause", "problem", "family_index"} {
					if strings.Contains(line, key+"=") || strings.Contains(line, `"`+key+`":`) {
						t.Errorf("kept warning %q carries a %s attribute, want the cause omitted", line, key)
					}
				}
			})
		}
	}
}
