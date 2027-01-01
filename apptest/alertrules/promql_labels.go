package alertrules

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/VictoriaMetrics/metricsql"
)

// has reports that a series of f can have label.
func (f *family) has(label string) bool {
	switch {
	case slices.Contains(scrapeLabels, label), slices.Contains(f.labels, label):
		return true
	case label == "le":
		return f.bucket
	case label == "quantile":
		return f.summary
	}
	return false
}

// carries reports that a series of e can have label. It answers true where it
// cannot know, as for a family the page does not serve, so a finding that
// rests on false is certain.
func (c *promChecker) carries(e metricsql.Expr, label string) bool {
	switch x := e.(type) {
	case *metricsql.MetricExpr:
		name, _ := metricName(x)
		f, ok := c.page[name]
		return !ok || f.has(label)
	case *metricsql.RollupExpr:
		return c.carries(x.Expr, label)
	case *metricsql.FuncExpr:
		return c.funcCarries(x, label)
	case *metricsql.AggrFuncExpr:
		in := operand(x)
		return slices.Contains(definedLabel(x.Name, x.Args, 0, "count_values"), label) ||
			in != nil && aggrKeeps(x, label) && c.carries(in, label)
	case *metricsql.BinaryOpExpr:
		return binaryKeeps(x, 0, label) && c.carries(x.Left, label) || binaryKeeps(x, 1, label) && c.carries(x.Right, label)
	case *metricsql.NumberExpr, *metricsql.StringExpr:
		return false
	}
	return true
}

// operand is what x aggregates, its last argument: topk, quantile and
// count_values have a parameter before it.
func operand(x *metricsql.AggrFuncExpr) metricsql.Expr {
	if len(x.Args) == 0 {
		return nil
	}
	return x.Args[len(x.Args)-1]
}

func (c *promChecker) funcCarries(x *metricsql.FuncExpr, label string) bool {
	switch strings.ToLower(x.Name) {
	case "absent", opAbsentOverTime:
		return len(x.Args) == 1 && absentGives(x.Args[0], label)
	case "scalar", opVector:
		return false
	case "histogram_quantile", "histogram_fraction":
		if label == "le" {
			return false
		}
	}
	return slices.Contains(definedLabel(x.Name, x.Args, 1, "label_replace", "label_join"), label) ||
		slices.ContainsFunc(x.Args, func(a metricsql.Expr) bool { return c.carries(a, label) })
}

// absentGives reports that absent over e has label: it takes each label that
// one = matcher of a plain selector names, and no other.
func absentGives(e metricsql.Expr, label string) bool {
	if r, ok := e.(*metricsql.RollupExpr); ok {
		e = r.Expr
	}
	m, ok := e.(*metricsql.MetricExpr)
	if !ok || len(m.LabelFilterss) != 1 {
		return false
	}
	gives := false
	for _, f := range m.LabelFilterss[0] {
		if f.Label == label {
			if gives || f.IsRegexp || f.IsNegative || f.Value == "" {
				return false
			}
			gives = true
		}
	}
	return gives
}

// operators finds the labels that an aggregation or a match of two sides in e
// names and that are not there, each once.
func (c *promChecker) operators(e metricsql.Expr) (grouped, matched []string) {
	metricsql.VisitAll(e, func(e metricsql.Expr) {
		switch x := e.(type) {
		case *metricsql.AggrFuncExpr:
			if in := operand(x); in != nil {
				grouped = append(grouped, missing(x.Modifier.Args, func(l string) bool { return c.carries(in, l) })...)
			}
		case *metricsql.BinaryOpExpr:
			matched = append(matched, c.unmatched(x)...)
		}
	})
	return once(grouped), once(matched)
}

// unmatched are the labels of x's on that one side does not have, those of
// its ignoring that neither has, and those that its group_left or group_right
// takes from a side without them.
func (c *promChecker) unmatched(x *metricsql.BinaryOpExpr) []string {
	on, one := strings.EqualFold(x.GroupModifier.Op, "on"), x.Right
	if strings.EqualFold(x.JoinModifier.Op, "group_right") {
		one = x.Left
	}
	out := missing(x.GroupModifier.Args, func(l string) bool {
		left, right := c.carries(x.Left, l), c.carries(x.Right, l)
		return left && right || !on && (left || right)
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
	grouped, matched := c.operators(e)
	say(grouped, "its expr groups by a label that what it groups does not have",
		"its expr groups by # labels that what it groups does not have")
	say(matched, "its expr matches two sides by a label that is not there",
		"its expr matches two sides by # labels that are not there")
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
		name, _ := metricName(m)
		f := c.page[name] // declares no label when the page does not serve it
		has := make([]string, 0, len(m.LabelFilterss[0]))
		for _, l := range m.LabelFilterss[0][1:] {
			has = append(has, l.Label)
		}
		lacks := missing(f.labels, func(l string) bool { return slices.Contains(has, l) })
		if more := missing(has, f.has); len(lacks) > 0 && len(more) > 0 {
			out = append(out, fmt.Sprintf("%s has a label that %s does not declare in place of one that it does", at, name))
		}
	}
	return out
}
