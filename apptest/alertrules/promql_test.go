package alertrules_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/apptest/alertrules"
	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/measure/v3"
)

var since = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// codes has a code with a subject, a plain code and a code no rule reads.
var codes = health.Codes{
	{Name: "connection_stopped", Subject: "connection", Level: health.LevelProblem, Meaning: "A connection stopped."},
	{Name: "store_full", Level: health.LevelProblem, Meaning: "The store is full."},
	{Name: "token_missing", Subject: "connection", Level: health.LevelWarning, Meaning: "A connection has no token."},
}

// read is a readable state: one of two connections stopped, the store full.
func read(context.Context) ([]health.Condition, map[string][]string, error) {
	return []health.Condition{
		{Code: "connection_stopped", ID: "c1", Level: health.LevelProblem, Since: since},
		{Code: "store_full", Level: health.LevelProblem, Since: since},
	}, map[string][]string{"connection": {"c1", "c2"}}, nil
}

func conditionDesc() *measure.Desc {
	return measure.NewGaugeDesc("condition", "1 while the condition is active.", measure.UnitNone, []string{"code", "id"})
}

// kitGlue is the collector the conditions kit writes: every code seeded,
// read at each scrape, the read's error returned.
func kitGlue(codes health.Codes, read alertrules.ConditionRead) *measure.Collector {
	d := conditionDesc()
	return measure.NewCollector(func(ctx context.Context, e *measure.Emitter) error {
		active, configured, err := read(ctx)
		if err != nil {
			return err
		}
		for _, s := range codes.Series(active, configured) {
			v := 0.0
			if s.Active {
				v = 1
			}
			e.Emit(d, v, s.Code, s.ID)
		}
		return nil
	}, d)
}

// activeOnlyGlue serves the active conditions and seeds nothing.
func activeOnlyGlue(_ health.Codes, read alertrules.ConditionRead) *measure.Collector {
	d := conditionDesc()
	return measure.NewCollector(func(ctx context.Context, e *measure.Emitter) error {
		active, _, err := read(ctx)
		if err != nil {
			return err
		}
		for _, c := range active {
			e.Emit(d, 1, c.Code, c.ID)
		}
		return nil
	}, d)
}

// buildTimeGlue serves what it read when it was built.
func buildTimeGlue(codes health.Codes, read alertrules.ConditionRead) *measure.Collector {
	d := conditionDesc()
	active, configured, _ := read(context.Background())
	series := codes.Series(active, configured)
	return measure.NewCollector(func(_ context.Context, e *measure.Emitter) error {
		for _, s := range series {
			v := 0.0
			if s.Active {
				v = 1
			}
			e.Emit(d, v, s.Code, s.ID)
		}
		return nil
	}, d)
}

// newRegistry is the app's registry, its logger discarding the drops some
// cases plant.
func newRegistry() *measure.Registry {
	return measure.NewRegistry("app", measure.WithLogger(slog.New(slog.DiscardHandler)))
}

type glue func(health.Codes, alertrules.ConditionRead) *measure.Collector

// poolCollector serves the hot pool of the two its label declares.
func poolCollector() *measure.Collector {
	d := measure.NewGaugeDesc("pool_ready", "1 while the pool is ready.", measure.UnitNone, []string{"pool"},
		measure.WithValues("pool", "hot", "cold"))
	return measure.NewCollector(func(_ context.Context, e *measure.Emitter) error {
		e.Emit(d, 1, "hot")
		return nil
	}, d)
}

// build returns a Build over the app's registry: build info, histograms
// with and without series, counters and gauges seeded on fixed lists, pipe,
// empty and two-line values, a chart-only gauge, a status counter seeded
// with 500, families whose labels declare values (seeded on another label,
// served empty, a histogram, one on job and a collector serving one of two
// values) and, with glue set, the condition collector.
func build(g glue) func(testing.TB, alertrules.ConditionRead) *measure.Registry {
	return func(t testing.TB, read alertrules.ConditionRead) *measure.Registry {
		r := newRegistry()
		info := measure.NewInfo("build_info", "Build information.", []string{"version"})
		info.Set("v1")
		r.MustRegister(
			info,
			measure.NewLabeledHistogram("request_seconds", "Request duration.", measure.UnitSeconds, []string{"route"}),
			measure.NewLabeledHistogram("task_seconds", "Task duration.", measure.UnitSeconds, []string{"task"},
				measure.WithBuckets([]float64{math.Copysign(0, -1), 0.5, 2}), measure.WithSeed([]string{"scan"})),
			measure.NewLabeledHistogram("payload_bytes", "Payload size.", measure.UnitBytes, []string{"route"},
				measure.WithBuckets([]float64{1e6}), measure.WithSeed([]string{"/"})),
			measure.NewLabeledCounter("errors_total", "Errors by kind.", measure.UnitCount, []string{"kind"},
				measure.WithSeed([]string{"fetch"}, []string{"parse"})),
			measure.NewLabeledCounter("jobs_total", "Jobs by kind and result.", measure.UnitCount, []string{"kind", "result"},
				measure.WithSeed([]string{"scan", "ok"}, []string{"sync", "failed"}, []string{"a|b", "ok"})),
			measure.NewLabeledCounter("marks_total", "Marks by kind.", measure.UnitCount, []string{"kind"},
				measure.WithSeed([]string{""}, []string{"x"})),
			measure.NewLabeledGauge("notice", "A notice.", measure.UnitNone, []string{"text"},
				measure.WithSeed([]string{"line one\nline two"})),
			measure.NewGauge("chart_points", "Points for charts.", measure.UnitCount, measure.WithExport(measure.ExportChartdata)),
			measure.NewLabeledCounter("responses_total", "Responses by status code.", measure.UnitCount, []string{"code"},
				measure.WithSeed([]string{"500"})),
			measure.NewLabeledCounter("backups_total", "Backups by database and result.", measure.UnitCount, []string{"db", "result"},
				measure.WithSeed([]string{"main"}), measure.WithValues("result", "ok", "failed", "fatal", "n.a")),
			measure.NewLabeledCounter("syncs_total", "Syncs by source and result.", measure.UnitCount, []string{"source", "result"},
				measure.WithValues("result", "ok", "failed")),
			measure.NewLabeledHistogram("step_seconds", "Step duration.", measure.UnitSeconds, []string{"step"},
				measure.WithValues("step", "fetch", "store")),
			measure.NewLabeledCounter("tasks_total", "Tasks by job.", measure.UnitCount, []string{"job"},
				measure.WithValues("job", "sync")),
			measure.NewLabeledGauge("door_open", "1 while the door is open.", measure.UnitNone, []string{"id"}),
			measure.NewLabeledCounter("runs_total", "Runs of other programs.", measure.UnitCount, []string{"exported_job"}),
			poolCollector(),
		)
		if g != nil {
			r.MustRegister(g(codes, read))
		}
		return r
	}
}

