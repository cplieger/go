package alertrules

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/health/v2"
)

// LogQL is the app under test.
type LogQL struct {
	// Released maps every alert name the file has shipped, as PromQL.Released.
	Released map[string]string
	// Unpaired maps an alert on one side only to the alert that covers it
	// on the other, when Alternative is set.
	Unpaired map[string]string
	// Lines are log lines as the app's own handler renders them: slogx's
	// handler at the app's format, written to a buffer, or a subprocess's
	// output, from the test runs that write every line a rule reads.
	Lines []string
	// Codes is the app's condition code list; nil for an app with no conditions.
	Codes health.Codes
	// Alternative is set when logql.yaml carries the same conditions as
	// promql.yaml.
	Alternative bool
}

// CheckLogQL reads dir/logql.yaml and checks each pipeline of each rule:
// its parser stage fits the rule's shape, its level filters are upper case,
// its code filters name listed codes, it selects one of app.Lines, and
// every label it groups by, formats from or unwraps comes from the stream
// selector or is a key the selected lines carry. Every label that the rule's
// texts read is one that its aggregations keep. It
// also checks Released and, with Alternative, the alert names against
// dir/promql.yaml. Each finding is one t.Errorf, naming the alert and the
// pipeline's position, never a line's text.
func CheckLogQL(t testing.TB, dir string, app LogQL) {
	t.Helper()
	rules, err := load(logqlRole, filepath.Join(dir, logqlRole.name))
	if err != nil {
		t.Fatalf("alertrules: %v", err)
	}
	if len(app.Lines) == 0 {
		t.Fatalf("alertrules: LogQL.Lines is empty; every rule must select a line")
	}
	var findings []string
	alerts := make([]string, 0, len(rules))
	for i := range rules {
		alerts = append(alerts, rules[i].Alert)
		findings = append(findings, checkLogRule(&rules[i].Rule, &app)...)
	}
	findings = append(findings, checkReleased(logqlRole, rules, app.Released)...)
	if !app.Alternative && len(app.Unpaired) > 0 {
		findings = append(findings, "LogQL.Unpaired is set while LogQL.Alternative is not")
	}
	if app.Alternative {
		other, err := load(promqlRole, filepath.Join(dir, promqlRole.name))
		if err != nil {
			t.Fatalf("alertrules: %v", err)
		}
		findings = append(findings, checkPaired(alerts, other, app.Unpaired)...)
	}
	for _, f := range findings {
		t.Errorf("alertrules: %s", f)
	}
}

// Matches reports whether a pipeline of the named alert of the LogQL rule
// file at path selects line, by the selection CheckLogQL applies.
func Matches(t testing.TB, path, alert, line string) bool {
	t.Helper()
	rules, err := load(anyRuleRole, path)
	if err != nil {
		t.Fatalf("alertrules: %v", err)
	}
	i := slices.IndexFunc(rules, func(r placedRule) bool { return r.Alert == alert })
	if i < 0 {
		t.Fatalf("alertrules: the rule file holds no alert of that name")
	}
	e, err := parseLogQL(rules[i].Expr)
	if err != nil {
		t.Fatalf("alertrules: %s: %v", rules[i].at, err)
	}
	pipes := pipelinesOf(e)
	if len(pipes) == 0 {
		t.Fatalf("alertrules: %s: its expr has no log pipeline", rules[i].at)
	}
	return slices.ContainsFunc(pipes, func(p placed) bool {
		_, ok := p.pipe.selects(line)
		return ok
	})
}

// placed is one pipeline in its expression: its range aggregation, whether
// that groups by, and every grouping label that applies to it. known is set
// when Loki knows from the grouping which labels the query reads, and kept are
// those it groups by.
type placed struct {
	pipe     *pipeline
	rangeOp  string
	grouping []string
	kept     []string
	rangeBy  bool
	known    bool
}

// summedOps are the range aggregations that Loki groups by the labels of the
// sum around them, before it adds up.
var summedOps = []string{"count_over_time", "rate", "bytes_over_time", "bytes_rate", "sum_over_time"}

