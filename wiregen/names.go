package wiregen

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"go/types"
	"maps"
	"regexp"
	"slices"
	"strings"
)

func decoderName(typeName string) string {
	return "decode" + typeName
}

// pathName returns a decoder's error-path name for a registered type: its TS
// name in snake_case.
func pathName(typeName string) string {
	var b strings.Builder
	runes := []rune(typeName)
	for i, ru := range runes {
		if ru < 'A' || ru > 'Z' {
			b.WriteRune(ru)
			continue
		}
		if needsWordBreak(runes, i) {
			b.WriteByte('_')
		}
		b.WriteRune(ru + 32)
	}
	return b.String()
}

// needsWordBreak reports whether an underscore should precede runes[i] (which
// the caller has determined is an uppercase letter): after a lowercase letter
// (camelCase boundary), or at the tail of an acronym immediately followed by a
// lowercase letter (e.g. the "S" in "HTTPServer").
func needsWordBreak(runes []rune, i int) bool {
	if i == 0 {
		return false
	}
	prev := runes[i-1]
	if prev >= 'a' && prev <= 'z' {
		return true
	}
	return prev >= 'A' && prev <= 'Z' && i+1 < len(runes) && runes[i+1] >= 'a' && runes[i+1] <= 'z'
}

func enumConstName(goTypeName string) string {
	name := goTypeName
	var b strings.Builder
	runes := []rune(name)
	for i, ru := range runes {
		switch {
		case ru >= 'a' && ru <= 'z':
			b.WriteRune(ru - 32)
		case ru >= 'A' && ru <= 'Z':
			if needsWordBreak(runes, i) {
				b.WriteByte('_')
			}
			b.WriteRune(ru)
		default:
			// Digits, '_', '$' pass through unchanged (the old unconditional
			// ru-32 corrupted them into control characters / other symbols).
			b.WriteRune(ru)
		}
	}
	b.WriteString("S")
	return b.String()
}

// keepIdentRune reports whether r is valid in a TS identifier: letters, '_'
// and '$' are always allowed; a digit is allowed only when a prefix has
// already been emitted (hasPrefix), so an identifier never starts with a digit.
func keepIdentRune(r rune, hasPrefix bool) bool {
	if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_' || r == '$' {
		return true
	}
	return hasPrefix && r >= '0' && r <= '9'
}

// isValidTSIdent reports whether s is usable as a bare TS identifier (an
// interface/object property name or a member access needs no quoting). It
// mirrors keepIdentRune's char-class and rejects the empty string and any
// leading digit.
func isValidTSIdent(s string) bool {
	if s == "" || (s[0] >= '0' && s[0] <= '9') {
		return false
	}
	for i, r := range s {
		if !keepIdentRune(r, i > 0) {
			return false
		}
	}
	return true
}

// tsPropName renders wireName as a TS property name: bare when it is a valid
// identifier (preserving existing golden output), otherwise a double-quoted
// string-literal key so a non-identifier JSON key (e.g. "content-type") stays
// valid TypeScript.
func tsPropName(wireName string) string {
	if isValidTSIdent(wireName) {
		return wireName
	}
	return "\"" + tsStringLiteral(wireName) + "\""
}

// tsMemberRef renders a member access into the decoded out object: ".name" for
// a valid identifier (preserving existing golden output), otherwise ["name"]
// bracket access so a non-identifier JSON key stays valid TypeScript.
func tsMemberRef(wireName string) string {
	if isValidTSIdent(wireName) {
		return "." + wireName
	}
	return "[\"" + tsStringLiteral(wireName) + "\"]"
}

// tsLiteralKey renders wireName as an object-literal key. A literal
// "__proto__" key sets the prototype; the computed form makes an own
// property (ECMA-262 PropertyDefinitionEvaluation, __proto__ property names).
func tsLiteralKey(wireName string) string {
	if wireName == protoKey {
		return "[\"" + protoKey + "\"]"
	}
	return tsPropName(wireName)
}

// tsQuotedKey renders key as a quoted object-literal key, computed for
// "__proto__", which quoted sets the prototype as a bare key does.
func tsQuotedKey(key string) string {
	q := "\"" + tsStringLiteral(key) + "\""
	if key == protoKey {
		return "[" + q + "]"
	}
	return q
}

