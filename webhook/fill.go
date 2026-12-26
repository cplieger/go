package webhook

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"

	"github.com/cplieger/go/masked"
)

// Values is what one person typed, by field ID. A field that is missing holds
// the template's own value; an empty one was emptied.
type Values map[string]masked.Secret

// covered stands in a preview where a secret is sent.
const covered = "••••"

// filler puts values where names stand.
type filler struct {
	t *Template
	v Values
	m *Message
	// wrap writes a value for XML; nil is as it is.
	wrap func(string) string
	// cover writes covered in place of every secret.
	cover bool
	// tooBig is set when a place alone is larger than any body may be.
	tooBig bool
}

// typed is what a field holds.
func (f *filler) typed(x Field) string {
	if s, ok := f.v[x.ID]; ok {
		return s.Reveal()
	}
	return x.Value
}

// value is the text a name stands for. raw is set for one that keeps its kind,
// a number or a level's entry.
func (f *filler) value(x part) (text string, raw jsontext.Value) {
	if id, ok := strings.CutPrefix(x.name, levelPrefix); ok {
		return levelText(f.t.levels[id][f.levelKey()])
	}
	id, ok := strings.CutPrefix(x.name, ownPrefix)
	if !ok {
		s, from := messageNames[x.name](f.m)
		if x.plain {
			return s, nil
		}
		return f.t.marks.harmless(s, from), nil
	}
	field, _ := f.t.field(id)
	s := f.typed(field)
	switch {
	case field.Kind == KindNumber:
		s = strings.TrimSpace(s)
		return s, jsontext.Value(s)
	case field.Kind == KindSecret && f.cover && s != "":
		return covered, nil
	default:
		return s, nil
	}
}

func levelText(v jsontext.Value) (string, jsontext.Value) {
	if v.Kind() != '"' {
		return string(v), v
	}
	var s string
	_ = json.Unmarshal(v, &s) // read once already, by checkLevels
	return s, v
}

func (f *filler) levelKey() string {
	if f.m.Over {
		return levelOver
	}
	return f.m.Level.String()
}

// expand puts what a person typed in place of the name of each line and text.
// What is left are names whose values are known to be the message's, a level's,
// a number, a choice or a secret, so that the rest can tell them apart.
func (f *filler) expand(p pattern) pattern {
	out := make(pattern, 0, len(p))
	for _, row := range p {
		var parts []part
		for _, x := range row {
			inner := f.typedAt(x)
			parts = append(parts, inner[0]...)
			for _, more := range inner[1:] {
				out = append(out, parts)
				parts = slices.Clone(more)
			}
		}
		out = append(out, parts)
	}
	return out
}

func (f *filler) typedAt(x part) pattern {
	whole := pattern{{x}}
	if k := f.t.kindOf(x.name); k != KindLine && k != KindText {
		return whole
	}
	field, _ := f.t.field(strings.TrimPrefix(x.name, ownPrefix))
	p, ok := parsePattern(f.typed(field))
	if !ok || f.typed(field) == "" {
		return whole // an empty name, as any other
	}
	for _, row := range p {
		for i := range row {
			row[i].plain = row[i].plain || x.plain
		}
	}
	return p
}

// text fills p. It answers false for a place to leave out: every name in it is
// empty, or what must stay whole does not fit.
func (f *filler) text(p pattern, l limit) (string, bool) {
	p = f.expand(p)
	vals, ok := f.values(p, l)
	if !ok {
		f.tooBig = true
		return "", false
	}
	for {
		if len(vals) > 0 && !anyFull(vals) {
			return "", false
		}
		out := f.join(p, vals)
		over := l.over(out)
		if over <= 0 {
			return out, true
		}
		x, ok := f.longest(vals, l)
		switch {
		case dropLink(vals, l, l.most()/2):
		case ok:
			vals[x] = l.cut(vals[x], l.size(vals[x])-over, f.t.marks)
		case dropLink(vals, l, 0):
		case f.holdsSecret(vals):
			return "", false
		default:
			return l.cut(out, l.most(), f.t.marks), true
		}
	}
}

