package alertrules_test

import (
	"bytes"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/apptest/alertrules"
	"github.com/cplieger/go/core/slogx"
)

// render returns the lines write logs through slogx's handler at format.
func render(t *testing.T, format slogx.Format, write func(l *slog.Logger)) []string {
	t.Helper()
	var buf bytes.Buffer
	h, _, _ := slogx.NewHandler(slogx.Options{Output: &buf, Format: format})
	write(slog.New(h))
	return strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
}

func checkLogQL(t *testing.T, rules []alertRule, app alertrules.LogQL) *recorder {
	t.Helper()
	if app.Released == nil {
		app.Released = released(rules)
	}
	dir := writeFiles(t, map[string]string{"logql.yaml": ruleYAML(rules)})
	return run(t, func(tb testing.TB) { alertrules.CheckLogQL(tb, dir, app) })
}

// The planted rules below are the shapes the shipped LogQL files use.
const (
	renovateAbsent  = "absent_over_time({container=\"renovate\"} |= `msg=\"run finished\"` | logfmt | scope=\"full\" | result=\"complete\" [14h])"
	renovateState   = "last_over_time({container=\"renovate\"} |= `msg=\"run finished\"` | logfmt ok, scope | unwrap ok [14h]) by (container, scope) == 0"
	renovateMisread = "absent_over_time({container=\"renovate\"} |= `msg=\"run finished\"` | logfmt scope, result | scope=\"full\" [14h])"
	manadeDown      = "sum by (pool) (count_over_time({container=\"manade\"} |= `msg=\"pass record\"` or `msg=\"manade is starting\"` or `msg=\"manade is still starting\"` or `msg=\"manade finished starting\"` | logfmt [24h]))" +
		" unless sum by (pool) (count_over_time({container=\"manade\"} |= `msg=\"pass record\"` or `msg=\"manade is still starting\"` | logfmt [10m]))" +
		" unless sum by (pool) (count_over_time({container=\"manade\"} |= `msg=\"manade is starting\"` | logfmt [10m])) <= 2" +
		" or absent_over_time({container=\"manade\"} |= `msg=\"pass record\"` or `msg=\"manade is starting\"` or `msg=\"manade is still starting\"` or `msg=\"manade finished starting\"` [24h])"
	manadeStarts = "sum by (pool) (sum_over_time({container=\"manade\"} |= `msg=\"pass record\"` | logfmt | unwrap start_errors [15m])) > 0" +
		" unless sum by (pool) (sum_over_time({container=\"manade\"} |= `msg=\"pass record\"` | logfmt | unwrap starts [15m])) > 0"
	manadeBoot = "last_over_time({container=\"manade\"} |= `msg=\"manade is starting\"` or `msg=\"manade is still starting\"` or `msg=\"manade finished starting\"` | logfmt" +
		" | label_format booting=`{{ if eq .msg \"manade finished starting\" }}0{{ else }}1{{ end }}` | unwrap booting [10m]) by (pool) == 1"
	manadePollAge   = "last_over_time({container=\"manade\"} |= `msg=\"pass record\"` | logfmt | unwrap poll_age_seconds [10m]) by (pool) > 300"
	certFailed      = "last_over_time({container=\"cert-converter\"} |= `scan complete` | logfmt failed | unwrap failed [13h]) by (container) > 0"
	certUnreachable = "(last_over_time({container=\"cert-converter\"} |= `scan complete` | logfmt unreadable | unwrap unreadable [13h]) by (container)" +
		" + last_over_time({container=\"cert-converter\"} |= `scan complete` | logfmt unresolved | unwrap unresolved [13h]) by (container)) > 0"
	knellExited  = "sum by (container) (count_over_time({container=\"knell\"} |= `level=ERROR` |= `msg=\"knell exited with error\"` [15m])) > 0"
	seadexByCond = "sum by (condition) (count_over_time({container=\"seadex-scout\"} | json | level=`ERROR` | condition=~`seadex-unreachable|anilist-lookups-failing` [1h])) > 0"
	seadexNoCond = "sum by (container) (count_over_time({container=\"seadex-scout\"} | json | level=`ERROR` | condition=`` [1h])) > 0"
	nutPerLine   = "count_over_time({container=\"nut-upsd\"} | logfmt | msg=\"comms watchdog UPS comms recovered\" [6h]) > 0"
	nutStateBare = "last_over_time({container=\"nut-upsd\"} | logfmt | event=~\"ONBATT|ONLINE\" or msg=\"starting upsmon\" | label_format raised=`{{ if eq .event \"ONBATT\" }}1{{ else }}0{{ end }}` | unwrap raised [6h]) by (container) == 1"
)