// goodRules is a file every check passes, each with its firing case.
var goodRules = []alertRule{
	{"AppDown", `up{job="app"} == 0 or absent(up{job="app"})`},
	{"AppSlow", `histogram_quantile(0.9, sum by (le, route) (rate(app_request_seconds_bucket[5m]))) > 1`},
	{"AppFDs", `process_open_fds / process_max_fds > 0.9 and on (job, instance) app_build_info`},
	{"AppGoroutines", `go_goroutines * on (job, instance) group_left (version) app_build_info{version!=""} > 1000`},
	{"AppConnectionStopped", `max by (code, id) (app_condition{code=~"connection_stopped"}) == 1`},
	{"AppStoreFull", `app_condition{code="store_full"} == 1 unless on (job, instance) app_condition{code="connection_stopped", id="c9"} == 1`},
}

const goodPromtool = `rule_files: [promql.yaml]
tests:
  - interval: 1m
    input_series: []
    alert_rule_test:
      - {eval_time: 5m, alertname: AppDown, exp_alerts: [{exp_labels: {severity: warning}}]}
      - {eval_time: 5m, alertname: AppSlow, exp_alerts: [{exp_labels: {severity: warning}}]}
      - {eval_time: 5m, alertname: AppFDs, exp_alerts: [{exp_labels: {severity: warning}}]}
      - {eval_time: 5m, alertname: AppGoroutines, exp_alerts: [{exp_labels: {severity: warning}}]}
      - eval_time: 5m
        alertname: AppConnectionStopped
        exp_alerts:
          - exp_labels: {severity: warning, code: connection_stopped, id: c1}
      - {eval_time: 5m, alertname: AppStoreFull, exp_alerts: [{exp_labels: {severity: warning, code: store_full}}]}
`

func released(rules []alertRule) map[string]string {
	out := map[string]string{}
	for _, r := range rules {
		out[r.name] = ""
	}
	return out
}

func goodApp(rules []alertRule) alertrules.PromQL {
	return alertrules.PromQL{
		Build:    build(kitGlue),
		Codes:    codes,
		Read:     read,
		Released: released(rules),
		NoRule:   map[string]string{"token_missing": "the setup state before a token is entered"},
	}
}

func checkPromQL(t *testing.T, rules []alertRule, promtool string, app alertrules.PromQL) *recorder {
	t.Helper()
	dir := writeFiles(t, map[string]string{"promql.yaml": ruleYAML(rules), "promql_test.yaml": promtool})
	return run(t, func(tb testing.TB) { alertrules.CheckPromQL(tb, dir, app) })
}

func TestCheckPromQLPasses(t *testing.T) {
	alertrules.CheckPromQL(t, writeFiles(t, map[string]string{
		"promql.yaml":      ruleYAML(goodRules),
		"promql_test.yaml": goodPromtool,
	}), goodApp(goodRules))
}

// withRule is goodRules with one more rule, and its firing case.
func withRule(name, expr string) ([]alertRule, string) {
	rules := append(append([]alertRule(nil), goodRules...), alertRule{name, expr})
	return rules, goodPromtool + fmt.Sprintf("      - {eval_time: 5m, alertname: %s, exp_alerts: [{exp_labels: {severity: warning}}]}\n", name)
}