// values looks each name of p up once. Words come no longer than the place. It
// answers false when p would be larger than any body, before it is made.
func (f *filler) values(p pattern, l limit) (map[part]string, bool) {
	vals := map[part]string{}
	size, most := 0, maxBody
	if l != (limit{}) {
		most *= 16 // it is shortened, but not from any size
	}
	for _, x := range p.all() {
		s, known := vals[x]
		if x.name != "" && !known {
			s, _ = f.value(x)
			if slices.Contains(words, x.name) && l.over(s) > 0 {
				s = l.cut(s, l.most(), f.t.marks)
			}
			vals[x] = s
		}
		size += len(s) + len(x.lit)
	}
	return vals, size <= most
}

func anyFull(vals map[part]string) bool {
	for _, s := range vals {
		if s != "" {
			return true
		}
	}
	return false
}

// longest is the name to shorten next: the longest words of the message.
func (f *filler) longest(vals map[part]string, l limit) (part, bool) {
	var best part
	size := 0
	for x, s := range vals {
		if !slices.Contains(words, x.name) {
			continue
		}
		if n := l.size(s); n > size || n == size && x.name < best.name {
			best, size = x, n
		}
	}
	return best, size > 0
}

// dropLink leaves out a link longer than n, since half of one leads nowhere.
func dropLink(vals map[part]string, l limit, n int) bool {
	for x, s := range vals {
		if x.name == nameLink && l.size(s) > n {
			vals[x] = ""
			return true
		}
	}
	return false
}

func (f *filler) holdsSecret(vals map[part]string) bool {
	for x := range vals {
		if f.t.kindOf(x.name) == KindSecret {
			return true
		}
	}
	return false
}

// join writes p with its values. A line whose names are all empty is left out,
// with the words around them.
func (f *filler) join(p pattern, vals map[part]string) string {
	rows := make([]string, 0, len(p))
	for _, row := range p {
		var b strings.Builder
		names, full := 0, 0
		for _, x := range row {
			if x.name == "" {
				b.WriteString(x.lit)
				continue
			}
			names++
			s := vals[x]
			if s != "" {
				full++
			}
			if f.wrap != nil {
				s = f.wrap(s)
			}
			b.WriteString(s)
		}
		if names == 0 || full > 0 {
			rows = append(rows, b.String())
		}
	}
	return strings.Join(rows, "\n")
}

// tree fills n and answers its JSON, false for a place to leave out.
func (f *filler) tree(n *node, at string) (jsontext.Value, bool) {
	switch n.kind {
	case '{', '[':
		return f.kids(n, at), true
	case '"':
		return f.leaf(n.text, f.t.req.limits[at])
	default:
		return n.raw, true
	}
}

func (f *filler) leaf(p pattern, l limit) (jsontext.Value, bool) {
	if x, ok := p.single(); ok {
		if s, raw := f.value(x); raw != nil {
			return raw, s != ""
		}
	}
	s, ok := f.text(p, l)
	if !ok {
		return nil, false
	}
	out, err := jsontext.AppendQuote(nil, s)
	return out, err == nil
}

func (f *filler) kids(n *node, at string) jsontext.Value {
	out := jsontext.Value{byte(n.kind)}
	for i, k := range n.kids {
		v, ok := f.tree(k, n.place(at, i))
		if !ok {
			continue
		}
		if len(out) > 1 {
			out = append(out, ',')
		}
		if n.kind == '{' {
			out, _ = jsontext.AppendQuote(out, n.names[i]) // read from JSON, so it is valid
			out = append(out, ':')
		}
		out = append(out, v...)
	}
	if n.kind == '{' {
		return append(out, '}')
	}
	return append(out, ']')
}
