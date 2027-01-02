package alertrules_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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

// noCanary fails t for each failure of r that quotes the canary or the
// distinctive sample value, and for each of want, the fixed texts the case
// is for, that no failure holds, so an unrelated failure cannot pass it.
func noCanary(t *testing.T, r *recorder, want ...string) {
	t.Helper()
	got := append([]string{r.fatal}, r.errors...)
	for _, f := range got {
		if strings.Contains(f, marker) || strings.Contains(f, sampleValue) {
			t.Errorf("failure quotes the canary: %q", f)
		}
	}
	for _, w := range want {
		if !slices.ContainsFunc(got, func(f string) bool { return strings.Contains(f, w) }) {
			t.Errorf("no failure holds %q; got %q", w, got)
		}
	}
}

// sampleValue is the value the canary app's collector serves, which no
// finding may show.
const sampleValue = "7041"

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
        exp_alerts: [{exp_labels: {x: ` + canary + `}}]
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
				e.Emit(d, 7041, canaryName, canary)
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
		noCanary(t, run(t, func(tb testing.TB) { alertrules.CheckPromQL(tb, dir, app) }),
			"rule 2 (line 9) of promql.yaml: selector 1 reads a family the page does not serve",
			"rule 3 (line 11) of promql.yaml: selector 1 matcher 1 matches a label app_errors_total does not declare",
			"rule 4 (line 13) of promql.yaml: selector 1 matcher 1 names a result value",
			"rule 4 (line 13) of promql.yaml: selector 1 matcher 2 names 2 result values",
			"rule 5 (line 15) of promql.yaml: selector 1 matcher 1 matches result by a pattern",
			"rule 6 (line 17) of promql.yaml: selector 1 matches no series the page served",
			"rule 7 (line 19) of promql.yaml: selector 1 names no metric by =",
			"rule 8 (line 21) of promql.yaml: its by or without names a label that what it groups does not have",
			"rule 9 (line 23) of promql.yaml: selector 1 matcher 1 matches code by a pattern",
			"rule 9 (line 23) of promql.yaml: selector 1 matcher 1 names a code that is not in PromQL.Codes",
			"rule 9 (line 23) of promql.yaml: selector 1 matcher 2 matches id on PromQL.Codes[1]",
			"rule 10 (line 25) of promql.yaml: its expr does not parse as PromQL",
			"PromQL.Codes[3] is selected by a rule and also a NoRule key",
			"NoRule gives PromQL.Codes[2] no reason",
			"NoRule key 2 (in name order) is not a code in PromQL.Codes",
			"PromQL.Codes fails Codes.Validate",
			"condition 2 of the read fails Codes.Check",
			"(PromQL.Codes[3]) at a value other than 0, which Codes.Series gives",
			"rule 9 (line 23) of promql.yaml: promql_test.yaml has no exp_alerts entry whose code label is PromQL.Codes[3]",
			"rule 1 (line 5) of promql.yaml: its alert is in the file, so Released must map it",
			"rule 2 (line 9) of promql.yaml: its alert is not in Released",
			`Released key 2 (in name order) maps to "", as shipped`,
			"Released key 4 (in name order) names a successor",
			"Released key 5 (in name order) gives no removal reason",
		)
	})
	t.Run("a read that fails", func(t *testing.T) {
		dir := canaryDir(t)
		writeIn(t, dir, map[string]string{"promql.yaml": ruleYAML(goodRules), "promql_test.yaml": goodPromtool})
		app := canaryApp()
		app.Read = func(context.Context) ([]health.Condition, map[string][]string, error) {
			return nil, nil, errors.New("open /" + canary + ": " + canary)
		}
		noCanary(t, run(t, func(tb testing.TB) { alertrules.CheckPromQL(tb, dir, app) }),
			"call 1 of the condition read during Gather returned an error")
	})
	t.Run("no promtool file", func(t *testing.T) {
		dir := canaryDir(t)
		writeIn(t, dir, map[string]string{"promql.yaml": ruleYAML(goodRules)})
		app := goodApp(goodRules)
		noCanary(t, run(t, func(tb testing.TB) { alertrules.CheckPromQL(tb, dir, app) }),
			"promql_test.yaml is missing")
	})
	for _, tt := range []struct{ name, promtool, want string }{
		{"a promtool file that is not YAML", "tests: [" + canary + "\n  - {\n", "promql_test.yaml is not YAML at line 2"},
		// The decoder quotes the first bytes of a scalar it cannot place.
		{"a promtool file of the wrong shape", "tests:\n  - alert_rule_test: " + marker + "\n", "promql_test.yaml does not fit promtool's test file shape at line 2"},
		{"an unreadable promtool file, a dir", "", "promql_test.yaml cannot be read: I/O error"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := canaryDir(t)
			writeIn(t, dir, map[string]string{"promql.yaml": ruleYAML(goodRules)})
			if tt.promtool == "" {
				if err := os.Mkdir(filepath.Join(dir, "promql_test.yaml"), 0o700); err != nil {
					t.Fatal(err)
				}
			} else {
				writeIn(t, dir, map[string]string{"promql_test.yaml": tt.promtool})
			}
			app := goodApp(goodRules)
			noCanary(t, run(t, func(tb testing.TB) { alertrules.CheckPromQL(tb, dir, app) }), tt.want)
		})
	}
}