func renovateLines(t *testing.T) []string {
	return render(t, slogx.Text, func(l *slog.Logger) {
		l.Info("run finished", "scope", "full", "result", "complete", "ok", 1)
		l.Info("run finished", "scope", "repo", "result", "failed", "ok", 0)
	})
}

func manadeLines(t *testing.T) []string {
	return render(t, slogx.Text, func(l *slog.Logger) {
		l = l.With("pool", "p1")
		l.Info("manade is starting")
		l.Info("manade is still starting")
		l.Info("manade finished starting")
		l.Info("pass record", "start_errors", 0, "starts", 2, "poll_age_seconds", 12)
	})
}

func certLines(t *testing.T) []string {
	return render(t, slogx.Text, func(l *slog.Logger) {
		l.Info("scan complete", "failed", 0, "unreadable", 1, "unresolved", 0)
	})
}

func seadexLines(t *testing.T) []string {
	return render(t, slogx.JSON, func(l *slog.Logger) {
		l.Error("seadex unreachable", "condition", "seadex-unreachable")
		l.Error("library walk failed", "arr", "sonarr")
	})
}

func TestCheckLogQLShippedShapes(t *testing.T) {
	tests := []struct {
		name  string
		lines func(*testing.T) []string
		rules []alertRule
		want  []string
	}{
		{
			"renovate's absent rule and named state rule", renovateLines,
			[]alertRule{{"RenovateNoRecentRun", renovateAbsent}, {"RenovateRunFailed", renovateState}},
			nil,
		},
		{
			"renovate's misread shape", renovateLines,
			[]alertRule{{"RenovateNoRecentRun", renovateMisread}},
			[]string{"alertrules: RenovateNoRecentRun: pipeline 1 filters labels after | logfmt with named keys, which Loki misreads once the query aggregates (grafana/loki#11334); filter the line before the parser instead"},
		},
		{
			"manade's down and starts rules as they ship", manadeLines,
			[]alertRule{{"ManadeDown", manadeDown}, {"ManadeRunnerStartsFailing", manadeStarts}},
			nil,
		},
		{
			"manade's state rules over a bare logfmt, grouped by inside the range", manadeLines,
			[]alertRule{{"ManadeBootStalled", manadeBoot}, {"ManadePollStalled", manadePollAge}},
			nil,
		},
		{
			"a label_format state rule with named keys", manadeLines,
			[]alertRule{{"ManadeBootStalled", strings.Replace(manadeBoot, "| logfmt |", "| logfmt msg, pool |", 1)}},
			nil,
		},
		{
			"a state rule over a bare logfmt grouped only outside the range", manadeLines,
			[]alertRule{{"ManadePollStalled", "max by (pool) (last_over_time({container=\"manade\"} |= `msg=\"pass record\"` | logfmt | unwrap poll_age_seconds [10m])) > 300"}},
			[]string{"alertrules: ManadePollStalled: pipeline 1 is a state rule, a last_over_time over unwrap, whose parser stage names no keys and whose range aggregation has no by grouping, so each line is its own series"},
		},
		{
			"a state rule over a bare logfmt grouped without on the range", manadeLines,
			[]alertRule{{"ManadePollStalled", "last_over_time({container=\"manade\"} |= `msg=\"pass record\"` | logfmt | unwrap poll_age_seconds [10m]) without (starts) > 300"}},
			[]string{"alertrules: ManadePollStalled: pipeline 1 is a state rule, a last_over_time over unwrap, whose parser stage names no keys and whose range aggregation has no by grouping, so each line is its own series"},
		},
		{
			"cert-converter's named state rules", certLines,
			[]alertRule{{"CertConverterConversionFailed", certFailed}, {"CertConverterInputPathUnreachable", certUnreachable}},
			nil,
		},
		{"knell's line-filter count", func(t *testing.T) []string {
			return render(t, slogx.Text, func(l *slog.Logger) { l.Error("knell exited with error", "error", "boom") })
		}, []alertRule{{"KnellExitedWithError", knellExited}}, nil},
		{
			"seadex-scout's bare json count and its empty condition filter", seadexLines,
			[]alertRule{{"SeadexScoutUpstreamUnavailable", seadexByCond}, {"SeadexScoutCycleError", seadexNoCond}},
			nil,
		},
		{"nut-upsd's per-line count over a bare logfmt", func(t *testing.T) []string {
			return render(t, slogx.Text, func(l *slog.Logger) { l.Warn("comms watchdog UPS comms recovered", "stale_secs", 40) })
		}, []alertRule{{"NutUpsdCommsRepaired", nutPerLine}}, nil},
		{
			"nut-upsd's label_format state rule over a bare logfmt", func(t *testing.T) []string {
				return render(t, slogx.Text, func(l *slog.Logger) { l.Warn("UPS event", "event", "ONBATT") })
			},
			[]alertRule{{"NutUpsdOnBattery", nutStateBare}},
			nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			report(t, checkLogQL(t, tt.rules, alertrules.LogQL{Lines: tt.lines(t)}), tt.want)
		})
	}
}