func pipelinesOf(e logExpr) []placed {
	var out []placed
	var walk func(e logExpr, grouping []string, around *aggNode)
	walk = func(e logExpr, grouping []string, around *aggNode) {
		switch x := e.(type) {
		case *binaryNode:
			walk(x.left, grouping, nil)
			walk(x.right, grouping, nil)
		case *aggNode:
			walk(x.inner, append(slices.Clip(grouping), x.grouping...), x)
		case *rangeNode:
			p := placed{pipe: x.pipe, rangeOp: x.op, rangeBy: x.by, grouping: append(slices.Clip(grouping), x.grouping...)}
			if x.by {
				p.known, p.kept = true, x.grouping
			} else if x.grouping == nil && around != nil && around.op == "sum" && !around.without && slices.Contains(summedOps, x.op) {
				p.known, p.kept = true, around.grouping
			}
			out = append(out, p)
		}
	}
	walk(e, nil, nil)
	return out
}

func checkLogRule(r *Rule, app *LogQL) []string {
	e, err := parseLogQL(r.Expr)
	if err != nil {
		return []string{fmt.Sprintf("%s: expr is outside the LogQL the kit reads: %v", r.Alert, err)}
	}
	out := logTexts(r, e)
	for i, p := range pipelinesOf(e) {
		at := fmt.Sprintf("%s: pipeline %d", r.Alert, i+1)
		out = append(out, p.stages(at, app.Codes)...)
		var selected [][]map[string]string
		for _, line := range app.Lines {
			if trace, ok := p.pipe.selects(line); ok {
				selected = append(selected, trace)
			}
		}
		if len(selected) == 0 {
			out = append(out, at+" selects none of LogQL.Lines: the code no longer writes its line, or the test did not run the path that does")
			continue
		}
		out = append(out, p.fields(at, selected)...)
	}
	return out
}

// logTexts checks that the texts of a rule read only labels that the result of
// e has, as far as its grouping tells.
func logTexts(r *Rule, e logExpr) []string {
	read, err := labelsRead(r)
	if err != nil {
		return []string{r.Alert + ": a text of its labels or annotations is no template"}
	}
	has, known := resultLabels(e)
	var out []string
	for _, l := range read {
		if known && !slices.Contains(has, l) {
			out = append(out, fmt.Sprintf("%s: a text of its labels or annotations reads label %s, which its result does not have", r.Alert, l))
		}
	}
	return out
}

// keepingOps are the aggregations that pick or sort series and leave their
// labels alone.
var keepingOps = []string{opTopk, opBottomk, "sort", "sort_desc"}

// resultLabels are the labels that the result of e has at most; known is false
// where nothing limits them.
func resultLabels(e logExpr) (labels []string, known bool) {
	switch x := e.(type) {
	case *numberNode:
		return nil, true
	case *binaryNode:
		left, l := resultLabels(x.left)
		right, r := resultLabels(x.right)
		if _, number := x.left.(*numberNode); number {
			return right, r
		}
		if x.op == "or" {
			return append(slices.Clip(left), right...), l && r
		}
		return left, l
	case *aggNode:
		labels, known = resultLabels(x.inner)
		switch {
		case slices.Contains(keepingOps, x.op):
			return labels, known
		case x.without:
			return missing(labels, func(l string) bool { return slices.Contains(x.grouping, l) }), known
		}
		return x.grouping, true
	case *rangeNode:
		return x.grouping, x.by
	}
	return nil, false
}

// stages checks the pipeline's stages: one parser stage at most, named
// keys or a by grouping on the range in a state rule, no label filter after
// named keys, no logfmt keys that hold all the query reads, upper-case level
// filters and code filters naming listed codes.
func (p *placed) stages(at string, codes health.Codes) []string {
	var out []string
	var parser *parserStage
	for _, st := range p.pipe.stages {
		switch s := st.(type) {
		case *parserStage:
			if parser != nil {
				out = append(out, at+" has more than one parser stage")
			}
			parser = s
		case *labelFilter:
			if parser != nil && len(parser.keys) > 0 {
				out = append(out, fmt.Sprintf("%s filters labels after | %s with named keys, which Loki misreads once the query aggregates (grafana/loki#11334); filter the line before the parser instead", at, parser.kind))
			}
			out = append(out, labelValueFindings(at, s.expr, codes)...)
		}
	}
	if parser != nil && p.stopsEarly(parser) {
		out = append(out, at+" names in | logfmt every label the query reads, so Loki stops at the first of them that a line has and leaves the others empty; write | logfmt without names")
	}
	if p.state() && !p.rangeBy && (parser == nil || len(parser.keys) == 0) {
		out = append(out, at+" is a state rule, a last_over_time over unwrap, whose parser stage names no keys and whose range aggregation has no by grouping, so each line is its own series")
	}
	return out
}

