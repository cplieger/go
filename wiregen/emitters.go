package wiregen

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/cplieger/go/core/jsonx"
	"github.com/cplieger/go/httpwire"
)

const (
	tsUnknown      = "unknown"
	tsIdentityCast = "(v) => v as unknown"
	tsBoolean      = "boolean"
	tsString       = "string"
	tsNumber       = "number"
	tsUndefined    = "undefined"
	tsBlob         = "globalThis.Blob"

	helperDecodeArray  = "decodeArray"
	helperDecodeRecord = "decodeRecord"
	helperReqStr       = "reqStr"
	helperReqNum       = "reqNum"
	helperReqBool      = "reqBool"
	helperReqRaw       = "reqRaw"
)

// --- types generation ---

func (g *generator) generateTypes(w *strings.Builder, engine *astEngine) {
	w.WriteString(headerComment)
	g.emitEnumTypes(w)
	emitUnionTypes(w, engine)
	emitStructInterfaces(w, engine)
}

// listedName is the TS type of the values an open enum lists, which is all a
// request may send.
func listedName(enum string) string { return enum + "Listed" }

// answerForm is f as an answer carries it: an open enum is text within its
// bounds, any other value f itself.
func (g *generator) answerForm(f *fieldInfo) *fieldInfo {
	if f.Kind != kindEnum || !g.enums[f.Ref].open {
		return f
	}
	text := *f
	text.Kind, text.TSType, text.Bounds = kindString, tsString, g.enums[f.Ref].bounds
	return &text
}

// emitEnumTypes writes the `export type X = "a" | "b";` string-union aliases,
// then ENUM_VALUES listing each one's values, sorted by name.
func (g *generator) emitEnumTypes(w *strings.Builder) {
	enums := g.sortedEnums()
	for _, wt := range enums {
		name := g.names[wt]
		if g.enums[wt].open {
			w.WriteString("/** The values " + name + " lists. An answer may carry another one, which a later server added: show it as it is. */\n")
			w.WriteString("export type " + listedName(name) + " = ")
			writeQuoted(w, g.enums[wt].values, " | ")
			w.WriteString(";\n\nexport type " + name + " = " + listedName(name) + " | (string & {});\n\n")
			continue
		}
		w.WriteString("export type " + name + " = ")
		writeQuoted(w, g.enums[wt].values, " | ")
		w.WriteString(";\n\n")
	}
	if len(enums) == 0 {
		return
	}
	w.WriteString("export const " + enumValuesIdent + " = {\n")
	for _, wt := range enums {
		w.WriteString("  " + tsLiteralKey(g.names[wt]) + ": [")
		writeQuoted(w, g.enums[wt].values, ", ")
		w.WriteString("],\n")
	}
	w.WriteString("} as const;\n\n")
}

// writeQuoted writes values as TS string literals joined by sep.
func writeQuoted(w *strings.Builder, values []string, sep string) {
	for i, v := range values {
		if i > 0 {
			w.WriteString(sep)
		}
		w.WriteString("\"" + tsStringLiteral(v) + "\"")
	}
}

func emitUnionTypes(w *strings.Builder, engine *astEngine) {
	for _, ti := range engine.types {
		if ti.Union != nil {
			engine.requestForms().emitForms(w, ti)
		}
	}
}

func emitStructInterfaces(w *strings.Builder, engine *astEngine) {
	for _, ti := range engine.types {
		if ti.Union == nil {
			engine.requestForms().emitForms(w, ti)
		}
	}
}

// emitInterfaceField writes one `name: type;` (or `name?: type;`) object
// type member at indent, prefixed by its JSDoc when present, in the request
// form in names, or the response form when in is nil.
func emitInterfaceField(w *strings.Builder, f *fieldInfo, indent string, in *inputs) {
	writeDoc(w, f.Doc, indent)
	optional, ts := f.optional(), f.memberTS()
	if in != nil {
		optional, ts = f.optionalIn(), in.member(f)
	}
	q := ""
	if optional {
		q = "?"
	}
	w.WriteString(indent + tsPropName(f.WireName) + q + ": " + ts + ";\n")
}

// writeDoc writes doc, a JSDoc block or "", each line at indent.
func writeDoc(w *strings.Builder, doc, indent string) {
	for l := range strings.Lines(doc) {
		w.WriteString(indent + l)
	}
}

// --- decoders generation ---

// usedIdents accumulates the identifiers decoder emission actually uses, so
// the import/const header lines come from what was emitted rather than from
// scanning the emitted text, which could match an identifier inside an
// emitted string literal.
type usedIdents struct {
	helpers  map[string]bool // validators-contract helpers called
	types    map[string]bool // TS type / enum-type names referenced
	enums    map[string]bool // TS enum names whose const value array is referenced
	decoders map[string]bool // generated decoder functions referenced (client emission)
}

func newUsedIdents() *usedIdents {
	return &usedIdents{
		helpers:  map[string]bool{},
		types:    map[string]bool{},
		enums:    map[string]bool{},
		decoders: map[string]bool{},
	}
}

func (u *usedIdents) helper(name string)     { u.helpers[name] = true }
func (u *usedIdents) typeRef(tsName string)  { u.types[tsName] = true }
func (u *usedIdents) enumUse(name string)    { u.enums[name] = true }
func (u *usedIdents) decoderRef(name string) { u.decoders[name] = true }

func (g *generator) generateDecoders(w *strings.Builder, engine *astEngine) {
	body, used := g.decoderBodies(engine)

	w.WriteString(headerComment)
	emitHelperImports(w, used, len(engine.types) > 0)
	g.emitTypeImports(w, used, engine)
	g.emitEnumConsts(w, used)
	w.WriteString(body)
}

// decoderBodies returns the decoders' body and the identifiers it used,
// which decide the import and const lines above it. Decoders read answers,
// so a type no answer carries has none.
func (g *generator) decoderBodies(engine *astEngine) (string, *usedIdents) {
	var bodies strings.Builder
	used := newUsedIdents()
	for _, ti := range engine.types {
		if ti.Union == nil && engine.decoded(ti.Type) {
			g.emitDecoder(&bodies, ti, used)
		}
	}
	for _, ti := range engine.types {
		if ti.Union != nil && engine.decoded(ti.Type) {
			g.emitUnionDecoder(&bodies, ti, used)
		}
	}
	return bodies.String(), used
}

// emitHelperImports writes the validators-module import, listing (in the
// contract's canonical order) only the helpers the emitted decoders call,
// and the Decoder type only when a decoder is declared with it: a consumer's
// noUnusedLocals refuses an unread import.
func emitHelperImports(w *strings.Builder, used *usedIdents, decoders bool) {
	var names []string
	for _, h := range validatorsExports[1:] {
		if used.helpers[h] {
			names = append(names, h)
		}
	}
	if decoders {
		names = append(names, "type Decoder")
	}
	if len(names) > 0 {
		w.WriteString("import { " + strings.Join(names, ", ") + " } from \"" + moduleImport(validatorsFile) + "\";\n")
	}
}

// emitTypeImports writes the `import type { … }` line for the type/enum names
// the emitted decoders reference, sorted; it emits nothing when none are used.
func (g *generator) emitTypeImports(w *strings.Builder, used *usedIdents, engine *astEngine) {
	candidateNames := make([]string, 0, len(engine.types)+len(g.enums))
	for _, ti := range engine.types {
		candidateNames = append(candidateNames, ti.Name)
	}
	for wt := range g.enums {
		candidateNames = append(candidateNames, g.names[wt])
	}
	usedSet := map[string]bool{}
	for _, n := range candidateNames {
		if used.types[n] {
			usedSet[n] = true
		}
	}
	sorted := slices.Sorted(maps.Keys(usedSet))
	if len(sorted) > 0 {
		w.WriteString("import type { ")
		w.WriteString(strings.Join(sorted, ", "))
		w.WriteString(" } from \"" + moduleImport(typesFile) + "\";\n")
	}
	w.WriteString("\n")
}