// The answers of a real Loki to the same forms are in TestLokiIntegration.
func TestCheckLogQL_keysThatHoldAllTheQueryReads(t *testing.T) {
	const early = "alertrules: X: pipeline 1 names in | logfmt every label the query reads, so Loki stops at the first of them that a line has and leaves the others empty; write | logfmt without names"
	text := func(t *testing.T) []string {
		return render(t, slogx.Text, func(l *slog.Logger) {
			l.Error("condition.state.began", "code", "store_full", "id", "main", "standing", 1)
		})
	}
	json := func(t *testing.T) []string {
		return render(t, slogx.JSON, func(l *slog.Logger) {
			l.Error("condition.state.began", "code", "store_full", "id", "main", "standing", 1)
		})
	}
	for name, c := range map[string]struct {
		expr  string
		lines func(*testing.T) []string
		early bool
	}{
		"a state by all its keys":            {"last_over_time({app=\"a\"} | logfmt code, id, standing | unwrap standing [15m]) by (code, id) > 0", text, true},
		"one key more than it reads":         {"last_over_time({app=\"a\"} | logfmt code, id, standing | unwrap standing [15m]) by (code) > 0", text, true},
		"a sum around a count":               {"sum by (code, id) (count_over_time({app=\"a\"} | logfmt code, id [15m])) > 0", text, true},
		"a sum with its grouping behind it":  {"sum(count_over_time({app=\"a\"} | logfmt code, id [15m])) by (code) > 0", text, true},
		"a sum by nothing":                   {"sum(sum_over_time({app=\"a\"} | logfmt code, standing | unwrap standing [15m])) > 0", text, true},
		"a template that reads a key":        {"last_over_time({app=\"a\"} | logfmt code, standing | label_format up=`{{ .standing }}` | unwrap standing [15m]) by (code) > 0", text, true},
		"no names":                           {"last_over_time({app=\"a\"} | logfmt | unwrap standing [15m]) by (code, id) > 0", text, false},
		"a label of the stream besides":      {"last_over_time({app=\"a\"} | logfmt code, id, standing | unwrap standing [15m]) by (app, code, id) > 0", text, false},
		"one key":                            {"last_over_time({app=\"a\"} | logfmt standing | unwrap standing [15m]) by (standing) > 0", text, false},
		"no grouping":                        {"last_over_time({app=\"a\"} | logfmt code, standing | unwrap standing [15m]) > 0", text, false},
		"a max around it":                    {"max by (code) (last_over_time({app=\"a\"} | logfmt code, standing | unwrap standing [15m])) > 0", text, false},
		"a sum without some":                 {"sum without (id) (count_over_time({app=\"a\"} | logfmt code, id [15m])) > 0", text, false},
		"a sum around a state":               {"sum by (code) (last_over_time({app=\"a\"} | logfmt code, standing | unwrap standing [15m])) > 0", text, false},
		"JSON, which reads each path itself": {"last_over_time({app=\"a\"} | json code=\"code\", id=\"id\", standing=\"standing\" | unwrap standing [15m]) by (code, id) > 0", json, false},
	} {
		t.Run(name, func(t *testing.T) {
			var want []string
			if c.early {
				want = []string{early}
			}
			report(t, checkLogQL(t, []alertRule{{"X", c.expr}}, alertrules.LogQL{Lines: c.lines(t)}), want)
		})
	}
}

