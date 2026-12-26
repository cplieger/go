package webhook

import (
	"regexp"
	"strings"
)

// namePattern is a name in double braces. ":plain" says that the service does
// not read signs at that place.
var namePattern = regexp.MustCompile(`\{\{\s*([a-z][a-z0-9_]*(?:\.[a-z][a-z0-9_]*)?)(:plain)?\s*\}\}`)

const (
	ownPrefix   = "my."
	levelPrefix = "level."
)

// typedWords is the name of words a person typed, which stand in lit. No text
// can name it.
const typedWords = "<typed>"

// part is a literal, or a name when name is set.
type part struct {
	lit   string
	name  string
	plain bool
}

// pattern is a text with names in it, by lines.
type pattern [][]part

// maxNames bounds the names in one text, so that a text of names of texts of
// names stays small.
const maxNames = 50

// parsePattern reads s. It answers false for braces that are no name, and for
// too many names.
func parsePattern(s string) (pattern, bool) {
	rows := strings.Split(s, "\n")
	out := make(pattern, 0, len(rows))
	for _, row := range rows {
		var parts []part
		at := 0
		for _, m := range namePattern.FindAllStringSubmatchIndex(row, -1) {
			if m[0] > at {
				parts = append(parts, part{lit: row[at:m[0]]})
			}
			parts = append(parts, part{name: row[m[2]:m[3]], plain: m[4] >= 0})
			at = m[1]
		}
		if at < len(row) || len(parts) == 0 {
			parts = append(parts, part{lit: row[at:]})
		}
		out = append(out, parts)
	}
	for _, p := range out.all() {
		if strings.Contains(p.lit, "{{") {
			return nil, false
		}
	}
	return out, len(out.names()) <= maxNames
}

func (p pattern) all() []part {
	var out []part
	for _, row := range p {
		out = append(out, row...)
	}
	return out
}

// names are the names p holds, in order.
func (p pattern) names() []string {
	var out []string
	for _, x := range p.all() {
		if x.name != "" {
			out = append(out, x.name)
		}
	}
	return out
}

// single is the one name p consists of.
func (p pattern) single() (part, bool) {
	if len(p) == 1 && len(p[0]) == 1 && p[0][0].name != "" {
		return p[0][0], true
	}
	return part{}, false
}
