package alertrules_test

import (
	"fmt"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/apptest/alertrules"
	"github.com/cplieger/go/measure/v3"
)

const errorsLoggedCase = `rule_files: [promql.yaml]
tests:
  - interval: 1m
    input_series: []
    alert_rule_test:
      - {eval_time: 5m, alertname: AppErrorLogged, exp_alerts: [{exp_labels: {severity: warning}}]}
`

func TestCheckPromQLErrorsLogged(t *testing.T) {
	const (
		quiet = `increase(app_errors_logged_total{event!="feed.read.failed", event!="other"}[15m]) > 0
			or (app_errors_logged_total{event!="feed.read.failed", event!="other"} unless app_errors_logged_total{event!="feed.read.failed", event!="other"} offset 15m) > 0
				and on (job, instance) (app_errors_logged_total{event="other"} offset 15m)
			or app_errors_logged_total{event!="feed.read.failed", event!="other"} > 0 and on (job, instance) (process_start_time_seconds > time() - 900)`
		up   = `up == 0`
		bare = `increase(app_errors_logged_total[15m]) > 0`
	)
	for name, c := range map[string]struct {
		expr    string
		counts  bool
		quiet   map[string]string
		finding string
	}{
		"the expression as it is written": {expr: alertrules.ErrorsLogged("app"), counts: true},
		"written over two lines":          {expr: quiet, counts: true, quiet: map[string]string{"other": "a line of a library", "feed.read.failed": "the app tries again"}},
		"an app that does not count":      {expr: up},
		"no rule":                         {expr: up, counts: true, finding: "no rule reads app_errors_logged_total; its expression is what ErrorsLogged returns"},
		"without the first of a name":     {expr: bare, counts: true, finding: "rule 1 (line 4) of promql.yaml: the expression on app_errors_logged_total is not what ErrorsLogged returns for the names in PromQL.QuietErrors"},
		"a name the test does not know":   {expr: quiet, counts: true, quiet: map[string]string{"other": "a line of a library"}, finding: "rule 1 (line 4) of promql.yaml: the expression on app_errors_logged_total is not what ErrorsLogged returns for the names in PromQL.QuietErrors"},
		"a quiet name without a reason":   {expr: alertrules.ErrorsLogged("app", "other"), counts: true, quiet: map[string]string{"other": " "}, finding: "PromQL.QuietErrors key 1 has no reason"},
		"quiet names without the counter": {expr: up, quiet: map[string]string{"other": "x"}, finding: "PromQL.QuietErrors is set and the page does not serve app_errors_logged_total"},
	} {
		t.Run(name, func(t *testing.T) {
			rules := []alertRule{{"AppErrorLogged", c.expr}}
			got := checkPromQL(t, rules, errorsLoggedCase, alertrules.PromQL{
				Build: func(t testing.TB, read alertrules.ConditionRead) *measure.Registry {
					if c.counts {
						return countsErrors(t, read)
					}
					r := newRegistry()
					info := measure.NewInfo("build_info", "Build information.", []string{"version"})
					info.Set("v1")
					r.MustRegister(info)
					return r
				},
				Released: released(rules), QuietErrors: c.quiet,
			})
			var want []string
			if c.finding != "" {
				want = []string{"alertrules: " + c.finding}
			}
			report(t, got, want)
		})
	}
}

func TestCheckPromQLErrorsLogged_aRuleThatWaitsTooLong(t *testing.T) {
	rules := []alertRule{{"AppErrorLogged", alertrules.ErrorsLogged("app")}}
	for wait, finding := range map[string]string{
		"0m": "", "5m": "",
		"6m": "alertrules: rule 1 (line 4) of promql.yaml: its for is over 5m, and one line keeps the expression true for 15 minutes alone",
	} {
		dir := writeFiles(t, map[string]string{
			"promql.yaml":      strings.ReplaceAll(ruleYAML(rules), "for: 5m", "for: "+wait),
			"promql_test.yaml": errorsLoggedCase,
		})
		got := run(t, func(tb testing.TB) {
			alertrules.CheckPromQL(tb, dir, alertrules.PromQL{Build: countsErrors, Released: released(rules)})
		})
		var want []string
		if finding != "" {
			want = []string{finding}
		}
		report(t, got, want)
	}
}

