package alertrules

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/VictoriaMetrics/metricsql"
)

// has reports that a series of f can have label. A scrape renames a job or an
// instance of the app's own, and the metric's name counts as a label.
func (f *family) has(label string) bool {
	switch label {
	case "__name__":
		return true
	case "le":
		return f.bucket || slices.Contains(f.labels, label)
	case "quantile":
		return f.summary || slices.Contains(f.labels, label)
	}
	if own, ok := strings.CutPrefix(label, "exported_"); ok && slices.Contains(scrapeLabels, own) {
		return slices.Contains(f.labels, own)
	}
	return slices.Contains(scrapeLabels, label) || slices.Contains(f.labels, label)
}

// carries reports that a series of e can have label: a node makes it, or lets
// it pass from one of its parts. It is true for a family the page does not
// serve, which has a finding of its own.
func (c *promChecker) carries(e metricsql.Expr, label string) bool {
	var parts []metricsql.Expr
	switch x := e.(type) {
	case *metricsql.MetricExpr:
		name, _ := metricName(x)
		f, ok := c.page[name]
		return !ok || f.has(label)
	case *metricsql.RollupExpr:
		parts = []metricsql.Expr{x.Expr}
	case *metricsql.FuncExpr:
		parts = x.Args
	case *metricsql.AggrFuncExpr:
		parts = x.Args
	case *metricsql.BinaryOpExpr:
		parts = []metricsql.Expr{x.Left, x.Right}
	}
	if makes(e, label) {
		return true
	}
	for i, part := range parts {
		if passes(e, i, label) && c.carries(part, label) {
			return true
		}
	}
	return false
}

// makes reports that e gives its result label by itself.
func makes(e metricsql.Expr, label string) bool {
	switch x := e.(type) {
	case *metricsql.AggrFuncExpr:
		return slices.Contains(definedLabel(x.Name, x.Args, 0, "count_values"), label)
	case *metricsql.FuncExpr:
		if n := strings.ToLower(x.Name); n == "absent" || n == opAbsentOverTime {
			return len(x.Args) == 1 && absentGives(x.Args[0], label)
		}
		return slices.Contains(definedLabel(x.Name, x.Args, 1, opLabelReplace, opLabelJoin), label)
	}
	return false
}

// absentGives reports that absent over e has label. It takes the labels from
// the = matchers of a plain selector, and a second matcher on a label takes the
// label away again.
func absentGives(e metricsql.Expr, label string) bool {
	if r, ok := e.(*metricsql.RollupExpr); ok {
		e = r.Expr
	}
	m, ok := e.(*metricsql.MetricExpr)
	if !ok || len(m.LabelFilterss) != 1 {
		return false
	}
	gives, equal := false, false
	for _, f := range m.LabelFilterss[0] {
		if f.Label == label {
			gives = !equal && !f.IsRegexp && !f.IsNegative && f.Value != ""
			equal = equal || !f.IsRegexp && !f.IsNegative
		}
	}
	return gives
}

// misnamed are the labels that an expression names and that are not there, each
// once: in a by or without, in a match of two sides, and as what label_replace
// or label_join reads.
type misnamed struct{ grouped, matched, rewritten []string }

func (c *promChecker) misnamedIn(e metricsql.Expr) misnamed {
	var m misnamed
	metricsql.VisitAll(e, func(e metricsql.Expr) {
		switch x := e.(type) {
		case *metricsql.AggrFuncExpr:
			m.grouped = append(m.grouped, missing(x.Modifier.Args, func(l string) bool { return makes(x, l) || c.anyCarries(x.Args, l) })...)
		case *metricsql.BinaryOpExpr:
			m.matched = append(m.matched, c.unmatched(x)...)
		case *metricsql.FuncExpr:
			m.rewritten = append(m.rewritten, missing(rewrites(x), func(l string) bool { return c.anyCarries(x.Args, l) })...)
		}
	})
	return misnamed{grouped: once(m.grouped), matched: once(m.matched), rewritten: once(m.rewritten)}
}

func (c *promChecker) anyCarries(parts []metricsql.Expr, label string) bool {
	return slices.ContainsFunc(parts, func(e metricsql.Expr) bool { return c.carries(e, label) })
}