// emitEnumConsts writes the `const XS = [...] as const;` value arrays for the
// enums the emitted decoders reference (deduped), then a trailing blank line.
func (g *generator) emitEnumConsts(w *strings.Builder, used *usedIdents) {
	emitted := map[string]bool{}
	for _, wt := range g.sortedEnums() {
		constN := enumConstName(g.names[wt])
		if emitted[constN] || !emitsEnumConst(used, g.names[wt]) {
			continue
		}
		emitted[constN] = true
		w.WriteString("const " + constN + " = [")
		writeQuoted(w, g.enums[wt].values, ", ")
		w.WriteString("] as const;\n")
	}
	if len(emitted) > 0 {
		w.WriteString("\n")
	}
}

// emitsEnumConst reports whether the decoders module declares enum name's
// value array, which it does only where a decoder reads it.
func emitsEnumConst(used *usedIdents, name string) bool {
	return used.enums[name]
}

func (g *generator) emitDecoder(w *strings.Builder, ti *typeInfo, used *usedIdents) {
	tn := ti.Name
	path := "$." + pathName(tn)
	if ti.Map != nil {
		g.emitMapDecoder(w, ti, tn, path, used)
		return
	}
	used.helper("asObject")
	used.typeRef(tn)
	w.WriteString("export const " + decoderName(ti.Name) + ": Decoder<" + tn + "> = (v) => {\n")
	if len(ti.Fields) == 0 {
		// No field reads o, so bind none: a consumer's noUnusedLocals refuses
		// an unread local.
		w.WriteString("  asObject(v, \"" + path + "\");\n  return {};\n};\n\n")
		return
	}
	w.WriteString("  const o = asObject(v, \"" + path + "\");\n")
	fields := make([]*fieldInfo, 0, len(ti.Fields))
	for i := range ti.Fields {
		fields = append(fields, &ti.Fields[i])
	}
	g.emitFieldDecodes(w, tn, "", fields, path, used)
	w.WriteString("};\n\n")
}

// emitMapDecoder writes a named map type's decoder: each value decoded with
// the value's decoder and checked by its bounds, a decimal key checked by
// checkKeys and an instant key by checkInstantKeys (keyCheck), null read as
// {}, as encoding/json writes a nil map. The map takes no bound itself
// (bounds.misfit).
func (g *generator) emitMapDecoder(w *strings.Builder, ti *typeInfo, tn, path string, used *usedIdents) {
	used.helper(helperDecodeRecord)
	used.typeRef(tn)
	// The body's path, "$.x", is passed as the segment x under "$", so every
	// nested path names the body as a field's
	// value would.
	decode := helperDecodeRecord + "(v, " + g.elemDecoderExpr(ti.Map.Elem, strings.TrimPrefix(path, "$."), "$", used) + ", \"" + path + "\")"
	decode = ti.Map.keyCheck(decode, "\""+path+"\"", used)
	w.WriteString("export const " + decoderName(ti.Name) + ": Decoder<" + tn + "> = (v) => v === null ? {} : " + decode + ";\n\n")
}

// emitFieldDecodes writes the statements that decode fields from o into an
// out of type outType and return it; lead, when set, is out's first member.
func (g *generator) emitFieldDecodes(w *strings.Builder, outType, lead string, fields []*fieldInfo, path string, used *usedIdents) {
	var reqFields, optFields []*fieldInfo
	for _, f := range fields {
		if f.optional() {
			optFields = append(optFields, f)
		} else {
			reqFields = append(reqFields, f)
		}
	}
	if lead != "" || len(reqFields) > 0 || len(optFields) > 0 {
		w.WriteString("  const out: " + outType + " = {\n")
		if lead != "" {
			w.WriteString("    " + lead + ",\n")
		}
		for _, f := range reqFields {
			w.WriteString("    " + tsLiteralKey(f.WireName) + ": " + g.reqExpr(f, path, used) + ",\n")
		}
		w.WriteString("  };\n")
	} else {
		w.WriteString("  const out: " + outType + " = {};\n")
	}
	for _, f := range optFields {
		g.emitOptionalField(w, f, path, used)
	}
	w.WriteString("  return out;\n")
}

// reqExpr decodes f's present value; a required nullable f keeps null, which
// no bound check sees.
func (g *generator) reqExpr(f *fieldInfo, path string, used *usedIdents) string {
	f = g.answerForm(f)
	wn := tsStringLiteral(f.WireName)
	decode := f.checkedBounds().validatorCheck(g.reqDecode(f, path, used), "\""+path+"."+wn+"\"", used)
	if f.nullable() && !f.optional() {
		return ownRead(wn, used) + " === null ? null : " + decode
	}
	return decode
}

// ownRead is the expression reading o's own property wn; an inherited one
// (constructor, toString) reads as absent.
func ownRead(wn string, used *usedIdents) string {
	used.helper("own")
	return "own(o, \"" + wn + "\")"
}

// reqDecode is reqExpr before the bound checks and the nullable guard.
// refusesNull decides whether null is refused (presence.go); otherwise null
// reaches it only as raw JSON, kept as data, or as encoding/json's nil
// collection or []byte, which reads as empty.
func (g *generator) reqDecode(f *fieldInfo, path string, used *usedIdents) string {
	wn := tsStringLiteral(f.WireName)
	at := ", \"" + path + "\")"
	if f.Const != "" {
		used.helper("reqOneOf")
		return "reqOneOf(o, \"" + wn + "\", [" + f.TSType + "] as const" + at
	}
	switch f.Kind {
	case kindRaw:
		return wholeRead(f, wn, path, used)
	case kindBytes:
		used.helper(helperReqStr)
		if f.refusesNull() || f.nullable() {
			return "reqStr(o, \"" + wn + "\"" + at
		}
		return ownRead(wn, used) + " === null ? \"\" : reqStr(o, \"" + wn + "\"" + at
	case kindSlice, kindMap:
		return g.collectionDecode(f, wn, path, used)
	case kindEnum:
		used.helper("reqOneOf")
		used.enumUse(f.RefName)
		return "reqOneOf(o, \"" + wn + "\", " + enumConstName(f.RefName) + at
	case kindStruct:
		return decoderName(f.RefName) + "(" + wholeRead(f, wn, path, used) + ")"
	case kindString, kindNumber, kindInt, kindUint, kindBool, kindQuoted, kindTime:
		// A primitive reads through its helper below.
	}
	helper := primHelpers[f.Kind]
	used.helper(helper)
	return helper + "(o, \"" + wn + "\"" + at
}

// wholeRead reads f's value for a decode that takes it whole: checked
// present at f's path when f is required, as nothing after it names the
// field, and read bare when optional, whose guard already did.
func wholeRead(f *fieldInfo, wn, path string, used *usedIdents) string {
	if f.optional() {
		return ownRead(wn, used)
	}
	return presentRead(wn, path, used)
}

func presentRead(wn, path string, used *usedIdents) string {
	used.helper(helperReqRaw)
	return helperReqRaw + "(o, \"" + wn + "\", \"" + path + "\")"
}

// collectionDecode is reqDecode for a slice or map field; null reads as
// empty unless f refusesNull or is nullable.
func (g *generator) collectionDecode(f *fieldInfo, wn, path string, used *usedIdents) string {
	if f.mapRef() {
		if f.refusesNull() || f.nullable() {
			used.helper("asObject")
			return decoderName(f.RefName) + "(asObject(" + ownRead(wn, used) + ", \"" + path + "." + wn + "\"))"
		}
		// The named map's own decoder reads null as empty.
		return decoderName(f.RefName) + "(" + wholeRead(f, wn, path, used) + ")"
	}
	read := ownRead(wn, used)
	helper, empty := helperDecodeArray, "[]"
	if f.Kind == kindMap {
		helper, empty = helperDecodeRecord, "{}"
	}
	used.helper(helper)
	decode := helper + "(" + read + ", " + g.elemDecoderExpr(f.Elem, wn, path, used) + ", \"" + path + "." + wn + "\")"
	decode = f.keyCheck(decode, "\""+path+"."+wn+"\"", used)
	if f.refusesNull() || f.nullable() {
		return decode
	}
	return read + " === null ? " + empty + " : " + decode
}