func TestCheckLogQLSelection(t *testing.T) {
	t.Run("each pipeline of a joined rule must select a line", func(t *testing.T) {
		lines := render(t, slogx.Text, func(l *slog.Logger) {
			l.Info("pass record", "pool", "p1", "start_errors", 0, "starts", 2)
		})
		report(t, checkLogQL(t, []alertRule{{"ManadeDown", manadeDown}}, alertrules.LogQL{Lines: lines}), []string{
			"alertrules: ManadeDown: pipeline 3 selects none of LogQL.Lines: the code no longer writes its line, or the test did not run the path that does",
		})
	})
	t.Run("a filter on a renamed message", func(t *testing.T) {
		lines := render(t, slogx.Text, func(l *slog.Logger) { l.Info("scan finished", "failed", 0) })
		report(t, checkLogQL(t, []alertRule{{"CertConverterConversionFailed", certFailed}}, alertrules.LogQL{Lines: lines}), []string{
			"alertrules: CertConverterConversionFailed: pipeline 1 selects none of LogQL.Lines: the code no longer writes its line, or the test did not run the path that does",
		})
	})
	t.Run("a numeric filter over text keeps the line with __error__", func(t *testing.T) {
		lines := render(t, slogx.Text, func(l *slog.Logger) { l.Info("pass", "took", 12*time.Millisecond) })
		kept := "sum by (container) (count_over_time({container=\"c\"} |= `pass` | logfmt | took > 5 [1h])) > 0"
		report(t, checkLogQL(t, []alertRule{{"X", kept}, {"Y", strings.Replace(kept, "took > 5", "took > 5 | __error__=``", 1)}}, alertrules.LogQL{Lines: lines}), []string{
			"alertrules: Y: pipeline 1 selects none of LogQL.Lines: the code no longer writes its line, or the test did not run the path that does",
		})
	})
	t.Run("a negative line filter and a regexp line filter", func(t *testing.T) {
		lines := render(t, slogx.Text, func(l *slog.Logger) {
			l.Error("UPS event", "event", "x")
			l.Error("refusing to start", "reason", "bad")
		})
		rule := "sum by (container) (count_over_time({container=\"x\"} |~ `invalid configuration|refusing to start` != `msg=\"UPS event\"` [15m])) > 0"
		report(t, checkLogQL(t, []alertRule{{"XStartupRefused", rule}}, alertrules.LogQL{Lines: lines}), nil)
		if alertrules.Matches(t, writeFiles(t, map[string]string{"logql.yaml": ruleYAML([]alertRule{{"XStartupRefused", rule}})})+"/logql.yaml", "XStartupRefused", lines[0]) {
			t.Error("the != filter selected the UPS event line")
		}
	})
}