func TestCheckPromQLRuleFindings(t *testing.T) {
	const resultValues = `its result values are "ok", "failed", "fatal", "n.a"`
	tests := []struct {
		name, expr string
		want       []string
	}{
		{
			"a series the page does not serve", `app_missing_total > 0`,
			[]string{"alertrules: rule 7 (line 34) of promql.yaml: selector 1 reads a family the page does not serve"},
		},
		{
			"a series kept for charts", `app_chart_points > 0`,
			[]string{"alertrules: rule 7 (line 34) of promql.yaml: selector 1 reads a family the page does not serve"},
		},
		{
			"a histogram's base name", `app_request_seconds > 0`,
			[]string{"alertrules: rule 7 (line 34) of promql.yaml: selector 1 reads a family the page does not serve"},
		},
		{
			"a label the family does not declare", `app_request_seconds_count{path="/"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 matches a label app_request_seconds_count does not declare`},
		},
		{
			"le off a bucket", `app_request_seconds_sum{le="1"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 matches a label app_request_seconds_sum does not declare`},
		},
		{"quantile on the Go summary", `go_gc_duration_seconds{quantile="1.0"} > 1`, nil},
		{
			"a name matched by pattern", `{__name__=~"app_.*"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 names no metric by =, so its family cannot be known`},
		},
		{
			"a grouping label no family carries", `sum by (pool) (rate(app_request_seconds_count[5m])) > 0`,
			[]string{"alertrules: rule 7 (line 34) of promql.yaml: its by or without names a label that what it groups does not have"},
		},
		{
			"an on label no family carries", `app_build_info and on (pod) up`,
			[]string{"alertrules: rule 7 (line 34) of promql.yaml: a match of two sides names a label that a side does not have"},
		},
		{"a label label_replace defines", `max by (zone) (label_replace(app_build_info, "zone", "$1", "version", "(.*)")) > 0`, nil},
		{"a value the family serves", `app_errors_total{kind="fetch"} > 0`, nil},
		{
			"a value the family never serves", `app_errors_total{kind="fecth"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no series the page served`},
		},
		{"an alternation of served values", `app_errors_total{kind=~"fetch|parse"} > 0`, nil},
		{
			"a pattern is anchored", `app_errors_total{kind=~"fet"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no series the page served`},
		},
		{
			"an alternation is anchored as a whole", `app_errors_total{kind=~"f|etch"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no series the page served`},
		},
		{"an or-group served on its last side", `app_errors_total{kind="nope" or kind="fetch"} > 0`, nil},
		{"an or-group served on its first side", `app_errors_total{kind="fetch" or kind="nope"} > 0`, nil},
		{
			"an or-group with no served side", `app_errors_total{kind="nope" or kind="also"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no series the page served`},
		},
		{
			"an undeclared label on a served family is one finding", `app_errors_total{kind="fetch",zone="a"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 2 matches a label app_errors_total does not declare`},
		},
		{"a dot matches a newline", `app_notice{text=~"line one.line two"} > 0`, nil},
		{"an alternation is matched whole, not split", `app_errors_total{kind=~"fetch|parsex"} > 0`, nil},
		{"a list with one value served", `app_responses_total{code=~"500|429"} > 0`, nil},
		{
			"a list with no value served", `app_responses_total{code=~"429|404"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no series the page served`},
		},
		{"a pattern on a label with no declared values", `app_errors_total{kind=~"fet.h"} > 0`, nil},
		{"two alternations whose served pairs differ", `app_jobs_total{kind=~"scan|sync",result=~"ok|failed"} > 0`, nil},
		{"an equality on a value holding a pipe", `app_jobs_total{kind="a|b"} > 0`, nil},
		{"an escaped bar", `app_jobs_total{kind=~"a\\|b"} > 0`, nil},
		{"an alternation inside a larger pattern", `app_errors_total{kind=~"fe(tch|xx)"} > 0`, nil},
		{"a closing parenthesis the value does not open", `app_errors_total{kind=~"fetc)(h|x"} > 0`, nil},
		{
			"a pattern that does not compile", `app_errors_total{kind=~"fetch|[a"} > 0`,
			[]string{"alertrules: rule 7 (line 34) of promql.yaml: its expr does not parse as PromQL"},
		},
		{"= a declared value", `app_backups_total{result="fatal"} > 0`, nil},
		{
			"= an undeclared value", `app_backups_total{result="lost"} > 0`,
			[]string{
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 names a result value app_backups_total does not declare; ` + resultValues,
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no value app_backups_total declares`,
			},
		},
		{
			"= an undeclared value inside a declared one", `app_backups_total{result="fail"} > 0`,
			[]string{
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 names a result value app_backups_total does not declare; ` + resultValues,
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no value app_backups_total declares`,
			},
		},
		{"!= a declared value", `app_backups_total{result!="ok"} > 0`, nil},
		{
			"!= an undeclared value", `app_backups_total{result!="lost"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 names a result value app_backups_total does not declare; ` + resultValues},
		},
		{"=~ a list of declared values", `app_backups_total{result=~"ok|n\\.a"} > 0`, nil},
		{"=~ a list the parser factors", `app_backups_total{result=~"failed|fatal"} > 0`, nil},
		{
			"=~ a list with an undeclared value", `app_backups_total{result=~"ok|lost"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 names a result value app_backups_total does not declare; ` + resultValues},
		},
		{
			"=~ a list with an empty value", `app_backups_total{result=~"ok|"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 names a result value app_backups_total does not declare; ` + resultValues},
		},
		{
			"=~ a list naming one value twice", `app_backups_total{result=~"|ok|"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 names a result value app_backups_total does not declare; ` + resultValues},
		},
		{"!~ a list of declared values", `app_backups_total{result!~"failed|fatal"} > 0`, nil},
		{
			"!~ a list with an undeclared value", `app_backups_total{result!~"ok|lost"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 names a result value app_backups_total does not declare; ` + resultValues},
		},
		{
			"=~ a pattern", `app_backups_total{result=~"fa.*"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 matches result by a pattern that is not a plain list of literals; write the declared values it matches: result=~"failed|fatal"`},
		},
		{
			"!~ a group", `app_backups_total{result!~"(ok|failed)"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 matches result by a pattern that is not a plain list of literals; write the declared values it matches: result!~"ok|failed"`},
		},
		{
			"a refused pattern's list escapes each value", `app_backups_total{result=~"n.a"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 matches result by a pattern that is not a plain list of literals; write the declared values it matches: result=~"n\\.a"`},
		},
		{
			"a pattern that matches no declared value", `app_backups_total{result=~"x.*"} > 0`,
			[]string{
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 matches result by a pattern that is not a plain list of literals, and it matches none of the values app_backups_total declares for it: "ok", "failed", "fatal", "n.a"`,
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no value app_backups_total declares`,
			},
		},
		{
			"a case-folded literal", `app_backups_total{result=~"(?i)OK"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 matches result by a pattern that is not a plain list of literals; write the declared values it matches: result=~"ok"`},
		},
		{
			"a counted repeat", `app_backups_total{result=~"o{1}k"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 matches result by a pattern that is not a plain list of literals; write the declared values it matches: result=~"ok"`},
		},
		{
			"an anchor inside the pattern", `app_backups_total{result=~"^ok"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 matches result by a pattern that is not a plain list of literals; write the declared values it matches: result=~"ok"`},
		},
		{
			"a class whose strings outgrow the pattern", `app_backups_total{result=~"[a-z]"} > 0`,
			[]string{
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 matches result by a pattern that is not a plain list of literals, and it matches none of the values app_backups_total declares for it: "ok", "failed", "fatal", "n.a"`,
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no value app_backups_total declares`,
			},
		},
		{
			"a list the parser merges into a class", `app_backups_total{result=~"ok|ox"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 names a result value app_backups_total does not declare; ` + resultValues},
		},
		{
			"a concatenation of classes", `app_backups_total{result=~"[ab][ab][ab][ab][ab]"} > 0`,
			[]string{
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 matches result by a pattern that is not a plain list of literals, and it matches none of the values app_backups_total declares for it: "ok", "failed", "fatal", "n.a"`,
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no value app_backups_total declares`,
			},
		},
		{
			"an alternation of concatenations led by a class", `app_backups_total{result=~"[a-k]x|[b-l]y"} > 0`,
			[]string{
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 matches result by a pattern that is not a plain list of literals, and it matches none of the values app_backups_total declares for it: "ok", "failed", "fatal", "n.a"`,
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no value app_backups_total declares`,
			},
		},
		{
			"a pattern Prometheus does not parse", `app_backups_total{result=~"ok)|(lost"} > 0`,
			[]string{
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 matches result by a pattern that is not a plain list of literals, and it matches none of the values app_backups_total declares for it: "ok", "failed", "fatal", "n.a"`,
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no value app_backups_total declares`,
			},
		},
		{
			"a pattern Prometheus does not parse and its wrap reads as a list", `app_backups_total{result=~"ok)(?s:x"} > 0`,
			[]string{
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 matches result by a pattern that is not a plain list of literals, and it matches none of the values app_backups_total declares for it: "ok", "failed", "fatal", "n.a"`,
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no value app_backups_total declares`,
			},
		},
		{
			"a concatenation of classes", `app_backups_total{result=~"[of][ka]"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 matches result by a pattern that is not a plain list of literals; write the declared values it matches: result=~"ok"`},
		},
		{
			"a class before a literal", `app_backups_total{result=~"[a-c]x"} > 0`,
			[]string{
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 matches result by a pattern that is not a plain list of literals, and it matches none of the values app_backups_total declares for it: "ok", "failed", "fatal", "n.a"`,
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no value app_backups_total declares`,
			},
		},
		{
			"an alternation before a literal", `app_backups_total{result=~"(?:ok|fa)iled"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 matches result by a pattern that is not a plain list of literals; write the declared values it matches: result=~"failed"`},
		},
		{
			"=~ an empty class", `app_backups_total{result=~"\\P{Any}"} > 0`,
			[]string{
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 matches result by a pattern that is not a plain list of literals, and it matches none of the values app_backups_total declares for it: "ok", "failed", "fatal", "n.a"`,
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no value app_backups_total declares`,
			},
		},
		{
			"!~ an empty class", `app_backups_total{result!~"\\P{Any}"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 matches result by a pattern that is not a plain list of literals, and it matches none of the values app_backups_total declares for it: "ok", "failed", "fatal", "n.a"`},
		},
		{
			"a list beside an empty class", `app_backups_total{result=~"ok|\\P{Any}"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 matches result by a pattern that is not a plain list of literals; write the declared values it matches: result=~"ok"`},
		},
		{
			"!~ every declared value", `app_backups_total{result!~"ok|failed|fatal|n\\.a"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no value app_backups_total declares`},
		},
		{
			"two declared values at once", `app_backups_total{result="ok",result="failed"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no value app_backups_total declares`},
		},
		{
			"a declared value and its negation", `app_backups_total{result="ok",result!="ok"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no value app_backups_total declares`},
		},
		{
			"two declared values at once on a family served empty", `app_syncs_total{result="ok",result="failed"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no value app_syncs_total declares`},
		},
		{"an or-group that admits a declared value", `app_backups_total{result="ok",result="failed" or result="fatal"} > 0`, nil},
		{
			"only an or-group that admits a declared value is matched against the served series",
			`app_backups_total{db="main",result="ok",result="failed" or db="other",result="ok"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no series the page served`},
		},
		{"job is the scrape's on a family that declares job values", `app_tasks_total{job="app"} > 0`, nil},
		{
			"every or-group is checked against the declaration", `app_backups_total{result="ok" or result="lost"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 2 names a result value app_backups_total does not declare; ` + resultValues},
		},
		{"a declared and a served label together", `app_backups_total{db="main",result="ok"} > 0`, nil},
		{
			"a declared value beside a label value never served", `app_backups_total{db="other",result="ok"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no series the page served`},
		},
		{
			"an undeclared value beside a served label value", `app_backups_total{db="main",result="lost"} > 0`,
			[]string{
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 2 names a result value app_backups_total does not declare; ` + resultValues,
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no value app_backups_total declares`,
			},
		},
		{"a declared value the Gather did not serve", `app_pool_ready{pool="cold"} == 0`, nil},
		{
			"an undeclared value on a family served empty", `app_syncs_total{result="lost"} > 0`,
			[]string{
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 names a result value app_syncs_total does not declare; its result values are "ok", "failed"`,
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no value app_syncs_total declares`,
			},
		},
		{"a declared value on a family served empty", `app_syncs_total{source="plex",result="ok"} > 0`, nil},
		{
			"an undeclared value on a histogram's buckets", `app_step_seconds_bucket{step="push",le="+Inf"} > 0`,
			[]string{
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 names a step value app_step_seconds_bucket does not declare; its step values are "fetch", "store"`,
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no value app_step_seconds_bucket declares`,
			},
		},
		{"a declared value on a histogram's count", `app_step_seconds_count{step="store"} > 0`, nil},
		{
			"an undeclared value on a histogram's count", `app_step_seconds_count{step="push"} > 0`,
			[]string{
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 names a step value app_step_seconds_count does not declare; its step values are "fetch", "store"`,
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no value app_step_seconds_count declares`,
			},
		},
		{
			"an undeclared value on a histogram's sum", `app_step_seconds_sum{step="push"} > 0`,
			[]string{
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 names a step value app_step_seconds_sum does not declare; its step values are "fetch", "store"`,
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no value app_step_seconds_sum declares`,
			},
		},
		{"a negative alternation is not split", `app_errors_total{kind!~"fetch|nope"} > 0`, nil},
		{"a group that matches nothing is not split", `app_errors_total{kind="fetch" or kind=~"nope|also"} > 0`, nil},
		{"a negative matcher another value passes", `app_errors_total{kind!="fetch"} > 0`, nil},
		{
			"a negative pattern that excludes every value", `app_errors_total{kind!~"fetch|parse"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no series the page served`},
		},
		{
			"matchers apply together", `app_errors_total{kind="fetch",kind!="fetch"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no series the page served`},
		},
		{"job and instance are the scrape's", `app_errors_total{job="app",instance="h:1",kind="parse"} > 0`, nil},
		{"a family with no series is not value checked", `app_request_seconds_count{route="/none"} > 0`, nil},
		{"a served bucket bound", `app_task_seconds_bucket{le="0.5"} > 0 or app_task_seconds_bucket{le="+Inf"} > 0`, nil},
		{
			"a bucket bound the histogram does not have", `app_task_seconds_bucket{le="1"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no series the page served`},
		},
		{"a large bound as Prometheus 3 stores it", `app_payload_bytes_bucket{le="1e+06"} > 0`, nil},
		{
			"a whole bound as the exposition writes it", `app_task_seconds_bucket{le="2"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no series the page served`},
		},
		{"a whole bound as Prometheus 3 stores it", `app_task_seconds_bucket{le="2.0"} > 0`, nil},
		{"a negative zero bound as Prometheus 3 stores it", `app_task_seconds_bucket{le="0.0"} > 0`, nil},
		{"a served label on a histogram's count", `app_task_seconds_count{task="scan"} > 0`, nil},
		{
			"a value a histogram's count does not serve", `app_task_seconds_count{task="sync"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no series the page served`},
		},
		{
			"a value a histogram's sum does not serve", `app_task_seconds_sum{task="sync"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no series the page served`},
		},
		{
			"a quantile the summary does not serve", `go_gc_duration_seconds{quantile="0.99"} > 1`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no series the page served`},
		},
		{
			"matchers are numbered in the order written, the name aside", `{result="lost",__name__="app_backups_total",db="main"} > 0`,
			[]string{
				`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 names a result value app_backups_total does not declare; ` + resultValues,
				"alertrules: rule 7 (line 34) of promql.yaml: selector 1 matches no value app_backups_total declares",
			},
		},
		{
			"matchers are numbered across or-groups", `app_backups_total{db="main" or result="ok",zone="a"} > 0`,
			[]string{"alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 3 matches a label app_backups_total does not declare"},
		},
		{
			"=~ a list with two undeclared values is one finding", `app_backups_total{result=~"ok|lost|gone"} > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 names 2 result values app_backups_total does not declare; ` + resultValues},
		},
		{
			"two grouping labels no family carries are one finding", `sum by (pool, zone) (rate(app_request_seconds_count[5m])) > 0`,
			[]string{"alertrules: rule 7 (line 34) of promql.yaml: its by or without names 2 labels that what it groups does not have"},
		},
		{
			"a label in a grouping and in a match counts for each", `sum by (pool) (app_build_info) and on (pool) up`,
			[]string{
				"alertrules: rule 7 (line 34) of promql.yaml: its by or without names a label that what it groups does not have",
				"alertrules: rule 7 (line 34) of promql.yaml: a match of two sides names a label that a side does not have",
			},
		},
		{
			"the second selector is named by its number", `app_build_info > 0 and on (job, instance) app_missing_total > 0`,
			[]string{"alertrules: rule 7 (line 34) of promql.yaml: selector 2 reads a family the page does not serve"},
		},
		{
			"a rule that reads no series", `vector(1) > 0`,
			[]string{"alertrules: rule 7 (line 34) of promql.yaml: its expr reads no series"},
		},
		{
			"an expression that does not parse", `app_build_info >`,
			[]string{"alertrules: rule 7 (line 34) of promql.yaml: its expr does not parse as PromQL"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rules, promtool := withRule("AppX", tt.expr)
			r := checkPromQL(t, rules, promtool, goodApp(rules))
			if r.fatal != "" {
				t.Fatalf("fatal: %s", r.fatal)
			}
			if !slices.Equal(r.errors, tt.want) {
				t.Errorf("findings:\n got %q\nwant %q", r.errors, tt.want)
			}
		})
	}
}

func TestCheckPromQLConditionRules(t *testing.T) {
	const (
		unfiltered = `alertrules: rule 7 (line 34) of promql.yaml: selector 2 reaches unless before a comparison that drops 0 (== 1, > 0 or != 0)`
		dropsCode  = `selects codes but the alert drops the code label, so it cannot say which code fired`
	)
	tests := []struct {
		name, expr string
		want       []string
	}{
		{
			"an unfiltered operand on the right of unless",
			`app_condition{code="connection_stopped"} == 1 unless on (job, instance) app_condition{code="store_full"}`,
			[]string{unfiltered},
		},
		{
			"the same operand compared == 1",
			`app_condition{code="connection_stopped"} == 1 unless on (job, instance) app_condition{code="store_full"} == 1`, nil,
		},
		{
			"max by code and id",
			`max by (code, id) (app_condition{code="connection_stopped"}) == 1`, nil,
		},
		{
			"min over time, compared != 0",
			`min_over_time(app_condition{code="store_full"}[10m]) != 0`, nil,
		},
		{
			"count", `count(app_condition{code="store_full"}) > 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 reaches count before a comparison that drops 0 (== 1, > 0 or != 0)`, "alertrules: rule 7 (line 34) of promql.yaml: selector 1 " + dropsCode},
		},
		{
			"sum by code", `sum by (code) (app_condition{code="store_full"}) == 1`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 reaches sum before a comparison that drops 0 (== 1, > 0 or != 0)`},
		},
		{
			"the rule's result", `app_condition{code="store_full"}`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 reaches the rule's result before a comparison that drops 0 (== 1, > 0 or != 0)`},
		},
		{
			"a bool comparison", `app_condition{code="store_full"} == bool 1`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 reaches == before a comparison that drops 0 (== 1, > 0 or != 0)`},
		},
		{
			"compared == 0", `app_condition{code="store_full"} == 0`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 reaches == before a comparison that drops 0 (== 1, > 0 or != 0)`},
		},
		{
			"no code matcher", `app_condition == 1`,
			[]string{"alertrules: rule 7 (line 34) of promql.yaml: selector 1 has no code matcher, so it selects codes nobody decided on"},
		},
		{
			"a negative code matcher", `app_condition{code!~"store_full"} == 1`,
			[]string{"alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 matches code by != or !~, which selects codes nobody decided on"},
		},
		{
			"a code pattern", `app_condition{code=~"store_.*"} == 1`,
			[]string{"alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 matches code by a pattern, not a literal or an alternation of literals"},
		},
		{
			"an unlisted code", `app_condition{code="disk_gone"} == 1`,
			[]string{"alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 names a code that is not in PromQL.Codes"},
		},
		{
			"id on a code with no subject", `app_condition{code="store_full", id="x"} == 1`,
			[]string{"alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 2 matches id on PromQL.Codes[1], which has no subject"},
		},
		{
			"id in two or-groups beside a code with no subject", `app_condition{code="store_full",id="a" or code="store_full",id="b"} == 1`,
			[]string{
				"alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 2 matches id on PromQL.Codes[1], which has no subject",
				"alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 4 matches id on PromQL.Codes[1], which has no subject",
			},
		},
		{
			"two id matchers in one group beside a code with no subject", `app_condition{code="store_full",id="a",id!="b"} == 1`,
			[]string{"alertrules: rule 7 (line 34) of promql.yaml: selector 1 matchers 2, 3 match id on PromQL.Codes[1], which has no subject"},
		},
		{
			"two or-groups with no code matcher", `app_condition{id="a" or id="b"} == 1`,
			[]string{
				"alertrules: rule 7 (line 34) of promql.yaml: selector 1 or-group 1 has no code matcher, so it selects codes nobody decided on",
				"alertrules: rule 7 (line 34) of promql.yaml: selector 1 or-group 2 has no code matcher, so it selects codes nobody decided on",
			},
		},
		{
			"an aggregation that drops code", `max(app_condition{code="store_full"}) == 1`,
			[]string{"alertrules: rule 7 (line 34) of promql.yaml: selector 1 " + dropsCode},
		},
		{"a one-to-one on that drops code", `app_condition{code="store_full"} == 1 and on (job) app_build_info`, nil},
		{
			"two unlisted codes are one finding", `app_condition{code=~"disk_gone|disk_lost"} == 1`,
			[]string{"alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 names 2 codes that are not in PromQL.Codes"},
		},
		{
			// token_missing is a NoRule key and has no promtool case here, so
			// the last two findings show the pattern left it selected.
			"a pattern beside a listed code keeps the code selected", `max by (code, id) (app_condition{code=~"token_missing|store_.*|conn.*"}) == 1`,
			[]string{
				"alertrules: rule 7 (line 34) of promql.yaml: selector 1 matcher 1 matches code by a pattern, not a literal or an alternation of literals",
				"alertrules: PromQL.Codes[2] is selected by a rule and also a NoRule key",
				"alertrules: rule 7 (line 34) of promql.yaml: promql_test.yaml has no exp_alerts entry whose code label is PromQL.Codes[2]",
			},
		},
		{
			"an upper-case function is named in lower case", `MAX by (code) (COUNT_OVER_TIME(app_condition{code="store_full"}[5m])) > 0`,
			[]string{"alertrules: rule 7 (line 34) of promql.yaml: selector 1 reaches count_over_time before a comparison that drops 0 (== 1, > 0 or != 0)"},
		},
		{
			"an upper-case aggregation is named in lower case", `SUM by (code) (app_condition{code="store_full"}) == 1`,
			[]string{`alertrules: rule 7 (line 34) of promql.yaml: selector 1 reaches sum before a comparison that drops 0 (== 1, > 0 or != 0)`},
		},
		{
			"an upper-case operator is named in lower case",
			`app_condition{code="connection_stopped"} == 1 UNLESS on (job, instance) app_condition{code="store_full"}`,
			[]string{unfiltered},
		},
		{
			"code on the right of and", `app_build_info and on (job, instance) app_condition{code="store_full"} == 1`,
			[]string{"alertrules: rule 7 (line 34) of promql.yaml: selector 2 " + dropsCode},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rules, promtool := withRule("AppX", tt.expr)
			promtool += "      - {eval_time: 5m, alertname: AppX, exp_alerts: [{exp_labels: {code: store_full}}, {exp_labels: {code: connection_stopped}}]}\n"
			report(t, checkPromQL(t, rules, promtool, goodApp(rules)), tt.want)
		})
	}
}

