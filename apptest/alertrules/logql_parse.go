package alertrules

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/template"
)

// logExpr is a node of a LogQL metric query: *binaryNode, *numberNode,
// *aggNode or *rangeNode.
type logExpr any

type binaryNode struct {
	left, right logExpr
	op          string
}

type numberNode struct{}

// aggNode is an outer aggregation: sum, max and the others over a metric
// query.
type aggNode struct {
	inner    logExpr
	op       string
	grouping []string
	without  bool
}

// rangeNode is a range aggregation over one log pipeline; by is set when
// its grouping is by, not without.
type rangeNode struct {
	pipe     *pipeline
	op       string
	grouping []string
	by       bool
}

type pipeline struct {
	selector []matcher
	stages   []stage
}

type matcher struct{ name, op, value string }

// stage is one pipeline stage: *lineFilter, *parserStage, *labelFilter,
// *labelFormat or *unwrapStage.
type stage any

type lineFilter struct {
	res    []*regexp.Regexp
	op     string
	values []string
}

type parserStage struct {
	kind string
	keys []parserKey
}

// parserKey is one named key: the label it sets and the line key or JSON
// path it reads.
type parserKey struct{ label, from string }

type labelFilter struct{ expr labelExpr }

// labelExpr is *labelBinary or *labelCompare.
type labelExpr any

type labelBinary struct {
	left, right labelExpr
	or          bool
}

type labelCompare struct {
	re       *regexp.Regexp
	name, op string
	value    string
	number   float64
	numeric  bool
}

type labelFormat struct{ defs []labelDef }

// labelDef is one label_format assignment: a template, or a rename when
// rename is set.
type labelDef struct {
	tmpl         *template.Template
	name, source string
	inputs       []string
	rename       bool
}

type unwrapStage struct{ field string }

// rangeOps and aggOps are the LogQL functions the reader accepts.
var (
	rangeOps = []string{
		"count_over_time", "rate", "bytes_over_time", "bytes_rate", opAbsentOverTime,
		"sum_over_time", "avg_over_time", "max_over_time", "min_over_time", "first_over_time",
		opLastOverTime, "stdvar_over_time", "stddev_over_time", "quantile_over_time", "rate_counter",
	}
	aggOps = []string{"sum", "avg", "min", "max", "count", "stddev", "stdvar", opTopk, opBottomk, "sort", "sort_desc"}
)

const (
	opAbsentOverTime = "absent_over_time"
	opLastOverTime   = "last_over_time"
	opTopk           = "topk"
	opBottomk        = "bottomk"

	// Of PromQL alone.
	opVector       = "vector"
	opLabelReplace = "label_replace"
	opLabelJoin    = "label_join"
)

// binaryPrecedence is PromQL's, which LogQL shares.
var binaryPrecedence = map[string]int{
	"or": 1, "and": 2, "unless": 2,
	"==": 3, "!=": 3, ">": 3, ">=": 3, "<": 3, "<=": 3,
	"+": 4, "-": 4, "*": 5, "/": 5, "%": 5, "^": 6,
}

type logParser struct {
	toks []token
	i    int
}

// parseError carries a parse failure up through panic to parseLogQL.
type parseError struct{ err error }

func (p *logParser) fail(format string, args ...any) {
	panic(parseError{fmt.Errorf("offset %d: %s", p.peek().pos, fmt.Sprintf(format, args...))})
}

func (p *logParser) peek() token { return p.toks[p.i] }

func (p *logParser) next() token {
	t := p.toks[p.i]
	if t.kind != tokEOF {
		p.i++
	}
	return t
}

func (p *logParser) is(kind tokenKind, text string) bool {
	t := p.peek()
	return t.kind == kind && t.text == text
}

func (p *logParser) expect(text string) {
	if !p.is(tokOp, text) {
		p.fail("want %q, found %q", text, p.peek().text)
	}
	p.next()
}

func (p *logParser) ident() string {
	t := p.next()
	if t.kind != tokIdent {
		p.fail("want a name, found %q", t.text)
	}
	return t.text
}

func (p *logParser) str() string {
	t := p.next()
	if t.kind != tokString {
		p.fail("want a string, found %q", t.text)
	}
	return t.text
}

// parseLogQL parses the subset of LogQL shipped rule files use. An
// expression outside it is an error, so nothing passes unread.
func parseLogQL(s string) (e logExpr, err error) {
	toks, err := lex(s)
	if err != nil {
		return nil, err
	}
	p := &logParser{toks: toks}
	defer func() {
		if r := recover(); r != nil {
			pe, ok := r.(parseError)
			if !ok {
				panic(r)
			}
			e, err = nil, pe.err
		}
	}()
	e = p.binary(1)
	if p.peek().kind != tokEOF {
		p.fail("unexpected %q", p.peek().text)
	}
	return e, nil
}

