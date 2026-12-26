package webhook

import (
	"encoding/json/jsontext"
	"strconv"
	"strings"
)

// node is a JSON value whose texts are patterns.
type node struct {
	raw   jsontext.Value // a number, true, false or null
	text  pattern
	names []string // an object's, beside kids
	kids  []*node
	kind  jsontext.Kind
}

// maxPlace is the longest place a limit can name.
const maxPlace = 1000

// place is where the kid i of n stands, as a JSON pointer. Below a place that no
// limit can name it is no longer told.
func (n *node) place(at string, i int) string {
	if len(at) > maxPlace {
		return at
	}
	if n.kind == '{' {
		return at + pointer(n.names[i])
	}
	return at + "/" + strconv.Itoa(i)
}

// pointer is one step of a JSON pointer.
func pointer(name string) string {
	return "/" + strings.NewReplacer("~", "~0", "/", "~1").Replace(name)
}

// each calls do for each text in n.
func (n *node) each(do func(pattern)) {
	if n.text != nil {
		do(n.text)
	}
	for _, k := range n.kids {
		k.each(do)
	}
}

// texts adds each text in n under its place.
func (n *node) texts(at string, out map[string]pattern) {
	if n.text != nil {
		out[at] = n.text
	}
	for i, k := range n.kids {
		k.texts(n.place(at, i), out)
	}
}

const maxDepth = 20

// parseNode reads JSON. A key that comes twice is refused.
func parseNode(s string) (*node, bool) {
	if !jsontext.Value(s).IsValid() {
		return nil, false
	}
	return readNode(jsontext.NewDecoder(strings.NewReader(s)), 0)
}

// readNode reads the next value of d, which is known to be valid JSON.
func readNode(d *jsontext.Decoder, depth int) (*node, bool) {
	n := &node{kind: d.PeekKind()}
	switch {
	case depth > maxDepth:
		return nil, false
	case n.kind == '"':
		tok, _ := d.ReadToken()
		var ok bool
		n.text, ok = parsePattern(tok.String())
		return n, ok
	case n.kind != '{' && n.kind != '[':
		v, _ := d.ReadValue()
		n.raw = v.Clone()
		return n, true
	}
	_, _ = d.ReadToken()
	for d.PeekKind() != '}' && d.PeekKind() != ']' {
		if n.kind == '{' {
			name, _ := d.ReadToken()
			n.names = append(n.names, name.String())
			if strings.Contains(name.String(), "{{") {
				return nil, false // names stand in texts alone
			}
		}
		kid, ok := readNode(d, depth+1)
		if !ok {
			return nil, false
		}
		n.kids = append(n.kids, kid)
	}
	_, _ = d.ReadToken()
	return n, true
}