func TestCheckPromQLDecided(t *testing.T) {
	t.Run("a code no rule reads and no NoRule key", func(t *testing.T) {
		app := goodApp(goodRules)
		app.NoRule = nil
		report(t, checkPromQL(t, goodRules, goodPromtool, app),
			[]string{"alertrules: PromQL.Codes[2] is selected by no rule and is not a NoRule key"})
	})
	t.Run("NoRule keys that are selected, unlisted or without a reason", func(t *testing.T) {
		app := goodApp(goodRules)
		app.NoRule = map[string]string{"token_missing": " ", "store_full": "x", "disk_gone": "x"}
		report(t, checkPromQL(t, goodRules, goodPromtool, app), []string{
			"alertrules: PromQL.Codes[1] is selected by a rule and also a NoRule key",
			"alertrules: NoRule gives PromQL.Codes[2] no reason",
			"alertrules: NoRule key 1 (in name order) is not a code in PromQL.Codes",
		})
	})
	t.Run("a code is named by its first index, a repeat counted", func(t *testing.T) {
		app := goodApp(goodRules)
		app.Codes = health.Codes{codes[0], codes[1], codes[1], codes[2]}
		app.NoRule = map[string]string{"store_full": "x", "token_missing": "", "zz_gone": "x"}
		report(t, checkPromQL(t, goodRules, goodPromtool, app), []string{
			"alertrules: PromQL.Codes[1] is selected by a rule and also a NoRule key",
			"alertrules: NoRule gives PromQL.Codes[3] no reason",
			"alertrules: NoRule key 3 (in name order) is not a code in PromQL.Codes",
		})
	})
	t.Run("a code read only on the right of unless is decided", func(t *testing.T) {
		rules, promtool := withRule("AppX", `app_condition{code="store_full"} == 1 unless on (job) app_condition{code="token_missing"} == 1`)
		promtool += "      - {eval_time: 5m, alertname: AppX, exp_alerts: [{exp_labels: {code: store_full}}]}\n"
		app := goodApp(rules)
		app.NoRule = nil
		report(t, checkPromQL(t, rules, promtool, app), nil)
	})
}

