package measure

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Declared values: WithValues fixes a label's list, so construction refuses
// a list that cannot be one and Declaration reports it.

func TestWithValuesRefusalsCarryTheirOperands(t *testing.T) {
	_ = captureDebugLogs(t)
	nop := func(context.Context, *Emitter) error { return nil }
	cases := []struct {
		name    string
		metric  string
		m       Metric
		problem string
		value   string
	}{
		{
			"notALabel", "runs_total", NewLabeledCounter("runs_total", "h", UnitCount, []string{"op"}, WithValues("result", "ok")),
			"metric declares values for a label that is not one of its labels", "result",
		},
		{
			"stateLabel", "provider_health", NewStateSet("provider_health", "h", []string{"op", "result"}, []string{"ok"}, WithValues("result", "ok")),
			"metric declares values for its state label, whose values are its states", "result",
		},
		{
			"twice", "runs_total", NewLabeledCounter("runs_total", "h", UnitCount, []string{"result"}, WithValues("result", "ok"), WithValues("result", "ok")),
			"metric declares one label's values twice", "result",
		},
		{
			"empty", "runs_total", NewLabeledCounter("runs_total", "h", UnitCount, []string{"result"}, WithValues("result")),
			"metric declares a label with an empty list of values", "result",
		},
		{
			"unbounded", "runs_total", NewLabeledCounter("runs_total", "h", UnitCount, []string{"result"},
				WithValues("result", "ok"), WithUnbounded("result"), WithExport(ExportChartdata)),
			"metric declares a label both unbounded and with a list of values", "result",
		},
		{
			"repeatedValue", "runs_total", NewLabeledCounter("runs_total", "h", UnitCount, []string{"result"}, WithValues("result", "zzz", "ok", "zzz")),
			"metric declares a label value twice", "zzz",
		},
		{
			"invalidUTF8Value", "runs_total", NewLabeledCounter("runs_total", "h", UnitCount, []string{"result"}, WithValues("result", "zzz\xff")),
			"metric declares a label value that is not valid UTF-8", "zzz\xff",
		},
		{
			"seedOnAllDeclared", "runs_total", NewLabeledCounter("runs_total", "h", UnitCount, []string{"result"}, WithValues("result", "ok"), WithSeed()),
			"WithSeed on a metric whose labels all declare their values", "",
		},
		{
			"infoNotALabel", "build_info", NewInfo("build_info", "h", []string{"result"}, WithValues("version", "1")),
			"metric declares values for a label that is not one of its labels", "version",
		},
		{
			"infoSeedWithValues", "build_info", NewInfo("build_info", "h", []string{"result"}, WithValues("result", "ok"), WithSeed([]string{"ok"})),
			"WithSeed on a metric that takes no seed", "",
		},
		{
			"desc", "rows", NewCollector(nop, NewGaugeDesc("rows", "h", UnitCount, []string{"op"}, WithValues("result", "ok"))),
			"metric declares values for a label that is not one of its labels", "result",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mustRegisterDeclarationError(t, NewRegistry(""), tc.m, tc.problem, tc.metric, tc.value)
		})
	}
}

func TestWithValuesRefusalOrderIgnoresOptionOrder(t *testing.T) {
	_ = captureDebugLogs(t)
	const want = "metric declares a label both unbounded and with a list of values"
	for name, opts := range map[string][]Option{
		"valuesFirst":    {WithValues("result", "ok"), WithUnbounded("result"), WithExport(ExportChartdata)},
		"unboundedFirst": {WithUnbounded("result"), WithExport(ExportChartdata), WithValues("result", "ok")},
	} {
		t.Run(name, func(t *testing.T) {
			lc := NewLabeledCounter("runs_total", "h", UnitCount, []string{"result"}, opts...)
			mustRegisterDeclarationError(t, NewRegistry(""), lc, want, "runs_total", "result")
		})
	}
}