func TestCheckLogQLFields(t *testing.T) {
	tests := []struct {
		name, expr string
		lines      func(*testing.T) []string
		want       []string
	}{
		{
			"an unwrapped bool", "last_over_time({container=\"c\"} |= `scan complete` | logfmt failed | unwrap failed [13h]) by (container) > 0",
			func(t *testing.T) []string {
				return render(t, slogx.Text, func(l *slog.Logger) { l.Info("scan complete", "failed", true) })
			},
			[]string{"alertrules: X: pipeline 1 unwraps failed, which a selected line lacks or does not hold as a number"},
		},
		{
			"an unwrapped duration", "max_over_time({container=\"c\"} |= `scan complete` | logfmt took | unwrap took [13h]) by (container) > 0",
			func(t *testing.T) []string {
				return render(t, slogx.Text, func(l *slog.Logger) { l.Info("scan complete", "took", 1500*time.Millisecond) })
			},
			[]string{"alertrules: X: pipeline 1 unwraps took, which a selected line lacks or does not hold as a number"},
		},
		{
			"an unwrapped field one selected line lacks", "sum_over_time({container=\"c\"} |= `pass` | logfmt | unwrap starts [13h]) > 0",
			func(t *testing.T) []string {
				return render(t, slogx.Text, func(l *slog.Logger) { l.Info("pass", "starts", 1); l.Info("pass") })
			},
			[]string{"alertrules: X: pipeline 1 unwraps starts, which a selected line lacks or does not hold as a number"},
		},
		{
			"a grouping label no line carries", "sum by (pool) (count_over_time({container=\"c\"} |= `pass` | logfmt [1h])) > 0",
			func(t *testing.T) []string { return render(t, slogx.Text, func(l *slog.Logger) { l.Info("pass") }) },
			[]string{"alertrules: X: pipeline 1 reads label pool, which no selected line carries"},
		},
		{
			"a grouping label with no parser stage", "sum by (pool) (count_over_time({container=\"c\"} |= `pass` [1h])) > 0",
			func(t *testing.T) []string {
				return render(t, slogx.Text, func(l *slog.Logger) { l.Info("pass", "pool", "p") })
			},
			[]string{"alertrules: X: pipeline 1 reads label pool, which no stream matcher, label_format stage or parser stage gives"},
		},
		{
			"a grouping label a named list leaves out", "last_over_time({container=\"c\"} |= `pass` | logfmt ok | unwrap ok [1h]) by (scope) == 0",
			func(t *testing.T) []string {
				return render(t, slogx.Text, func(l *slog.Logger) { l.Info("pass", "ok", 1, "scope", "s") })
			},
			[]string{"alertrules: X: pipeline 1 reads label scope, which | logfmt does not name"},
		},
		{
			"a template input no line carries", "count_over_time({container=\"c\"} |= `pass` | logfmt | label_format x=`{{ .missing }}` [1h]) > 0",
			func(t *testing.T) []string { return render(t, slogx.Text, func(l *slog.Logger) { l.Info("pass") }) },
			[]string{"alertrules: X: pipeline 1 reads label missing, which no selected line carries"},
		},
		{"a label filter's own field need not be a key", seadexNoCond, seadexLines, nil},
		{
			"a rename of a parser label", "sum by (p) (count_over_time({container=\"c\"} |= `pass` | logfmt | label_format p=pool [1h])) > 0",
			func(t *testing.T) []string {
				return render(t, slogx.Text, func(l *slog.Logger) { l.Info("pass", "pool", "p1") })
			},
			nil,
		},
		{
			"a rename of a label no line carries", "sum by (p) (count_over_time({container=\"c\"} |= `pass` | logfmt | label_format p=pool [1h])) > 0",
			func(t *testing.T) []string { return render(t, slogx.Text, func(l *slog.Logger) { l.Info("pass") }) },
			[]string{
				"alertrules: X: pipeline 1 reads label pool, which no selected line carries",
				"alertrules: X: pipeline 1 reads label p, which no selected line carries",
			},
		},
		{
			"an unwrapped template that fails on the lines", "last_over_time({container=\"c\"} |= `pass` | logfmt | label_format x=`{{.msg.nope}}` | unwrap x [1h]) by (container) > 0",
			func(t *testing.T) []string { return render(t, slogx.Text, func(l *slog.Logger) { l.Info("pass") }) },
			[]string{"alertrules: X: pipeline 1 unwraps x, which a selected line lacks or does not hold as a number"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			report(t, checkLogQL(t, []alertRule{{"X", tt.expr}}, alertrules.LogQL{Lines: tt.lines(t)}), tt.want)
		})
	}
}