func TestCheckPromQLScrape(t *testing.T) {
	t.Run("a glue that seeds nothing", func(t *testing.T) {
		app := goodApp(goodRules)
		app.Build = build(activeOnlyGlue)
		report(t, checkPromQL(t, goodRules, goodPromtool, app), []string{
			"alertrules: app_condition does not serve series 2 of Codes.Series of the read (PromQL.Codes[0]), which it gives at 0",
			"alertrules: app_condition does not serve series 4 of Codes.Series of the read (PromQL.Codes[2]), which it gives at 0",
			"alertrules: app_condition does not serve series 5 of Codes.Series of the read (PromQL.Codes[2]), which it gives at 0",
		})
	})
	t.Run("a glue that serves its build-time read", func(t *testing.T) {
		app := goodApp(goodRules)
		app.Build = build(buildTimeGlue)
		r := checkPromQL(t, goodRules, goodPromtool, app)
		if !strings.Contains(r.fatal, "not called during Gather") {
			t.Errorf("fatal = %q, want the read not called during Gather", r.fatal)
		}
	})
	t.Run("a condition that fails Codes.Check", func(t *testing.T) {
		app := goodApp(goodRules)
		app.Read = func(context.Context) ([]health.Condition, map[string][]string, error) {
			return []health.Condition{{Code: "store_full", Level: health.LevelWarning, Since: since}}, nil, nil
		}
		report(t, checkPromQL(t, goodRules, goodPromtool, app), []string{"alertrules: condition 1 of the read fails Codes.Check"})
	})
	t.Run("a code list that fails Validate", func(t *testing.T) {
		app := goodApp(goodRules)
		app.Codes = append(append(health.Codes(nil), codes...), health.Code{Name: "Bad", Level: health.LevelProblem, Meaning: "x"})
		app.NoRule["Bad"] = "x"
		app.Build = func(t testing.TB, read alertrules.ConditionRead) *measure.Registry {
			r := build(nil)(t, read)
			r.MustRegister(kitGlue(app.Codes, read))
			return r
		}
		r := checkPromQL(t, goodRules, goodPromtool, app)
		if len(r.errors) == 0 || r.errors[0] != "alertrules: PromQL.Codes fails Codes.Validate" {
			t.Errorf("findings = %q, want the Validate finding first", r.errors)
		}
	})
	t.Run("a glue that serves a sample the read does not give, and every series at 0.5", func(t *testing.T) {
		app := goodApp(goodRules)
		app.Build = build(func(codes health.Codes, read alertrules.ConditionRead) *measure.Collector {
			d := conditionDesc()
			return measure.NewCollector(func(ctx context.Context, e *measure.Emitter) error {
				active, configured, err := read(ctx)
				for _, s := range codes.Series(active, configured) {
					e.Emit(d, 0.5, s.Code, s.ID)
				}
				e.Emit(d, 1, "ghost", "")
				return err
			}, d)
		})
		// The findings give the value Codes.Series gives, never the one served.
		report(t, checkPromQL(t, goodRules, goodPromtool, app), []string{
			"alertrules: app_condition serves series 1 of Codes.Series of the read (PromQL.Codes[0]) at a value other than 1, which Codes.Series gives",
			"alertrules: app_condition serves series 2 of Codes.Series of the read (PromQL.Codes[0]) at a value other than 0, which Codes.Series gives",
			"alertrules: app_condition serves series 3 of Codes.Series of the read (PromQL.Codes[1]) at a value other than 1, which Codes.Series gives",
			"alertrules: app_condition serves series 4 of Codes.Series of the read (PromQL.Codes[2]) at a value other than 0, which Codes.Series gives",
			"alertrules: app_condition serves series 5 of Codes.Series of the read (PromQL.Codes[2]) at a value other than 0, which Codes.Series gives",
			// Gather orders the family's samples by label values, so ghost is
			// third, after connection_stopped's two.
			"alertrules: app_condition serves sample 3, which Codes.Series of the read does not give",
		})
	})
	t.Run("a family that drops samples", func(t *testing.T) {
		app := goodApp(goodRules)
		inner := app.Build
		app.Build = func(t testing.TB, read alertrules.ConditionRead) *measure.Registry {
			r := inner(t, read)
			d := measure.NewGaugeDesc("pair", "h", measure.UnitNone, []string{"a"})
			r.MustRegister(measure.NewCollector(func(_ context.Context, e *measure.Emitter) error {
				e.Emit(d, 1)
				return nil
			}, d))
			return r
		}
		r := checkPromQL(t, goodRules, goodPromtool, app)
		if len(r.errors) != 1 || r.errors[0] != "alertrules: the registry's Gather dropped samples" {
			t.Errorf("findings = %q, want one Gather finding", r.errors)
		}
	})
}

