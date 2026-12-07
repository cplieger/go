package httpwire

import (
	"fmt"
)

// schemes checks the table's Schemes and answers their names.
func (c *tableChecker) schemes() map[string]bool {
	offered := map[string]bool{}
	for _, s := range c.t.Schemes {
		at := fmt.Sprintf("scheme %q", s.Name)
		switch {
		case !isCode(s.Name):
			c.fail("%s: the name is not in the code grammar", at)
		case offered[s.Name]:
			c.fail("%s: declared twice", at)
		}
		offered[s.Name] = true
		if p := schemeProblem(s); p != "" {
			c.fail("%s: %s", at, p)
		}
	}
	return offered
}

func schemeProblem(s Scheme) string {
	switch s.Kind {
	case SchemeAPIKeyCookie, SchemeAPIKeyHeader:
		// A cookie-name is a token too (RFC 6265 section 4.1.1).
		if !isToken(s.Param) {
			return fmt.Sprintf("Param %q is not the cookie or header name an API key travels in", s.Param)
		}
	case SchemeBearer, SchemeMutualTLS, SchemeNone:
		if s.Param != "" {
			return "Param is set only on an API key scheme"
		}
	default:
		return fmt.Sprintf("Kind %d is not one of the SchemeKind constants", s.Kind)
	}
	return ""
}

// usedSchemes refuses a table scheme no row names in Access.Schemes, so
// the document declares exactly the schemes rows accept.
func (c *tableChecker) usedSchemes(refs []*Endpoint) {
	used := map[string]bool{}
	for _, ep := range refs {
		for _, name := range ep.Access.Schemes {
			used[name] = true
		}
	}
	for _, s := range c.t.Schemes {
		if !used[s.Name] {
			c.fail("scheme %q is accepted by no row", s.Name)
		}
	}
}

// rowSchemes refuses an Access naming a scheme the table does not offer,
// any scheme on a Public row, and none on another.
func (c *tableChecker) rowSchemes(a Access, at string) {
	if a.Class < Public || a.Class > Scoped {
		return
	}
	if a.Class == Public {
		if len(a.Schemes) > 0 {
			c.fail("%s: Access.Schemes is refused on a Public row, which admits every request", at)
		}
		return
	}
	if len(a.Schemes) == 0 {
		c.fail("%s: a row whose class is not Public names no scheme in Access.Schemes", at)
	}
	seen := map[string]bool{}
	for _, name := range a.Schemes {
		switch {
		case seen[name]:
			c.fail("%s: Access.Schemes names %q twice", at, name)
		case !c.offered[name]:
			c.fail("%s: Access.Schemes names %q, which the table's Schemes do not offer", at, name)
		}
		seen[name] = true
	}
}
