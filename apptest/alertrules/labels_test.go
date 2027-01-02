package alertrules_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cplieger/go/apptest/alertrules"
)

const (
	groupsBy   = "its by or without names a label that what it groups does not have"
	matchesBy  = "a match of two sides names a label that a side does not have"
	textReads  = "a text of its labels or annotations reads a label that its result does not have"
	rewrites   = "its label_replace or label_join reads a label that is not there"
	notThereAt = "alertrules: rule 7 (line 34) of promql.yaml: "
)

func TestCheckPromQLLabelsOfOperators(t *testing.T) {
	tests := []struct {
		name, expr, want string
	}{
		{"on a label of one side only", `app_backups_total == 0 unless on (job, instance, source) app_syncs_total > 0`, matchesBy},
		{"on a label of the other side only", `app_syncs_total == 0 unless on (job, instance, db) app_backups_total > 0`, matchesBy},
		{"on a label of both sides", `app_backups_total == 0 unless on (job, instance, result) app_syncs_total > 0`, ""},
		{"on a label that one side has lost", `app_backups_total == 0 unless on (job, result) sum by (job) (app_syncs_total) > 0`, matchesBy},
		{"on a label that label_replace makes", `app_backups_total == 0 unless on (job, db) label_replace(app_syncs_total, "db", "$1", "source", "(.*)") > 0`, ""},
		{"on a label that absent takes from a matcher", `up == 0 unless on (job) absent(app_build_info{job="app"})`, ""},
		{"on a label that absent matches by a pattern", `up == 0 unless on (job) absent(app_build_info{job=~"app"})`, matchesBy},
		{"on a label that absent does not want", `up == 0 unless on (job) absent(app_build_info{job!="app"})`, matchesBy},
		{"on a label that absent takes empty", `up == 0 unless on (job) absent(app_build_info{job=""})`, matchesBy},
		{"on a label that absent matches twice", `up == 0 unless on (job) absent(app_build_info{job="app",job="b"})`, matchesBy},
		{"on a label that absent does not name", `up == 0 unless on (job, instance) absent_over_time(app_build_info{job="app"}[5m])`, matchesBy},
		{"on a label that absent takes after a pattern", `up == 0 unless on (job) absent(app_build_info{job=~"app|b",job="app"})`, ""},
		{"on a label that absent takes before a pattern", `up == 0 unless on (job) absent(app_build_info{job="app",job=~"app|b"})`, matchesBy},
		{"on a label of one side of or", `app_backups_total == 0 or on (job, instance, db) up == 0`, ""},
		{"on a label of neither side of or", `app_backups_total == 0 or on (job, source) up == 0`, matchesBy},
		{"ignoring a label of one side", `app_backups_total == 0 and ignoring (db, result) app_build_info`, ""},
		{"ignoring a label of neither side", `app_backups_total == 0 and ignoring (source) up`, matchesBy},
		{"group_left takes a label of the other side", `go_goroutines * on (job) group_left (version) app_build_info > 1`, ""},
		{"group_left takes a label the other side has not", `go_goroutines * on (job) group_left (db) app_build_info > 1`, matchesBy},
		{"group_right takes a label of the other side", `app_build_info * on (job) group_right (version) go_goroutines > 1`, ""},
		{"group_right takes a label of its own side", `go_goroutines * on (job) group_right (version) app_build_info > 1`, matchesBy},
		{"by a label the operand has lost", `max by (db) (sum by (result) (app_backups_total)) > 0`, groupsBy},
		{"by a label an on match drops", `sum by (db) (app_backups_total / on (job) app_build_info) > 0`, groupsBy},
		{"by a label of the side that unless drops", `sum by (source) (app_backups_total unless on (job) app_syncs_total) > 0`, groupsBy},
		{"by a label of one side of or", `sum by (source) (app_backups_total or app_syncs_total) > 0`, ""},
		{"without a label the operand has", `sum without (db) (app_backups_total) > 0`, ""},
		{"without a label the operand has not", `sum without (source) (app_backups_total) > 0`, groupsBy},
		{"le after histogram_quantile", `max by (le) (histogram_quantile(0.9, rate(app_task_seconds_bucket[5m]))) > 1`, groupsBy},
		{"by a label topk keeps", `sum by (db) (topk(3, app_backups_total)) > 0`, ""},
		{"by a label count_values makes", `max by (v) (count_values("v", app_build_info)) > 1`, ""},
		{"by the label count_values makes", `count_values by (job, v) ("v", up) > 1`, ""},
		{"by the name of the metric", `count by (__name__) (up) > 1`, ""},
		{"by a label of a vector made of a number", `sum by (job) (vector(scalar(up))) > 0`, groupsBy},
		{"by a label of a family nobody knows", `sum by (x) (app_missing_total) > 0`, "selector 1 reads a family the page does not serve"},
		{"by a label a scrape has renamed", `sum by (exported_job) (app_tasks_total) == 0`, ""},
		{"by a label that is called so", `sum by (exported_job) (app_runs_total) == 0`, ""},
		{"by a label no scrape renames", `sum by (exported_job) (app_backups_total) == 0`, groupsBy},
		{"by a label beside a length of time", `max by (db) (time() - max by (job) (app_build_info) > 1h) > 0`, groupsBy},
		{"by a label of the right side of unless", `max by (db) (vector(1) unless on () app_backups_total) > 0`, groupsBy},
		{"label_replace reads a label that is there", `label_replace(app_backups_total, "x", "$1", "db", "(.*)") == 0`, ""},
		{"label_replace reads an old name", `label_replace(app_backups_total, "x", "$1", "id", "(.*)") == 0`, rewrites},
		{"label_replace fills an empty label", `label_replace(app_backups_total, "zone", "none", "zone", "") == 0`, ""},
		{"label_replace writes a dollar", `label_replace(app_backups_total, "zone", "a$$", "zone", "^$") == 0`, ""},
		{"label_join reads labels that are there", `label_join(app_backups_total, "x", "-", "db", "result") == 0`, ""},
		{"by a label that label_join makes", `sum by (x) (label_join(app_backups_total, "x", "-", "db", "result")) == 0`, ""},
		{"label_join reads an old name", `label_join(app_backups_total, "x", "-", "db", "id") == 0`, rewrites},
		{"two labels", `max by (db, source) (up) > 0`, "its by or without names 2 labels that what it groups does not have"},
		{"two labels of a match", `up == 0 unless on (db, source, db) up`, "its matches of two sides name 2 labels that a side does not have"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rules, promtool := withRule("AppX", tt.expr)
			var want []string
			if tt.want != "" {
				want = []string{notThereAt + tt.want}
			}
			report(t, checkPromQL(t, rules, promtool, goodApp(rules)), want)
		})
	}
}