func (p *logParser) binaryOp() (op string, prec int, ok bool) {
	t := p.peek()
	if t.kind != tokOp && t.kind != tokIdent {
		return "", 0, false
	}
	prec, ok = binaryPrecedence[t.text]
	return t.text, prec, ok
}

func (p *logParser) binary(minPrec int) logExpr {
	left := p.unary()
	for {
		op, prec, ok := p.binaryOp()
		if !ok || prec < minPrec {
			return left
		}
		p.next()
		if p.is(tokIdent, "bool") {
			p.next()
		}
		if t := p.peek(); t.kind == tokIdent && slices.Contains([]string{"on", "ignoring", "group_left", "group_right"}, t.text) {
			p.fail("%s on a binary operator is outside the subset", t.text)
		}
		next := prec + 1
		if op == "^" {
			next = prec
		}
		left = &binaryNode{left: left, right: p.binary(next), op: op}
	}
}

func (p *logParser) unary() logExpr {
	if p.is(tokOp, "-") {
		p.next()
		p.number()
		return &numberNode{}
	}
	return p.primary()
}

func (p *logParser) number() {
	t := p.next()
	if _, err := strconv.ParseFloat(t.text, 64); t.kind != tokNumber || err != nil {
		p.fail("want a number, found %q", t.text)
	}
}

func (p *logParser) primary() logExpr {
	t := p.peek()
	switch {
	case t.kind == tokNumber:
		p.number()
		return &numberNode{}
	case p.is(tokOp, "("):
		p.next()
		e := p.binary(1)
		p.expect(")")
		return e
	case t.kind == tokIdent && slices.Contains(rangeOps, t.text):
		return p.rangeAgg()
	case t.kind == tokIdent && slices.Contains(aggOps, t.text):
		return p.agg()
	}
	p.fail("want a metric query, found %q", t.text)
	return nil
}

// grouping reads an optional by or without clause; by reports which.
func (p *logParser) grouping() (labels []string, by bool) {
	if !p.is(tokIdent, "by") && !p.is(tokIdent, "without") {
		return nil, false
	}
	by = p.next().text == "by"
	p.expect("(")
	labels = []string{}
	for !p.is(tokOp, ")") {
		labels = append(labels, p.ident())
		if !p.is(tokOp, ",") {
			break
		}
		p.next()
	}
	p.expect(")")
	return labels, by
}

func (p *logParser) agg() logExpr {
	n := &aggNode{op: p.ident()}
	before, by := p.grouping()
	n.grouping, n.without = before, before != nil && !by
	p.expect("(")
	if n.op == opTopk || n.op == opBottomk {
		p.number()
		p.expect(",")
	}
	n.inner = p.binary(1)
	p.expect(")")
	after, by := p.grouping()
	n.grouping, n.without = append(n.grouping, after...), n.without || after != nil && !by
	return n
}

func (p *logParser) rangeAgg() logExpr {
	n := &rangeNode{op: p.ident()}
	p.expect("(")
	if n.op == "quantile_over_time" {
		p.number()
		p.expect(",")
	}
	n.pipe = p.pipeline()
	p.expect("[")
	p.next()
	p.expect("]")
	if p.is(tokIdent, "offset") {
		p.next()
		p.next()
	}
	p.expect(")")
	n.grouping, n.by = p.grouping()
	return n
}

func (p *logParser) pipeline() *pipeline {
	pl := &pipeline{selector: p.selector()}
	for {
		t := p.peek()
		switch {
		case t.kind == tokOp && slices.Contains([]string{"|=", "!=", "|~", "!~"}, t.text):
			pl.stages = append(pl.stages, p.lineFilter())
		case p.is(tokOp, "|"):
			p.next()
			pl.stages = append(pl.stages, p.stage())
		default:
			return pl
		}
	}
}

func (p *logParser) selector() []matcher {
	p.expect("{")
	var out []matcher
	for !p.is(tokOp, "}") {
		m := matcher{name: p.ident(), op: p.next().text}
		if !slices.Contains([]string{"=", "!=", "=~", "!~"}, m.op) {
			p.fail("a stream matcher's operator is =, !=, =~ or !~, not %q", m.op)
		}
		m.value = p.str()
		if m.op == "=~" || m.op == "!~" {
			p.anchored(m.value)
		}
		out = append(out, m)
		if !p.is(tokOp, ",") {
			break
		}
		p.next()
	}
	p.expect("}")
	return out
}

func (p *logParser) lineFilter() stage {
	f := &lineFilter{op: p.next().text}
	for {
		v := p.str()
		f.values = append(f.values, v)
		if f.op == "|~" || f.op == "!~" {
			re, err := regexp.Compile(v)
			if err != nil {
				p.fail("line filter %q: %v", v, err)
			}
			f.res = append(f.res, re)
		}
		if !p.is(tokIdent, "or") || p.toks[p.i+1].kind != tokString {
			return f
		}
		p.next()
	}
}