// stopsEarly reports logfmt keys that hold every label the query reads. Loki
// 3.7.11 sets each named label to "" first, which counts as read, so the scan of
// a line ends at the first key it finds (LogfmtExpressionParser.Process). One key
// alone is read all the same, and a label of the stream is never counted.
func (p *placed) stopsEarly(parser *parserStage) bool {
	if !p.known || parser.kind != "logfmt" || len(parser.keys) < 2 {
		return false
	}
	reads := slices.Clone(p.kept)
	for _, st := range p.pipe.stages {
		switch s := st.(type) {
		case *unwrapStage:
			reads = append(reads, s.field)
		case *labelFormat:
			for _, d := range s.defs {
				reads = append(reads, d.inputs...)
			}
		}
	}
	return len(reads) > 0 && !slices.ContainsFunc(reads, func(label string) bool {
		return !slices.ContainsFunc(parser.keys, func(k parserKey) bool { return k.label == label }) ||
			slices.ContainsFunc(p.pipe.selector, func(m matcher) bool { return m.name == label })
	})
}

func (p *placed) state() bool {
	return p.rangeOp == opLastOverTime && slices.ContainsFunc(p.pipe.stages, func(s stage) bool {
		_, ok := s.(*unwrapStage)
		return ok
	})
}

func labelValueFindings(at string, e labelExpr, codes health.Codes) []string {
	switch x := e.(type) {
	case *labelBinary:
		return append(labelValueFindings(at, x.left, codes), labelValueFindings(at, x.right, codes)...)
	case *labelCompare:
		if x.numeric {
			return nil
		}
		switch x.name {
		case "level":
			if x.value != strings.ToUpper(x.value) {
				return []string{fmt.Sprintf("%s filters level on %q; slog renders levels upper case", at, x.value)}
			}
		case codeLabel:
			return codeFilterFindings(at, x, codes)
		}
	}
	return nil
}

func codeFilterFindings(at string, c *labelCompare, codes health.Codes) []string {
	values := []string{c.value}
	if c.re != nil {
		values = strings.Split(c.value, "|")
	}
	var out []string
	for _, v := range values {
		switch {
		case !literal(v):
			out = append(out, fmt.Sprintf("%s filters code by a pattern, %q, not a literal or an alternation of literals", at, c.value))
		case !slices.Contains(codes.Names(), v):
			out = append(out, fmt.Sprintf("%s filters code %s, which is not in LogQL.Codes", at, v))
		}
	}
	return out
}

// fields checks that every label the pipeline groups by, formats from or
// unwraps comes from the stream selector, an earlier label_format stage or
// the parser stage, and is a key of the selected lines: a label_format
// input as its stage began, the others as the pipeline ends. selected holds
// each selected line's trace from pipeline.selects.
func (p *placed) fields(at string, selected [][]map[string]string) []string {
	src := &sources{at: at}
	for _, m := range p.pipe.selector {
		src.stream = append(src.stream, m.name)
	}
	var out []string
	unwrapped := ""
	for i, st := range p.pipe.stages {
		switch s := st.(type) {
		case *parserStage:
			src.parser = s
		case *labelFormat:
			out = append(out, src.format(s, column(selected, i))...)
		case *unwrapStage:
			unwrapped = s.field
		}
	}
	ended := column(selected, len(p.pipe.stages))
	for _, label := range p.grouping {
		out = append(out, src.someLine(label, ended)...)
	}
	if unwrapped != "" {
		out = append(out, src.unwrap(unwrapped, ended)...)
	}
	return out
}

// sources are the places a pipeline's label can come from, as far as the
// stages read so far.
type sources struct {
	parser          *parserStage
	at              string
	stream, defined []string
}

// column is each trace's labels as stage i began.
func column(traces [][]map[string]string, i int) []map[string]string {
	out := make([]map[string]string, len(traces))
	for j, trace := range traces {
		out[j] = trace[i]
	}
	return out
}