var primHelpers = map[wireKind]string{
	kindString: helperReqStr, kindTime: helperReqStr, kindQuoted: helperReqStr, kindBool: helperReqBool,
	kindNumber: helperReqNum, kindInt: helperReqNum, kindUint: helperReqNum,
}

// emitOptionalField decodes f into out when present. Null reads as absent,
// except as a json.RawMessage's data and where a Count bound refuses it. The
// block scopes its local, so no field name can collide with it.
func (g *generator) emitOptionalField(w *strings.Builder, f *fieldInfo, path string, used *usedIdents) {
	cond := "$v !== undefined"
	if f.Kind != kindRaw && !f.refusesNull() {
		cond += " && $v !== null"
	}
	w.WriteString("  {\n    const $v = " + ownRead(tsStringLiteral(f.WireName), used) + ";\n")
	w.WriteString("    if (" + cond + ") " + setOwn(f.WireName, g.reqExpr(f, path, used)) + ";\n  }\n")
}

// elemDecoderExpr returns the per-element decoder expression for the slice
// element or map value described by elem. wn and path are the owning field's
// wire name and type-level path: a mapping's element decoder keeps its
// (obj, key, path) contract by being called through a synthesized single-key
// object carrying the real wire name, so its error messages locate the actual
// field (decodeArray prefixes the element's index and decodeRecord [*]).
func (g *generator) elemDecoderExpr(elem *fieldInfo, wn, path string, used *usedIdents) string {
	elem = g.answerForm(elem)
	dec := g.elemDecode(elem, wn, path, used)
	if b := elem.checkedBounds(); b != nil {
		dec = "(v) => " + b.validatorCheck("("+dec+")(v)", "\""+path+"."+wn+"\"", used)
	}
	if elem.nullable() {
		dec = "(v) => v === null ? null : (" + dec + ")(v)"
	}
	return dec
}

// elemDecode is elemDecoderExpr before the element's bound checks and its
// null guard. Each collection level with no pointer accepts null as empty,
// as encoding/json writes a nil one, unless a Count lower bound refuses it.
func (g *generator) elemDecode(elem *fieldInfo, wn, path string, used *usedIdents) string {
	switch elem.Kind {
	case kindSlice, kindMap:
		if elem.mapRef() {
			return decoderName(elem.RefName)
		}
		helper, empty := helperDecodeArray, "[]"
		if elem.Kind == kindMap {
			helper, empty = helperDecodeRecord, "{}"
		}
		used.helper(helper)
		decode := helper + "(v, " + g.elemDecoderExpr(elem.Elem, wn, path, used) + ", \"" + path + "." + wn + "\")"
		decode = elem.keyCheck(decode, "\""+path+"."+wn+"\"", used)
		if elem.refusesNull() || elem.nullable() {
			return "(v) => " + decode
		}
		return "(v) => v === null ? " + empty + " : " + decode
	case kindStruct:
		return decoderName(elem.RefName)
	case kindEnum:
		constName := enumConstName(elem.RefName)
		used.enumUse(elem.RefName)
		used.typeRef(elem.RefName)
		return "(v) => { const s = v as string; if (!" + constName + ".includes(s as never)) throw new globalThis.TypeError(\"invalid enum value\"); return s as " + elem.RefName + "; }"
	case kindBytes:
		check := "if (typeof v !== \"string\") throw new globalThis.TypeError(\"expected string\"); return v; }"
		if elem.nullable() {
			return "(v) => { " + check
		}
		// A nil []byte element marshals to null, which reads as empty.
		return "(v) => { if (v === null) return \"\"; " + check
	case kindRaw:
		return tsIdentityCast
	case kindString, kindNumber, kindInt, kindUint, kindBool, kindQuoted, kindTime:
		// A primitive element is checked by its TypeScript type below.
	}
	ts := elem.TSType
	check := "typeof v !== \"" + ts + "\""
	if ts == tsNumber {
		// JSON.parse reads 1e400 as Infinity, which reqNum refuses too.
		check += " || !globalThis.Number.isFinite(v)"
	}
	return "(v) => { if (" + check + ") throw new globalThis.TypeError(\"expected " + ts + "\"); return v as " + ts + "; }"
}

// --- arbitraries generation ---

// The emitted collections that can hold a model entry share one depth
// identifier, so fast-check counts nesting across the whole model instead of
// per arbitrary instance: a self-referential slice inside a self-referential
// map is one recursion to the generator, which is what keeps a cyclic
// schema's generated values small.
const (
	arbDepthIdentifier   = "wiregen"
	arbArrayConstraints  = `{ maxLength: 2, size: "small", depthIdentifier: "` + arbDepthIdentifier + `" }`
	arbRecordConstraints = `{ maxKeys: 2, size: "small", depthIdentifier: "` + arbDepthIdentifier + `" }`
	// The shared identifier only biases fast-check toward shallow values, so a
	// recursive type terminates with high probability rather than always, and a
	// deep draw overflows the stack. At this depth on the shared counter a
	// recursive type's oneof is forced to its first branch, a leaf that ends.
	arbRecursionCap = `{ maxDepth: 5, depthIdentifier: "` + arbDepthIdentifier + `" }`
	arbJSON         = "fc.jsonValue()"
	arbJSONNotNull  = arbJSON + ".filter((v) => v !== null)"
	arbString       = `fc.string({ unit: "binary" })`
	arbBool         = "fc.boolean()"
	arbBase64       = "fc.base64String()"
	// A time.Time crosses as RFC 3339 text, which toISOString writes for a
	// date within the four-digit years.
	arbTime         = `fc.date({ min: new globalThis.Date("0000-01-01T00:00:00.000Z"), max: new globalThis.Date("9999-12-31T23:59:59.999Z"), noInvalidDate: true }).map((d) => d.toISOString())`
	arbFiniteNumber = "fc.double({ noNaN: true, noDefaultInfinity: true })"
	arbFiniteFloat  = "fc.float({ noNaN: true, noDefaultInfinity: true })"
)

// The arbitraries module's helpers, each written once a draw calls it.
const (
	arbHelperScalar   = "utf8Scalar"
	arbHelperText     = "utf8Text"
	arbHelperDistinct = "distinctItems"
	arbHelperUnrank   = "utf8Unrank"
)