func TestCheckLogQLStages(t *testing.T) {
	lines := render(t, slogx.Text, func(l *slog.Logger) {
		l.Error("pass", "code", "store_full", "n", 1)
	})
	tests := []struct {
		name, expr string
		want       []string
	}{
		{
			"a lower-case level", "sum by (container) (count_over_time({container=\"c\"} | logfmt | level=\"error\" [1h])) > 0",
			[]string{
				`alertrules: X: pipeline 1 filters level on "error"; slog renders levels upper case`,
				"alertrules: X: pipeline 1 selects none of LogQL.Lines: the code no longer writes its line, or the test did not run the path that does",
			},
		},
		{"an upper-case level", "sum by (container) (count_over_time({container=\"c\"} | logfmt | level=\"ERROR\" [1h])) > 0", nil},
		{"a listed code", "sum by (container) (count_over_time({container=\"c\"} | logfmt | code=\"store_full\" [1h])) > 0", nil},
		{
			"an unlisted code", "sum by (container) (count_over_time({container=\"c\"} | logfmt | code=~\"store_full|disk_gone\" [1h])) > 0",
			[]string{"alertrules: X: pipeline 1 filters code disk_gone, which is not in LogQL.Codes"},
		},
		{
			"two parser stages", "sum by (container) (count_over_time({container=\"c\"} | logfmt | json [1h])) > 0",
			[]string{"alertrules: X: pipeline 1 has more than one parser stage"},
		},
		{
			"a regexp stage", "sum by (container) (count_over_time({container=\"c\"} | regexp \"(?P<n>.)\" [1h])) > 0",
			[]string{`alertrules: X: expr is outside the LogQL the kit reads: offset 54: stage "regexp" is outside the subset`},
		},
		{
			"on over a binary operator", "count_over_time({container=\"c\"} [1h]) > on (container) count_over_time({container=\"c\"} [1h])",
			[]string{"alertrules: X: expr is outside the LogQL the kit reads: offset 40: on on a binary operator is outside the subset"},
		},
		{"a numeric label filter", "sum by (container) (count_over_time({container=\"c\"} | logfmt | n > 0 [1h])) > 0", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			report(t, checkLogQL(t, []alertRule{{"X", tt.expr}}, alertrules.LogQL{Lines: lines, Codes: codes}), tt.want)
		})
	}
}

func TestCheckLogQLNames(t *testing.T) {
	lines := render(t, slogx.Text, func(l *slog.Logger) { l.Info("pass") })
	rule := func(name string) alertRule {
		return alertRule{name, "sum by (container) (count_over_time({container=\"c\"} |= `pass` [1h])) > 0"}
	}
	t.Run("released", func(t *testing.T) {
		app := alertrules.LogQL{Lines: lines, Released: map[string]string{"AppA": "", "AppGone": ""}}
		report(t, checkLogQL(t, []alertRule{rule("AppA"), rule("AppB")}, app), []string{
			"alertrules: rule 2 (line 9) of logql.yaml: its alert is not in Released",
			`alertrules: logql.yaml: Released key 2 (in name order) maps to "", as shipped, but no alert in the file has its name`,
		})
	})
	t.Run("alternative files", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"logql.yaml":  ruleYAML([]alertRule{rule("AppA"), rule("AppLogOnly"), rule("AppStray")}),
			"promql.yaml": ruleYAML([]alertRule{{"AppA", "up == 0"}, {"AppMetricOnly", "up == 0"}, {"AppB", "up == 0"}}),
		})
		app := alertrules.LogQL{
			Lines:       lines,
			Released:    map[string]string{"AppA": "", "AppLogOnly": "", "AppStray": ""},
			Alternative: true,
			Unpaired:    map[string]string{"AppLogOnly": "AppA", "AppMetricOnly": "AppA", "AppA": "AppB", "AppNone": "AppA"},
		}
		r := run(t, func(tb testing.TB) { alertrules.CheckLogQL(tb, dir, app) })
		report(t, r, []string{
			"alertrules: Unpaired lists AppA, which both files hold",
			"alertrules: logql.yaml holds AppStray and promql.yaml does not; name it in Unpaired with the alert that covers it",
			"alertrules: promql.yaml holds AppB and logql.yaml does not; name it in Unpaired with the alert that covers it",
			"alertrules: Unpaired lists AppNone, which neither file holds",
		})
	})
}