// withText is a rule file whose last rule has one annotation.
func withText(rules []alertRule, text string) string {
	return ruleYAML(rules) + fmt.Sprintf("        annotations:\n          summary: %q\n", text)
}

func TestCheckPromQLLabelsOfTexts(t *testing.T) {
	const byDB = `sum by (db) (app_backups_total) == 0`
	tests := []struct {
		name, expr, text, want string
	}{
		{"a label the result has", byDB, `{{ $labels.db }} has no backup, {{ $value | humanize }}`, ""},
		{"a label the grouping drops", byDB, `{{ $labels.result }}`, textReads},
		{"an old name of a label", `app_backups_total == 0`, `{{ $labels.id }}`, textReads},
		{"a label of the scrape", `app_backups_total == 0`, `{{ $labels.instance }}`, ""},
		{"by index", byDB, `{{ index $labels "result" }}`, textReads},
		{"by index, one that is there", byDB, `{{ index $labels "db" }}`, ""},
		{"only where it is there", byDB, `no backup{{ with $labels.cluster }} in {{ . }}{{ end }}`, ""},
		{"only where it is there, by name", byDB, `{{ if $labels.cluster }}{{ $labels.cluster }}{{ end }}`, ""},
		{"where it is not there first", byDB, `{{ if not $labels.cluster }}local{{ else }}{{ $labels.cluster }}{{ end }}`, ""},
		{"inside a condition and a function", byDB, `{{ if $labels.db }}{{ printf "%s" (title $labels.result) }}{{ end }}`, textReads},
		{"in the other branch", byDB, `{{ if $labels.db }}a{{ else }}{{ $labels.result }}{{ end }}`, textReads},
		{"two labels", byDB, `{{ $labels.result }} {{ $labels.instance }} {{ $labels.result }}`, "the texts of its labels and annotations read 2 labels that its result does not have"},
		{"a label of the installation", byDB, `{{ $externalLabels.cluster }}`, ""},
		{"a label of another query", byDB, `{{ range query "up" }}{{ .Labels.instance }}{{ end }}`, ""},
		{"one side of or has it", `sum by (db) (app_backups_total) == 0 or up == 0`, `{{ $labels.instance }}`, ""},
		{"group_left brings it", `go_goroutines * on (job) group_left (version) app_build_info > 1`, `{{ $labels.version }}`, ""},
		{"handed to a named template", byDB, `{{ define "x" }}{{ . }}{{ end }}{{ template "x" $labels.result }}`, textReads},
		{"no template", byDB, `{{ $labels.db `, "a text of its labels or annotations is no template"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rules, promtool := withRule("AppX", tt.expr)
			dir := writeFiles(t, map[string]string{"promql.yaml": withText(rules, tt.text), "promql_test.yaml": promtool})
			var want []string
			if tt.want != "" {
				want = []string{notThereAt + tt.want}
			}
			report(t, run(t, func(tb testing.TB) { alertrules.CheckPromQL(tb, dir, goodApp(rules)) }), want)
		})
	}
	t.Run("a label of the rule is a text too", func(t *testing.T) {
		rules, promtool := withRule("AppX", byDB)
		file := ruleYAML(rules) + "          db: \"{{ $labels.result }}\"\n"
		dir := writeFiles(t, map[string]string{"promql.yaml": file, "promql_test.yaml": promtool})
		report(t, run(t, func(tb testing.TB) { alertrules.CheckPromQL(tb, dir, goodApp(rules)) }), []string{notThereAt + textReads})
	})
}

