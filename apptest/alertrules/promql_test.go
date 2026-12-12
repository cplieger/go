package alertrules_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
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

// build returns a Build over the app's registry: build info, a labelled
// histogram with no series, two seeded with a series, a counter seeded on a
// fixed list, a counter on two labels seeded with two pairs and a value
// holding a pipe, a counter seeded with an empty and a set value, a gauge
// seeded with a two-line value, a gauge kept for charts and, with glue set, the condition
// collector.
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
	tests := []struct {
		name, expr string
		want       []string
	}{
		{
			"a series the page does not serve", `app_missing_total > 0`,
			[]string{"alertrules: AppX: reads app_missing_total, which the page does not serve"},
		},
		{
			"a series kept for charts", `app_chart_points > 0`,
			[]string{"alertrules: AppX: reads app_chart_points, which the page does not serve"},
		},
		{
			"a histogram's base name", `app_request_seconds > 0`,
			[]string{"alertrules: AppX: reads app_request_seconds, which the page does not serve"},
		},
		{
			"a label the family does not declare", `app_request_seconds_count{path="/"} > 0`,
			[]string{`alertrules: AppX: app_request_seconds_count{path="/"} matches label path, which app_request_seconds_count does not declare`},
		},
		{
			"le off a bucket", `app_request_seconds_sum{le="1"} > 0`,
			[]string{`alertrules: AppX: app_request_seconds_sum{le="1"} matches label le, which app_request_seconds_sum does not declare`},
		},
		{"quantile on the Go summary", `go_gc_duration_seconds{quantile="1.0"} > 1`, nil},
		{
			"a name matched by pattern", `{__name__=~"app_.*"} > 0`,
			[]string{`alertrules: AppX: selector {__name__=~"app_.*"} names no metric by =, so its family cannot be known`},
		},
		{
			"a grouping label no family carries", `sum by (pool) (rate(app_request_seconds_count[5m])) > 0`,
			[]string{"alertrules: AppX: groups by pool, which no family the rule reads carries"},
		},
		{
			"an on label no family carries", `app_build_info and on (pod) up`,
			[]string{"alertrules: AppX: groups by pod, which no family the rule reads carries"},
		},
		{"a label label_replace defines", `max by (zone) (label_replace(app_build_info, "zone", "$1", "version", "(.*)")) > 0`, nil},
		{"a value the family serves", `app_errors_total{kind="fetch"} > 0`, nil},
		{
			"a value the family never serves", `app_errors_total{kind="fecth"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind="fecth"} matches no series the page served`},
		},
		{"an alternation of served values", `app_errors_total{kind=~"fetch|parse"} > 0`, nil},
		{
			"a pattern is anchored", `app_errors_total{kind=~"fet"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind=~"fet"} matches no series the page served`},
		},
		{
			"an alternation is anchored as a whole", `app_errors_total{kind=~"f|etch"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind=~"f|etch"} matches no series the page served`},
		},
		{"an or-group served on its last side", `app_errors_total{kind="nope" or kind="fetch"} > 0`, nil},
		{"an or-group served on its first side", `app_errors_total{kind="fetch" or kind="nope"} > 0`, nil},
		{
			"an or-group with no served side", `app_errors_total{kind="nope" or kind="also"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind="nope" or kind="also"} matches no series the page served`},
		},
		{
			"an undeclared label on a served family is one finding", `app_errors_total{kind="fetch",zone="a"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind="fetch",zone="a"} matches label zone, which app_errors_total does not declare`},
		},
		{"a dot matches a newline", `app_notice{text=~"line one.line two"} > 0`, nil},
		{
			"an alternation with one value the family never serves", `app_errors_total{kind=~"fetch|parsex"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind=~"fetch|parsex"} matches no series the page served with kind="parsex"`},
		},
		{
			"an alternation literal is matched as written", `app_errors_total{kind=~"fetch|Parse"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind=~"fetch|Parse"} matches no series the page served with kind="Parse"`},
		},
		{
			"each alternation literal with the selector's other matchers", `app_errors_total{kind=~"fetch|parse",kind!="parse"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind=~"fetch|parse",kind!="parse"} matches no series the page served with kind="parse"`},
		},
		{
			"the first literal of an alternation is checked too", `app_errors_total{kind=~"parsex|fetch"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind=~"parsex|fetch"} matches no series the page served with kind="parsex"`},
		},
		{
			"an empty alternative is a literal", `app_errors_total{kind=~"fetch|parsex|"} > 0`,
			[]string{
				`alertrules: AppX: app_errors_total{kind=~"fetch|parsex|"} matches no series the page served with kind="parsex"`,
				`alertrules: AppX: app_errors_total{kind=~"fetch|parsex|"} matches no series the page served with kind=""`,
			},
		},
		{"an empty alternative a series serves", `app_marks_total{kind=~"x|"} > 0`, nil},
		{
			"a dead literal in a later alternation", `app_jobs_total{kind=~"scan|sync",result=~"ok|failed|lost"} > 0`,
			[]string{`alertrules: AppX: app_jobs_total{kind=~"scan|sync",result=~"ok|failed|lost"} matches no series the page served with result="lost"`},
		},
		{"two alternations whose served pairs differ", `app_jobs_total{kind=~"scan|sync",result=~"ok|failed"} > 0`, nil},
		{"an equality on a value holding a pipe is not split", `app_jobs_total{kind="a|b"} > 0`, nil},
		{"a pattern alternative that matches", `app_errors_total{kind=~"fetch|pars."} > 0`, nil},
		{
			"a pattern alternative that matches nothing", `app_errors_total{kind=~"fetch|parsx."} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind=~"fetch|parsx."} matches no series the page served with kind=~"parsx."`},
		},
		{
			"a pattern alternative does not spare a literal", `app_errors_total{kind=~"fetc.|parsex"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind=~"fetc.|parsex"} matches no series the page served with kind="parsex"`},
		},
		{
			"an alternation in one group", `app_errors_total{kind=~"(fetch|parsex)"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind=~"(fetch|parsex)"} matches no series the page served with kind="parsex"`},
		},
		{
			"an alternation in one non-capturing group", `app_errors_total{kind=~"(?:fetch|parsex)"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind=~"(?:fetch|parsex)"} matches no series the page served with kind="parsex"`},
		},
		{"an alternation inside a larger pattern is matched whole", `app_errors_total{kind=~"fe(tch|xx)"} > 0`, nil},
		{"two groups are not one group", `app_errors_total{kind=~"(fetch)|(parse)"} > 0`, nil},
		{
			"two groups split at their top-level bar", `app_errors_total{kind=~"(fetch)|(parsex)"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind=~"(fetch)|(parsex)"} matches no series the page served with kind=~"(parsex)"`},
		},
		{"a bar inside a class does not split", `app_errors_total{kind=~"[f|p]etch"} > 0`, nil},
		{"an escaped bar does not split", `app_jobs_total{kind=~"a\\|b"} > 0`, nil},
		{
			"a group with a bar is one alternative", `app_errors_total{kind=~"(?:fetch|parse)|nope"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind=~"(?:fetch|parse)|nope"} matches no series the page served with kind="nope"`},
		},
		{
			"a class with a bar is one alternative", `app_errors_total{kind=~"[f|]etch|nope"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind=~"[f|]etch|nope"} matches no series the page served with kind="nope"`},
		},
		{
			"an escaped bar is one alternative", `app_jobs_total{kind=~"a\\|b|nope"} > 0`,
			[]string{`alertrules: AppX: app_jobs_total{kind=~"a\\|b|nope"} matches no series the page served with kind="nope"`},
		},
		{
			"a named class with a bar is one alternative", `app_errors_total{kind=~"[[:alpha:]|]+|nope"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind=~"[[:alpha:]|]+|nope"} matches no series the page served with kind="nope"`},
		},
		{
			"a bar inside a quote is not a split", `app_errors_total{kind=~"fetch|\\Q|\\\\E"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind=~"fetch|\\Q|\\\\E"} matches no series the page served with kind=~"\\Q|\\\\E"`},
		},
		{"a quoted alternative that is served", `app_jobs_total{kind=~"\\Qa|b\\E|scan"} > 0`, nil},
		{
			"a scoped flag group splits", `app_errors_total{kind=~"(?i:FETCH)|PARSE"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind=~"(?i:FETCH)|PARSE"} matches no series the page served with kind="PARSE"`},
		},
		{
			"a named group splits", `app_errors_total{kind=~"(?P<n>fetch)|parsex"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind=~"(?P<n>fetch)|parsex"} matches no series the page served with kind="parsex"`},
		},
		{
			"a class with a question mark splits", `app_errors_total{kind=~"[(?]|parse"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind=~"[(?]|parse"} matches no series the page served with kind=~"[(?]"`},
		},
		{
			"a class whose first character is a bracket", `app_errors_total{kind=~"[]|]|fetch"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind=~"[]|]|fetch"} matches no series the page served with kind=~"[]|]"`},
		},
		{
			"a negated class whose first character is a bracket", `app_errors_total{kind=~"[^]|]etch|nope"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind=~"[^]|]etch|nope"} matches no series the page served with kind="nope"`},
		},
		{
			"a non-capturing group around a group", `app_errors_total{kind=~"(?:(fetch)|parsex)"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind=~"(?:(fetch)|parsex)"} matches no series the page served with kind="parsex"`},
		},
		{
			"a non-capturing group around a non-capturing group", `app_errors_total{kind=~"(?:(?:fetch)|parsex)"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind=~"(?:(?:fetch)|parsex)"} matches no series the page served with kind="parsex"`},
		},
		{
			"an escaped bracket inside a class", `app_errors_total{kind=~"[\\]f|]etch|nope"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind=~"[\\]f|]etch|nope"} matches no series the page served with kind="nope"`},
		},
		{
			"a quote ends at its terminator", `app_jobs_total{kind=~"\\Qa|b\\E|nope"} > 0`,
			[]string{`alertrules: AppX: app_jobs_total{kind=~"\\Qa|b\\E|nope"} matches no series the page served with kind="nope"`},
		},
		{"a closing parenthesis the value does not open", `app_errors_total{kind=~"fetc)(h|x"} > 0`, nil},
		{
			"a range up to a bracket", `app_errors_total{kind=~"fetch|[!-[:x:][]|x]"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind=~"fetch|[!-[:x:][]|x]"} matches no series the page served with kind=~"[!-[:x:][]|x]"`},
		},
		{
			"a class with a Perl and a Unicode escape", `app_errors_total{kind=~"[\\d\\pN]|fetch|nope"} > 0`,
			[]string{
				`alertrules: AppX: app_errors_total{kind=~"[\\d\\pN]|fetch|nope"} matches no series the page served with kind=~"[\\d\\pN]"`,
				`alertrules: AppX: app_errors_total{kind=~"[\\d\\pN]|fetch|nope"} matches no series the page served with kind="nope"`,
			},
		},
		{
			"a pattern that does not compile", `app_errors_total{kind=~"fetch|[a"} > 0`,
			[]string{"alertrules: AppX: expr does not parse: "},
		},
		{"one group only is unwrapped", `app_errors_total{kind=~"((fetch|parsex))"} > 0`, nil},
		{"a flag applies to every alternative, so it does not split", `app_errors_total{kind=~"(?i)FETCH|PARSE"} > 0`, nil},
		{"a negative alternation is not split", `app_errors_total{kind!~"fetch|nope"} > 0`, nil},
		{"a group that matches nothing is not split", `app_errors_total{kind="fetch" or kind=~"nope|also"} > 0`, nil},
		{"a negative matcher another value passes", `app_errors_total{kind!="fetch"} > 0`, nil},
		{
			"a negative pattern that excludes every value", `app_errors_total{kind!~"fetch|parse"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind!~"fetch|parse"} matches no series the page served`},
		},
		{
			"matchers apply together", `app_errors_total{kind="fetch",kind!="fetch"} > 0`,
			[]string{`alertrules: AppX: app_errors_total{kind="fetch",kind!="fetch"} matches no series the page served`},
		},
		{"job and instance are the scrape's", `app_errors_total{job="app",instance="h:1",kind="parse"} > 0`, nil},
		{"a family with no series is not value checked", `app_request_seconds_count{route="/none"} > 0`, nil},
		{"a served bucket bound", `app_task_seconds_bucket{le="0.5"} > 0 or app_task_seconds_bucket{le="+Inf"} > 0`, nil},
		{
			"a bucket bound the histogram does not have", `app_task_seconds_bucket{le="1"} > 0`,
			[]string{`alertrules: AppX: app_task_seconds_bucket{le="1"} matches no series the page served`},
		},
		{"a large bound as Prometheus 3 stores it", `app_payload_bytes_bucket{le="1e+06"} > 0`, nil},
		{
			"a whole bound as the exposition writes it", `app_task_seconds_bucket{le="2"} > 0`,
			[]string{`alertrules: AppX: app_task_seconds_bucket{le="2"} matches no series the page served`},
		},
		{"a whole bound as Prometheus 3 stores it", `app_task_seconds_bucket{le="2.0"} > 0`, nil},
		{"a negative zero bound as Prometheus 3 stores it", `app_task_seconds_bucket{le="0.0"} > 0`, nil},
		{"a served label on a histogram's count", `app_task_seconds_count{task="scan"} > 0`, nil},
		{
			"a value a histogram's count does not serve", `app_task_seconds_count{task="sync"} > 0`,
			[]string{`alertrules: AppX: app_task_seconds_count{task="sync"} matches no series the page served`},
		},
		{
			"a value a histogram's sum does not serve", `app_task_seconds_sum{task="sync"} > 0`,
			[]string{`alertrules: AppX: app_task_seconds_sum{task="sync"} matches no series the page served`},
		},
		{
			"a quantile the summary does not serve", `go_gc_duration_seconds{quantile="0.99"} > 1`,
			[]string{`alertrules: AppX: go_gc_duration_seconds{quantile="0.99"} matches no series the page served`},
		},
		{
			"a rule that reads no series", `vector(1) > 0`,
			[]string{"alertrules: AppX: reads no series"},
		},
		{
			"an expression that does not parse", `app_build_info >`,
			[]string{"alertrules: AppX: expr does not parse: "},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rules, promtool := withRule("AppX", tt.expr)
			r := checkPromQL(t, rules, promtool, goodApp(rules))
			if r.fatal != "" {
				t.Fatalf("fatal: %s", r.fatal)
			}
			if len(r.errors) != len(tt.want) {
				t.Fatalf("findings:\n got %q\nwant %q", r.errors, tt.want)
			}
			for i := range tt.want {
				if !strings.HasPrefix(r.errors[i], tt.want[i]) {
					t.Errorf("finding %d = %q, want prefix %q", i, r.errors[i], tt.want[i])
				}
			}
		})
	}
}