func TestCheckLogQLFatal(t *testing.T) {
	t.Run("no lines", func(t *testing.T) {
		r := checkLogQL(t, []alertRule{{"X", knellExited}}, alertrules.LogQL{})
		if !strings.Contains(r.fatal, "LogQL.Lines is empty") {
			t.Errorf("fatal = %q", r.fatal)
		}
	})
	t.Run("no promql.yaml beside an alternative file", func(t *testing.T) {
		r := checkLogQL(t, []alertRule{{"X", knellExited}}, alertrules.LogQL{Lines: []string{"x"}, Alternative: true})
		if !strings.Contains(r.fatal, "promql.yaml") {
			t.Errorf("fatal = %q", r.fatal)
		}
	})
}

func TestMatches(t *testing.T) {
	path := filepath.Join(writeFiles(t, map[string]string{"logql.yaml": ruleYAML([]alertRule{
		{"KnellExitedWithError", knellExited},
		{"Constant", "1 > 0"},
	})}), "logql.yaml")
	lines := render(t, slogx.Text, func(l *slog.Logger) {
		l.Error("knell exited with error", "error", "boom")
		l.Info("knell exited with error")
	})
	t.Run("a line every filter passes", func(t *testing.T) {
		if !alertrules.Matches(t, path, "KnellExitedWithError", lines[0]) {
			t.Error("Matches = false for the ERROR exit line")
		}
	})
	t.Run("a line one filter drops", func(t *testing.T) {
		if alertrules.Matches(t, path, "KnellExitedWithError", lines[1]) {
			t.Error("Matches = true for the INFO line")
		}
	})
	t.Run("an alert the file does not hold", func(t *testing.T) {
		r := run(t, func(tb testing.TB) { alertrules.Matches(tb, path, "Nope", lines[0]) })
		if want := "alertrules: the rule file holds no alert of that name"; r.fatal != want {
			t.Errorf("fatal = %q, want %q", r.fatal, want)
		}
	})
	t.Run("an alert with no log pipeline", func(t *testing.T) {
		r := run(t, func(tb testing.TB) { alertrules.Matches(tb, path, "Constant", lines[0]) })
		if want := "alertrules: rule 2 (line 9) of the rule file: its expr has no log pipeline"; r.fatal != want {
			t.Errorf("fatal = %q, want %q", r.fatal, want)
		}
	})
}