func TestCheckPromQLInputSeries(t *testing.T) {
	const renamed = "has a label that "
	tests := []struct {
		name, series, want string
	}{
		{"labels the family has", `app_backups_total{job="app",instance="a:1",db="main",result="ok"}`, ""},
		{"no label", `up`, ""},
		{"an old name of a label", `app_backups_total{job="app",database="main",result="ok"}`, renamed + "app_backups_total does not declare in place of one that it does"},
		{"a label that the scrape adds", `app_backups_total{job="app",db="main",result="ok",hostname="a"}`, ""},
		{"a label less", `app_backups_total{job="app",db="main"}`, ""},
		{"a label that the scrape renames", `app_tasks_total{exported_job="sync",hostname="a"}`, ""},
		{"a condition without its id", `app_condition{code="store_full",hostname="a"}`, ""},
		{"another id left out", `app_door_open{hostname="a"}`, renamed + "app_door_open does not declare in place of one that it does"},
		{"a condition without its code", `app_condition{kind="store_full",id=""}`, renamed + "app_condition does not declare in place of one that it does"},
		{"an empty label", `app_backups_total{db="main",result="",hostname="a"}`, ""},
		{"le on a bucket", `app_task_seconds_bucket{le="1"}`, ""},
		{"le off a bucket", `app_task_seconds_sum{le="1"}`, renamed + "app_task_seconds_sum does not declare in place of one that it does"},
		{"quantile off a summary", `app_task_seconds_count{quantile="0.5"}`, renamed + "app_task_seconds_count does not declare in place of one that it does"},
		{"a family of another program", `node_load1{zone="a"}`, ""},
		{"a series without a name", `{job="app"}`, ""},
		{"nothing at all", `{}`, ""},
		{"no series", `app_backups_total{`, "does not parse as a series"},
		{"an expression", `up + up`, "does not parse as a series"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			planted := fmt.Sprintf("input_series:\n      - {series: up, values: 1x5}\n      - series: %q\n        values: 0x5\n", tt.series)
			promtool := strings.Replace(goodPromtool, "input_series: []\n", planted, 1)
			var want []string
			if tt.want != "" {
				want = []string{"alertrules: promql_test.yaml: the input series on line 6 " + tt.want}
			}
			report(t, checkPromQL(t, goodRules, promtool, goodApp(goodRules)), want)
		})
	}
}