// canaryFiles are rule files that each fail the load, the canary next to
// or in what fails, with the whole fatal text, %s standing for the file's
// role, so a failure that adds the decoder's text cannot pass.
var canaryFiles = []struct{ name, body, want string }{
	{"not YAML", "groups: [" + canary + "\n  - {\n", "%s is not YAML at line 2, column 5"},
	{"an unknown anchor", "groups:\n  - name: *" + canaryName + "\n", "%s is not YAML at line 2, column 11"},
	{"an invalid UTF-8 byte", "groups:\n  - name: " + canary + "\xff\n", "%s is not YAML at byte 29"},
	{"an unknown key", "groups:\n  - name: a\n    " + canaryName + ": []\n", "%s does not fit the ruler's file shape at line 3, column 5"},
	{"an explicit tag that does not fit", "groups:\n  - name: a\n    limit: !!int " + canary + "\n", "%s does not fit the ruler's file shape"},
	// The decoder quotes a repeated key and a scalar it cannot place.
	{
		"a repeated key", "groups:\n  - name: a\n    rules:\n      - {alert: A, expr: up, labels: {" + canaryName + ": a, " + canaryName + ": b}}\n",
		"%s does not fit the ruler's file shape at line 4, column 55",
	},
	{"a value of a wrong type", "groups:\n  - name: a\n    limit: " + canary + "\n", "%s does not fit the ruler's file shape at line 3, column 12"},
	{"a group with no name", "groups:\n  - rules:\n      - {alert: " + canary + ", expr: up}\n", "group 1 (line 2) of %s has no name"},
	{"a rule with no expr", "groups:\n  - name: " + canary + "\n    rules:\n      - {alert: " + canary + "}\n", "rule 1 (line 4) of %s needs an expr and exactly one of alert and record"},
	{"no alerting rule", "groups:\n  - name: " + canary + "\n    rules:\n      - {record: " + canaryName + ", expr: up}\n", "%s holds no alerting rule"},
}

// eachLoad runs every check that loads a rule file of dir: Load and
// Matches on dir/promql.yaml, CheckPromQL and CheckLogQL, each with the
// role its failures give the file. Each must fail with want, %s the role,
// and quote no canary.
func eachLoad(t *testing.T, dir, want string) {
	t.Helper()
	path := filepath.Join(dir, "promql.yaml")
	for _, c := range []struct {
		role  string
		check func(testing.TB)
	}{
		{"the rule file", func(tb testing.TB) { alertrules.Load(tb, path) }},
		{"promql.yaml", func(tb testing.TB) { alertrules.CheckPromQL(tb, dir, goodApp(goodRules)) }},
		{"logql.yaml", func(tb testing.TB) { alertrules.CheckLogQL(tb, dir, alertrules.LogQL{Lines: []string{"x"}}) }},
		{"the rule file", func(tb testing.TB) { alertrules.Matches(tb, path, canary, canary) }},
	} {
		r := run(t, c.check)
		noCanary(t, r)
		if w := "alertrules: " + fmt.Sprintf(want, c.role); r.fatal != w {
			t.Errorf("fatal = %q, want %q", r.fatal, w)
		}
	}
}

