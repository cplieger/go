package alertrules

import (
	"bytes"
	"encoding/json"
	"maps"
	"reflect"
	"strconv"
	"strings"
	"text/template"
	"text/template/parse"
)

// parseTemplate parses a label_format template and returns the labels it
// reads.
func parseTemplate(text string) (*template.Template, []string, error) {
	tmpl, err := template.New("label_format").Funcs(templateFuncs).Option("missingkey=zero").Parse(text)
	if err != nil {
		return nil, nil, err
	}
	var inputs []string
	var walk func(n parse.Node)
	walk = func(n parse.Node) {
		if f, ok := n.(*parse.FieldNode); ok {
			inputs = append(inputs, f.Ident[0])
		}
		for _, c := range children(n) {
			walk(c)
		}
	}
	walk(tmpl.Root)
	return tmpl, inputs, nil
}

// children are a template node's child nodes.
func children(n parse.Node) []parse.Node {
	var out []parse.Node
	add := func(nodes ...parse.Node) {
		for _, c := range nodes {
			if c != nil && !reflect.ValueOf(c).IsNil() {
				out = append(out, c)
			}
		}
	}
	switch x := n.(type) {
	case *parse.ListNode:
		add(x.Nodes...)
	case *parse.ActionNode:
		add(x.Pipe)
	case *parse.IfNode:
		add(x.Pipe, x.List, x.ElseList)
	case *parse.RangeNode:
		add(x.Pipe, x.List, x.ElseList)
	case *parse.WithNode:
		add(x.Pipe, x.List, x.ElseList)
	case *parse.PipeNode:
		for _, c := range x.Cmds {
			add(c)
		}
	case *parse.CommandNode:
		add(x.Args...)
	case *parse.TemplateNode:
		add(x.Pipe)
	}
	return out
}

// parseLine reads a rendered line as a parser stage of kind does: logfmt
// pairs, or a JSON object with nested objects flattened with "_". A line
// the stage cannot read sets __error__, as Loki does.
func parseLine(kind, line string) map[string]string {
	if kind == "json" {
		return parseJSON(line)
	}
	return parseLogfmt(line)
}

func parseLogfmt(line string) map[string]string {
	out := map[string]string{}
	s := strings.TrimSpace(line)
	for s != "" {
		end := strings.IndexAny(s, "= ")
		if end < 0 {
			out[sanitize(s)] = ""
			break
		}
		key := s[:end]
		s = s[end:]
		if s[0] == ' ' {
			out[sanitize(key)] = ""
			s = strings.TrimLeft(s, " ")
			continue
		}
		s = s[1:]
		value, rest, ok := logfmtValue(s)
		if !ok || key == "" {
			out["__error__"] = "LogfmtParserErr"
			return out
		}
		out[sanitize(key)] = value
		s = strings.TrimLeft(rest, " ")
	}
	return out
}

// logfmtValue reads one value: quoted by Go's rules, as slog's text
// handler writes a value that needs quoting, or bare to the next space.
func logfmtValue(s string) (value, rest string, ok bool) {
	if s == "" || s[0] != '"' {
		end := strings.IndexByte(s, ' ')
		if end < 0 {
			return s, "", true
		}
		return s[:end], s[end:], true
	}
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			v, err := strconv.Unquote(s[:i+1])
			return v, s[i+1:], err == nil
		}
	}
	return "", "", false
}

func parseJSON(line string) map[string]string {
	var obj map[string]any
	dec := json.NewDecoder(strings.NewReader(line))
	dec.UseNumber()
	if err := dec.Decode(&obj); err != nil {
		return map[string]string{"__error__": "JSONParserErr"}
	}
	out := map[string]string{}
	flatten(out, "", obj)
	return out
}

func flatten(out map[string]string, prefix string, obj map[string]any) {
	for k, v := range obj {
		key := sanitize(prefix + k)
		switch x := v.(type) {
		case map[string]any:
			flatten(out, key+"_", x)
		case string:
			out[key] = x
		case json.Number:
			out[key] = x.String()
		case bool:
			out[key] = strconv.FormatBool(x)
		}
	}
}

// jsonPath reads a named json key's path, dot-separated object keys.
func jsonPath(line, path string) (string, bool) {
	var v any
	dec := json.NewDecoder(strings.NewReader(line))
	dec.UseNumber()
	if dec.Decode(&v) != nil {
		return "", false
	}
	for part := range strings.SplitSeq(path, ".") {
		obj, ok := v.(map[string]any)
		if !ok {
			return "", false
		}
		if v, ok = obj[part]; !ok {
			return "", false
		}
	}
	switch x := v.(type) {
	case string:
		return x, true
	case json.Number:
		return x.String(), true
	case bool:
		return strconv.FormatBool(x), true
	}
	return "", false
}