// arbHelpers are the helpers' declarations in the order the module writes
// them, each after the ones it calls.
var arbHelpers = []struct{ name, body string }{
	{arbHelperScalar, `// utf8Scalar is the code point of index c among the scalars of UTF-8 width
// w, the surrogates left out.
const utf8Scalar = (w: number, c: number): string => {
  switch (w) {
    case 1:
      return globalThis.String.fromCodePoint(c % 0x80);
    case 2:
      return globalThis.String.fromCodePoint(0x80 + (c % 0x780));
    case 3: {
      const p = 0x800 + (c % 0xf000);
      return globalThis.String.fromCodePoint(p < 0xd800 ? p : p + 0x800);
    }
    default:
      return globalThis.String.fromCodePoint(0x10000 + (c % 0x100000));
  }
};
`},
	{arbHelperText, `// utf8Text draws text of lo to hi UTF-8 bytes, every draw in bounds: lo
// bytes, hi bytes, or what fast-check's size gives. Each drawn scalar takes
// its drawn width within what the scalars left still need, and one drawn
// ASCII scalar, repeated, fills what the draw's least still needs (hi for a
// draw at the top).
const utf8Text = (lo: number, hi: number): fc.Arbitrary<string> => {
  const fill = (least: number, most: number): fc.Arbitrary<string> =>
    fc.tuple(fc.array(fc.tuple(fc.nat(3), fc.nat()), { maxLength: most }), fc.nat(0x7f)).map(([picks, pad]) => {
      let room = most;
      let text = "";
      for (const [i, [w, c]] of picks.entries()) {
        const width = 1 + (w % globalThis.Math.min(4, room - (picks.length - i - 1)));
        text += utf8Scalar(width, c);
        room -= width;
      }
      return text + globalThis.String.fromCodePoint(pad).repeat(globalThis.Math.max(0, least - (most - room)));
    });
  return lo === hi ? fill(lo, hi) : fc.oneof(fill(lo, lo), fill(hi, hi), fill(lo, hi));
};
`},
	{arbHelperDistinct, `// distinctItems is k distinct values: the drawn ones in order, then those of
// the lowest ranks the draws missed.
const distinctItems = <T>(k: number, drawn: readonly T[], rank: (r: number) => T): T[] => {
  const out = new globalThis.Set<T>();
  for (const v of drawn) {
    if (out.size === k) {
      break;
    }
    out.add(v);
  }
  for (let r = 0; out.size < k; r++) {
    out.add(rank(r));
  }
  return [...out];
};
`},
	{arbHelperUnrank, `// utf8Counts[n] is the number of UTF-8 texts of n bytes, up to the first
// length with 2^53 - 1 or more; a longer text has more texts.
const utf8Counts = [globalThis.BigInt(1)];

// utf8Unrank is the text of rank r among the texts of at least lo UTF-8
// bytes, shorter texts first, then by each scalar's width and code point. A
// length past the table counts as 2^53 - 1, past every rank, which keeps
// the exact order.
const utf8Unrank = (lo: number, r: number): string => {
  const cap = globalThis.BigInt(globalThis.Number.MAX_SAFE_INTEGER);
  const widths = [0x80, 0x780, 0xf000, 0x100000];
  const count = (n: number): bigint => {
    if (n < 0) {
      return globalThis.BigInt(0);
    }
    while (utf8Counts.length <= n && (utf8Counts[utf8Counts.length - 1] ?? cap) < cap) {
      let c = globalThis.BigInt(0);
      for (const [k, points] of widths.entries()) {
        c += globalThis.BigInt(points) * (utf8Counts[utf8Counts.length - 1 - k] ?? globalThis.BigInt(0));
      }
      utf8Counts.push(c);
    }
    return utf8Counts[n] ?? cap;
  };
  let left = globalThis.BigInt(r);
  let n = lo;
  for (; left >= count(n); n++) {
    left -= count(n);
  }
  // Each scalar before the last m bytes is NUL, m the least length up to n
  // with more texts than the rank left, so a long text costs one repeat, not
  // a step per byte.
  let m = 0;
  while (m < n && count(m) <= left) {
    m++;
  }
  let text = utf8Scalar(1, 0).repeat(n - m);
  n = m;
  while (n > 0) {
    for (const [k, points] of widths.entries()) {
      const rest = count(n - 1 - k);
      const block = globalThis.BigInt(points) * rest;
      if (left < block) {
        text += utf8Scalar(k + 1, globalThis.Number(left / rest));
        left %= rest;
        n -= k + 1;
        break;
      }
      left -= block;
    }
  }
  return text;
};
`},
}

// useArbHelper records that a draw calls helper name, and the helpers it
// calls.
func (g *generator) useArbHelper(name string) {
	if g.arbUsed == nil {
		g.arbUsed = map[string]bool{}
	}
	g.arbUsed[name] = true
	if name == arbHelperText || name == arbHelperUnrank {
		g.arbUsed[arbHelperScalar] = true
	}
}

// arbName is the exported arbitrary's name for a TS type or enum name.
func arbName(tsName string) string { return "arb" + tsName }

// generateArbitraries writes the arbitraries file: one fast-check arbitrary per
// registered enum and per registered type, plus the ARBITRARY_BY_TYPE lookup
// table a consumer's property test iterates.
func (g *generator) generateArbitraries(w *strings.Builder, engine *astEngine) {
	g.arbUsed = nil
	var body strings.Builder
	g.emitEnumArbitraries(&body)
	g.emitTypeArbitraries(&body, engine)
	g.emitArbitraryTable(&body, engine)

	w.WriteString(headerComment)
	w.WriteString("import * as fc from \"" + fastCheckModule + "\";\n")
	g.emitArbTypeImports(w, engine)
	for _, h := range arbHelpers {
		if g.arbUsed[h.name] {
			w.WriteString(h.body + "\n")
		}
	}
	w.WriteString(body.String())
}

// emitArbTypeImports writes the `import type { … }` line naming every type
// form and enum the emitted arbitraries annotate, sorted.
func (g *generator) emitArbTypeImports(w *strings.Builder, engine *astEngine) {
	names := map[string]bool{}
	for _, m := range engine.draws.model {
		if m.name != tsUnknown {
			names[m.name] = true
		}
	}
	for wt := range g.enums {
		names[g.names[wt]] = true
	}
	sorted := slices.Sorted(maps.Keys(names))
	if len(sorted) > 0 {
		w.WriteString("import type { " + strings.Join(sorted, ", ") + " } from \"" + moduleImport(typesFile) + "\";\n")
	}
	w.WriteString("\n")
}

// emitEnumArbitraries writes one fc.constantFrom per registered enum, drawing
// exactly the registered value set — the vocabulary the decoder's reqOneOf
// membership check accepts, from the same members the check was emitted from.
func (g *generator) emitEnumArbitraries(w *strings.Builder) {
	emitted := 0
	for _, wt := range g.sortedEnums() {
		emitted++
		tn, def := g.names[wt], g.enums[wt]
		w.WriteString("export const " + arbName(tn) + ": fc.Arbitrary<" + tn + "> = ")
		w.WriteString("fc.constantFrom(")
		for i, v := range def.values {
			if i > 0 {
				w.WriteString(", ")
			}
			w.WriteString("\"" + tsStringLiteral(v) + "\"")
		}
		if def.open {
			w.WriteString(", \"" + tsStringLiteral(def.unlisted()) + "\"")
		}
		w.WriteString(");\n")
	}
	if emitted > 0 {
		w.WriteString("\n")
	}
}

// arbEnum draws a value of f's enum: any it lists and, in an answer, one an
// open enum lacks.
func (g *generator) arbEnum(f *fieldInfo, in *inputs) string {
	if def := g.enums[f.Ref]; in != nil && def.open {
		return "fc.constantFrom(" + def.listed() + ")"
	}
	return arbName(f.RefName)
}

// listed is an open enum's listed values as TypeScript literals, which a
// request's draws are typed by.
func (d *enumDef) listed() string {
	quoted := make([]string, len(d.values))
	for i, v := range d.values {
		quoted[i] = "\"" + tsStringLiteral(v) + "\" as const"
	}
	return strings.Join(quoted, ", ")
}

// unlisted is a value an open enum's bounds take and its list lacks, or a
// listed one where every text within the bounds is listed.
func (d *enumDef) unlisted() string {
	for n := max(d.bounds.minBytes, 1); n <= min(d.bounds.maxBytes, 64); n++ {
		if v := strings.Repeat("z", n); !slices.Contains(d.values, v) {
			return v
		}
	}
	return d.values[0]
}