// rewrites are the labels whose values x puts into another one. A label_replace
// without a $ in its text only asks whether the value matches, as the usual way
// to fill an empty label does.
func rewrites(x *metricsql.FuncExpr) []string {
	var texts []string
	for _, a := range x.Args {
		if s, ok := a.(*metricsql.StringExpr); ok {
			texts = append(texts, s.S)
		}
	}
	switch n := strings.ToLower(x.Name); {
	case n == opLabelReplace && len(texts) == 4 && strings.Contains(texts[1], "$"):
		return texts[2:3]
	case n == opLabelJoin && len(texts) > 2:
		return texts[2:]
	}
	return nil
}

// unmatched are the labels of x's on that one side does not have, those of
// its ignoring that neither has, and those that its group_left or group_right
// takes from a side without them. An or has use for an on label of one side: it
// adds what the left side has no match for.
func (c *promChecker) unmatched(x *metricsql.BinaryOpExpr) []string {
	both, one := strings.EqualFold(x.GroupModifier.Op, "on") && !strings.EqualFold(x.Op, "or"), x.Right
	if strings.EqualFold(x.JoinModifier.Op, "group_right") {
		one = x.Left
	}
	out := missing(x.GroupModifier.Args, func(l string) bool {
		left, right := c.carries(x.Left, l), c.carries(x.Right, l)
		return left && right || !both && (left || right)
	})
	return append(out, missing(x.JoinModifier.Args, func(l string) bool { return c.carries(one, l) })...)
}

// missing are the labels that are not there.
func missing(labels []string, there func(label string) bool) []string {
	return slices.DeleteFunc(slices.Clone(labels), there)
}

func once(labels []string) []string {
	slices.Sort(labels)
	return slices.Compact(labels)
}

// labelFindings are the findings of a rule about labels that are not there, in
// its expr and in its texts.
func (c *promChecker) labelFindings(r *placedRule, e metricsql.Expr) []string {
	var out []string
	say := func(labels []string, one, many string) {
		if n := len(labels); n == 1 {
			out = append(out, string(r.at)+": "+one)
		} else if n > 1 {
			out = append(out, string(r.at)+": "+strings.Replace(many, "#", strconv.Itoa(n), 1))
		}
	}
	m := c.misnamedIn(e)
	say(m.grouped, "its by or without names a label that what it groups does not have",
		"its by or without names # labels that what it groups does not have")
	say(m.matched, "a match of two sides names a label that a side does not have",
		"its matches of two sides name # labels that a side does not have")
	say(m.rewritten, "its label_replace or label_join reads a label that is not there",
		"its label_replace and label_join read # labels that are not there")
	read, err := labelsRead(&r.Rule)
	if err != nil {
		return append(out, string(r.at)+": a text of its labels or annotations is no template")
	}
	say(missing(read, func(l string) bool { return c.carries(e, l) }), "a text of its labels or annotations reads a label that its result does not have",
		"the texts of its labels and annotations read # labels that its result does not have")
	return out
}

// inputSeries finds each input series of the promtool file that lacks a label
// its family declares and has one that it does not declare, as after a change
// of the label's name. A label more is no fault by itself, since a scrape can
// add labels of its own, and a label less is the same as an empty one. A
// series of a family the page does not serve is left alone.
func (c *promChecker) inputSeries(all []inputSeries) []string {
	var out []string
	for _, s := range all {
		at := fmt.Sprintf("%s: the input series on line %d", promtoolRole.name, s.line)
		e, err := metricsql.Parse(s.text)
		m, ok := e.(*metricsql.MetricExpr)
		if err != nil || !ok {
			out = append(out, at+" does not parse as a series")
			continue
		}
		name, ok := metricName(m)
		f, served := c.page[name]
		if !ok || !served {
			continue
		}
		has := make([]string, 0, len(m.LabelFilterss[0]))
		for _, l := range m.LabelFilterss[0][1:] {
			has = append(has, l.Label)
		}
		lacks := missing(f.labels, func(l string) bool {
			return slices.Contains(has, l) || slices.Contains(has, "exported_"+l) || name == c.cond && l == "id" // empty for a code without a subject
		})
		if more := missing(has, f.has); len(lacks) > 0 && len(more) > 0 {
			out = append(out, fmt.Sprintf("%s has a label that %s does not declare in place of one that it does", at, name))
		}
	}
	return out
}