func TestCheckLogQLLabelsOfTexts(t *testing.T) {
	const reads = "a text of its labels or annotations reads label %s, which its result does not have"
	const counted = "count_over_time({container=\"manade\"} |= `msg=\"pass record\"` | logfmt [5m])"
	tests := []struct {
		name, expr, text, want string
	}{
		{"a label the grouping keeps", "sum by (pool) (" + counted + ") > 0", `{{ $labels.pool }}`, ""},
		{"a label the grouping drops", "sum by (pool) (" + counted + ") > 0", `{{ $labels.starts }}`, fmt.Sprintf(reads, "starts")},
		{"no grouping at all", "sum(" + counted + ") > 0", `{{ $labels.pool }}`, fmt.Sprintf(reads, "pool")},
		{"grouped at the range", manadePollAge, `{{ $labels.starts }}`, fmt.Sprintf(reads, "starts")},
		{"grouped at the range, one that is there", manadePollAge, `{{ $labels.pool }}`, ""},
		{"nothing limits the labels", counted + " > 0", `{{ $labels.anything }}`, ""},
		{"topk keeps what it gets", "topk(1, sum by (pool) (" + counted + ")) > 0", `{{ $labels.pool }}`, ""},
		{"topk adds nothing", "topk(1, sum by (pool) (" + counted + ")) > 0", `{{ $labels.starts }}`, fmt.Sprintf(reads, "starts")},
		{"sort keeps what it gets", "sort_desc(" + counted + ") > 0", `{{ $labels.starts }}`, ""},
		{"sort keeps what it gets, upwards", "sort(sum by (pool) (" + counted + ")) > 0", `{{ $labels.pool }}`, ""},
		{"sort adds nothing", "sort(sum by (pool) (" + counted + ")) > 0", `{{ $labels.starts }}`, fmt.Sprintf(reads, "starts")},
		{"without takes one away", "sum without (pool) (sum by (pool, level) (" + counted + ")) > 0", `{{ $labels.pool }}`, fmt.Sprintf(reads, "pool")},
		{"without leaves the others", "sum without (pool) (sum by (pool, level) (" + counted + ")) > 0", `{{ $labels.level }}`, ""},
		{"only the left side of unless counts", "sum by (pool) (" + counted + ") > 0 unless sum by (starts) (" + counted + ") > 0", `{{ $labels.starts }}`, fmt.Sprintf(reads, "starts")},
		{"a number on the left", "0 < sum by (pool) (" + counted + ")", `{{ $labels.pool }}`, ""},
		{"without adds nothing", "sum without (pool) (sum by (pool) (" + counted + ")) > 0", `{{ $labels.starts }}`, fmt.Sprintf(reads, "starts")},
		{"without over labels nobody knows", "sum without (pool) (" + counted + ") > 0", `{{ $labels.starts }}`, ""},
		{"one side of or has it", "sum by (pool) (" + counted + ") > 0 or sum by (starts) (" + counted + ") > 0", `{{ $labels.starts }}`, ""},
		{"neither side of or has it", "sum by (pool) (" + counted + ") > 0 or sum by (starts) (" + counted + ") > 0", `{{ $labels.level }}`, fmt.Sprintf(reads, "level")},
		{"one side of or is not limited", "sum by (pool) (" + counted + ") > 0 or " + counted + " > 0", `{{ $labels.starts }}`, ""},
		{"no template", "sum by (pool) (" + counted + ") > 0", `{{ end }}`, "a text of its labels or annotations is no template"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rules := []alertRule{{"AppX", tt.expr}}
			dir := writeFiles(t, map[string]string{"logql.yaml": withText(rules, tt.text)})
			app := alertrules.LogQL{Lines: manadeLines(t), Released: released(rules)}
			var want []string
			if tt.want != "" {
				want = []string{"alertrules: AppX: " + tt.want}
			}
			report(t, run(t, func(tb testing.TB) { alertrules.CheckLogQL(tb, dir, app) }), want)
		})
	}
}