// emitTypeArbitraries writes every model entry inside one fc.letrec, then
// one exported const per registered type, the entry under its name; a
// request entry is exported nowhere.
func (g *generator) emitTypeArbitraries(w *strings.Builder, engine *astEngine) {
	model := engine.draws.model
	if len(model) == 0 {
		return
	}
	// fc.letrec ties every reference by name and resolves it when a value is
	// generated, so a mutual cycle (A holds a B, B holds an A) and a self
	// reference both work. A plain const referring to a const declared later
	// would be a temporal-dead-zone ReferenceError at module evaluation, which
	// no consumer's typecheck reports.
	w.WriteString("const arbModel = fc.letrec<{\n")
	for _, m := range model {
		w.WriteString("  " + tsPropName(m.entry) + ": " + m.name + ";\n")
	}
	edges := arbEdges(model)
	reaches := make(map[string]map[string]bool, len(model))
	for _, m := range model {
		reaches[m.entry] = reachableFrom(edges[m.entry], edges)
	}
	var body strings.Builder
	tied := false
	for _, m := range model {
		body.WriteString("  " + tsLiteralKey(m.entry) + ": " + g.arbForType(m, reaches, engine.ends[m.entry]) + ",\n")
		tied = tied || len(edges[m.entry]) > 0
	}
	// The callback names tie only when an arbitrary calls it, so a consumer's
	// noUnusedParameters accepts a registry with no reference between types.
	if tied {
		w.WriteString("}>((tie) => ({\n")
	} else {
		w.WriteString("}>(() => ({\n")
	}
	w.WriteString(body.String())
	w.WriteString("}));\n\n")
	for _, ti := range engine.types {
		tn := ti.Name
		w.WriteString("export const " + arbName(tn) + ": fc.Arbitrary<" + tn + "> = arbModel." + tn + ";\n")
	}
	w.WriteString("\n")
}

// arbForType renders one form's arbitrary: a oneof over the cases for a
// union, a dictionary for a named map, otherwise a record over the fields. A
// form that can reach itself is a depth-capped oneof of its leaf records and
// its full ones; end is a union's end case (rankEnds).
func (g *generator) arbForType(m form, reaches map[string]map[string]bool, end int) string {
	ti, in := m.ti, m.in
	var recursive func(*fieldInfo) bool
	if reaches[m.entry][m.entry] {
		recursive = func(f *fieldInfo) bool {
			for _, ref := range arbRefs(f, in) {
				if ref == m.entry || reaches[ref][m.entry] {
					return true
				}
			}
			return false
		}
	}
	if ti.Union != nil {
		return g.arbForUnion(m, recursive, end)
	}
	if ti.Map != nil {
		return g.arbForMap(ti, in, recursive != nil)
	}
	fields := m.fields[0]
	if len(fields) == 0 {
		return "fc.record({})"
	}
	if recursive == nil {
		return g.arbRecord(fields, in, "  ", nil, nil)
	}
	return "fc.oneof(\n    " + arbRecursionCap + ",\n    " +
		g.arbRecord(fields, in, "    ", recursive, nil) + ",\n    " +
		g.arbRecord(fields, in, "    ", nil, nil) + ",\n  )"
}

// arbRecord renders an fc.record over fields in the form in names, at the
// given closing indent, fixed giving a field's arbitrary by wire name. With a
// non-nil recursive predicate it renders the LEAF record a depth cap forces:
// a recursive field the form may omit is absent, and any other ends by
// arbLeafEnd, while a recursive struct field that must be present and not
// null keeps its tie, because that type is capped too and rankEnds proves
// its capped draw ends.
func (g *generator) arbRecord(fields []*fieldInfo, in *inputs, indent string, recursive func(*fieldInfo) bool, fixed map[string]string) string {
	var b strings.Builder
	var required []string
	b.WriteString("fc.record(\n" + indent + "  {\n")
	for _, f := range fields {
		leaf := recursive != nil && recursive(f)
		omit := f.mayOmit(in)
		if leaf && omit {
			continue
		}
		if !omit {
			required = append(required, "\""+tsStringLiteral(f.WireName)+"\"")
		}
		// Only the expression written is rendered: rendering marks the helpers
		// it calls, and a helper no draw calls fails noUnusedLocals.
		var expr string
		if leaf {
			expr = g.arbLeafEnd(f, in, false)
		}
		if fx, ok := fixed[f.WireName]; ok && expr == "" {
			expr = fx
		}
		if expr == "" {
			expr = g.arbFieldExpr(f, in)
		}
		b.WriteString(indent + "    " + tsLiteralKey(f.WireName) + ": " + expr + ",\n")
	}
	b.WriteString(indent + "  },\n")
	// An optional key is ABSENT from the generated record rather than present
	// and undefined: the two are the same to JSON, and absence is the only one
	// assignable to the emitted `key?: T` under exactOptionalPropertyTypes.
	b.WriteString(indent + "  { requiredKeys: [" + strings.Join(required, ", ") + "] },\n" + indent + ")")
	return b.String()
}

// arbLeafEnd is the value that ends a recursive f in a leaf record, in the
// form in names, as a member or, with elem, a collection element: null where
// the form allows it, an empty collection where its Count allows one, else
// a collection of the Count's least length whose items end the same way, a
// tie among them. It is "" for a struct tie, which ends through its own cap.
func (g *generator) arbLeafEnd(f *fieldInfo, in *inputs, elem bool) string {
	if f.mayBeNull(in, elem) {
		return "fc.constant(null)"
	}
	switch f.Kind {
	case kindSlice:
		n := f.leastItems()
		if n == 0 {
			return "fc.constant<" + tsIn(f, in) + ">([])"
		}
		item := g.arbLeafEnd(f.Elem, in, true)
		if item == "" {
			item = g.arbElemValue(f.Elem, in)
		}
		return fmt.Sprintf("fc.array(%s, { minLength: %d, maxLength: %d, depthIdentifier: %q })", item, n, n, arbDepthIdentifier)
	case kindMap:
		return "fc.constant<" + tsIn(f, in) + ">({})"
	}
	return ""
}

// arbRefs lists the model entries a field's arbitrary ties to in the form
// in names.
func arbRefs(f *fieldInfo, in *inputs) []string {
	refs := refFields(f)
	out := make([]string, 0, len(refs))
	for _, r := range refs {
		out = append(out, refName(r, in))
	}
	return out
}

// arbForMap is a named map's arbitrary in the form in names: a dictionary of
// its value, capped with the empty map, which ends it, when the map reaches
// itself. The null a request body of the map may hold is the body's
// (bodyType), not the map's.
func (g *generator) arbForMap(ti *typeInfo, in *inputs, recursive bool) string {
	dict := g.arbElemValue(ti.Map, in)
	if !recursive {
		return dict
	}
	return "fc.oneof(\n    " + arbRecursionCap + ",\n    fc.constant({}),\n    " + dict + ",\n  )"
}

// arbEdges maps each model entry to the entries its arbitrary ties to.
func arbEdges(model []form) map[string][]string {
	edges := make(map[string][]string, len(model))
	for _, m := range model {
		for _, fields := range m.fields {
			for _, f := range fields {
				edges[m.entry] = append(edges[m.entry], arbRefs(f, m.in)...)
			}
		}
	}
	return edges
}

// reachableFrom is the set of nodes reachable from start over edges.
func reachableFrom[N comparable](start []N, edges map[N][]N) map[N]bool {
	seen := map[N]bool{}
	stack := slices.Clone(start)
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[n] {
			continue
		}
		seen[n] = true
		stack = append(stack, edges[n]...)
	}
	return seen
}

// arbFieldExpr returns the arbitrary expression for one struct field in the
// form in names: its value, or null where the form allows it.
func (g *generator) arbFieldExpr(f *fieldInfo, in *inputs) string {
	switch {
	case f.mayBeNull(in, false):
		return "fc.option(" + g.arbElemValue(f, in) + ", { nil: null })"
	case f.Kind == kindRaw && !f.rawNull(in):
		return arbJSONNotNull
	}
	return g.arbElemValue(f, in)
}

// arbElemExpr returns the arbitrary for a slice element or map value,
// recursing through nested collections the way elemDecoderExpr does.
func (g *generator) arbElemExpr(elem *fieldInfo, in *inputs) string {
	if elem.mayBeNull(in, true) {
		return "fc.option(" + g.arbElemValue(elem, in) + ", { nil: null })"
	}
	return g.arbElemValue(elem, in)
}