// sanitize makes a key a label name as Loki's parsers do: each character
// outside [a-zA-Z0-9_] becomes "_", and a leading digit gains a "_".
func sanitize(key string) string {
	var b strings.Builder
	for i := range len(key) {
		c := key[i]
		if isIdentStart(c) || isDigit(c) {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	s := b.String()
	if s != "" && isDigit(s[0]) {
		s = "_" + s
	}
	return s
}

// selects runs line through the pipeline and returns its trace: the labels
// as each stage began and, last, as the pipeline ends. It returns false
// when a filter drops the line.
func (pl *pipeline) selects(line string) ([]map[string]string, bool) {
	labels := map[string]string{}
	for _, m := range pl.selector {
		if m.op == "=" {
			labels[m.name] = m.value
		}
	}
	trace := make([]map[string]string, 0, len(pl.stages)+1)
	for _, st := range pl.stages {
		trace = append(trace, maps.Clone(labels))
		switch s := st.(type) {
		case *lineFilter:
			if !s.passes(line) {
				return nil, false
			}
		case *parserStage:
			s.extract(line, labels, pl.selector)
		case *labelFilter:
			if !evalLabels(s.expr, labels) {
				return nil, false
			}
		case *labelFormat:
			s.apply(labels)
		}
	}
	return append(trace, labels), true
}

// passes applies a line filter. Its or alternatives widen a positive filter
// to any one of them and a negative filter to none of them.
func (f *lineFilter) passes(line string) bool {
	matched := false
	for i, v := range f.values {
		if f.res != nil {
			matched = matched || f.res[i].MatchString(line)
		} else {
			matched = matched || strings.Contains(line, v)
		}
	}
	if f.op == "|=" || f.op == "|~" {
		return matched
	}
	return !matched
}

// extract sets the labels the stage extracts from line. A key that names a
// stream label is set as <key>_extracted, as Loki does.
func (s *parserStage) extract(line string, labels map[string]string, selector []matcher) {
	set := func(k, v string) {
		for _, m := range selector {
			if m.name == k {
				k += "_extracted"
				break
			}
		}
		labels[k] = v
	}
	if len(s.keys) == 0 {
		for k, v := range parseLine(s.kind, line) {
			set(k, v)
		}
		return
	}
	var kv map[string]string
	if s.kind == "logfmt" {
		kv = parseLogfmt(line)
	}
	for _, k := range s.keys {
		var v string
		var ok bool
		if kv != nil {
			v, ok = kv[k.from]
		} else {
			v, ok = jsonPath(line, k.from)
		}
		if ok {
			set(k.label, v)
		}
	}
}

// apply runs the stage as Loki's LabelsFormatter.Process does: a rename
// skips an absent source, and every template reads one copy of the labels
// taken when the stage's first template runs.
func (f *labelFormat) apply(labels map[string]string) {
	var data map[string]string
	for _, d := range f.defs {
		if d.rename {
			if v, ok := labels[d.source]; ok {
				delete(labels, d.source)
				labels[d.name] = v
			}
			continue
		}
		if data == nil {
			data = maps.Clone(labels)
		}
		var b bytes.Buffer
		if d.tmpl.Execute(&b, data) != nil {
			labels["__error__"] = "TemplateFormatErr"
			continue
		}
		labels[d.name] = b.String()
	}
}

// evalLabels applies a label filter as Loki v3.7.0 does. A string
// comparison reads an absent label as ""; a numeric one drops a line that
// lacks the label, and keeps a line whose value is not a number, setting
// __error__ unless one is set.
func evalLabels(e labelExpr, labels map[string]string) bool {
	switch x := e.(type) {
	case *labelBinary:
		if x.or {
			return evalLabels(x.left, labels) || evalLabels(x.right, labels)
		}
		return evalLabels(x.left, labels) && evalLabels(x.right, labels)
	case *labelCompare:
		v, has := labels[x.name]
		if !x.numeric {
			return x.matches(v)
		}
		if !has {
			return false
		}
		n, err := strconv.ParseFloat(v, 64)
		if err != nil {
			if _, failed := labels["__error__"]; !failed {
				labels["__error__"] = "LabelFilterErr"
			}
			return true
		}
		return x.matchesNumber(n)
	}
	return false
}

func (c *labelCompare) matches(v string) bool {
	switch c.op {
	case "=":
		return v == c.value
	case "!=":
		return v != c.value
	case "=~":
		return c.re.MatchString(v)
	}
	return !c.re.MatchString(v)
}

func (c *labelCompare) matchesNumber(n float64) bool {
	switch c.op {
	case "=", "==":
		return n == c.number
	case "!=":
		return n != c.number
	case ">":
		return n > c.number
	case ">=":
		return n >= c.number
	case "<":
		return n < c.number
	}
	return n <= c.number
}