func TestDeclarationValuesAreACopy(t *testing.T) {
	results := []string{"ok", "failed", ""}
	lc := NewLabeledCounter("runs_total", "h", UnitCount, []string{"op", "result"},
		WithValues("result", results...), WithValues("op", "get", "put"))
	r := NewRegistry("")
	r.MustRegister(lc)
	want := map[string][]string{"op": {"get", "put"}, "result": {"ok", "failed", ""}}

	results[0] = "edited"
	d := lc.Declaration()
	d.Values["result"][1] = "edited"
	d.Values["op"] = nil
	d.Values["extra"] = []string{"x"}
	listed := r.Declarations()
	listed[0].Values["result"][2] = "edited"

	t.Run("throughDeclaration", func(t *testing.T) {
		if got := lc.Declaration().Values; !maps.EqualFunc(got, want, slices.Equal) {
			t.Errorf("Declaration().Values = %q, want %q", got, want)
		}
	})
	t.Run("throughDeclarations", func(t *testing.T) {
		if got := r.Declarations()[0].Values; !maps.EqualFunc(got, want, slices.Equal) {
			t.Errorf("Declarations()[0].Values = %q, want %q", got, want)
		}
	})
}

func TestDeclarationValuesNamesEachDeclaredLabel(t *testing.T) {
	cases := []struct {
		name string
		d    Declared
		want map[string][]string
	}{
		{"noWithValues", NewLabeledCounter("runs_total", "h", UnitCount, []string{"result"}), nil},
		{"noWithValuesDesc", NewGaugeDesc("rows", "h", UnitCount, []string{"table"}), nil},
		{
			"twoLabels", NewLabeledGauge("pool_up", "h", UnitNone, []string{"pool", "zone", "tier"},
				WithValues("tier", "hot", "cold"), WithValues("pool", "a")),
			map[string][]string{"pool": {"a"}, "tier": {"hot", "cold"}},
		},
		{
			"histogram", NewLabeledHistogram("op_seconds", "h", UnitSeconds, []string{"op"}, WithValues("op", "put", "get")),
			map[string][]string{"op": {"put", "get"}},
		},
		{
			"stateSet", NewStateSet("provider_health", "h", []string{"provider", "health"}, []string{"ok"}, WithValues("provider", "b", "a")),
			map[string][]string{"provider": {"b", "a"}},
		},
		{
			"info", NewInfo("build_info", "h", []string{"version", "channel"}, WithValues("channel", "stable", "")),
			map[string][]string{"channel": {"stable", ""}},
		},
		{
			"infoDesc", NewInfoDesc("store_info", "h", []string{"engine"}, WithValues("engine", "sqlite", "")),
			map[string][]string{"engine": {"sqlite", ""}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.d.Declaration().Values
			if tc.want == nil && got != nil {
				t.Fatalf("Declaration().Values = %q, want nil", got)
			}
			if !maps.EqualFunc(got, tc.want, slices.Equal) {
				t.Errorf("Declaration().Values = %q, want %q", got, tc.want)
			}
		})
	}
}

// samplesOf registers m alone, gathers d and returns each sample's label
// values, joined by ",", with its value: a histogram's is its count.
func samplesOf(t *testing.T, m Metric, d Declared) map[string]float64 {
	t.Helper()
	r := NewRegistry("")
	r.MustRegister(m)
	fams, err := r.GatherOf(t.Context(), d)
	if err != nil {
		t.Fatalf("GatherOf: %v", err)
	}
	return sampleValues(fams...)
}

// sampleValues returns each sample's label values in fams, joined by ",",
// with its value: a histogram's is its count.
func sampleValues(fams ...Family) map[string]float64 {
	got := map[string]float64{}
	for _, f := range fams {
		for _, s := range f.Samples {
			v := s.Value
			if s.Histogram != nil {
				v = float64(s.Histogram.Count)
			}
			got[strings.Join(valuesOf(s), ",")] = v
		}
	}
	return got
}