func TestCheckPromQLConditionFamily(t *testing.T) {
	t.Run("no family with Codes set", func(t *testing.T) {
		app := goodApp(goodRules)
		app.Build = func(t testing.TB, read alertrules.ConditionRead) *measure.Registry {
			r := build(nil)(t, read)
			_, _, _ = read(t.Context())
			return r
		}
		r := checkPromQL(t, goodRules, goodPromtool, app)
		if !strings.Contains(r.fatal, "not called during Gather") {
			t.Errorf("fatal = %q, want the read not called during Gather", r.fatal)
		}
	})
	t.Run("a family in another shape", func(t *testing.T) {
		app := goodApp(goodRules)
		app.Build = func(t testing.TB, read alertrules.ConditionRead) *measure.Registry {
			r := build(nil)(t, read)
			d := measure.NewGaugeDesc("condition", "h", measure.UnitNone, []string{"condition"})
			r.MustRegister(measure.NewCollector(func(ctx context.Context, e *measure.Emitter) error {
				_, _, err := read(ctx)
				return err
			}, d))
			return r
		}
		r := checkPromQL(t, goodRules, goodPromtool, app)
		if len(r.errors) == 0 || r.errors[0] != "alertrules: app_condition is a gauge on [condition], not a gauge on [code id]" {
			t.Errorf("findings = %q, want the shape finding first", r.errors)
		}
	})
	t.Run("a family with Codes nil", func(t *testing.T) {
		rules := goodRules[:4]
		app := alertrules.PromQL{
			Build: func(t testing.TB, _ alertrules.ConditionRead) *measure.Registry {
				return build(kitGlue)(t, read)
			},
			Released: released(rules),
		}
		report(t, checkPromQL(t, rules, goodPromtool, app),
			[]string{"alertrules: app_condition exists while PromQL.Codes is nil; a condition family is served from a health.Codes list"})
	})
	t.Run("an app with no conditions", func(t *testing.T) {
		rules := goodRules[:4]
		var got alertrules.ConditionRead = read
		app := alertrules.PromQL{
			Build: func(t testing.TB, r alertrules.ConditionRead) *measure.Registry {
				got = r
				return build(nil)(t, r)
			},
			Released: released(rules),
		}
		report(t, checkPromQL(t, rules, goodPromtool, app), nil)
		if got != nil {
			t.Error("Build received a read, want nil for an app with no conditions")
		}
	})
}

