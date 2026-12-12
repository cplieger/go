package measure

import (
	"context"
	"maps"
	"slices"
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
