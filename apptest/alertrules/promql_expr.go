package alertrules

import (
	"slices"
	"strings"

	"github.com/VictoriaMetrics/metricsql"
)

// step is one node above a selector: the node and which of its arguments
// leads down to the selector (0 is a binary operator's left side).
type step struct {
	expr metricsql.Expr
	arg  int
}

// selector is one series selector and its path from the expression's root.
type selector struct {
	m    *metricsql.MetricExpr
	path []step
}

func selectorsOf(e metricsql.Expr) []selector {
	var out []selector
	var walk func(e metricsql.Expr, path []step)
	walk = func(e metricsql.Expr, path []step) {
		down := func(child metricsql.Expr, arg int) {
			walk(child, append(slices.Clip(path), step{expr: e, arg: arg}))
		}
		switch x := e.(type) {
		case *metricsql.MetricExpr:
			out = append(out, selector{m: x, path: path})
		case *metricsql.RollupExpr:
			down(x.Expr, 0)
		case *metricsql.FuncExpr:
			for i, a := range x.Args {
				down(a, i)
			}
		case *metricsql.AggrFuncExpr:
			for i, a := range x.Args {
				down(a, i)
			}
		case *metricsql.BinaryOpExpr:
			down(x.Left, 0)
			down(x.Right, 1)
		}
	}
	walk(e, nil)
	return out
}

// metricName is the selector's metric name when every matcher group names
// it by =.
func metricName(m *metricsql.MetricExpr) (string, bool) {
	name := ""
	for _, group := range m.LabelFilterss {
		if len(group) == 0 || group[0].Label != "__name__" || group[0].IsRegexp || group[0].IsNegative {
			return "", false
		}
		if name != "" && group[0].Value != name {
			return "", false
		}
		name = group[0].Value
	}
	return name, name != ""
}

// groupingOf returns every label an aggregation or a binary operator's
// modifiers name, and the labels label_replace, label_join and
// count_values define.
func groupingOf(e metricsql.Expr) (grouping, defined []string) {
	var walk func(e metricsql.Expr)
	walk = func(e metricsql.Expr) {
		switch x := e.(type) {
		case *metricsql.RollupExpr:
			walk(x.Expr)
		case *metricsql.FuncExpr:
			defined = append(defined, definedLabel(x.Name, x.Args, 1, "label_replace", "label_join")...)
			for _, a := range x.Args {
				walk(a)
			}
		case *metricsql.AggrFuncExpr:
			grouping = append(grouping, x.Modifier.Args...)
			defined = append(defined, definedLabel(x.Name, x.Args, 0, "count_values")...)
			for _, a := range x.Args {
				walk(a)
			}
		case *metricsql.BinaryOpExpr:
			grouping = append(grouping, x.GroupModifier.Args...)
			grouping = append(grouping, x.JoinModifier.Args...)
			walk(x.Left)
			walk(x.Right)
		}
	}
	walk(e)
	return grouping, defined
}

// definedLabel is the label a call to one of funcs names in its string
// argument at arg.
func definedLabel(name string, args []metricsql.Expr, arg int, funcs ...string) []string {
	if !slices.ContainsFunc(funcs, func(f string) bool { return strings.EqualFold(f, name) }) || len(args) <= arg {
		return nil
	}
	if s, ok := args[arg].(*metricsql.StringExpr); ok {
		return []string{s.S}
	}
	return nil
}

// filtered reports whether a condition selector meets a comparison that
// drops 0 on its way up, passing only through max, min and the
// max, min and last _over_time functions; otherwise it names what the
// selector reached first, in lower case, from metricsql's own names of the
// functions, aggregations and operators it parses: its parser lowers an
// aggregation's and an operator's, and a function's is lowered here. Over a
// 0/1 family those keep the value 0 or 1, so == 1, > 0 and != 0 each mean
// active.
func filtered(path []step) (string, bool) {
	for _, st := range slices.Backward(path) {
		switch x := st.expr.(type) {
		case *metricsql.RollupExpr:
			continue
		case *metricsql.AggrFuncExpr:
			if n := strings.ToLower(x.Name); n == "max" || n == "min" {
				continue
			}
			return x.Name, false
		case *metricsql.FuncExpr:
			switch n := strings.ToLower(x.Name); n {
			case "max_over_time", "min_over_time", opLastOverTime:
				continue
			default:
				return n, false
			}
		case *metricsql.BinaryOpExpr:
			n, ok := x.Right.(*metricsql.NumberExpr)
			if st.arg == 0 && ok && !x.Bool && dropsZero(x.Op, n.N) {
				return "", true
			}
			return x.Op, false
		}
		return "an operator", false
	}
	return "the rule's result", false
}

func dropsZero(op string, n float64) bool {
	switch op {
	case "==":
		return n == 1
	case ">", "!=":
		return n == 0
	}
	return false
}

// inhibits reports whether the selector sits on the right of an unless,
// where it can only silence the alert.
func inhibits(path []step) bool {
	return slices.ContainsFunc(path, func(s step) bool {
		b, ok := s.expr.(*metricsql.BinaryOpExpr)
		return ok && s.arg == 1 && strings.EqualFold(b.Op, "unless")
	})
}

// keepsLabel reports whether the selector's label survives to the rule's
// result, by PromQL's rules for which labels an aggregation, a function
// and a binary operator keep.
func keepsLabel(path []step, label string) bool {
	for _, st := range slices.Backward(path) {
		var keeps bool
		switch x := st.expr.(type) {
		case *metricsql.RollupExpr:
			keeps = true
		case *metricsql.FuncExpr:
			switch strings.ToLower(x.Name) {
			case "absent", "absent_over_time", "scalar", "vector":
			default:
				keeps = true
			}
		case *metricsql.AggrFuncExpr:
			keeps = aggrKeeps(x, label)
		case *metricsql.BinaryOpExpr:
			keeps = binaryKeeps(x, st.arg, label)
		}
		if !keeps {
			return false
		}
	}
	return true
}

func aggrKeeps(x *metricsql.AggrFuncExpr, label string) bool {
	switch strings.ToLower(x.Name) {
	case opTopk, opBottomk, "limitk":
		return true
	}
	switch strings.ToLower(x.Modifier.Op) {
	case "by":
		return slices.Contains(x.Modifier.Args, label)
	case "without":
		return !slices.Contains(x.Modifier.Args, label)
	}
	return false
}

// binaryKeeps applies PromQL's result labels: a set operator keeps the
// left side's (or each side's, for or), a one-to-one match drops what
// ignoring lists or keeps only what on lists, and a group_left or
// group_right match keeps the many side's labels and those it includes.
func binaryKeeps(x *metricsql.BinaryOpExpr, arg int, label string) bool {
	other := x.Left
	if arg == 0 {
		other = x.Right
	}
	if len(selectorsOf(other)) == 0 {
		return true
	}
	switch strings.ToLower(x.Op) {
	case "or":
		return true
	case "and", "unless":
		return arg == 0
	}
	listed := slices.Contains(x.GroupModifier.Args, label)
	matching := listed
	if !strings.EqualFold(x.GroupModifier.Op, "on") {
		matching = !listed
	}
	many := -1
	switch strings.ToLower(x.JoinModifier.Op) {
	case "group_left":
		many = 0
	case "group_right":
		many = 1
	}
	switch {
	case many < 0:
		return matching
	case arg == many:
		return true
	}
	return matching || slices.Contains(x.JoinModifier.Args, label)
}