func TestLoad(t *testing.T) {
	path := filepath.Join(writeFiles(t, map[string]string{"r.yaml": `groups:
  - name: a
    rules:
      - record: a:b
        expr: up
      - alert: A1
        expr: up == 0
        for: 5m
        labels: {severity: warning}
        annotations: {summary: s}
  - name: b
    rules:
      - alert: B1
        expr: up == 1
`}), "r.yaml")
	got := alertrules.Load(t, path)
	if len(got) != 2 {
		t.Fatalf("Load = %d rules, want the 2 alerting rules", len(got))
	}
	a, b := got[0], got[1]
	if a.Group != "a" || a.Alert != "A1" || a.Expr != "up == 0" || a.For != "5m" || a.Labels["severity"] != "warning" || a.Annotations["summary"] != "s" {
		t.Errorf("rule 0 = %+v", a)
	}
	if b.Group != "b" || b.Alert != "B1" {
		t.Errorf("rule 1 = %+v", b)
	}
	const shape = "alertrules: the rule file does not fit the ruler's file shape at "
	for _, tt := range []struct{ name, body, want string }{
		{
			"a rule with alert and record", "groups:\n  - name: a\n    rules:\n      - {alert: A, record: r, expr: up}\n",
			"alertrules: rule 1 (line 4) of the rule file needs an expr and exactly one of alert and record",
		},
		{
			"a rule with no expr, after a recording rule", "groups:\n  - name: a\n    rules:\n      - {record: r, expr: up}\n      - {alert: A}\n",
			"alertrules: rule 2 (line 5) of the rule file needs an expr and exactly one of alert and record",
		},
		{
			"a group with no name", "groups:\n  - name: a\n    rules: []\n  - rules:\n      - {alert: A, expr: up}\n",
			"alertrules: group 2 (line 4) of the rule file has no name",
		},
		{
			"a null rule entry is skipped, as the ruler skips it", "groups:\n  - name: a\n    rules:\n      -\n      - {alert: A}\n",
			"alertrules: rule 1 (line 5) of the rule file needs an expr and exactly one of alert and record",
		},
		{
			"a null group entry is skipped", "groups:\n  - ~\n  - rules: [{alert: A, expr: up}]\n",
			"alertrules: group 1 (line 3) of the rule file has no name",
		},
		{
			"a dash alone on its line names the line the rule starts on", "groups:\n  - name: a\n    rules:\n      -\n        alert: A\n",
			"alertrules: rule 1 (line 5) of the rule file needs an expr and exactly one of alert and record",
		},
		{"a byte-order mark", "\xef\xbb\xbfgroups:\n  - name: [a]\n", shape + "line 2, column 11"},
		{"an invalid first byte", "\xff", "alertrules: the rule file is not YAML at byte 0"},
		{"an invalid byte after a byte-order mark", "\xef\xbb\xbfgroups: \xff\n", "alertrules: the rule file is not YAML at byte 11"},
		{"a stray low surrogate in UTF-16", "\xff\xfea\x00\n\x00\x00\xdc", "alertrules: the rule file is not YAML at byte 6"},
		{"an unknown key in the file", "groupz: []\n", shape + "line 1, column 1"},
		{"an unknown key in a group", "groups:\n  - name: a\n    rulez: []\n", shape + "line 3, column 5"},
		{"an unknown key in a rule", "groups:\n  - name: a\n    rules:\n      - {alert: A, exprr: up}\n", shape + "line 4, column 20"},
		{"a repeated key", "groups:\n  - name: a\n    rules:\n      - alert: A\n        alert: B\n        expr: up\n", shape + "line 5, column 9"},
		{"a value of the wrong type", "groups:\n  - name: [a]\n", shape + "line 2, column 11"},
		{"not YAML", "groups: [\n", "alertrules: the rule file is not YAML at line 2, column 1"},
		{"no alerting rule", "groups:\n  - name: a\n    rules:\n      - {record: r, expr: up}\n", "alertrules: the rule file holds no alerting rule"},
		{"an empty file", "", "alertrules: the rule file holds no alerting rule"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := filepath.Join(writeFiles(t, map[string]string{"r.yaml": tt.body}), "r.yaml")
			if r := run(t, func(tb testing.TB) { alertrules.Load(tb, p) }); r.fatal != tt.want {
				t.Errorf("fatal = %q, want %q", r.fatal, tt.want)
			}
		})
	}
	t.Run("a missing file", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "gone.yaml")
		if r := run(t, func(tb testing.TB) { alertrules.Load(tb, p) }); r.fatal != "alertrules: the rule file cannot be read: file does not exist" {
			t.Errorf("fatal = %q", r.fatal)
		}
	})
}
