package httpwire

import (
	"fmt"
	"net/http"
	"net/textproto"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/cplieger/go/core/textsafe"
)

// GuardHeader is a request header only the table's guard reads, such as one
// that names which of a key's identities acts. The document states it on
// each row it is used on and a generated client takes it as an argument.
// The guard parses the value and refuses it with a code of its own, and no
// handler sees it (docs/binder.md "Headers only the guard reads").
type GuardHeader struct {
	// Name is the header's name, matched in any case. Derive writes it in
	// canonical form.
	Name string
	// Description says what the value means: plain text on one line of at
	// most 1,000 bytes.
	Description string
	// Pattern is the regular expression a whole value matches, from ^ to $,
	// in the syntax RE2 and ECMA-262's u flag read alike;
	// empty is PatternHeader.
	Pattern string
	// Values are the values the guard takes, in the order the document lists
	// them; empty is any the Pattern matches.
	Values []string
	// Uses are where the guard reads the header, one or more, no two for one
	// row and kind.
	Uses []GuardHeaderUse
	// MaxLength is the longest value, 1 to 8,192 characters.
	MaxLength int
}

// GuardHeaderUse is where a guard reads one GuardHeader: from which kind of
// principal, on which rows.
type GuardHeaderUse struct {
	// Rows name rows of the derived table, an adapter's mounted rows
	// included.
	Rows []string
	// Kind is ShapeSession or ShapeKey, a kind each of the Rows admits.
	Kind ShapeKind
	// Required says the guard refuses such a request without the header.
	Required bool
}

const (
	maxGuardHeader      = 8192
	maxGuardDescription = 1000
)

// guardHeaders checks the table's GuardHeaders against its schemes and rows
// and writes each name in canonical form.
func (c *tableChecker) guardHeaders(refs []*Endpoint) {
	rows := map[string]*Endpoint{}
	for _, ep := range refs {
		rows[ep.Name] = ep
	}
	declared := map[string]bool{}
	for i := range c.t.GuardHeaders {
		h := &c.t.GuardHeaders[i]
		at := fmt.Sprintf("GuardHeaders %q", h.Name)
		if !isToken(h.Name) {
			c.fail("%s is not a header name", at)
			continue
		}
		h.Name = textproto.CanonicalMIMEHeaderKey(h.Name)
		if declared[h.Name] {
			c.fail("%s is declared twice", at)
			continue
		}
		declared[h.Name] = true
		if p := headerNameProblem(h.Name); p != "" {
			c.fail("%s names %s", at, p)
		}
		c.failEach(at+": ", guardValueProblems(h))
		c.guardHeaderClash(h.Name, at, refs)
		c.guardHeaderUses(h, at, rows)
	}
}

// guardHeaderClash refuses a name another reader has: the strip deletes a
// guard header on every row, so no row's handler could read it.
func (c *tableChecker) guardHeaderClash(name, at string, refs []*Endpoint) {
	for _, s := range c.t.Schemes {
		if s.Kind == SchemeAPIKeyHeader && textproto.CanonicalMIMEHeaderKey(s.Param) == name {
			c.fail("%s is scheme %q's credential field", at, s.Name)
		}
	}
	for _, ep := range refs {
		if ep.Headers == nil {
			continue
		}
		fields, _ := headerFields(ep.Headers)
		if slices.ContainsFunc(fields, func(f textField) bool { return f.name == name }) {
			c.fail("%s is a Headers field of %s, whose handler would never see it", at, rowAt(ep))
		}
	}
}

func (c *tableChecker) guardHeaderUses(h *GuardHeader, at string, rows map[string]*Endpoint) {
	if len(h.Uses) == 0 {
		c.fail("%s has no Uses, so no row states it", at)
	}
	type use struct {
		row  string
		kind ShapeKind
	}
	seen := map[use]bool{}
	for i, u := range h.Uses {
		if kindWords[u.Kind] == "" {
			c.fail("%s: Uses[%d] names a kind other than ShapeSession and ShapeKey", at, i)
			continue
		}
		if len(u.Rows) == 0 {
			c.fail("%s: Uses[%d] names no row", at, i)
		}
		for _, name := range u.Rows {
			ep := rows[name]
			switch {
			case ep == nil:
				c.fail("%s: Uses[%d] names %q, which is no row of the table", at, i, name)
			case c.t.AdmittedBy(ep) != "":
				c.fail("%s: Uses[%d] names %q, whose adapter admits it itself, so the guard never reads it", at, i, name)
			case !admitsKind(ep.Access, u.Kind):
				c.fail("%s: Uses[%d] names %q, which admits no %s", at, i, name, kindWords[u.Kind])
			case seen[use{name, u.Kind}]:
				c.fail("%s: %q is used twice for a %s", at, name, kindWords[u.Kind])
			}
			seen[use{name, u.Kind}] = true
		}
	}
}

// admitsKind reports whether a row of access a admits a principal of kind k
// (eligible).
func admitsKind(a Access, k ShapeKind) bool {
	switch k {
	case ShapeSession:
		return a.Class == Session || a.Class == Scoped
	case ShapeKey:
		return admitsKey(a.Class)
	}
	return false
}