func TestCheckPromQLPromtool(t *testing.T) {
	t.Run("an alert with no case", func(t *testing.T) {
		rules, _ := withRule("AppX", `app_build_info == 0`)
		report(t, checkPromQL(t, rules, goodPromtool, goodApp(rules)),
			[]string{"alertrules: rule 7 (line 34) of promql.yaml: promql_test.yaml has no alert_rule_test with a non-empty exp_alerts for its alert"})
	})
	t.Run("a case with empty exp_alerts only", func(t *testing.T) {
		rules, _ := withRule("AppX", `app_build_info == 0`)
		promtool := goodPromtool + "      - {eval_time: 5m, alertname: AppX, exp_alerts: []}\n"
		report(t, checkPromQL(t, rules, promtool, goodApp(rules)),
			[]string{"alertrules: rule 7 (line 34) of promql.yaml: promql_test.yaml has no alert_rule_test with a non-empty exp_alerts for its alert"})
	})
	t.Run("a code with no firing case", func(t *testing.T) {
		promtool := strings.Replace(goodPromtool, "code: store_full", "code: other", 1)
		report(t, checkPromQL(t, goodRules, promtool, goodApp(goodRules)),
			[]string{"alertrules: rule 6 (line 29) of promql.yaml: promql_test.yaml has no exp_alerts entry whose code label is PromQL.Codes[1]"})
	})
	t.Run("an alternation needs a case per code", func(t *testing.T) {
		rules, promtool := withRule("AppX", `max by (code, id) (app_condition{code=~"connection_stopped|token_missing"}) == 1`)
		promtool += "      - {eval_time: 5m, alertname: AppX, exp_alerts: [{exp_labels: {code: connection_stopped}}]}\n"
		app := goodApp(rules)
		app.NoRule = nil
		report(t, checkPromQL(t, rules, promtool, app),
			[]string{"alertrules: rule 7 (line 34) of promql.yaml: promql_test.yaml has no exp_alerts entry whose code label is PromQL.Codes[2]"})
	})
	t.Run("two rules of one name are held to their own codes", func(t *testing.T) {
		rules := append(append([]alertRule(nil), goodRules...),
			alertRule{"AppDup", `app_condition{code="store_full"} == 1`},
			alertRule{"AppDup", `max by (code, id) (app_condition{code="connection_stopped"}) == 1`})
		promtool := goodPromtool + "      - {eval_time: 5m, alertname: AppDup, exp_alerts: [{exp_labels: {code: store_full}}]}\n"
		report(t, checkPromQL(t, rules, promtool, goodApp(rules)),
			[]string{"alertrules: rule 8 (line 39) of promql.yaml: promql_test.yaml has no exp_alerts entry whose code label is PromQL.Codes[0]"})
	})
	t.Run("no promtool file", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{"promql.yaml": ruleYAML(goodRules)})
		r := run(t, func(tb testing.TB) { alertrules.CheckPromQL(tb, dir, goodApp(goodRules)) })
		if len(r.errors) != 1 || r.errors[0] != "alertrules: promql_test.yaml is missing; every alert needs a firing promtool case" {
			t.Errorf("findings = %q, want the missing promtool file", r.errors)
		}
	})
}

func TestCheckPromQLReleased(t *testing.T) {
	app := goodApp(goodRules)
	app.Released = released(goodRules)
	delete(app.Released, "AppDown")
	app.Released["AppSlow"] = "AppFDs"
	app.Released["AppGone"] = ""
	app.Released["AppOld"] = "AppStoreFull"
	app.Released["AppRetired"] = "removed: the queue it watched is gone"
	app.Released["AppNoReason"] = "removed: "
	app.Released["AppLost"] = "AppNowhere"
	// The keys in name order: AppConnectionStopped, AppFDs, AppGone,
	// AppGoroutines, AppLost, AppNoReason, AppOld, AppRetired, AppSlow and
	// AppStoreFull.
	report(t, checkPromQL(t, goodRules, goodPromtool, app), []string{
		"alertrules: rule 1 (line 4) of promql.yaml: its alert is not in Released",
		`alertrules: rule 2 (line 9) of promql.yaml: its alert is in the file, so Released must map it to "", not to a successor or a removal`,
		`alertrules: promql.yaml: Released key 3 (in name order) maps to "", as shipped, but no alert in the file has its name`,
		"alertrules: promql.yaml: Released key 5 (in name order) names a successor that is not an alert in the file",
		"alertrules: promql.yaml: Released key 6 (in name order) gives no removal reason",
	})
}