func TestLoadQuotesNoInput(t *testing.T) {
	for _, tt := range canaryFiles {
		t.Run(tt.name, func(t *testing.T) {
			dir := canaryDir(t)
			writeIn(t, dir, map[string]string{"promql.yaml": tt.body, "logql.yaml": tt.body})
			eachLoad(t, dir, tt.want)
		})
	}
	t.Run("the alternative promql.yaml of CheckLogQL", func(t *testing.T) {
		dir := canaryDir(t)
		writeIn(t, dir, map[string]string{
			"logql.yaml":  ruleYAML([]alertRule{{"AppA", "sum by (container) (count_over_time({container=\"c\"} |= `pass` [1h])) > 0"}}),
			"promql.yaml": canaryFiles[0].body,
		})
		app := alertrules.LogQL{Lines: []string{"level=INFO msg=pass"}, Released: map[string]string{"AppA": ""}, Alternative: true}
		r := run(t, func(tb testing.TB) { alertrules.CheckLogQL(tb, dir, app) })
		noCanary(t, r)
		if want := "alertrules: promql.yaml is not YAML at line 2, column 5"; r.fatal != want {
			t.Errorf("fatal = %q, want %q", r.fatal, want)
		}
	})
	for _, tt := range []struct{ name, want string }{
		{"a missing file", "%s cannot be read: file does not exist"},
		{"a directory", "%s cannot be read: I/O error"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := canaryDir(t)
			if tt.name == "a directory" {
				for _, name := range []string{"promql.yaml", "logql.yaml"} {
					if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
						t.Fatal(err)
					}
				}
			}
			eachLoad(t, dir, tt.want)
		})
	}
}

func TestMatchesAndCheckLogQLQuoteNoNames(t *testing.T) {
	dir := canaryDir(t)
	writeIn(t, dir, map[string]string{"logql.yaml": ruleYAML([]alertRule{{"Constant-" + canary, "1 > 0"}})})
	path := filepath.Join(dir, "logql.yaml")
	t.Run("an alert the file does not hold", func(t *testing.T) {
		noCanary(t, run(t, func(tb testing.TB) { alertrules.Matches(tb, path, canary, canary) }),
			"the rule file holds no alert of that name")
	})
	t.Run("an alert with no log pipeline", func(t *testing.T) {
		noCanary(t, run(t, func(tb testing.TB) { alertrules.Matches(tb, path, "Constant-"+canary, canary) }),
			"rule 1 (line 4) of the rule file: its expr has no log pipeline")
	})
	t.Run("Released", func(t *testing.T) {
		lines := []string{"level=INFO msg=pass"}
		writeIn(t, dir, map[string]string{"logql.yaml": ruleYAML([]alertRule{
			{"AppA", "sum by (container) (count_over_time({container=\"c\"} |= `pass` [1h])) > 0"},
		})})
		app := alertrules.LogQL{Lines: lines, Released: map[string]string{
			"AppA": canary, canary: "", canary + "-old": "removed: ", canary + "-moved": "Elsewhere-" + canary,
		}}
		noCanary(t, run(t, func(tb testing.TB) { alertrules.CheckLogQL(tb, dir, app) }),
			"rule 1 (line 4) of logql.yaml: its alert is in the file, so Released must map it",
			`logql.yaml: Released key 2 (in name order) maps to "", as shipped`,
			"logql.yaml: Released key 3 (in name order) names a successor",
			"logql.yaml: Released key 4 (in name order) gives no removal reason",
		)
	})
}
