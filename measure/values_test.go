package measure

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Declared values: WithValues fixes a label's list, so construction refuses
// a list that cannot be one and Declaration reports it.

func TestWithValuesRefusalsCarryTheirOperands(t *testing.T) {
	_ = captureDebugLogs(t)
	nop := func(context.Context, *Emitter) error { return nil }
	cases := []struct {
		name    string
		m       Metric
		problem string
		value   string
	}{
		{
			"notALabel", NewLabeledCounter("runs_total", "h", UnitCount, []string{"op"}, WithValues("result", "ok")),
			"metric declares values for a label that is not one of its labels", "result",
		},
		{
			"stateLabel", NewStateSet("runs_total", "h", []string{"op", "result"}, []string{"ok"}, WithValues("result", "ok")),
			"metric declares values for its state label, whose values are its states", "result",
		},
		{
			"twice", NewLabeledCounter("runs_total", "h", UnitCount, []string{"result"}, WithValues("result", "ok"), WithValues("result", "ok")),
			"metric declares one label's values twice", "result",
		},
		{
			"empty", NewLabeledCounter("runs_total", "h", UnitCount, []string{"result"}, WithValues("result")),
			"metric declares a label with an empty list of values", "result",
		},
		{
			"unbounded", NewLabeledCounter("runs_total", "h", UnitCount, []string{"result"},
				WithValues("result", "ok"), WithUnbounded("result"), WithExport(ExportChartdata)),
			"metric declares a label both unbounded and with a list of values", "result",
		},
		{
			"repeatedValue", NewLabeledCounter("runs_total", "h", UnitCount, []string{"result"}, WithValues("result", "zzz", "ok", "zzz")),
			"metric declares a label value twice", "zzz",
		},
		{
			"invalidUTF8Value", NewLabeledCounter("runs_total", "h", UnitCount, []string{"result"}, WithValues("result", "zzz\xff")),
			"metric declares a label value that is not valid UTF-8", "zzz\xff",
		},
		{
			"seedOnAllDeclared", NewLabeledCounter("runs_total", "h", UnitCount, []string{"result"}, WithValues("result", "ok"), WithSeed()),
			"WithSeed on a metric whose labels all declare their values", "",
		},
		{
			"info", NewInfo("runs_total", "h", []string{"result"}, WithValues("result", "ok")),
			"WithValues on an info series", "",
		},
		{
			"desc", NewCollector(nop, NewGaugeDesc("runs_total", "h", UnitCount, []string{"op"}, WithValues("result", "ok"))),
			"metric declares values for a label that is not one of its labels", "result",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mustRegisterDeclarationError(t, NewRegistry(""), tc.m, tc.problem, "runs_total", tc.value)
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
	got := map[string]float64{}
	for _, f := range fams {
		for _, s := range f.Samples {
			vals := make([]string, len(s.Labels))
			for i, l := range s.Labels {
				vals[i] = l.Value
			}
			v := s.Value
			if s.Histogram != nil {
				v = float64(s.Histogram.Count)
			}
			got[strings.Join(vals, ",")] = v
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