// arbElemValue is the arbitrary of f's values in the form in names, without
// the null its member or element may hold (raw JSON draws null as data).
func (g *generator) arbElemValue(f *fieldInfo, in *inputs) string {
	if f.Const != "" {
		return "fc.constant(" + f.TSType + " as const)"
	}
	switch f.Kind {
	case kindSlice:
		return g.arbSlice(f, in)
	case kindMap:
		return g.arbMapValue(f, in)
	case kindStruct:
		return "tie(\"" + refName(f, in) + "\")"
	case kindEnum:
		return g.arbEnum(f, in)
	case kindBytes:
		return arbBase64
	case kindRaw:
		return arbJSON
	case kindTime:
		return arbTime
	case kindQuoted:
		return g.arbQuoted(f, in)
	case kindNumber:
		if f.Float == 32 {
			return arbFiniteFloat
		}
	case kindString, kindInt, kindUint, kindBool:
		// A primitive's arbitrary is built below.
	}
	if b := f.checkedBounds(); b != nil {
		return g.arbBoundedPrim(f.TSType, b)
	}
	return arbPrim(f.TSType)
}

// arbSlice is slice field f's arbitrary in the form in names, a set's by
// arbSet.
func (g *generator) arbSlice(f *fieldInfo, in *inputs) string {
	if f.Bounds != nil && f.Bounds.unique {
		return g.arbSet(f, in)
	}
	return "fc.array(" + g.arbElemExpr(f.Elem, in) + ", " + arbArrayConstraintsFor(f.Bounds) + ")"
}

// arbMapValue is map field f's arbitrary in the form in names: its named
// map's tie, or a dictionary over its key's domain and its value.
func (g *generator) arbMapValue(f *fieldInfo, in *inputs) string {
	if f.mapRef() {
		return "tie(\"" + refName(f, in) + "\")"
	}
	keys := arbString
	switch {
	case f.KeyRange != nil:
		// encoding/json writes an integer key as its decimal text.
		keys = arbDecimal(f.KeyRange)
	case f.KeyText != nil:
		keys = g.arbElemValue(f.KeyText, in)
	}
	return "fc.dictionary(" + keys + ", " + g.arbElemExpr(f.Elem, in) + ", " + arbRecordConstraints + ")"
}

// arbSet is set f's arbitrary in the form in names, its items distinct by
// construction where fc.uniqueArray gives up after a run of repeated draws,
// short of the Count: a bool's or an enum's values as a subarray, an
// integer's or a text's own draws topped up to the drawn length with the
// lowest ranks they missed (distinctItems).
func (g *generator) arbSet(f *fieldInfo, in *inputs) string {
	elem := f.Elem
	lo, hi := arrayLengths(f.Bounds)
	lengths := fmt.Sprintf("{ minLength: %d, maxLength: %d }", lo, hi)
	var rank string
	switch elem.Kind {
	case kindBool:
		return "fc.subarray([false, true], " + lengths + ")"
	case kindEnum:
		def := g.enums[elem.Ref]
		if def.open && in != nil {
			return fmt.Sprintf("fc.subarray([%s], { minLength: %d, maxLength: %d })", def.listed(), lo, min(hi, len(def.values)))
		}
		values := def.values
		if def.open && !slices.Contains(values, def.unlisted()) {
			values = append(slices.Clip(values), def.unlisted())
		}
		quoted := make([]string, len(values))
		for i, v := range values {
			quoted[i] = "\"" + tsStringLiteral(v) + "\""
		}
		return fmt.Sprintf("fc.subarray<%s>([%s], { minLength: %d, maxLength: %d })", elem.RefName, strings.Join(quoted, ", "), lo, min(hi, len(values)))
	case kindString:
		g.useArbHelper(arbHelperUnrank)
		least := 0
		if elem.Bounds != nil {
			least = elem.Bounds.minBytes
		}
		rank = fmt.Sprintf("(r) => utf8Unrank(%d, r)", least)
	default:
		rank = fmt.Sprintf("(r) => %d + r", elem.checkedBounds().min)
	}
	g.useArbHelper(arbHelperDistinct)
	return fmt.Sprintf("fc.tuple(fc.integer({ min: %d, max: %d }), fc.array(%s, { maxLength: %d })).map(([k, drawn]) => distinctItems(k, drawn, %s))", lo, hi, g.arbElemExpr(elem, in), hi, rank)
}

// arbQuoted draws ,string field f's text: an integer's decimal text over its
// checked range, else its scalar's draw in the JSON encoding encoding/json
// writes inside the string, which httpwire's binder unquotes and checks.
func (g *generator) arbQuoted(f *fieldInfo, in *inputs) string {
	switch q := f.Quoted; {
	case f.Bounds.decimal != nil:
		return arbDecimal(f.Bounds.decimal)
	case q.Kind == kindNumber && q.Float == 0:
		return g.arbBoundedPrim(tsString, f.Bounds)
	}
	return g.arbElemValue(f.Quoted, in) + ".map((v) => globalThis.JSON.stringify(v))"
}

func arbDecimal(r *[2]string) string {
	return "fc.bigInt({ min: globalThis.BigInt(\"" + r[0] + "\"), max: globalThis.BigInt(\"" + r[1] + "\") }).map(globalThis.String)"
}

func arbArrayConstraintsFor(b *bounds) string {
	lo, hi := arrayLengths(b)
	if (b == nil || !b.hasCount) && hi == 2 {
		return arbArrayConstraints
	}
	return fmt.Sprintf(`{ minLength: %d, maxLength: %d, size: "small", depthIdentifier: %q }`, lo, hi, arbDepthIdentifier)
}

// arrayLengths are an array's least and most drawn items: within b's Count
// when it declares one, at most two unless its least is more, and no more
// than a set's members.
func arrayLengths(b *bounds) (lo, hi int) {
	lo, hi = 0, 2
	if b != nil && b.hasCount {
		lo, hi = b.minItems, min(b.maxItems, max(b.minItems, 2))
	}
	if b != nil && b.members > 0 && b.members < int64(hi) {
		hi = int(b.members)
	}
	return lo, hi
}

// arbBoundedPrim is the arbitrary of a primitive within b, so a drawn value
// passes the bound checks the decoder emits. A pattern's text is filtered by
// its bytes; any other bounded text is drawn within them (utf8Text).
func (g *generator) arbBoundedPrim(tsType string, b *bounds) string {
	if tsType != tsString {
		if !b.hasRange {
			return arbPrim(tsType)
		}
		// fc.integer takes no bound past Number.MAX_SAFE_INTEGER.
		lo, hi := max(b.min, -jsonx.MaxSafeInteger), min(b.max, jsonx.MaxSafeInteger)
		return fmt.Sprintf("fc.integer({ min: %d, max: %d })", lo, hi)
	}
	if b.pattern == "" && b.maxBytes > 0 {
		g.useArbHelper(arbHelperText)
		return fmt.Sprintf("utf8Text(%d, %d)", b.minBytes, b.maxBytes)
	}
	expr := arbString
	if b.pattern != "" {
		expr = "fc.stringMatching(new globalThis.RegExp(" + jsString(b.pattern) + ", \"u\"))"
	}
	switch {
	case b.minBytes > 0:
		expr = fmt.Sprintf("%s.filter((s) => { const n = new globalThis.TextEncoder().encode(s).length; return n >= %d && n <= %d; })", expr, b.minBytes, b.maxBytes)
	case b.maxBytes > 0:
		expr = fmt.Sprintf("%s.filter((s) => new globalThis.TextEncoder().encode(s).length <= %d)", expr, b.maxBytes)
	}
	return expr
}

// arbPrim is the arbitrary for a primitive TS type, mirroring primHelpers'
// choice of validator: a number is finite, because reqNum rejects NaN and
// Infinity (and JSON has no spelling for either).
func arbPrim(tsType string) string {
	switch tsType {
	case tsString:
		return arbString
	case tsBoolean:
		return arbBool
	default:
		return arbFiniteNumber
	}
}