func (p *logParser) stage() stage {
	t := p.peek()
	switch {
	case p.is(tokIdent, "logfmt") || p.is(tokIdent, "json"):
		return p.parserStage()
	case p.is(tokIdent, "label_format"):
		return p.labelFormat()
	case p.is(tokIdent, "unwrap"):
		p.next()
		field := p.ident()
		if p.is(tokOp, "(") {
			p.fail("unwrap %s(...) is outside the subset", field)
		}
		return &unwrapStage{field: field}
	case t.kind == tokIdent && p.toks[p.i+1].kind == tokOp && compareOps[p.toks[p.i+1].text], p.is(tokOp, "("):
		return &labelFilter{expr: p.labelOr()}
	}
	p.fail("stage %q is outside the subset", t.text)
	return nil
}

func (p *logParser) parserStage() stage {
	s := &parserStage{kind: p.ident()}
	if p.is(tokOp, "-") {
		p.fail("%s flags are outside the subset", s.kind)
	}
	for p.peek().kind == tokIdent {
		k := parserKey{label: p.ident()}
		k.from = k.label
		if p.is(tokOp, "=") {
			p.next()
			k.from = p.str()
		}
		s.keys = append(s.keys, k)
		if !p.is(tokOp, ",") {
			break
		}
		p.next()
	}
	return s
}

func (p *logParser) labelFormat() stage {
	p.next()
	f := &labelFormat{}
	for {
		d := labelDef{name: p.ident()}
		p.expect("=")
		if p.peek().kind == tokIdent {
			d.rename, d.source = true, p.ident()
			d.inputs = []string{d.source}
		} else {
			d.source = p.str()
			tmpl, inputs, err := parseTemplate(d.source)
			if err != nil {
				p.fail("label_format %s: %v", d.name, err)
			}
			d.tmpl, d.inputs = tmpl, inputs
		}
		f.defs = append(f.defs, d)
		if !p.is(tokOp, ",") {
			return f
		}
		p.next()
	}
}

var compareOps = map[string]bool{"=": true, "!=": true, "=~": true, "!~": true, ">": true, ">=": true, "<": true, "<=": true, "==": true}

func (p *logParser) labelOr() labelExpr {
	left := p.labelAnd()
	for p.is(tokIdent, "or") {
		p.next()
		left = &labelBinary{or: true, left: left, right: p.labelAnd()}
	}
	return left
}

func (p *logParser) labelAnd() labelExpr {
	left := p.labelPrimary()
	for p.is(tokIdent, "and") || p.is(tokOp, ",") {
		p.next()
		left = &labelBinary{left: left, right: p.labelPrimary()}
	}
	return left
}

func (p *logParser) labelPrimary() labelExpr {
	if p.is(tokOp, "(") {
		p.next()
		e := p.labelOr()
		p.expect(")")
		return e
	}
	c := &labelCompare{name: p.ident(), op: p.next().text}
	if !compareOps[c.op] {
		p.fail("label filter on %s: %q is not a comparison", c.name, c.op)
	}
	switch t := p.next(); t.kind {
	case tokString:
		c.value = t.text
		if c.op == "=~" || c.op == "!~" {
			c.re = p.anchored(c.value)
		} else if c.op != "=" && c.op != "!=" {
			p.fail("label filter on %s: %s against a string", c.name, c.op)
		}
	case tokNumber:
		v, err := strconv.ParseFloat(t.text, 64)
		if err != nil || c.op == "=~" || c.op == "!~" {
			p.fail("label filter on %s: %q is outside the subset", c.name, t.text)
		}
		c.value, c.number, c.numeric = t.text, v, true
	default:
		p.fail("label filter on %s: want a value, found %q", c.name, t.text)
	}
	return c
}

// anchored compiles a matcher's pattern as Loki and Prometheus match it,
// against the whole value.
func (p *logParser) anchored(pattern string) *regexp.Regexp {
	re, err := regexp.Compile("^(?:" + pattern + ")$")
	if err != nil {
		p.fail("pattern %q: %v", pattern, err)
	}
	return re
}

// templateFuncs are the label_format template functions the reader runs,
// a subset of Loki's.
var templateFuncs = template.FuncMap{
	"lower": strings.ToLower, "upper": strings.ToUpper, "trim": strings.TrimSpace,
	"contains":  func(sub, s string) bool { return strings.Contains(s, sub) },
	"hasPrefix": func(prefix, s string) bool { return strings.HasPrefix(s, prefix) },
	"hasSuffix": func(suffix, s string) bool { return strings.HasSuffix(s, suffix) },
	"replace":   func(old, repl, s string) string { return strings.ReplaceAll(s, old, repl) },
	"regexReplaceAll": func(pattern, s, repl string) (string, error) {
		re, err := regexp.Compile(pattern)
		if err != nil {
			return "", err
		}
		return re.ReplaceAllString(s, repl), nil
	},
}