// TestCheckPromQLNamesRulesByLine pins the line that names a rule: the
// line its mapping starts on, the alias's line for a rule an alias brings
// in, itself or with its group, line 1 for each rule of a file written in
// flow style, and no line under a merge key.
func TestCheckPromQLNamesRulesByLine(t *testing.T) {
	const up = `up{job="app"} == 0`
	app := alertrules.PromQL{Build: build(nil), Released: map[string]string{}}
	for _, tt := range []struct {
		name, file string
		want       []string
	}{
		{
			"a rules sequence an alias reuses",
			"groups:\n  - name: a\n    rules: &r\n      - {alert: AppDown, expr: '" + up + "'}\n  - name: b\n    rules: *r\n",
			[]string{"rule 1 (line 4)", "rule 2 (line 6)"},
		},
		{
			"a group an alias reuses",
			"groups:\n  - &g {name: a, rules: [{alert: A, expr: '" + up + "'}]}\n  - *g\n",
			[]string{"rule 1 (line 2)", "rule 2 (line 3)"},
		},
		{
			"a merge key in a group",
			"groups:\n  - name: a\n    <<: {interval: 1m}\n    rules:\n      - {alert: A, expr: '" + up + "'}\n",
			[]string{"rule 1"},
		},
		{
			"a merge key standing as a rule entry, which the decode skips",
			"groups:\n  - name: a\n    rules:\n      - !!merge <<\n      - {alert: A, expr: '" + up + "'}\n",
			[]string{"rule 1 (line 5)"},
		},
		{
			"a key tagged as a merge key",
			"groups:\n  - name: a\n    !!merge rules:\n      rules:\n        - {alert: A, expr: '" + up + "'}\n",
			[]string{"rule 1"},
		},
		{"flow style", "groups: [{name: a, rules: [{alert: A, expr: '" + up + "'}, {alert: B, expr: '" + up + "'}]}]\n", []string{"rule 1 (line 1)", "rule 2 (line 1)"}},
		{"a dash alone on its line", "groups:\n  - name: a\n    rules:\n      -\n        alert: A\n        expr: '" + up + "'\n", []string{"rule 1 (line 5)"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{"promql.yaml": tt.file})
			want := []string{"alertrules: promql_test.yaml is missing; every alert needs a firing promtool case"}
			for _, at := range tt.want {
				want = append(want, "alertrules: "+at+" of promql.yaml: its alert is not in Released")
			}
			report(t, run(t, func(tb testing.TB) { alertrules.CheckPromQL(tb, dir, app) }), want)
		})
	}
}

func TestCheckPromQLFatal(t *testing.T) {
	good := func() alertrules.PromQL { return goodApp(goodRules) }
	tests := []struct {
		name  string
		files map[string]string
		app   func() alertrules.PromQL
		want  string
	}{
		{"no rule file", map[string]string{}, good, "alertrules: promql.yaml cannot be read: file does not exist"},
		{"not the ruler's shape", map[string]string{"promql.yaml": "groups:\n  - name: app\n    rulez: []\n"}, good, "alertrules: promql.yaml does not fit the ruler's file shape at line 3, column 5"},
		{"no alerting rule", map[string]string{"promql.yaml": "groups:\n  - name: app\n    rules: []\n"}, good, "no alerting rule"},
		{"a nil Build", nil, func() alertrules.PromQL { a := good(); a.Build = nil; return a }, "PromQL.Build is nil"},
		{"a nil registry", nil, func() alertrules.PromQL {
			a := good()
			a.Build = func(testing.TB, alertrules.ConditionRead) *measure.Registry { return nil }
			return a
		}, "nil registry"},
		{"Codes without Read", nil, func() alertrules.PromQL { a := good(); a.Read = nil; return a }, "PromQL.Codes is set and PromQL.Read is nil"},
		{"Read without Codes", nil, func() alertrules.PromQL { a := good(); a.Codes = nil; return a }, "PromQL.Read is set and PromQL.Codes is nil"},
		{"a read that fails", nil, func() alertrules.PromQL {
			a := good()
			a.Read = func(context.Context) ([]health.Condition, map[string][]string, error) {
				return nil, nil, errors.New("store closed")
			}
			return a
		}, "alertrules: call 1 of the condition read during Gather returned an error"},
		{"a read that fails on its second call", nil, func() alertrules.PromQL {
			a := good()
			calls := 0
			a.Read = func(ctx context.Context) ([]health.Condition, map[string][]string, error) {
				if calls++; calls > 1 {
					return nil, nil, errors.New("store closed")
				}
				return read(ctx)
			}
			a.Build = func(t testing.TB, read alertrules.ConditionRead) *measure.Registry {
				r := build(kitGlue)(t, read)
				d := measure.NewGaugeDesc("second", "h", measure.UnitNone, nil)
				r.MustRegister(measure.NewCollector(func(ctx context.Context, e *measure.Emitter) error {
					_, _, err := read(ctx)
					e.Emit(d, 1)
					return err
				}, d))
				return r
			}
			return a
		}, "alertrules: call 2 of the condition read during Gather returned an error"},
		{"a read that fails on its first call and finishes last", nil, func() alertrules.PromQL {
			// Call 1 waits until call 2 has returned through the recorder,
			// so call 1 is the last to finish and its error is the answer.
			a := good()
			var calls atomic.Int32
			entered, second := make(chan struct{}), make(chan struct{})
			a.Read = func(ctx context.Context) ([]health.Condition, map[string][]string, error) {
				if calls.Add(1) == 1 {
					close(entered)
					<-second
					return nil, nil, errors.New("store closed")
				}
				return read(ctx)
			}
			a.Build = func(t testing.TB, read alertrules.ConditionRead) *measure.Registry {
				r := build(nil)(t, read)
				d := conditionDesc()
				r.MustRegister(measure.NewCollector(func(ctx context.Context, _ *measure.Emitter) error {
					errs := make(chan error, 1)
					go func() {
						_, _, err := read(ctx)
						errs <- err
					}()
					<-entered
					_, _, _ = read(ctx)
					close(second)
					return <-errs
				}, d))
				return r
			}
			return a
		}, "alertrules: call 1 of the condition read during Gather returned an error"},
		{"a read that starts during Gather and has not finished at its end", nil, func() alertrules.PromQL {
			a := good()
			entered, release := make(chan struct{}), make(chan struct{})
			a.Read = func(ctx context.Context) ([]health.Condition, map[string][]string, error) {
				close(entered)
				<-release
				return read(ctx)
			}
			a.Build = func(t testing.TB, read alertrules.ConditionRead) *measure.Registry {
				r := build(nil)(t, read)
				d := conditionDesc()
				t.Cleanup(func() { close(release) })
				r.MustRegister(measure.NewCollector(func(ctx context.Context, _ *measure.Emitter) error {
					go func() { _, _, _ = read(ctx) }()
					<-entered
					return nil
				}, d))
				return r
			}
			return a
		}, "alertrules: no call of the condition read finished during Gather, so the family is not read at scrape time"},
		{"no build info", nil, func() alertrules.PromQL {
			a := good()
			a.Build = func(_ testing.TB, read alertrules.ConditionRead) *measure.Registry {
				r := newRegistry()
				r.MustRegister(kitGlue(codes, read))
				return r
			}
			return a
		}, "declares no <prefix>_build_info"},
		{"a promtool file that is not YAML", map[string]string{"promql.yaml": ruleYAML(goodRules), "promql_test.yaml": "tests: [\n"}, good, "alertrules: promql_test.yaml is not YAML at line 2, column 1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := tt.files
			if files == nil {
				files = map[string]string{"promql.yaml": ruleYAML(goodRules), "promql_test.yaml": goodPromtool}
			}
			dir := writeFiles(t, files)
			app := tt.app()
			r := run(t, func(tb testing.TB) { alertrules.CheckPromQL(tb, dir, app) })
			if !strings.Contains(r.fatal, tt.want) {
				t.Errorf("fatal = %q, want it to contain %q", r.fatal, tt.want)
			}
		})
	}
}