func TestWithValuesSeedsTheDeclaredCombinations(t *testing.T) {
	cases := []struct {
		name string
		d    interface {
			Metric
			Declared
		}
		want map[string]float64
	}{
		{
			"everyLabelDeclared", NewLabeledCounter("runs_total", "h", UnitCount, []string{"op", "result"},
				WithValues("op", "get", "put"), WithValues("result", "ok", "")),
			map[string]float64{"get,ok": 0, "get,": 0, "put,ok": 0, "put,": 0},
		},
		{
			"declaredLabelLast", NewLabeledCounter("backup_runs_total", "h", UnitCount, []string{"server", "db", "result"},
				WithValues("result", "ok", "failed"), WithSeed([]string{"main", "app"}, []string{"main", "logs"})),
			map[string]float64{"main,app,ok": 0, "main,app,failed": 0, "main,logs,ok": 0, "main,logs,failed": 0},
		},
		{
			"declaredLabelsAroundASeededOne", NewLabeledGauge("pool_up", "h", UnitNone, []string{"tier", "pool", "zone"},
				WithValues("zone", "eu", "us"), WithValues("tier", "hot", "cold"), WithSeed([]string{"a"}, []string{"b"})),
			map[string]float64{
				"hot,a,eu": 0, "hot,a,us": 0, "cold,a,eu": 0, "cold,a,us": 0,
				"hot,b,eu": 0, "hot,b,us": 0, "cold,b,eu": 0, "cold,b,us": 0,
			},
		},
		{
			"partlyDeclaredWithoutSeed", NewLabeledCounter("backup_runs_total", "h", UnitCount, []string{"server", "result"},
				WithValues("result", "ok", "failed")),
			map[string]float64{},
		},
		{
			"gaugeEveryLabelDeclared", NewLabeledGauge("pool_up", "h", UnitNone, []string{"pool"}, WithValues("pool", "a", "b", "c")),
			map[string]float64{"a": 0, "b": 0, "c": 0},
		},
		{
			"histogramEveryLabelDeclared", NewLabeledHistogram("op_seconds", "h", UnitSeconds, []string{"op", "result"},
				WithBuckets([]float64{1}), WithValues("op", "get", "put"), WithValues("result", "ok")),
			map[string]float64{"get,ok": 0, "put,ok": 0},
		},
		{
			"stateSetEveryLabelDeclared", NewStateSet("provider_health", "h", []string{"provider", "health"}, []string{"ok", "down"},
				WithValues("provider", "a", "b")),
			map[string]float64{"a,down": 0, "a,ok": 0, "b,down": 0, "b,ok": 0},
		},
		{
			"stateSetPartlyDeclared", NewStateSet("provider_health", "h", []string{"provider", "zone", "health"}, []string{"ok"},
				WithValues("provider", "a", "b"), WithSeed([]string{"eu"})),
			map[string]float64{"a,eu,ok": 0, "b,eu,ok": 0},
		},
		{
			"zeroLabelGaugeWithoutSeed", NewLabeledGauge("pool_up", "h", UnitNone, nil),
			map[string]float64{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := samplesOf(t, tc.d, tc.d); !maps.Equal(got, tc.want) {
				t.Errorf("seeded samples = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWithValuesSeedsNoDesc(t *testing.T) {
	up := NewGaugeDesc("pool_up", "h", UnitNone, []string{"pool"}, WithValues("pool", "a", "b"))
	c := NewCollector(func(context.Context, *Emitter) error { return nil }, up)
	if got := samplesOf(t, c, up); len(got) != 0 {
		t.Errorf("an all-declared Desc whose collector emits nothing serves %v, want no samples", got)
	}
}

func TestWithValuesSeedsNoInfo(t *testing.T) {
	for name, i := range map[string]*Info{
		"everyLabelDeclared": NewInfo("build_info", "h", []string{"version", "channel"},
			WithValues("version", "1.0", "2.0"), WithValues("channel", "stable", "")),
		"partlyDeclared": NewInfo("build_info", "h", []string{"version", "channel"}, WithValues("channel", "stable", "")),
	} {
		t.Run(name, func(t *testing.T) {
			if got := samplesOf(t, i, i); len(got) != 0 {
				t.Errorf("an info series never Set serves %v, want no samples", got)
			}
		})
	}
}

func TestWithValuesPutsADeclaredEmptyValueOnThePage(t *testing.T) {
	r := NewRegistry("")
	r.MustRegister(NewLabeledCounter("runs_total", "h", UnitCount, []string{"op", "result"},
		WithValues("op", "get"), WithValues("result", "ok", "")))
	page := body(t, r)
	for _, line := range []string{`runs_total{op="get",result=""} 0`, `runs_total{op="get",result="ok"} 0`} {
		if !strings.Contains(page, line+"\n") {
			t.Errorf("page has no seeded line %q:\n%s", line, page)
		}
	}
}

// Serial: it captures slog.Default().
func TestWithValuesSeedsCountTowardTheSeriesWarning(t *testing.T) {
	buf := captureDebugLogs(t)
	vals := make([]string, 32)
	for i := range vals {
		vals[i] = strconv.Itoa(i)
	}
	lc := NewLabeledCounter("runs_total", "h", UnitCount, []string{"op", "result"},
		WithValues("op", vals...), WithValues("result", vals...))
	if got := len(lc.vals); got != 32*32 {
		t.Errorf("seeded series = %d, want %d", got, 32*32)
	}
	if got := strings.Count(buf.String(), "possible label-cardinality explosion"); got != 1 {
		t.Errorf("series warnings after seeding 1,024 series = %d, want 1\nlogs: %s", got, buf.String())
	}
}

const outsideDeclaredPanic = "measure: label value outside the label's declared values"

// declaredResult declares result's values on a [server, result] series, so
// nothing is seeded and every series a case finds was recorded.
func declaredResult(vals ...string) (labels []string, opt Option) {
	return []string{"server", "result"}, WithValues("result", vals...)
}

func TestWithValuesPanicsOnAValueOutsideTheList(t *testing.T) {
	labels, opt := declaredResult("ok", "")
	stateLabels := []string{"server", "result", "health"}
	cases := []struct {
		name  string
		setup func() (record func(), seriesCount func() int)
	}{
		{"counterAdd", func() (func(), func() int) {
			lc := NewLabeledCounter("runs_total", "h", UnitCount, labels, opt)
			return func() { lc.Add(2, "main", "zzz") }, func() int { return len(lc.vals) }
		}},
		{"counterInc", func() (func(), func() int) {
			lc := NewLabeledCounter("runs_total", "h", UnitCount, labels, opt)
			return func() { lc.Inc("main", "zzz") }, func() int { return len(lc.vals) }
		}},
		{"counterDelete", func() (func(), func() int) {
			lc := NewLabeledCounter("runs_total", "h", UnitCount, labels, opt)
			lc.Inc("main", "ok")
			return func() { lc.Delete("main", "zzz") }, func() int { return len(lc.vals) }
		}},
		{"gaugeSet", func() (func(), func() int) {
			lg := NewLabeledGauge("pool_up", "h", UnitNone, labels, opt)
			return func() { lg.Set(1, "main", "zzz") }, func() int { return len(lg.vals) }
		}},
		{"gaugeDelete", func() (func(), func() int) {
			lg := NewLabeledGauge("pool_up", "h", UnitNone, labels, opt)
			lg.Set(1, "main", "ok")
			return func() { lg.Delete("main", "zzz") }, func() int { return len(lg.vals) }
		}},
		{"histogramObserve", func() (func(), func() int) {
			lh := NewLabeledHistogram("op_seconds", "h", UnitSeconds, labels, opt)
			return func() { lh.Observe(1, "main", "zzz") }, func() int { return len(lh.vals) }
		}},
		{"histogramSeed", func() (func(), func() int) {
			lh := NewLabeledHistogram("op_seconds", "h", UnitSeconds, labels, opt)
			return func() { lh.Seed("main", "zzz") }, func() int { return len(lh.vals) }
		}},
		{"histogramDelete", func() (func(), func() int) {
			lh := NewLabeledHistogram("op_seconds", "h", UnitSeconds, labels, opt)
			lh.Observe(1, "main", "ok")
			return func() { lh.Delete("main", "zzz") }, func() int { return len(lh.vals) }
		}},
		{"histogramNewTimer", func() (func(), func() int) {
			lh := NewLabeledHistogram("op_seconds", "h", UnitSeconds, labels, opt)
			return func() { lh.NewTimer("main", "zzz") }, func() int { return len(lh.vals) }
		}},
		{"stateSetSet", func() (func(), func() int) {
			s := NewStateSet("provider_health", "h", stateLabels, []string{"up"}, opt)
			return func() { s.Set("up", "main", "zzz") }, func() int { return len(s.vals) }
		}},
		{"stateSetDelete", func() (func(), func() int) {
			s := NewStateSet("provider_health", "h", stateLabels, []string{"up"}, opt)
			s.Set("up", "main", "ok")
			return func() { s.Delete("main", "zzz") }, func() int { return len(s.vals) }
		}},
		{"infoSet", func() (func(), func() int) {
			i := NewInfo("build_info", "h", labels, opt)
			return func() { i.Set("main", "zzz") }, func() int { return infoSeries(i) }
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			record, seriesCount := tc.setup()
			before := seriesCount()
			mustPanicContaining(t, outsideDeclaredPanic, record)
			if got := seriesCount(); got != before {
				t.Errorf("series after the panic = %d, want %d", got, before)
			}
		})
	}
}

// infoSeries returns how many label sets i serves: 0 or 1.
func infoSeries(i *Info) int {
	if i.current() == nil {
		return 0
	}
	return 1
}

func TestWithValuesComparesTheValueAsWritten(t *testing.T) {
	labels, opt := declaredResult("a\uFFFD", "")
	lc := NewLabeledCounter("runs_total", "h", UnitCount, labels, opt)
	t.Run("invalidValueRepairingToADeclaredOne", func(t *testing.T) {
		mustPanicContaining(t, outsideDeclaredPanic, func() { lc.Add(1, "main", "a\xff") })
		if got := len(lc.vals); got != 0 {
			t.Errorf("series after the panic = %d, want 0", got)
		}
	})
	t.Run("declaredValues", func(t *testing.T) {
		lc.Add(1, "main", "a\uFFFD")
		lc.Add(2, "main", "")
		want := map[string]float64{"main,a\uFFFD": 1, "main,": 2}
		if got := samplesOf(t, lc, lc); !maps.Equal(got, want) {
			t.Errorf("samples = %v, want %v", got, want)
		}
	})
	t.Run("info", func(t *testing.T) {
		i := NewInfo("build_info", "h", labels, opt)
		mustPanicContaining(t, outsideDeclaredPanic, func() { i.Set("main", "a\xff") })
		if got := infoSeries(i); got != 0 {
			t.Errorf("series after the panic = %d, want 0", got)
		}
		i.Set("main", "")
		want := map[string]float64{"main,": 1}
		if got := samplesOf(t, i, i); !maps.Equal(got, want) {
			t.Errorf("samples = %v, want %v", got, want)
		}
	})
}

// Serial: it captures slog.Default().
func TestWithValuesOnAnInertInstrumentRecordsNothing(t *testing.T) {
	labels, opt := declaredResult("ok")
	stateLabels := []string{"server", "result", "health"}
	badSeed := WithSeed([]string{"main", "ok"})
	cases := []struct {
		name  string
		setup func() (record func(), seriesCount func() int)
	}{
		{"counterAdd", func() (func(), func() int) {
			lc := NewLabeledCounter("runs_total", "h", UnitCount, labels, opt, badSeed)
			return func() { lc.Add(1, "main", "zzz") }, func() int { return len(lc.vals) }
		}},
		{"gaugeSet", func() (func(), func() int) {
			lg := NewLabeledGauge("pool_up", "h", UnitNone, labels, opt, badSeed)
			return func() { lg.Set(1, "main", "zzz") }, func() int { return len(lg.vals) }
		}},
		{"histogramObserve", func() (func(), func() int) {
			lh := NewLabeledHistogram("op_seconds", "h", UnitSeconds, labels, opt, badSeed)
			return func() { lh.Observe(1, "main", "zzz") }, func() int { return len(lh.vals) }
		}},
		{"histogramNewTimer", func() (func(), func() int) {
			lh := NewLabeledHistogram("op_seconds", "h", UnitSeconds, labels, opt, badSeed)
			return func() { lh.NewTimer("main", "zzz").ObserveDuration() }, func() int { return len(lh.vals) }
		}},
		{"stateSetSet", func() (func(), func() int) {
			s := NewStateSet("provider_health", "h", stateLabels, []string{"up"}, opt, badSeed)
			return func() { s.Set("up", "main", "zzz") }, func() int { return len(s.vals) }
		}},
		{"infoSet", func() (func(), func() int) {
			i := NewInfo("build_info", "h", labels, opt, WithSeed([]string{"main"}))
			return func() { i.Set("main", "zzz") }, func() int { return infoSeries(i) }
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buf := captureDebugLogs(t)
			record, seriesCount := tc.setup()
			record()
			record()
			if got := seriesCount(); got != 0 {
				t.Errorf("series = %d, want 0", got)
			}
			if got := strings.Count(buf.String(), "metric carries a construction error"); got != 1 {
				t.Errorf("inert-record warnings = %d, want 1\nlogs: %s", got, buf.String())
			}
		})
	}
}

// Serial: it captures slog.Default().
func TestWithValuesLeavesAnUndeclaredLabelAsItWas(t *testing.T) {
	t.Run("otherLabelTakesAnyValue", func(t *testing.T) {
		buf := captureDebugLogs(t)
		labels, opt := declaredResult("ok")
		lc := NewLabeledCounter("runs_total", "h", UnitCount, labels, opt)
		lc.Inc("main", "ok")
		lc.Inc("", "ok")
		lc.Inc("x\xff", "ok")
		want := map[string]float64{"main,ok": 1, ",ok": 1, "x\uFFFD,ok": 1}
		if got := samplesOf(t, lc, lc); !maps.Equal(got, want) {
			t.Errorf("samples = %v, want %v", got, want)
		}
		line := loggedLine(t, buf.String(), "label value contained invalid UTF-8")
		if got := loggedAttr(t, line, "label_index"); got != "0" {
			t.Errorf("label_index = %q, want 0", got)
		}
		if got := strings.Count(buf.String(), "label value contained invalid UTF-8"); got != 1 {
			t.Errorf("sanitize warnings = %d, want 1\nlogs: %s", got, buf.String())
		}
	})
	t.Run("noWithValues", func(t *testing.T) {
		lc := NewLabeledCounter("runs_total", "h", UnitCount, []string{"server", "result"})
		lc.Inc("main", "zzz")
		lc.Inc("main", "")
		want := map[string]float64{"main,zzz": 1, "main,": 1}
		if got := samplesOf(t, lc, lc); !maps.Equal(got, want) {
			t.Errorf("samples = %v, want %v", got, want)
		}
	})
}

const outsideDeclaredDrop = "sample(s) dropped for a label value outside the label's declared values"

// Serial: it captures slog.Default().
func TestWithValuesDropsAnEmittedValueOutsideTheList(t *testing.T) {
	labels, opt := declaredResult("ok", "")
	stateLabels := []string{"server", "result", "health"}
	asOf := time.Unix(1700000000, 0)
	cases := []struct {
		name     string
		descs    func() []*Desc
		emit     func(e *Emitter, run int, d []*Desc)
		wantErrs []string
		want     map[string]map[string]float64
	}{
		{
			"emit",
			func() []*Desc { return []*Desc{NewGaugeDesc("pool_up", "h", UnitNone, labels, opt)} },
			func(e *Emitter, _ int, d []*Desc) {
				e.Emit(d[0], 1, "main", "zzz")
				e.Emit(d[0], 2, "main", "ok")
				e.Emit(d[0], 3, "main", "")
			},
			[]string{"collector family 0: 1 " + outsideDeclaredDrop},
			map[string]map[string]float64{"pool_up": {"main,ok": 2, "main,": 3}},
		},
		{
			"emitHistogram",
			func() []*Desc {
				return []*Desc{NewHistogramDesc("op_seconds", "h", UnitSeconds, labels, []float64{1}, opt)}
			},
			func(e *Emitter, _ int, d []*Desc) {
				e.EmitHistogram(d[0], []uint64{1}, 1, 0.5, "main", "zzz")
				e.EmitHistogram(d[0], []uint64{1}, 2, 3, "main", "ok")
				e.EmitHistogram(d[0], []uint64{0}, 3, 9, "main", "")
			},
			[]string{"collector family 0: 1 " + outsideDeclaredDrop},
			map[string]map[string]float64{"op_seconds": {"main,ok": 2, "main,": 3}},
		},
		{
			"emitState",
			func() []*Desc {
				return []*Desc{NewStateSetDesc("provider_health", "h", stateLabels, []string{"up", "down"}, opt)}
			},
			func(e *Emitter, _ int, d []*Desc) {
				e.EmitState(d[0], "up", "main", "zzz")
				e.EmitState(d[0], "up", "main", "ok")
				e.EmitState(d[0], "down", "main", "")
			},
			[]string{"collector family 0: 1 " + outsideDeclaredDrop},
			map[string]map[string]float64{"provider_health": {
				"main,ok,up": 1, "main,ok,down": 0, "main,,up": 0, "main,,down": 1,
			}},
		},
		{
			"emitLast",
			func() []*Desc { return []*Desc{NewGaugeDesc("pool_up", "h", UnitNone, labels, opt)} },
			func(e *Emitter, run int, d []*Desc) {
				if run == 0 {
					e.Emit(d[0], 2, "main", "ok")
					e.Emit(d[0], 3, "main", "")
					return
				}
				e.EmitLast(d[0], "main", "zzz")
				e.EmitLast(d[0], "main", "ok")
				e.EmitLast(d[0], "main", "")
			},
			[]string{"collector family 0: 1 " + outsideDeclaredDrop},
			map[string]map[string]float64{"pool_up": {"main,ok": 2, "main,": 3}},
		},
		{
			"emitRead",
			func() []*Desc {
				rd := NewReadDescs("scan", "the scan", []string{"scope"}, WithValues("scope", "lib", ""))
				return []*Desc{rd.State, rd.Complete}
			},
			func(e *Emitter, _ int, d []*Desc) {
				rd := ReadDescs{State: d[0], Complete: d[1]}
				e.EmitRead(rd, Whole(asOf), "zzz")
				e.EmitRead(rd, Whole(asOf), "lib")
				e.EmitRead(rd, Read{}, "")
			},
			[]string{"collector family 0: 1 " + outsideDeclaredDrop, "collector family 1: 1 " + outsideDeclaredDrop},
			map[string]map[string]float64{
				"scan_state": {
					"lib,complete": 1, "lib,partial": 0, "lib,blind": 0, "lib,unread": 0, "lib,unsupported": 0, "lib,excluded": 0,
					",complete": 0, ",partial": 0, ",blind": 0, ",unread": 1, ",unsupported": 0, ",excluded": 0,
				},
				"scan_complete_timestamp_seconds": {"lib": 1700000000, "": 0},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureDebugLogs(t)
			descs := tc.descs()
			var run atomic.Int64
			r := NewRegistry("")
			r.MustRegister(NewCollector(func(_ context.Context, e *Emitter) error {
				tc.emit(e, int(run.Add(1)-1), descs)
				return nil
			}, descs...))
			for range 3 {
				w := httptest.NewRecorder()
				r.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
				if w.Code != http.StatusOK {
					t.Fatalf("scrape answered %d, want 200", w.Code)
				}
			}
			fams, err := r.Gather(t.Context())
			if err == nil {
				t.Fatal("Gather error = nil, want the drop reported")
			}
			if got, want := strings.Count(err.Error(), "\n")+1, len(tc.wantErrs); got != want {
				t.Errorf("Gather reports %d problems, want %d: %v", got, want, err)
			}
			for _, want := range tc.wantErrs {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Gather error = %v, want one naming %q", err, want)
				}
			}
			for name, want := range tc.want {
				if got := sampleValues(findFamily(t, fams, name)); !maps.Equal(got, want) {
					t.Errorf("%s samples = %v, want %v", name, got, want)
				}
			}
			if got := droppedWarnings(logs.String()); got != len(tc.wantErrs) {
				t.Errorf("%d drop warnings over four runs, want %d:\n%s", got, len(tc.wantErrs), logs)
			}
		})
	}
}

// Serial: it captures slog.Default().
func TestWithValuesDropsAnEmittedValueThatOnlyRepairsIntoTheList(t *testing.T) {
	logs := captureDebugLogs(t)
	labels, opt := declaredResult("a\uFFFD")
	d := NewGaugeDesc("pool_up", "h", UnitNone, labels, opt)
	r := NewRegistry("")
	r.MustRegister(staticCollector(func(e *Emitter) { e.Emit(d, 1, "main", "a\xff") }, d))
	fams, err := r.Gather(t.Context())
	if want := "collector family 0: 1 " + outsideDeclaredDrop; err == nil || err.Error() != "measure: "+want {
		t.Errorf("Gather error = %v, want %q only", err, "measure: "+want)
	}
	if got := sampleValues(findFamily(t, fams, "pool_up")); len(got) != 0 {
		t.Errorf("samples = %v, want none", got)
	}
	if strings.Contains(logs.String(), "invalid UTF-8") {
		t.Errorf("a dropped value was sanitized:\n%s", logs)
	}
}