// guardValueProblems is what is wrong with h's description and the values it
// states.
func guardValueProblems(h *GuardHeader) (problems []string) {
	switch {
	case strings.TrimSpace(h.Description) == "":
		problems = append(problems, "it has no Description")
	case len(h.Description) > maxGuardDescription || !utf8.ValidString(h.Description) || strings.ContainsFunc(h.Description, textsafe.IsUnsafeSingleLine):
		problems = append(problems, fmt.Sprintf("the Description is not one line of at most %d bytes", maxGuardDescription))
	}
	if h.MaxLength < 1 || h.MaxLength > maxGuardHeader {
		problems = append(problems, fmt.Sprintf("MaxLength %d is outside 1 to %d", h.MaxLength, maxGuardHeader))
	}
	match := isHeaderText
	if h.Pattern != "" {
		if p := sharedPattern(h.Pattern); p != "" {
			return append(problems, fmt.Sprintf("Pattern %q %s", h.Pattern, p))
		}
		match = regexp.MustCompile(h.Pattern).MatchString
	}
	for i, v := range h.Values {
		switch {
		case slices.Contains(h.Values[:i], v):
			problems = append(problems, fmt.Sprintf("Values holds %q twice", v))
		case !isHeaderText(v), strings.TrimSpace(v) != v:
			problems = append(problems, fmt.Sprintf("Values holds %q, which no header carries as it is", v))
		case !match(v), len(v) > h.MaxLength:
			problems = append(problems, fmt.Sprintf("Values holds %q, which its own Pattern or MaxLength refuses", v))
		}
	}
	return problems
}

// sharedSyntax is the part of regular expression syntax RE2 and ECMA-262's u
// flag read alike, from ^ to $: a literal, an escaped operator or byte, any
// character, a class or a group's end, each repeated or not; a group's start;
// and a branch.
var sharedSyntax = regexp.MustCompile(`^\^(?:` +
	`(?:[^\\^$.*+?()\[\]{}|]|\\(?:[\\^$.*+?()\[\]{}|/]|x[0-9A-Fa-f]{2})|\.|` +
	`\[\^?(?:[^\\\[\]]|\\(?:[\\^$.*+?()\[\]{}|/-]|x[0-9A-Fa-f]{2}))+\]|\))` +
	`(?:(?:[*+?]|\{(?:0|[1-9]\d*)(?:,(?:0|[1-9]\d*)?)?\})\??)?` +
	`|\((?:\?:)?|\|)*\$$`)

// sharedPattern says why p is no Pattern, or "".
func sharedPattern(p string) string {
	if len(p) > 1024 || !isHeaderText(p) {
		return "is not printable ASCII of at most 1,024 characters"
	}
	if !sharedSyntax.MatchString(p) {
		return "is not one expression from ^ to $ in the syntax Go and ECMA-262 share"
	}
	re, err := syntax.Parse(p, syntax.Perl)
	if err != nil {
		return "is no regular expression Go reads"
	}
	if re.Op == syntax.OpAlternate {
		return "has a branch outside a group, so ^ and $ do not bind each side"
	}
	return ""
}

// GuardHeaderField describes one GuardHeader as a header parameter of one
// row.
type GuardHeaderField struct {
	// Schema is the JSON Schema of the value.
	Schema map[string]any
	// Kinds hold each principal kind the guard reads the header from on the
	// row, "session" or "key", and whether it requires it there. A kind the
	// row admits and Kinds lacks need not send it.
	Kinds       map[string]bool
	Name        string
	Description string
	// Required says every kind the row admits has to send it.
	Required bool
}

// GuardHeaderFields answers the guard headers t's row ep takes, in the
// table's order; t is a table Derive returned.
func GuardHeaderFields(t *Table, ep *Endpoint) []GuardHeaderField {
	var out []GuardHeaderField
	for i := range t.GuardHeaders {
		h := &t.GuardHeaders[i]
		kinds := map[string]bool{}
		for _, u := range h.Uses {
			if slices.Contains(u.Rows, ep.Name) {
				kinds[kindWords[u.Kind]] = u.Required
			}
		}
		if len(kinds) == 0 {
			continue
		}
		required := true
		for k, word := range kindWords {
			required = required && (!admitsKind(ep.Access, k) || kinds[word])
		}
		out = append(out, GuardHeaderField{Name: h.Name, Description: h.Description, Schema: guardSchema(h), Kinds: kinds, Required: required})
	}
	return out
}

func guardSchema(h *GuardHeader) map[string]any {
	s := map[string]any{"type": typeString, "pattern": PatternHeader, "maxLength": h.MaxLength}
	if h.Pattern != "" {
		s["pattern"] = h.Pattern
	}
	if len(h.Values) > 0 {
		s["enum"] = slices.Clone(h.Values)
	}
	return s
}

// guardReads answers the guard headers read on ep from each kind of
// principal.
func guardReads(t *Table, ep *Endpoint) map[ShapeKind][]string {
	reads := map[ShapeKind][]string{}
	for i := range t.GuardHeaders {
		for _, u := range t.GuardHeaders[i].Uses {
			if slices.Contains(u.Rows, ep.Name) {
				reads[u.Kind] = append(reads[u.Kind], t.GuardHeaders[i].Name)
			}
		}
	}
	return reads
}

// sentGuardHeaders answers what h carries of names, as the guard saw it and
// before strip deletes it: each name, with no value where h lacks it, and
// every other key of h that spells one. A middleware can set such a key,
// which a guard calling Get does not read, so a resend under it is another
// request. It answers nil when names holds none.
func sentGuardHeaders(h http.Header, names []string) map[string][]string {
	if len(names) == 0 {
		return nil
	}
	sent := make(map[string][]string, len(names))
	for _, name := range names {
		sent[name] = nil
	}
	for k, vs := range h {
		if slices.Contains(names, http.CanonicalHeaderKey(k)) {
			sent[k] = slices.Clone(vs)
		}
	}
	return sent
}