// format checks a label_format stage's inputs against began, the labels as
// the stage began, then records the names it defines.
func (s *sources) format(f *labelFormat, began []map[string]string) []string {
	var out []string
	for _, d := range f.defs {
		for _, in := range d.inputs {
			out = append(out, s.someLine(in, began)...)
		}
	}
	for _, d := range f.defs {
		s.defined = append(s.defined, d.name)
	}
	return out
}

// given reports a label no source can give, or whether the stream gives
// it; a label it neither refuses nor accepts comes from a label_format
// stage or the parser stage, and so from the selected lines.
func (s *sources) given(label string) (problem string, fixed bool) {
	switch {
	case slices.Contains(s.stream, label):
		return "", true
	case slices.Contains(s.defined, label):
		return "", false
	case s.parser == nil:
		return fmt.Sprintf("%s reads label %s, which no stream matcher, label_format stage or parser stage gives", s.at, label), false
	case len(s.parser.keys) > 0 && !slices.ContainsFunc(s.parser.keys, func(k parserKey) bool { return k.label == label }):
		return fmt.Sprintf("%s reads label %s, which | %s does not name", s.at, label, s.parser.kind), false
	}
	return "", false
}

func carried(labels []map[string]string, label string) bool {
	return slices.ContainsFunc(labels, func(l map[string]string) bool { _, has := l[label]; return has })
}

// someLine checks a grouping label or a template input: given, and a key
// of at least one of labels unless the stream gives it.
func (s *sources) someLine(label string, labels []map[string]string) []string {
	problem, fixed := s.given(label)
	switch {
	case problem != "":
		return []string{problem}
	case !fixed && !carried(labels, label):
		return []string{fmt.Sprintf("%s reads label %s, which no selected line carries", s.at, label)}
	}
	return nil
}

// unwrap checks the unwrapped field: given, and a number in every one of
// labels, since Loki unwraps the value as a float.
func (s *sources) unwrap(field string, labels []map[string]string) []string {
	problem, fixed := s.given(field)
	if problem != "" {
		return []string{problem}
	}
	if fixed && !carried(labels, field) {
		return nil
	}
	for _, l := range labels {
		v, has := l[field]
		if _, err := strconv.ParseFloat(v, 64); !has || err != nil {
			return []string{fmt.Sprintf("%s unwraps %s, which a selected line lacks or does not hold as a number", s.at, field)}
		}
	}
	return nil
}

// checkPaired holds the LogQL file's alert names to promql.yaml's: each
// alert on one side only is an Unpaired key whose value is an alert on the
// other side.
func checkPaired(logAlerts []string, promRules []placedRule, unpaired map[string]string) []string {
	promAlerts := make([]string, 0, len(promRules))
	for i := range promRules {
		promAlerts = append(promAlerts, promRules[i].Alert)
	}
	var out []string
	for _, a := range logAlerts {
		if _, ok := unpaired[a]; ok && slices.Contains(promAlerts, a) {
			out = append(out, fmt.Sprintf("Unpaired lists %s, which both files hold", a))
		}
	}
	out = append(out, oneSided(logAlerts, promAlerts, "logql.yaml", "promql.yaml", unpaired)...)
	out = append(out, oneSided(promAlerts, logAlerts, "promql.yaml", "logql.yaml", unpaired)...)
	for _, a := range sortedKeys(unpaired) {
		if !slices.Contains(logAlerts, a) && !slices.Contains(promAlerts, a) {
			out = append(out, fmt.Sprintf("Unpaired lists %s, which neither file holds", a))
		}
	}
	return out
}

// oneSided checks each alert of file that other lacks: an Unpaired key
// whose value is an alert of other.
func oneSided(alerts, other []string, file, otherFile string, unpaired map[string]string) []string {
	var out []string
	for _, a := range alerts {
		if slices.Contains(other, a) {
			continue
		}
		cover, ok := unpaired[a]
		switch {
		case !ok:
			out = append(out, fmt.Sprintf("%s holds %s and %s does not; name it in Unpaired with the alert that covers it", file, a, otherFile))
		case !slices.Contains(other, cover):
			out = append(out, fmt.Sprintf("Unpaired maps %s to %s, which is not an alert in %s", a, cover, otherFile))
		}
	}
	return out
}