// countsErrors builds the registry of an app that counts its ERROR lines.
func countsErrors(testing.TB, alertrules.ConditionRead) *measure.Registry {
	r := newRegistry()
	info := measure.NewInfo("build_info", "Build information.", []string{"version"})
	info.Set("v1")
	r.MustRegister(info, measure.NewLabeledCounter("errors_logged_total", "Lines at ERROR.", measure.UnitCount, []string{"event"},
		measure.WithSeed([]string{"other"})))
	return r
}

// What Prometheus makes of the expression. The series of a failed scrape are stale, as
// Prometheus marks them, and _ is a scrape that did not have the series.
func TestErrorsLoggedInPrometheus(t *testing.T) {
	promtool, err := exec.LookPath("promtool")
	if err != nil {
		t.Skip("promtool is not on PATH")
	}
	const store, backup = "store.export.failed", "backup.night.failed"
	type at struct {
		time   string
		events []string
	}
	for name, c := range map[string]struct {
		series map[string]string // an event, or "start" for the process, and its values by the minute
		want   []at
	}{
		"the first line of a name, a second one and a quiet one": {
			map[string]string{"start": "0x90", "other": "0x90", store: "_x39 1x50", backup: "_x29 1x29 2x31", "feed.read.failed": "_x39 1+1x50"},
			[]at{{"28m", nil}, {"30m", []string{backup}}, {"40m", []string{store, backup}}, {"57m", nil}, {"61m", []string{backup}}, {"80m", nil}},
		},
		"logged before the first scrape": {
			map[string]string{"start": "0x40", "other": "0x40", store: "1x40"},
			[]at{{"0m", []string{store}}, {"14m", []string{store}}, {"20m", nil}},
		},
		"one failed scrape long after a line": {
			map[string]string{"start": "0x59 stale 0x60", "other": "0x59 stale 0x60", store: "1x59 stale 1x60"},
			[]at{{"30m", nil}, {"60m", nil}, {"62m", nil}, {"75m", nil}, {"76m", nil}, {"90m", nil}},
		},
		"the same line at every start": {
			map[string]string{"start": "0x39 2400x40", "other": "0x80", store: "1x39 1x40"},
			[]at{{"30m", nil}, {"40m", []string{store}}, {"50m", []string{store}}, {"60m", nil}},
		},
		"a restart without a line": {
			map[string]string{"start": "0x39 2400x40", "other": "0x80", store: "1x39 stale"},
			[]at{{"41m", nil}, {"50m", nil}, {"60m", nil}},
		},
		"a new Prometheus and an old process": {
			map[string]string{"start": "-90000x60", "other": "0x60", store: "3x60"},
			[]at{{"0m", nil}, {"5m", nil}, {"20m", nil}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			var in, cases strings.Builder
			for _, s := range slices.Sorted(maps.Keys(c.series)) {
				series := `app_errors_logged_total{event="` + s + `", job="app", instance="a"}`
				if s == "start" {
					series = `process_start_time_seconds{job="app", instance="a"}`
				}
				fmt.Fprintf(&in, "      - {series: '%s', values: '%s'}\n", series, c.series[s])
			}
			for _, w := range c.want {
				var exp []string
				for _, e := range w.events {
					exp = append(exp, fmt.Sprintf("{exp_labels: {severity: warning, event: %s, job: app, instance: a}}", e))
				}
				fmt.Fprintf(&cases, "      - {eval_time: %s, alertname: AppErrorLogged, exp_alerts: [%s]}\n", w.time, strings.Join(exp, ", "))
			}
			dir := writeFiles(t, map[string]string{
				"promql.yaml":      strings.ReplaceAll(ruleYAML([]alertRule{{"AppErrorLogged", alertrules.ErrorsLogged("app", "feed.read.failed")}}), "for: 5m", "for: 0m"),
				"promql_test.yaml": "rule_files: [promql.yaml]\ntests:\n  - interval: 1m\n    input_series:\n" + in.String() + "    alert_rule_test:\n" + cases.String(),
			})
			cmd := exec.CommandContext(t.Context(), promtool, "test", "rules", "promql_test.yaml")
			cmd.Dir = dir
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("promtool: %v\n%s", err, out)
			}
		})
	}
}