// emitArbitraryTable writes the ARBITRARY_BY_TYPE lookup table, keyed by TS
// name and total over the registry: every registered type and enum has a row,
// and a row exists for nothing else.
func (g *generator) emitArbitraryTable(w *strings.Builder, engine *astEngine) {
	rows := map[string]bool{}
	for _, ti := range engine.types {
		rows[ti.Name] = true
	}
	for wt := range g.enums {
		rows[g.names[wt]] = true
	}
	w.WriteString("export const ARBITRARY_BY_TYPE: globalThis.Record<string, fc.Arbitrary<unknown>> = {\n")
	for _, name := range slices.Sorted(maps.Keys(rows)) {
		w.WriteString("  " + tsLiteralKey(name) + ": " + arbName(name) + ",\n")
	}
	w.WriteString("};\n")
}

// --- events generation ---

// generateEvents writes the events module: the EventFrame union of every
// event's name and data, EVENT_DECODERS with one decoder per name, and
// decodeEventFrame, which decodes one frame and answers undefined for a name
// this client does not know, as a later server may send one.
func (g *generator) generateEvents(w *strings.Builder) {
	w.WriteString(headerComment)
	events := g.Events
	decoders := map[string]bool{}
	types := map[string]bool{}
	for _, ev := range events {
		decoders[decoderName(g.nameOfType(ev.Data))] = true
		types[g.nameOfType(ev.Data)] = true
	}
	w.WriteString("import { " + strings.Join(slices.Sorted(maps.Keys(decoders)), ", ") + " } from \"" + moduleImport(decodersFile) + "\";\n")
	w.WriteString("import type { " + strings.Join(slices.Sorted(maps.Keys(types)), ", ") + " } from \"" + moduleImport(typesFile) + "\";\n")
	w.WriteString("import type { Decoder } from \"" + moduleImport(validatorsFile) + "\";\n\n")

	w.WriteString("export type EventFrame =")
	for _, ev := range events {
		w.WriteString("\n  | { readonly event: \"" + tsStringLiteral(ev.Name) + "\"; readonly data: " + g.nameOfType(ev.Data) + " }")
	}
	w.WriteString(";\n\n")
	w.WriteString("export type EventName = EventFrame[\"event\"];\n\n")

	w.WriteString("export const EVENT_DECODERS: { readonly [K in EventName]: Decoder<globalThis.Extract<EventFrame, { readonly event: K }>[\"data\"]> } = {\n")
	for _, ev := range events {
		w.WriteString("  " + tsLiteralKey(ev.Name) + ": " + decoderName(g.nameOfType(ev.Data)) + ",\n")
	}
	w.WriteString("};\n\n")

	w.WriteString("export function decodeEventFrame(event: string, data: unknown): EventFrame | undefined {\n")
	w.WriteString("  switch (event) {\n")
	for _, ev := range events {
		lit := "\"" + tsStringLiteral(ev.Name) + "\""
		w.WriteString("    case " + lit + ":\n      return { event: " + lit + ", data: " + decoderName(g.nameOfType(ev.Data)) + "(data) };\n")
	}
	w.WriteString("    default:\n      return undefined;\n")
	w.WriteString("  }\n")
	w.WriteString("}\n")
}

// --- constants generation ---

// generateConstants relies on validateConstants having refused a TSName
// with no identifier character.
func (g *generator) generateConstants(w *strings.Builder) {
	w.WriteString(headerComment)
	for _, c := range g.Constants {
		fmt.Fprintf(w, "export const %s = %d;\n", sanitizeTSIdent(c.TSName), c.Value)
	}
}

// --- validators module generation (library-owned) ---

// generateValidators writes the validators module: the runtime helpers and
// the Decoder<T> alias the generated decoders import. Its content depends on
// the registry only through instants, whether a time.Time crosses
// (carriesInstant): then it also holds the instant checks, which read with
// @cplieger/httpwire's parseInstant, so a registry with none needs no
// @cplieger/httpwire.
func generateValidators(w *strings.Builder, instants bool) {
	w.WriteString(headerComment)
	if instants {
		w.WriteString("import { parseInstant } from \"@cplieger/httpwire\";\n\n")
	}
	w.WriteString(validatorsBody)
	if instants {
		w.WriteString(instantValidators)
	}
}

// carriesInstant reports whether a time.Time crosses: a planned type's
// field, item, map value or map key, or a row's header httpwire states as
// an instant.
func (g *generator) carriesInstant(engine *astEngine) bool {
	var holds func(f *fieldInfo) bool
	holds = func(f *fieldInfo) bool {
		return f != nil && (f.Kind == kindTime || f.instantKeys() || holds(f.Elem))
	}
	for _, ti := range engine.types {
		if slices.ContainsFunc(ti.graphFields(), holds) {
			return true
		}
	}
	for i := range g.endpoints {
		if slices.ContainsFunc(g.endpoints[i].headers, func(h httpwire.HeaderField) bool { return h.Schema[kwPattern] == httpwire.PatternInstant }) {
			return true
		}
	}
	return false
}

