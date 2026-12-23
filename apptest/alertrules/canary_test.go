package alertrules_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cplieger/go/apptest/alertrules"
	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/measure/v3"
)

// canary is planted in every outside input a failure could quote: a path,
// the rule and promtool files' text, the app's read, its NoRule and
// Released maps, a served label value and an error the app returns.
// canaryName is the form a name that must be an identifier takes, and
// marker is the part both share.
const (
	canary     = "canary-7c41"
	canaryName = "canary_7c41"
	marker     = "7c41"
)

// noCanary fails t for each failure of r that quotes the canary, and when
// r reported nothing, since a case that reports nothing proves nothing.
func noCanary(t *testing.T, r *recorder) {
	t.Helper()
	got := append([]string{r.fatal}, r.errors...)
	if r.fatal == "" && len(r.errors) == 0 {
		t.Fatal("the check reported nothing, so the case tests no failure text")
	}
	for _, f := range got {
		if strings.Contains(f, marker) {
			t.Errorf("failure quotes the canary: %q", f)
		}
	}
}

// canaryDir is a fresh directory whose path holds the canary.
func canaryDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), canary)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeIn(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// canaryRules is a rule file of one group named by the canary whose rules
// carry it in their alert names, labels, annotations and expressions, each
// rule failing a different check.
const canaryRules = `groups:
  - name: ` + canary + `
    labels: {team: ` + canary + `}
    rules:
      - alert: AppDown-` + canary + `
        expr: up{job="app"} == 0
        labels: {severity: ` + canary + `}
        annotations: {summary: ` + canary + `}
      - alert: Unserved-` + canary + `
        expr: app_` + canaryName + `_total > 0
      - alert: Label-` + canary + `
        expr: app_errors_total{` + canaryName + `="x"} > 0
      - alert: Value-` + canary + `
        expr: app_backups_total{result="` + canary + `",result=~"ok|` + canary + `|` + canaryName + `"} > 0
      - alert: Pattern-` + canary + `
        expr: app_backups_total{result=~"` + canaryName + `.*"} > 0
      - alert: Unseen-` + canary + `
        expr: app_errors_total{kind="` + canary + `"} > 0
      - alert: NoName-` + canary + `
        expr: '{__name__=~"` + canaryName + `"} > 0'
      - alert: Grouping-` + canary + `
        expr: sum by (` + canaryName + `) (app_build_info) > 0
      - alert: Code-` + canary + `
        expr: app_condition{code=~"` + canaryName + `|store_.*|store_full|nope_` + marker + `",id="` + canary + `"} == 1
      - alert: Parse-` + canary + `
        expr: app_build_info{version="` + canary + `"} >
      - record: ` + canaryName + `:none
        expr: vector(1)
`

// canaryPromtool names one of the file's alerts and an unknown one, with
// the canary in its labels.
const canaryPromtool = `tests:
  - alert_rule_test:
      - alertname: Code-` + canary + `
        exp_alerts: [{exp_labels: {code: ` + canaryName + `, x: ` + canary + `}}]
      - alertname: Gone-` + canary + `
        exp_alerts: [{exp_labels: {x: ` + canary + `}}]
`

// canaryCodes adds two codes named by the canary to codes, the second
// failing Validate, since its name is not snake case.
var canaryCodes = append(append(health.Codes(nil), codes...),
	health.Code{Name: canaryName, Subject: "connection", Level: health.LevelProblem, Meaning: canary},
	health.Code{Name: canary, Level: health.LevelProblem, Meaning: canary},
)

// canaryRead returns conditions whose ids and codes hold the canary, one of
// them failing Codes.Check, and a configured subject list of canary ids.
func canaryRead(context.Context) ([]health.Condition, map[string][]string, error) {
	return []health.Condition{
		{Code: "connection_stopped", ID: canary, Level: health.LevelProblem, Since: since},
		{Code: canaryName + "_gone", ID: canary, Level: health.LevelWarning, Since: since},
	}, map[string][]string{"connection": {canary, canaryName}}, nil
}

// canaryApp is an app whose every outside input holds the canary: its
// codes, read, served series, NoRule and Released keys and values.
func canaryApp() alertrules.PromQL {
	return alertrules.PromQL{
		Build: func(t testing.TB, read alertrules.ConditionRead) *measure.Registry {
			r := build(nil)(t, read)
			d := conditionDesc()
			r.MustRegister(measure.NewCollector(func(ctx context.Context, e *measure.Emitter) error {
				_, _, err := read(ctx)
				e.Emit(d, 1, canaryName, canary)
				return err
			}, d))
			return r
		},
		Codes: canaryCodes,
		Read:  canaryRead,
		NoRule: map[string]string{
			canaryName: canary, "store_full": canary, canaryName + "_unlisted": canary, "token_missing": " ",
		},
		Released: map[string]string{
			"AppDown-" + canary: canary, canary: "", canary + "-old": "removed: ",
			canary + "-moved": "Elsewhere-" + canary, canary + "-gone": "removed: " + canary,
		},
	}
}

func TestCheckPromQLQuotesNoInput(t *testing.T) {
	t.Run("every finding", func(t *testing.T) {
		dir := canaryDir(t)
		writeIn(t, dir, map[string]string{"promql.yaml": canaryRules, "promql_test.yaml": canaryPromtool})
		app := canaryApp()
		noCanary(t, run(t, func(tb testing.TB) { alertrules.CheckPromQL(tb, dir, app) }))
	})
	t.Run("a read that fails", func(t *testing.T) {
		dir := canaryDir(t)
		writeIn(t, dir, map[string]string{"promql.yaml": ruleYAML(goodRules), "promql_test.yaml": goodPromtool})
		app := canaryApp()
		app.Read = func(context.Context) ([]health.Condition, map[string][]string, error) {
			return nil, nil, errors.New("open /" + canary + ": " + canary)
		}
		noCanary(t, run(t, func(tb testing.TB) { alertrules.CheckPromQL(tb, dir, app) }))
	})
	t.Run("no promtool file", func(t *testing.T) {
		dir := canaryDir(t)
		writeIn(t, dir, map[string]string{"promql.yaml": ruleYAML(goodRules)})
		app := goodApp(goodRules)
		noCanary(t, run(t, func(tb testing.TB) { alertrules.CheckPromQL(tb, dir, app) }))
	})
	for name, promtool := range map[string]string{
		"a promtool file that is not YAML":   "tests: [" + canary + "\n  - {\n",
		"a promtool file of the wrong shape": "tests:\n  - alert_rule_test: " + canary + "\n",
		"an unreadable promtool file, a dir": "",
	} {
		t.Run(name, func(t *testing.T) {
			dir := canaryDir(t)
			writeIn(t, dir, map[string]string{"promql.yaml": ruleYAML(goodRules)})
			if promtool == "" {
				if err := os.Mkdir(filepath.Join(dir, "promql_test.yaml"), 0o700); err != nil {
					t.Fatal(err)
				}
			} else {
				writeIn(t, dir, map[string]string{"promql_test.yaml": promtool})
			}
			app := goodApp(goodRules)
			noCanary(t, run(t, func(tb testing.TB) { alertrules.CheckPromQL(tb, dir, app) }))
		})
	}
}

// canaryFiles are rule files that each fail the load, the canary next to
// or in what fails.
var canaryFiles = map[string]string{
	"not YAML":                "groups: [" + canary + "\n  - {\n",
	"an unknown key":          "groups:\n  - name: a\n    " + canaryName + ": []\n",
	"a repeated key":          "groups:\n  - name: a\n    rules:\n      - {alert: " + canary + ", alert: " + canary + ", expr: up}\n",
	"a value of a wrong type": "groups:\n  - name: {" + canaryName + ": " + canary + "}\n",
	"a group with no name":    "groups:\n  - rules:\n      - {alert: " + canary + ", expr: up}\n",
	"a rule with no expr":     "groups:\n  - name: " + canary + "\n    rules:\n      - {alert: " + canary + "}\n",
	"no alerting rule":        "groups:\n  - name: " + canary + "\n    rules:\n      - {record: " + canaryName + ", expr: up}\n",
}

func TestLoadQuotesNoInput(t *testing.T) {
	for name, body := range canaryFiles {
		t.Run(name, func(t *testing.T) {
			dir := canaryDir(t)
			writeIn(t, dir, map[string]string{"promql.yaml": body, "logql.yaml": body})
			path := filepath.Join(dir, "promql.yaml")
			noCanary(t, run(t, func(tb testing.TB) { alertrules.Load(tb, path) }))
			noCanary(t, run(t, func(tb testing.TB) { alertrules.CheckPromQL(tb, dir, goodApp(goodRules)) }))
			noCanary(t, run(t, func(tb testing.TB) { alertrules.CheckLogQL(tb, dir, alertrules.LogQL{Lines: []string{"x"}}) }))
			noCanary(t, run(t, func(tb testing.TB) { alertrules.Matches(tb, path, canary, canary) }))
		})
	}
	t.Run("a missing file", func(t *testing.T) {
		dir := canaryDir(t)
		path := filepath.Join(dir, canary+".yaml")
		noCanary(t, run(t, func(tb testing.TB) { alertrules.Load(tb, path) }))
		noCanary(t, run(t, func(tb testing.TB) { alertrules.CheckPromQL(tb, dir, goodApp(goodRules)) }))
		noCanary(t, run(t, func(tb testing.TB) { alertrules.CheckLogQL(tb, dir, alertrules.LogQL{Lines: []string{"x"}}) }))
		noCanary(t, run(t, func(tb testing.TB) { alertrules.Matches(tb, path, canary, canary) }))
	})
}

func TestMatchesAndCheckLogQLQuoteNoNames(t *testing.T) {
	dir := canaryDir(t)
	writeIn(t, dir, map[string]string{"logql.yaml": ruleYAML([]alertRule{{"Constant-" + canary, "1 > 0"}})})
	path := filepath.Join(dir, "logql.yaml")
	t.Run("an alert the file does not hold", func(t *testing.T) {
		noCanary(t, run(t, func(tb testing.TB) { alertrules.Matches(tb, path, canary, canary) }))
	})
	t.Run("an alert with no log pipeline", func(t *testing.T) {
		noCanary(t, run(t, func(tb testing.TB) { alertrules.Matches(tb, path, "Constant-"+canary, canary) }))
	})
	t.Run("Released", func(t *testing.T) {
		lines := []string{"level=INFO msg=pass"}
		writeIn(t, dir, map[string]string{"logql.yaml": ruleYAML([]alertRule{
			{"AppA", "sum by (container) (count_over_time({container=\"c\"} |= `pass` [1h])) > 0"},
		})})
		app := alertrules.LogQL{Lines: lines, Released: map[string]string{
			"AppA": canary, canary: "", canary + "-old": "removed: ", canary + "-moved": "Elsewhere-" + canary,
		}}
		noCanary(t, run(t, func(tb testing.TB) { alertrules.CheckLogQL(tb, dir, app) }))
	})
}