func TestCheckPromQLConditionRules(t *testing.T) {
	const (
		unfiltered = `alertrules: AppX: app_condition{code="store_full"} reaches unless before a comparison that drops 0 (== 1, > 0 or != 0)`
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
			[]string{`alertrules: AppX: app_condition{code="store_full"} reaches count before a comparison that drops 0 (== 1, > 0 or != 0)`, "alertrules: AppX: app_condition{code=\"store_full\"} " + dropsCode},
		},
		{
			"sum by code", `sum by (code) (app_condition{code="store_full"}) == 1`,
			[]string{`alertrules: AppX: app_condition{code="store_full"} reaches sum before a comparison that drops 0 (== 1, > 0 or != 0)`},
		},
		{
			"the rule's result", `app_condition{code="store_full"}`,
			[]string{`alertrules: AppX: app_condition{code="store_full"} reaches the rule's result before a comparison that drops 0 (== 1, > 0 or != 0)`},
		},
		{
			"a bool comparison", `app_condition{code="store_full"} == bool 1`,
			[]string{`alertrules: AppX: app_condition{code="store_full"} reaches == before a comparison that drops 0 (== 1, > 0 or != 0)`},
		},
		{
			"compared == 0", `app_condition{code="store_full"} == 0`,
			[]string{`alertrules: AppX: app_condition{code="store_full"} reaches == before a comparison that drops 0 (== 1, > 0 or != 0)`},
		},
		{
			"no code matcher", `app_condition == 1`,
			[]string{"alertrules: AppX: app_condition has no code matcher, so it selects codes nobody decided on"},
		},
		{
			"a negative code matcher", `app_condition{code!~"store_full"} == 1`,
			[]string{`alertrules: AppX: app_condition{code!~"store_full"} matches code by != or !~, which selects codes nobody decided on`},
		},
		{
			"a code pattern", `app_condition{code=~"store_.*"} == 1`,
			[]string{`alertrules: AppX: app_condition{code=~"store_.*"} matches code by a pattern, "store_.*", not a literal or an alternation of literals`},
		},
		{
			"an unlisted code", `app_condition{code="disk_gone"} == 1`,
			[]string{`alertrules: AppX: app_condition{code="disk_gone"} names code disk_gone, which is not in PromQL.Codes`},
		},
		{
			"id on a code with no subject", `app_condition{code="store_full", id="x"} == 1`,
			[]string{`alertrules: AppX: app_condition{code="store_full",id="x"} matches id on code store_full, which has no subject`},
		},
		{
			"an aggregation that drops code", `max(app_condition{code="store_full"}) == 1`,
			[]string{`alertrules: AppX: app_condition{code="store_full"} ` + dropsCode},
		},
		{"a one-to-one on that drops code", `app_condition{code="store_full"} == 1 and on (job) app_build_info`, nil},
		{
			"code on the right of and", `app_build_info and on (job, instance) app_condition{code="store_full"} == 1`,
			[]string{`alertrules: AppX: app_condition{code="store_full"} ` + dropsCode},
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
			[]string{"alertrules: code token_missing is selected by no rule and is not a NoRule key"})
	})
	t.Run("NoRule keys that are selected, unlisted or without a reason", func(t *testing.T) {
		app := goodApp(goodRules)
		app.NoRule = map[string]string{"token_missing": " ", "store_full": "x", "disk_gone": "x"}
		report(t, checkPromQL(t, goodRules, goodPromtool, app), []string{
			"alertrules: code store_full is selected by a rule and also a NoRule key",
			"alertrules: NoRule gives code token_missing no reason",
			"alertrules: NoRule key disk_gone is not a code in PromQL.Codes",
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
			`alertrules: app_condition does not serve code="connection_stopped" id="c2", which Codes.Series of the read gives at 0`,
			`alertrules: app_condition does not serve code="token_missing" id="c1", which Codes.Series of the read gives at 0`,
			`alertrules: app_condition does not serve code="token_missing" id="c2", which Codes.Series of the read gives at 0`,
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
		r := checkPromQL(t, goodRules, goodPromtool, app)
		if len(r.errors) != 1 || !strings.Contains(r.errors[0], "fails Codes.Check") || !strings.Contains(r.errors[0], "level") {
			t.Errorf("findings = %q, want one Codes.Check level finding", r.errors)
		}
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
		if len(r.errors) == 0 || !strings.Contains(r.errors[0], "PromQL.Codes: health: codes[3] \"Bad\": name is not snake case") {
			t.Errorf("findings = %q, want the Validate finding first", r.errors)
		}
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
		if len(r.errors) != 1 || !strings.HasPrefix(r.errors[0], "alertrules: Gather: ") {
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
			[]string{"alertrules: AppX: promql_test.yaml has no alert_rule_test with a non-empty exp_alerts for it"})
	})
	t.Run("a case with empty exp_alerts only", func(t *testing.T) {
		rules, _ := withRule("AppX", `app_build_info == 0`)
		promtool := goodPromtool + "      - {eval_time: 5m, alertname: AppX, exp_alerts: []}\n"
		report(t, checkPromQL(t, rules, promtool, goodApp(rules)),
			[]string{"alertrules: AppX: promql_test.yaml has no alert_rule_test with a non-empty exp_alerts for it"})
	})
	t.Run("a code with no firing case", func(t *testing.T) {
		promtool := strings.Replace(goodPromtool, "code: store_full", "code: other", 1)
		report(t, checkPromQL(t, goodRules, promtool, goodApp(goodRules)),
			[]string{"alertrules: AppStoreFull: promql_test.yaml has no exp_alerts entry with code: store_full"})
	})
	t.Run("an alternation needs a case per code", func(t *testing.T) {
		rules, promtool := withRule("AppX", `max by (code, id) (app_condition{code=~"connection_stopped|token_missing"}) == 1`)
		promtool += "      - {eval_time: 5m, alertname: AppX, exp_alerts: [{exp_labels: {code: connection_stopped}}]}\n"
		app := goodApp(rules)
		app.NoRule = nil
		report(t, checkPromQL(t, rules, promtool, app),
			[]string{"alertrules: AppX: promql_test.yaml has no exp_alerts entry with code: token_missing"})
	})
	t.Run("no promtool file", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{"promql.yaml": ruleYAML(goodRules)})
		r := run(t, func(tb testing.TB) { alertrules.CheckPromQL(tb, dir, goodApp(goodRules)) })
		if len(r.errors) != 1 || !strings.HasSuffix(r.errors[0], "promql_test.yaml: missing; every alert needs a firing promtool case") {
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
	r := checkPromQL(t, goodRules, goodPromtool, app)
	var got []string
	for _, e := range r.errors {
		_, after, _ := strings.Cut(e, "promql.yaml: ")
		got = append(got, after)
	}
	want := []string{
		"alert AppDown is not in Released",
		`alert AppSlow is in the file but Released maps it to "AppFDs"`,
		"Released lists AppGone as shipped but the file has no such alert",
		"Released maps AppLost to AppNowhere, which is not an alert in the file",
		"Released gives AppNoReason no removal reason",
	}
	if r.fatal != "" || !slices.Equal(got, want) {
		t.Errorf("findings = %q (fatal %q), want %q", got, r.fatal, want)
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
		{"no rule file", map[string]string{}, good, "no such file"},
		{"not the ruler's shape", map[string]string{"promql.yaml": "groups:\n  - name: app\n    rulez: []\n"}, good, "field rulez not found"},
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
		}, "returned an error during Gather: store closed"},
		{"no build info", nil, func() alertrules.PromQL {
			a := good()
			a.Build = func(_ testing.TB, read alertrules.ConditionRead) *measure.Registry {
				r := newRegistry()
				r.MustRegister(kitGlue(codes, read))
				return r
			}
			return a
		}, "declares no <prefix>_build_info"},
		{"a promtool file that is not YAML", map[string]string{"promql.yaml": ruleYAML(goodRules), "promql_test.yaml": "tests: [\n"}, good, "promql_test.yaml"},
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
