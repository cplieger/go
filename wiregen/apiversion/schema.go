package apiversion

import (
	"cmp"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// kwRef names a schema of the document, and kwErrorCodes lists the codes of a
// refusal and explains each at the document's root.
const (
	kwRef        = "$ref"
	kwErrorCodes = "x-error-codes"
)

// kwOpenEnum lists the words of an answer's list that may grow, by the name
// Zalando's guidelines give it (rule 112).
const kwOpenEnum = "x-extensible-enum"

// kwOpenUnion says that an answer's union may gain a case, which a client
// skips, as a list of offers does a call.
const kwOpenUnion = "x-extensible-one-of"

// resolve is the schema v names or is, in doc, and the name it goes by, ""
// for one with none.
func resolve(doc map[string]any, v any) (s map[string]any, name string) {
	s, _ = v.(map[string]any)
	for range 32 {
		next, ok := strings.CutPrefix(str(s, kwRef), "#/components/schemas/")
		if !ok {
			break
		}
		name, s = next, members(members(members(doc, "components"), "schemas"), next)
	}
	return s, name
}

// place is a schema of a document: its name, or for one with none its place
// in memory, which is the same each time a comparison comes by.
type place struct {
	id    string
	named bool
}

func placeOf(s map[string]any, name string) place {
	if name != "" {
		return place{id: name, named: true}
	}
	return place{id: fmt.Sprintf("%p", s)}
}

// plain is the schema v names or is without its null, its place, and whether
// it takes null, as wiregen writes it.
func plain(doc map[string]any, v any) (s map[string]any, at place, null bool) {
	s, name := resolve(doc, v)
	at = placeOf(s, name)
	if alts := list(s, "anyOf"); len(alts) == 2 {
		isNull := func(a any) bool { m, _ := a.(map[string]any); return len(m) == 1 && m["type"] == "null" }
		if i := slices.IndexFunc(alts, isNull); i >= 0 {
			// An inline alternative goes by the name of the schema it is in,
			// which alone ends a type that holds itself.
			inner, innerName := resolve(doc, alts[1-i])
			return inner, placeOf(inner, cmp.Or(innerName, name)), true
		}
	}
	types := list(s, "type")
	if i := slices.Index(types, any("null")); i >= 0 && len(types) == 2 {
		out := maps.Clone(s)
		out["type"] = types[1-i]
		return out, at, true
	}
	return s, at, false
}

// beside is what stands beside a schema's $ref, nil for a schema with none.
func beside(v any) map[string]any {
	s, _ := v.(map[string]any)
	if len(s) < 2 || s[kwRef] == nil {
		return nil
	}
	s = maps.Clone(s)
	delete(s, kwRef)
	return s
}

// The limits a schema states, each a number.
var (
	lowerLimits = []string{"minimum", "minLength", "minItems", "minProperties", "x-min-bytes"}
	upperLimits = []string{"maximum", "maxLength", "maxItems", "maxProperties", "x-max-bytes"}
)

// schema compares two schemas of one place, in an answer or a request. An
// answer that holds more than it did stops a program that reads it, and so
// does a request that takes less.
func (c *check) schema(what string, was, is any, answer bool) {
	if o, n := beside(was), beside(is); o != nil || n != nil {
		c.rest(what, o, n, "description", "title", "example", "examples")
	}
	old, oldAt, oldNull := plain(c.was, was)
	now, nowAt, nowNull := plain(c.is, is)
	switch {
	case nowNull && !oldNull:
		c.more(answer, "%s can now be null", what)
	case oldNull && !nowNull:
		c.less(answer, "%s can no longer be null", what)
	}
	// A pair with a name on either side is compared once, where it is met
	// first, so a type that holds itself ends.
	if pair := (seenPair{was: oldAt, is: nowAt, answer: answer}); oldAt.named || nowAt.named {
		if c.seen[pair] {
			return
		}
		c.seen[pair] = true
	}
	if !reflect.DeepEqual(old["type"], now["type"]) {
		c.first("%s is now %v, before %v", what, typeWord(now), typeWord(old))
		return
	}
	c.wordList(what, old, now, answer)
	for _, k := range lowerLimits {
		c.limit(what, k, old, now, true, answer)
	}
	for _, k := range upperLimits {
		c.limit(what, k, old, now, false, answer)
	}
	c.fields(what, old, now, answer)
	c.variants(what, old, now, answer)
	each(set(list(old, "x-offer-holds")), set(list(now, "x-offer-holds")),
		func(k string) { c.first("%s can lack %s while the call is open", what, k) },
		func(k string) { c.second("%s always has %s while the call is open", what, k) },
		func(string) {})
	c.nested(what+"[]", "items", old, now, answer)
	c.nested("the names in "+what, "propertyNames", old, now, answer)
	c.nested(what+"{}", "additionalProperties", old, now, answer)
	known := append([]string{
		"type", "description", "x-untrusted", "title", "example", "examples", "enum", kwOpenEnum, "required", "properties",
		"oneOf", "discriminator", kwOpenUnion, "x-offer-holds", "items", "propertyNames", "additionalProperties",
	}, lowerLimits...)
	c.rest(what, unmarked(old), unmarked(now), append(known, upperLimits...)...)
}

// unmarked is s without what says that it is a secret or an address, which
// changes nothing that a program sends or reads.
func unmarked(s map[string]any) map[string]any {
	secret := s["writeOnly"] == true && s["format"] == "password"
	if !secret && s["format"] != "uri" {
		return s
	}
	s = maps.Clone(s)
	if secret {
		delete(s, "writeOnly")
	}
	delete(s, "format")
	return s
}

// more notes a change by which a place holds or takes more than it did, and
// less one by which it does less.
func (c *check) more(answer bool, format string, args ...any) {
	if answer {
		c.first(format, args...)
		return
	}
	c.second(format, args...)
}

func (c *check) less(answer bool, format string, args ...any) { c.more(!answer, format, args...) }

func typeWord(s map[string]any) any {
	switch {
	case s["type"] != nil:
		return s["type"]
	case s["oneOf"] != nil:
		return "one of several cases"
	}
	return "any value"
}

func (c *check) wordList(what string, was, is map[string]any, answer bool) {
	listOf := func(s map[string]any) (words []any, listed, open bool) {
		if s[kwOpenEnum] != nil {
			return list(s, kwOpenEnum), true, true
		}
		return list(s, "enum"), s["enum"] != nil, false
	}
	old, oldListed, oldOpen := listOf(was)
	now, nowListed, nowOpen := listOf(is)
	switch {
	case (!oldListed || oldOpen) && (!nowListed || nowOpen) && oldListed != nowListed:
		// An open list takes what no list takes.
	case !oldListed && !nowListed:
	case !oldListed:
		c.less(answer, "%s is now one word of a list", what)
	case !nowListed:
		c.more(answer, "%s is no longer one word of a list", what)
	default:
		c.words("the words of "+what, old, now, oldOpen, nowOpen, answer)
	}
}

// limit compares the limit k, absent where there is none. One that is gone
// says nothing where a list now names every value.
func (c *check) limit(what, k string, was, is map[string]any, lower, answer bool) {
	o, n := number(was[k]), number(is[k])
	if o == nil && n == nil || o != nil && n != nil && o.Cmp(n) == 0 || n == nil && is["enum"] != nil {
		return
	}
	wider := n == nil || o != nil && (n.Cmp(o) > 0) != lower
	note := c.less
	if wider {
		note = c.more
	}
	none := func(v any) any {
		if v == nil {
			return "none"
		}
		return v
	}
	note(answer, "the limit %s of %s is now %v, before %v", k, what, none(is[k]), none(was[k]))
}

// sent is s's members by name, one that s only requires as any value, and
// without one that is never sent, as the detail of a code that has none, which
// a program skips once the code has one.
func sent(s map[string]any) map[string]any {
	out := maps.Clone(members(s, "properties"))
	if out == nil {
		out = map[string]any{}
	}
	for k, v := range out {
		m, _ := v.(map[string]any)
		if never, ok := m["not"].(map[string]any); ok && len(never) == 0 {
			delete(out, k)
		}
	}
	for _, k := range list(s, "required") {
		if name, ok := k.(string); ok && out[name] == nil {
			out[name] = map[string]any{}
		}
	}
	return out
}

func (c *check) fields(what string, was, is map[string]any, answer bool) {
	old, now := sent(was), sent(is)
	had, has := set(list(was, "required")), set(list(is, "required"))
	field := func(k string) string {
		if strings.Contains(what, " field ") {
			return what + "." + k
		}
		return what + "'s field " + k
	}
	each(old, now,
		func(k string) { c.first("%s is gone", field(k)) },
		func(k string) {
			if !answer && has[k] != nil {
				c.first("%s is new and must be sent", field(k))
				return
			}
			c.second("%s is new", field(k))
		},
		func(k string) {
			switch {
			case has[k] != nil && had[k] == nil && answer:
				c.second("%s is now always there", field(k))
			case has[k] == nil && had[k] != nil && answer:
				c.first("%s can now be missing", field(k))
			case !answer:
				c.demand(field(k), "", had[k] != nil, has[k] != nil)
			}
			c.schema(field(k), old[k], now[k], answer)
		})
}

// variants compares a tagged union's cases by the tag's value.
func (c *check) variants(what string, was, is map[string]any, answer bool) {
	old, now := members(was, "discriminator"), members(is, "discriminator")
	if old == nil || now == nil {
		c.rest(what, was, is, slices.DeleteFunc(bothKeys(was, is), func(k string) bool { return k == "oneOf" || k == "discriminator" })...)
		return
	}
	c.rest(what, old, now, "mapping")
	if reflect.DeepEqual(old["mapping"], now["mapping"]) && !reflect.DeepEqual(set(list(was, "oneOf")), set(list(is, "oneOf"))) {
		c.first("%s changed its cases", what)
	}
	tag := str(now, "propertyName")
	wasOpen, isOpen := was[kwOpenUnion] == true, is[kwOpenUnion] == true
	if answer && isOpen && !wasOpen {
		c.first("%s can now have a case nobody listed", what)
	}
	added := c.more
	if answer && wasOpen {
		added = c.less
	}
	oldCases, nowCases := members(old, "mapping"), members(now, "mapping")
	each(oldCases, nowCases,
		func(k string) { c.less(answer, "%s no longer has the case %s %q", what, tag, k) },
		func(k string) { added(answer, "%s now has the case %s %q", what, tag, k) },
		func(k string) {
			before, after := map[string]any{kwRef: oldCases[k]}, map[string]any{kwRef: nowCases[k]}
			if wasOpen && c.endsNow(before, after) {
				// A program that does not know it takes the offer for blocked.
				c.first("%s %q can name a code while it is still open", what, k)
			}
			c.schema(what, before, after, answer)
		})
}

// nested compares the schema a schema holds under k. None, and true, take
// any value.
func (c *check) nested(what, k string, was, is map[string]any, answer bool) {
	limits := func(v any) bool { return v != nil && v != true }
	_, before := was[k].(map[string]any)
	_, after := is[k].(map[string]any)
	switch {
	case before && after:
		c.schema(what, was[k], is[k], answer)
	case limits(was[k]) && !limits(is[k]):
		c.more(answer, "%s can now be anything", what)
	case limits(is[k]) && !limits(was[k]):
		c.less(answer, "%s can no longer be anything", what)
	case limits(was[k]) && !reflect.DeepEqual(was[k], is[k]):
		c.first("%s changed", what)
	}
}

// endsNow reports whether is, an offer of a call, can end at a known time
// (blocked_from), which was could not.
func (c *check) endsNow(was, is map[string]any) bool {
	old, _ := resolve(c.was, was)
	now, _ := resolve(c.is, is)
	return members(old, "properties")["blocked_from"] == nil && members(now, "properties")["blocked_from"] != nil
}