// validatorsBody is the validators module's TypeScript, the contract
// docs/generated-files.md lists.
const validatorsBody = `/** A decoder is a pure function that returns T or throws on shape mismatch. */
export type Decoder<T> = (v: unknown) => T;

function fail(path: string, msg: string): never {
  throw new globalThis.TypeError(` + "`${path}: ${msg}`" + `);
}

function typeName(v: unknown): string {
  if (v === null) {
    return "null";
  }
  if (globalThis.Array.isArray(v)) {
    return "array";
  }
  return typeof v;
}

/** Reads o's own property key: an inherited one (constructor, toString,
 *  __proto__) reads as absent, as JSON never sends it. */
export function own(o: globalThis.Record<string, unknown>, key: string): unknown {
  return globalThis.Object.hasOwn(o, key) ? o[key] : undefined;
}

/** Asserts v is a plain object (not array, not null). Returns the typed map. */
export function asObject(v: unknown, path = "$"): globalThis.Record<string, unknown> {
  if (typeof v !== "object" || v === null || globalThis.Array.isArray(v)) {
    fail(path, ` + "`expected object, got ${typeName(v)}`" + `);
  }
  return v as globalThis.Record<string, unknown>;
}

/** Asserts v is an array; returns it. */
export function asArray(v: unknown, path = "$"): unknown[] {
  if (!globalThis.Array.isArray(v)) {
    fail(path, ` + "`expected array, got ${typeName(v)}`" + `);
  }
  return v;
}

/** Required string field; throws if absent or not a string. */
export function reqStr(o: globalThis.Record<string, unknown>, key: string, path = "$"): string {
  const v = own(o, key);
  if (typeof v !== "string") {
    fail(` + "`${path}.${key}`" + `, ` + "`expected string, got ${typeName(v)}`" + `);
  }
  return v;
}

/** Required finite number field. NaN and Infinity are rejected. */
export function reqNum(o: globalThis.Record<string, unknown>, key: string, path = "$"): number {
  const v = own(o, key);
  if (typeof v !== "number" || !globalThis.Number.isFinite(v)) {
    fail(` + "`${path}.${key}`" + `, ` + "`expected number, got ${typeName(v)}`" + `);
  }
  return v;
}

/** Required boolean field. */
export function reqBool(o: globalThis.Record<string, unknown>, key: string, path = "$"): boolean {
  const v = own(o, key);
  if (typeof v !== "boolean") {
    fail(` + "`${path}.${key}`" + `, ` + "`expected boolean, got ${typeName(v)}`" + `);
  }
  return v;
}

/** Optional string: undefined if key absent, otherwise must be a string. */
export function optStr(o: globalThis.Record<string, unknown>, key: string, path = "$"): string | undefined {
  const v = own(o, key);
  if (v === undefined) {
    return undefined;
  }
  if (typeof v !== "string") {
    fail(` + "`${path}.${key}`" + `, ` + "`expected string or undefined, got ${typeName(v)}`" + `);
  }
  return v;
}

/** Optional finite number. */
export function optNum(o: globalThis.Record<string, unknown>, key: string, path = "$"): number | undefined {
  const v = own(o, key);
  if (v === undefined) {
    return undefined;
  }
  if (typeof v !== "number" || !globalThis.Number.isFinite(v)) {
    fail(` + "`${path}.${key}`" + `, ` + "`expected number or undefined, got ${typeName(v)}`" + `);
  }
  return v;
}

/** Optional boolean. */
export function optBool(o: globalThis.Record<string, unknown>, key: string, path = "$"): boolean | undefined {
  const v = own(o, key);
  if (v === undefined) {
    return undefined;
  }
  if (typeof v !== "boolean") {
    fail(` + "`${path}.${key}`" + `, ` + "`expected boolean or undefined, got ${typeName(v)}`" + `);
  }
  return v;
}

/** Required JSON value of any shape; throws if absent. Null is a value. */
export function reqRaw(o: globalThis.Record<string, unknown>, key: string, path = "$"): unknown {
  const v = own(o, key);
  if (v === undefined) {
    fail(` + "`${path}.${key}`" + `, "expected a JSON value, got undefined");
  }
  return v;
}

/** Required string from a fixed set. The error names the set, never the
 *  value it refused. */
export function reqOneOf<T extends string>(
  o: globalThis.Record<string, unknown>,
  key: string,
  vals: readonly T[],
  path = "$",
): T {
  const v = own(o, key);
  if (typeof v !== "string" || !(vals as readonly string[]).includes(v)) {
    fail(` + "`${path}.${key}`" + `, ` + "`expected one of ${vals.join(\"|\")}`" + `);
  }
  return v as T;
}

/** Decodes an array of T using the given per-element decoder. A
 *  TypeError decode throws is thrown again with the entry's path, the
 *  parent path + "[i]", before its message, which must name a place and
 *  never the input's own text, as every generated decoder's does. */
export function decodeArray<T>(v: unknown, decode: Decoder<T>, path = "$"): T[] {
  const arr = asArray(v, path);
  return arr.map((el, i) => {
    try {
      return decode(el);
    } catch (e) {
      if (e instanceof globalThis.TypeError) {
        throw new globalThis.TypeError(` + "`${path}[${globalThis.String(i)}]: ${e.message}`" + `, { cause: e });
      }
      throw e;
    }
  });
}

/** Decodes a Record<string, T> by iterating own keys and applying
 *  decode to each value, as decodeArray does an entry. A key is input,
 *  so the error path names it [*]. Every key, "__proto__" included,
 *  becomes an own property. */
export function decodeRecord<T>(v: unknown, decode: Decoder<T>, path = "$"): globalThis.Record<string, T> {
  const o = asObject(v, path);
  return globalThis.Object.fromEntries(
    globalThis.Object.entries(o).map(([k, val]): [string, T] => {
      try {
        return [k, decode(val)];
      } catch (e) {
        if (e instanceof globalThis.TypeError) {
          throw new globalThis.TypeError(` + "`${path}[*]: ${e.message}`" + `, { cause: e });
        }
        throw e;
      }
    }),
  );
}

/** Checks v is an integer from lo to hi. */
export function checkRange(v: number, lo: number, hi: number, path = "$"): number {
  if (!globalThis.Number.isSafeInteger(v) || v < lo || v > hi) {
    fail(path, ` + "`expected an integer from ${globalThis.String(lo)} to ${globalThis.String(hi)}`" + `);
  }
  return v;
}

const utf8 = new globalThis.TextEncoder();

/** Checks s is lo to hi bytes in UTF-8. */
export function checkBytes<T extends string>(s: T, lo: number, hi: number, path = "$"): T {
  const n = utf8.encode(s).length;
  if (n < lo || n > hi) {
    fail(path, ` + "`expected ${globalThis.String(lo)} to ${globalThis.String(hi)} UTF-8 bytes, got ${globalThis.String(n)}`" + `);
  }
  return s;
}

const patterns = new globalThis.Map<string, globalThis.RegExp>();

/** Checks s matches the ECMA-262 pattern, unanchored as JSON Schema's
 *  pattern keyword is. */
export function checkPattern<T extends string>(s: T, pattern: string, path = "$"): T {
  let re = patterns.get(pattern);
  if (re === undefined) {
    re = new globalThis.RegExp(pattern, "u");
    patterns.set(pattern, re);
  }
  if (!re.test(s)) {
    fail(path, ` + "`expected a match of ${pattern}`" + `);
  }
  return s;
}

/** Checks s, decimal text checkPattern already matched, names an integer
 *  from lo to hi, given as decimal text: a 64-bit integer passes the
 *  numbers a JavaScript number holds exactly. Text BigInt cannot read
 *  fails with a fixed message, since BigInt's own quotes the text. */
export function checkDecimal<T extends string>(s: T, lo: string, hi: string, path = "$"): T {
  let n: bigint;
  try {
    n = globalThis.BigInt(s);
  } catch {
    fail(path, "expected decimal integer text");
  }
  if (n < globalThis.BigInt(lo) || n > globalThis.BigInt(hi)) {
    fail(path, ` + "`expected an integer from ${lo} to ${hi}`" + `);
  }
  return s;
}

/** Checks each of o's keys matches pattern and names an integer from lo
 *  to hi, given as decimal text, and that no two keys name one integer,
 *  which encoding/json would read into one entry ("0" and "-0"). A key
 *  is input, so the error path names it [*]. */
export function checkKeys<T extends object>(o: T, pattern: string, lo: string, hi: string, path = "$"): T {
  const seen = new globalThis.Set<bigint>();
  for (const k of globalThis.Object.keys(o)) {
    const at = ` + "`${path}[*]`" + `;
    const n = globalThis.BigInt(checkDecimal(checkPattern(k, pattern, at), lo, hi, at));
    // Generated decoders validate canonical decimal keys above, so distinct
    // keys name distinct integers; a hand-written decoder may pass a looser
    // pattern (wiregen docs/generated-files.md, Validators module).
    if (seen.has(n)) {
      fail(at, "names the same integer key as another member");
    }
    seen.add(n);
  }
  return o;
}

/** Checks a holds lo to hi items. */
export function checkCount<A extends readonly unknown[]>(a: A, lo: number, hi: number, path = "$"): A {
  if (a.length < lo || a.length > hi) {
    fail(path, ` + "`expected ${globalThis.String(lo)} to ${globalThis.String(hi)} items, got ${globalThis.String(a.length)}`" + `);
  }
  return a;
}

/** Checks no item of a set repeats an earlier one. */
export function checkUnique<A extends readonly unknown[]>(a: A, path = "$"): A {
  const seen = new globalThis.Set<unknown>();
  a.forEach((v, i) => {
    if (seen.has(v)) {
      fail(` + "`${path}[${globalThis.String(i)}]`" + `, "repeats an earlier item of a set");
    }
    seen.add(v);
  });
  return a;
}
`

// instantValidators are the validators module's instant checks, which
// generateValidators adds when a time.Time crosses.
const instantValidators = `
/** Checks s is an instant as a Go server writes it, the text parseInstant
 *  reads (httpwire's PatternInstant), and returns s whole, every fraction
 *  digit kept. */
export function checkInstant<T extends string>(s: T, path = "$"): T {
  try {
    parseInstant(s);
  } catch {
    fail(path, "expected an RFC 3339 date-time as a Go server writes it");
  }
  return s;
}

/** Checks each of o's keys is an instant (checkInstant). A key is input,
 *  so the error path names it [*]. */
export function checkInstantKeys<T extends object>(o: T, path = "$"): T {
  for (const k of globalThis.Object.keys(o)) {
    checkInstant(k, ` + "`${path}[*]`" + `);
  }
  return o;
}
`