// setOwn renders the statement giving out the own property wireName; an
// assignment to "__proto__" would call the prototype setter instead.
func setOwn(wireName, expr string) string {
	if wireName == protoKey {
		return "globalThis.Object.defineProperty(out, \"" + protoKey + "\", { value: " + expr + ", enumerable: true, writable: true, configurable: true })"
	}
	return "out" + tsMemberRef(wireName) + " = " + expr
}

const protoKey = "__proto__"

// sanitizeTSIdent strips characters that are not valid in a TS identifier,
// preserving case and underscores.
func sanitizeTSIdent(s string) string {
	var b strings.Builder
	for _, r := range s {
		if keepIdentRune(r, b.Len() > 0) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// esBindingReserved are the names no ES-module value binding may take: the
// ES keywords, the strict-mode reserved words (generated files are ES
// modules), module-level `await` and the restricted names `eval` and
// `arguments`. A standalone constant is held to these alone, since the
// constants module declares no type and no decoder and reads no global.
var esBindingReserved = map[string]bool{
	// ES keywords
	"break": true, "case": true, "catch": true, "class": true, "const": true,
	"continue": true, "debugger": true, "default": true, "delete": true,
	"do": true, "else": true, "enum": true, "export": true, "extends": true,
	"false": true, "finally": true, "for": true, "function": true, "if": true,
	"import": true, "in": true, "instanceof": true, "new": true, "null": true,
	"return": true, "super": true, "switch": true, "this": true, "throw": true,
	"true": true, "try": true, "typeof": true, "var": true, "void": true,
	"while": true, "with": true,
	// strict-mode reserved words, restricted binding names, module-level await
	"implements": true, "interface": true, "let": true, "package": true,
	"private": true, "protected": true, "public": true, "static": true,
	"yield": true, "await": true, "eval": true, "arguments": true,
}

// tsReservedWords are the identifiers a type, an enum or an endpoint function
// must never take: esBindingReserved, the two globals the other modules read
// bare (`undefined`, and `globalThis`, through which they name every other),
// the predefined type names no interface or type alias may take (TS2427,
// TS2457), and the decoder's locals (`o`, `out`, `v`).
var tsReservedWords = func() map[string]bool {
	m := maps.Clone(esBindingReserved)
	for _, w := range []string{
		"undefined", "globalThis",
		"any", "bigint", "boolean", "never", "number", "object", "string", "symbol", "unknown",
		"o", "out", "v",
	} {
		m[w] = true
	}
	return m
}()

// tsStringLiteral escapes a string for safe embedding in a TS double-quoted string literal.
func tsStringLiteral(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// jsString renders s as a JS string literal, with every quote and line
// terminator escaped.
func jsString(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // a string always encodes
	return strings.TrimSuffix(b.String(), "\n")
}

// sortedEnums lists the registered enums by TS name, then by Go name among
// two claimTypeIdents refuses for sharing one.
func (g *generator) sortedEnums() []Type {
	return slices.SortedFunc(maps.Keys(g.enums), func(a, b Type) int {
		return cmp.Or(strings.Compare(g.names[a], g.names[b]), compareTypes(a, b))
	})
}

// validatorsExports are the names the validators module exports, which the
// other modules import, in the order an import line lists them; Decoder,
// the one type, stays first.
var validatorsExports = []string{
	"Decoder", "own", "asObject", "asArray", helperReqStr, helperReqNum, helperReqBool,
	helperReqRaw, "optStr", "optNum", "optBool", "reqOneOf", helperDecodeArray, helperDecodeRecord,
	"checkRange", "checkBytes", "checkPattern", "checkDecimal", "checkKeys", "checkCount", "checkUnique",
	"checkInstant", "checkInstantKeys",
}

// enumValuesIdent is the types module's one value export: every enum's
// values, keyed by its TS name.
const enumValuesIdent = "ENUM_VALUES"

// arbitrariesIdents are the names the arbitraries module binds itself.
var arbitrariesIdents = []string{"fc", "arbModel", "ARBITRARY_BY_TYPE", arbHelperScalar, arbHelperText, arbHelperDistinct, arbHelperUnrank, "utf8Counts"}

// claimIdents claims every top-level identifier the generated modules bind
// or import, but the types' and enums' (claimTypeIdents'), in one namespace,
// refusing a name two of them would take: the modules import each other's
// exports, so a repeat is a TS compile error or a silently shadowed binding.
// It returns the claims for the endpoints to join.
func (g *generator) claimIdents() (map[string]string, error) {
	c := identClaims{taken: map[string]string{}}
	c.claim("the validators module", validatorsExports...)
	c.claim("the types module", enumValuesIdent)
	if len(g.Events) > 0 {
		c.claim("the events module", eventsIdents...)
	}
	if g.writesClient() {
		c.claim("the client module", clientReserved...)
		c.claim("the client module", g.clientConstants()...)
	}
	if len(g.errorDetails()) > 0 {
		c.claim("the client module", detailIdents...)
	}
	c.claim("the client module", formatterImports(g.endpoints)...)
	if g.o.arbitraries {
		c.claim("the arbitraries module", arbitrariesIdents...)
	}
	return c.taken, errors.Join(c.errs...)
}

// claimTypeIdents joins taken with the TS names of the planned types and of
// every enum, refusing two types or enums taking one, and, when TS files are
// written, with the identifiers the TS files derive from them.
func (g *generator) claimTypeIdents(engine *astEngine, taken map[string]string) error {
	c := identClaims{taken: taken}
	ts, arbs := g.o.tsDir != "", g.o.arbitraries
	for _, ti := range engine.types {
		label := typeLabel(ti.Type)
		c.claim(label, ti.Name)
		if !ts {
			continue
		}
		if engine.decoded(ti.Type) {
			c.claim(label, decoderName(ti.Name))
		}
		if engine.requestForms().renamed(ti.Type) {
			c.claim("the request form of "+label, inputName(ti.Name))
		}
		if arbs {
			c.claim("the arbitrary of "+label, arbName(ti.Name))
		}
	}
	g.claimEnumIdents(&c)
	return errors.Join(c.errs...)
}

func (g *generator) claimEnumIdents(c *identClaims) {
	for _, wt := range g.sortedEnums() {
		label, name := enumLabel(wt), g.names[wt]
		c.claim(label, name)
		if g.o.tsDir == "" {
			continue
		}
		c.claim(label, enumConstName(name))
		if g.enums[wt].open {
			c.claim(label, listedName(name))
		}
		if g.o.arbitraries {
			c.claim("the arbitrary of "+label, arbName(name))
		}
	}
}

// identClaims is one TS namespace's claims, by identifier, and every
// refused repeat.
type identClaims struct {
	taken map[string]string
	errs  []error
}

func (c *identClaims) claim(who string, ids ...string) {
	for _, id := range ids {
		if prev, dup := c.taken[id]; dup {
			c.errs = append(c.errs, identCollision(prev, who, id))
			continue
		}
		c.taken[id] = who
	}
}

// identCollision refuses two claimants of one TS identifier.
func identCollision(prev, who, id string) error {
	return fmt.Errorf("wiregen: %s and %s both emit the TS identifier %s; rename one of the Go types, or give one a TSNames entry", prev, who, id)
}

// The rule of a table's field names, and the edges of the words in a name
// that breaks it: a capital after a small letter or digit, and an
// abbreviation's last capital before a word, but not before its plural s.
var (
	snakeCase   = regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+)*$`)
	wordStart   = regexp.MustCompile(`([a-z0-9])([A-Z])`)
	shortForm   = regexp.MustCompile(`([A-Z])([A-Z](?:[a-rt-z]|s[a-z]))`)
	betweenWord = regexp.MustCompile(`[^a-z0-9\x{80}-\x{10ffff}]+`)
)

// spellingRefusal is why a table's field may not have the wire name name,
// with the right spelling where name holds one, or "".
func spellingRefusal(name string) string {
	if snakeCase.MatchString(name) {
		return ""
	}
	why := fmt.Sprintf("has the wire name %q, which is not snake_case", name)
	right := shortForm.ReplaceAllString(wordStart.ReplaceAllString(name, "${1}_$2"), "${1}_$2")
	right = strings.Trim(betweenWord.ReplaceAllString(strings.ToLower(right), "_"), "_")
	if !snakeCase.MatchString(right) {
		return why
	}
	return why + "; write " + right
}

// foreignNames reports whether t itself says, by a method
// ForeignNames() string, that another standard gives its fields their names.
// One that an embedded type brings speaks of that type's fields alone.
func foreignNames(t types.Type) bool {
	sel := types.NewMethodSet(t).Lookup(nil, "ForeignNames")
	if sel == nil || len(sel.Index()) > 1 {
		return false
	}
	sig, ok := sel.Type().(*types.Signature)
	return ok && sig.Params().Len() == 0 && sig.Results().Len() == 1 && types.Identical(sig.Results().At(0).Type(), types.Typ[types.String])
}
