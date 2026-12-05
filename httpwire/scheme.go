package httpwire

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// The OpenAPI 3.1 security scheme types (section 4.8.27) a Scheme writes.
const (
	typeAPIKey    = "apiKey"
	typeHTTP      = "http"
	typeMutualTLS = "mutualTLS"
)

// docScheme is one components.securitySchemes entry, the members New
// compares.
type docScheme struct {
	typ, in, name, scheme string
}

// requirement is one security requirement object: scheme names to scopes.
type requirement map[string][]string

// document is the security scheme OpenAPI writes for s; false on
// SchemeNone, which it has no type for.
func (s Scheme) document() (docScheme, bool) {
	switch s.Kind {
	case SchemeAPIKeyCookie:
		return docScheme{typ: typeAPIKey, in: inCookie, name: s.Param}, true
	case SchemeAPIKeyHeader:
		return docScheme{typ: typeAPIKey, in: inHeader, name: s.Param}, true
	case SchemeBearer:
		return docScheme{typ: typeHTTP, scheme: "bearer"}, true
	case SchemeMutualTLS:
		return docScheme{typ: typeMutualTLS}, true
	}
	return docScheme{}, false
}

// matches compares a document's scheme with the one the table wants. An
// auth scheme and a header name are case-insensitive (RFC 9110 sections
// 11.1 and 5.1); a cookie name is not (RFC 6265 section 5.3).
func (d docScheme) matches(want docScheme) bool {
	switch {
	case d.typ != want.typ || d.in != want.in:
		return false
	case want.typ == typeHTTP:
		return strings.EqualFold(d.scheme, want.scheme)
	case want.in == inHeader:
		return strings.EqualFold(d.name, want.name)
	}
	return d.name == want.name
}

func (d docScheme) String() string {
	m := map[string]string{"type": d.typ}
	for k, v := range map[string]string{"in": d.in, "name": d.name, "scheme": d.scheme} {
		if v != "" {
			m[k] = v
		}
	}
	return jsonText(m)
}

func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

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

// schemes matches the document's components.securitySchemes with the
// table's Schemes, SchemeNone ones absent.
func (c *newChecker) schemes(s *Schema) {
	offered := map[string]bool{}
	for _, sc := range c.t.Schemes {
		offered[sc.Name] = true
		want, typed := sc.document()
		got, declared := s.schemes[sc.Name]
		switch {
		case !typed && declared:
			c.fail("scheme %q is SchemeNone, which OpenAPI has no type for, but the document declares it", sc.Name)
		case typed && !declared:
			c.fail("scheme %q has no components.securitySchemes entry in the document; want %s", sc.Name, want)
		case typed && !got.matches(want):
			c.fail("scheme %q: the document declares %s, but the table's scheme is %s", sc.Name, got, want)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(s.schemes)) {
		if !offered[name] {
			c.fail("the document's security scheme %q is none of the table's Schemes", name)
		}
	}
}

// security matches an operation's security, the document's own when the
// operation declares none (OpenAPI 3.1 section 4.8.10), with the
// requirements the row's Access names.
func (c *newChecker) security(ep *Endpoint, op *operation, s *Schema) {
	got := s.security
	if op.ownSecurity {
		got = op.security
	}
	for _, r := range got {
		if len(r) > 1 {
			c.fail("row %q: a document security requirement names %d schemes, but each scheme admits a request alone", ep.Name, len(r))
		}
	}
	if want := c.requirements(ep.Access); !sameRequirements(got, want) {
		c.fail("row %q: the document's security is %s, but the row accepts %s", ep.Name, jsonText(got), jsonText(want))
	}
}

// requirements is one requirement per typed scheme a accepts, each
// carrying a's Scope, and an empty one when a also accepts a SchemeNone
// scheme, since such a request carries no credential OpenAPI names.
func (c *newChecker) requirements(a Access) []requirement {
	kinds := map[string]SchemeKind{}
	for _, s := range c.t.Schemes {
		kinds[s.Name] = s.Kind
	}
	scopes := []string{}
	if a.Scope != "" {
		scopes = []string{a.Scope}
	}
	out := []requirement{}
	untyped := false
	for _, name := range a.Schemes {
		if kinds[name] == SchemeNone {
			untyped = true
			continue
		}
		out = append(out, requirement{name: scopes})
	}
	if untyped && len(out) > 0 {
		out = append(out, requirement{})
	}
	return out
}

// sameRequirements compares two requirement lists as sets.
func sameRequirements(a, b []requirement) bool {
	key := func(rs []requirement) []string {
		out := make([]string, len(rs))
		for i, r := range rs {
			out[i] = jsonText(r)
		}
		slices.Sort(out)
		return out
	}
	return slices.Equal(key(a), key(b))
}
