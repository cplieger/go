package wiregen

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/cplieger/go/httpwire"
)

// OpenAPIInfo is the OpenAPI document's info object.
type OpenAPIInfo struct {
	Title       string
	Version     string
	Description string
}

// The JSON Schema and OpenAPI vocabulary the document is written in.
const (
	kwType        = "type"
	kwRef         = "$ref"
	kwConst       = "const"
	kwRequired    = "required"
	kwDescription = "description"
	kwName        = "name"
	kwSchema      = "schema"
	kwContent     = "content"
	kwItems       = "items"
	kwParameters  = "parameters"
	kwPattern     = "pattern"
	kwAddlProps   = "additionalProperties"
	inHeader      = "header"
	schemaString  = "string"
	schemaNull    = "null"
	schemaObject  = "object"
	schemaArray   = "array"
	mediaJSON     = "application/json"
	componentsRef = "#/components/schemas/"
)

// maxBytesKeyword is the schema extension carrying a MaxBytes bound in UTF-8
// bytes; maxLength beside it counts code points, so it is only a coarse form.
const maxBytesKeyword = "x-max-bytes"

// direction is which way a schema's value crosses: encoding/json writes a
// response and decodes a request, and the two differ in presence and null.
type direction uint8

const (
	dirResponse direction = iota
	dirRequest
)

// validateOpenAPI rejects, when OpenAPI files are written, a registry the
// document cannot describe.
func (g *generator) validateOpenAPI() error {
	if len(g.o.openAPIFiles) == 0 {
		return nil
	}
	if g.OpenAPI.Title == "" || g.OpenAPI.Version == "" {
		return errors.New("wiregen: WithOpenAPIFiles needs Registry.OpenAPI's Title and Version")
	}
	if err := validateServers(g.o.servers); err != nil {
		return err
	}
	for _, key := range slices.Sorted(maps.Keys(g.Mappings)) {
		if g.Mappings[key].Schema == nil {
			return fmt.Errorf("wiregen: mapping %s has no Schema, which the OpenAPI document needs", key)
		}
	}
	return nil
}

// docBuilder renders one OpenAPI document. differs holds the registered
// types whose request schema differs from their response schema, and used
// the directions each type's component is emitted in, by Go name.
type docBuilder struct {
	g       *generator
	engine  *astEngine
	differs map[string]bool
	used    map[string]map[direction]bool
}

func (g *generator) renderOpenAPI(engine *astEngine) (string, error) {
	b := &docBuilder{g: g, engine: engine}
	b.differs = b.differingTypes()
	b.used = engine.usedDirections()
	schemas, err := b.componentSchemas()
	if err != nil {
		return "", err
	}
	components := map[string]any{"schemas": schemas}
	if sec := g.securitySchemes(); len(sec) > 0 {
		components["securitySchemes"] = sec
	}
	paths := map[string]any{}
	for i := range g.endpoints {
		e := &g.endpoints[i]
		item, _ := paths[e.Path].(map[string]any)
		if item == nil {
			item = map[string]any{}
			paths[e.Path] = item
		}
		item[strings.ToLower(e.Method)] = b.operation(e)
	}
	doc := map[string]any{
		"openapi":    "3.1.0",
		"info":       omitEmpty(map[string]any{"title": g.OpenAPI.Title, "version": g.OpenAPI.Version, kwDescription: g.OpenAPI.Description}),
		"paths":      paths,
		"components": components,
	}
	if len(g.o.servers) > 0 {
		doc["servers"] = serversValue(g.o.servers)
	}
	if g.Table != nil && g.Table.ClientHeader != "" {
		doc["x-client-floor"] = g.Table.ClientHeader
	}
	var out strings.Builder
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return "", fmt.Errorf("wiregen: encode the OpenAPI document (an extension value JSON cannot encode?): %w", err)
	}
	var written any
	if err := json.Unmarshal([]byte(out.String()), &written); err != nil {
		return "", fmt.Errorf("wiregen: read back the OpenAPI document: %w", err)
	}
	if err := checkDocumentRefs(written); err != nil {
		return "", err
	}
	// The binder starts from this document, so one it cannot read (a
	// Mapping's schema keyword or pattern outside its closed set) fails here
	// rather than at the app's start.
	if _, err := httpwire.ParseSchema([]byte(out.String())); err != nil {
		return "", fmt.Errorf("wiregen: the OpenAPI document is not one httpwire reads: %w", err)
	}
	return out.String(), nil
}

// The JSON Schema keywords whose value is a schema, a list of schemas, or a
// map of payload names to schemas (JSON Schema 2020-12, sections 10 and 8.2.4).
// Inside a Schema Object only these hold references; enum, const, default and
// examples hold data, so a "$ref" there is a value.
var (
	schemaOne  = map[string]bool{kwItems: true, kwAddlProps: true, "not": true, "if": true, "then": true, "else": true, "contains": true, "propertyNames": true, "unevaluatedItems": true, "unevaluatedProperties": true, "contentSchema": true}
	schemaList = map[string]bool{"allOf": true, "anyOf": true, "oneOf": true, "prefixItems": true}
	schemaMaps = map[string]bool{"properties": true, "patternProperties": true, "$defs": true, "dependentSchemas": true}
)

// pointerToken escapes k as one JSON pointer reference token (RFC 6901).
var pointerToken = strings.NewReplacer("~", "~0", "/", "~1")

// checkDocumentRefs refuses a "$ref" in doc, an OpenAPI 3.1 document, that is
// not a string or does not resolve inside doc. It reads doc by object role
// (https://spec.openapis.org/oas/v3.1.0#schema), so a component, property,
// server variable or extension named "$ref", "properties" or "$defs" is a
// name, and a value spelled "$ref" outside a reference is data.
func checkDocumentRefs(doc any) error {
	w := refWalk{doc: doc}
	return w.fields(doc, "", map[string]refCheck{
		"paths":      w.membersOf(w.pathItem),
		"components": w.components,
	})
}

// refCheck checks the value v at JSON pointer at in one role.
type refCheck func(v any, at string) error

// refWalk walks one document for checkDocumentRefs.
type refWalk struct{ doc any }

// fields runs each role's check on the member of the object v it names.
func (w refWalk) fields(v any, at string, roles map[string]refCheck) error {
	m, _ := v.(map[string]any)
	for _, k := range slices.Sorted(maps.Keys(roles)) {
		if x, ok := m[k]; ok {
			if err := roles[k](x, at+"/"+pointerToken.Replace(k)); err != nil {
				return err
			}
		}
	}
	return nil
}

// membersOf checks every member of an object, each in role f.
func (w refWalk) membersOf(f refCheck) refCheck {
	return func(v any, at string) error {
		m, _ := v.(map[string]any)
		for _, k := range slices.Sorted(maps.Keys(m)) {
			if err := f(m[k], at+"/"+pointerToken.Replace(k)); err != nil {
				return err
			}
		}
		return nil
	}
}

// itemsOf checks every element of an array, each in role f.
func (w refWalk) itemsOf(f refCheck) refCheck {
	return func(v any, at string) error {
		l, _ := v.([]any)
		for i, e := range l {
			if err := f(e, at+"/"+strconv.Itoa(i)); err != nil {
				return err
			}
		}
		return nil
	}
}

// reference checks the $ref of v, an object that may be a Reference Object.
func (w refWalk) reference(v any, at string) error {
	m, _ := v.(map[string]any)
	return checkRef(w.doc, m, at)
}

func (w refWalk) components(v any, at string) error {
	return w.fields(v, at, map[string]refCheck{
		"schemas":       w.membersOf(w.schema),
		kwParameters:    w.membersOf(w.parameter),
		"requestBodies": w.membersOf(w.requestBody),
		"responses":     w.membersOf(w.response),
		"headers":       w.membersOf(w.parameter),
		"pathItems":     w.membersOf(w.pathItem),
	})
}

func (w refWalk) pathItem(v any, at string) error {
	if err := w.reference(v, at); err != nil {
		return err
	}
	roles := map[string]refCheck{kwParameters: w.itemsOf(w.parameter)}
	for _, method := range []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"} {
		roles[method] = w.operation
	}
	return w.fields(v, at, roles)
}

func (w refWalk) operation(v any, at string) error {
	return w.fields(v, at, map[string]refCheck{
		kwParameters:  w.itemsOf(w.parameter),
		"requestBody": w.requestBody,
		"responses":   w.membersOf(w.response),
	})
}

// parameter checks a Parameter or Header Object, which share their schema
// and content members.
func (w refWalk) parameter(v any, at string) error {
	if err := w.reference(v, at); err != nil {
		return err
	}
	return w.fields(v, at, map[string]refCheck{kwSchema: w.schema, kwContent: w.membersOf(w.media)})
}

func (w refWalk) requestBody(v any, at string) error {
	if err := w.reference(v, at); err != nil {
		return err
	}
	return w.fields(v, at, map[string]refCheck{kwContent: w.membersOf(w.media)})
}

func (w refWalk) response(v any, at string) error {
	if err := w.reference(v, at); err != nil {
		return err
	}
	return w.fields(v, at, map[string]refCheck{"headers": w.membersOf(w.parameter), kwContent: w.membersOf(w.media)})
}

// media checks a Media Type Object, x-events holding a schema per event.
func (w refWalk) media(v any, at string) error {
	return w.fields(v, at, map[string]refCheck{kwSchema: w.schema, "x-events": w.membersOf(w.schema)})
}

// schema checks a Schema Object; a boolean schema holds no reference.
func (w refWalk) schema(v any, at string) error {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	if err := checkRef(w.doc, m, at); err != nil {
		return err
	}
	roles := map[string]refCheck{}
	for k := range m {
		switch {
		case schemaOne[k]:
			roles[k] = w.schema
		case schemaList[k]:
			roles[k] = w.itemsOf(w.schema)
		case schemaMaps[k]:
			roles[k] = w.membersOf(w.schema)
		}
	}
	return w.fields(m, at, roles)
}

// checkRef refuses the $ref member of m, at JSON pointer at, unless it is
// absent or a string that resolves inside doc.
func checkRef(doc any, m map[string]any, at string) error {
	raw, ok := m[kwRef]
	if !ok {
		return nil
	}
	ref, ok := raw.(string)
	if !ok {
		return fmt.Errorf("wiregen: the $ref at %s is not a string; a Mappings Schema gives every $ref wiregen does not write", cmp.Or(at, "/"))
	}
	if !resolvesIn(doc, ref) {
		return fmt.Errorf("wiregen: the OpenAPI document's $ref %q at %s names nothing in the document; a Mappings Schema gives every $ref wiregen does not write", ref, cmp.Or(at, "/"))
	}
	return nil
}

// resolvesIn reports whether ref is a fragment whose JSON pointer names a
// value in doc.
func resolvesIn(doc any, ref string) bool {
	tokens, ok := pointerTokens(ref)
	if !ok {
		return false
	}
	cur := doc
	for _, key := range tokens {
		switch c := cur.(type) {
		case map[string]any:
			if cur, ok = c[key]; !ok {
				return false
			}
		case []any:
			i, valid := arrayIndex(key)
			if !valid || i >= len(c) {
				return false
			}
			cur = c[i]
		default:
			return false
		}
	}
	return true
}

// pointerTokens decodes ref, a URI fragment holding a JSON pointer, into its
// reference tokens (https://www.rfc-editor.org/rfc/rfc6901#section-6).
func pointerTokens(ref string) ([]string, bool) {
	frag, ok := strings.CutPrefix(ref, "#")
	if !ok {
		return nil, false
	}
	ptr, err := url.PathUnescape(frag)
	if err != nil {
		return nil, false
	}
	if ptr == "" {
		return nil, true
	}
	rest, ok := strings.CutPrefix(ptr, "/")
	if !ok {
		return nil, false
	}
	var tokens []string
	for tok := range strings.SplitSeq(rest, "/") {
		key, ok := unescapeToken(tok)
		if !ok {
			return nil, false
		}
		tokens = append(tokens, key)
	}
	return tokens, true
}

// unescapeToken decodes a reference token, in which "~" appears only as
// "~0" or "~1" (RFC 6901 section 3).
func unescapeToken(tok string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(tok); i++ {
		if tok[i] != '~' {
			b.WriteByte(tok[i])
			continue
		}
		if i+1 == len(tok) || (tok[i+1] != '0' && tok[i+1] != '1') {
			return "", false
		}
		b.WriteByte("~/"[tok[i+1]-'0'])
		i++
	}
	return b.String(), true
}

// arrayIndex reads an array-index token: "0", or a nonzero digit then
// digits (RFC 6901 section 4), so no sign, leading zero or "-".
func arrayIndex(tok string) (int, bool) {
	if tok == "" || (tok[0] == '0' && len(tok) > 1) || strings.Trim(tok, "0123456789") != "" {
		return 0, false
	}
	i, err := strconv.Atoi(tok)
	return i, err == nil
}

// omitEmpty drops m's empty string members.
func omitEmpty(m map[string]any) map[string]any {
	for k, v := range m {
		if v == "" {
			delete(m, k)
		}
	}
	return m
}

// differingTypes returns the types whose two schemas differ: by their own
// fields, or through a type they reference.
func (b *docBuilder) differingTypes() map[string]bool {
	differs := map[string]bool{}
	for _, ti := range b.engine.docTypes {
		if !reflect.DeepEqual(b.typeSchemas(ti, dirResponse), b.typeSchemas(ti, dirRequest)) {
			differs[ti.Name] = true
		}
	}
	b.spreadDiffers(differs)
	return differs
}

// spreadDiffers marks every type that references a differing one, until
// none is left to mark.
func (b *docBuilder) spreadDiffers(differs map[string]bool) {
	for changed := true; changed; {
		changed = false
		for _, ti := range b.engine.docTypes {
			if !differs[ti.Name] && ti.refsAny(differs) {
				differs[ti.Name], changed = true, true
			}
		}
	}
}

// refsAny reports whether any of ti's fields references a type in set.
func (ti *typeInfo) refsAny(set map[string]bool) bool {
	for _, f := range ti.graphFields() {
		if refsAny(f, set) {
			return true
		}
	}
	return false
}

// refsAny reports whether f's schema references a type in set.
func refsAny(f *fieldInfo, set map[string]bool) bool {
	switch {
	case f == nil:
		return false
	case f.mapRef():
		return set[f.GoTypeName]
	case f.Kind == kindSlice || f.Kind == kindMap:
		return refsAny(f.Elem, set)
	case f.Kind == kindStruct:
		return set[f.GoTypeName]
	}
	return false
}

// componentSchemas renders every component schema, refusing two that share a
// name.
func (b *docBuilder) componentSchemas() (map[string]any, error) {
	c := components{schemas: map[string]any{}, owner: map[string]string{}}
	for _, name := range enumNamesSlice(b.g.enums) {
		values := b.g.enums[name].values
		if err := c.add(b.g.tsEnumName(name), b.g.enumLabel(name), map[string]any{kwType: schemaString, "enum": slices.Clone(values)}); err != nil {
			return nil, err
		}
	}
	for _, ti := range b.engine.docTypes {
		for _, d := range b.componentDirections(ti.Name) {
			for name, s := range b.typeSchemas(ti, d) {
				if err := c.add(name, b.g.typeLabel(ti.Name), s); err != nil {
					return nil, err
				}
			}
		}
	}
	return c.schemas, nil
}

// components collects component schemas by name, with the registered type or
// enum each name came from.
type components struct {
	schemas map[string]any
	owner   map[string]string
}

// add files schema under name for who, refusing a name OpenAPI does not allow
// or one another type or enum already took.
func (c *components) add(name, who string, schema any) error {
	if !isComponentNamePart(name) {
		return fmt.Errorf("wiregen: OpenAPI component name %q, of %s, holds a character outside ASCII letters, digits, '.', '-' and '_' (https://spec.openapis.org/oas/v3.1.0#components-object); rename it through TSNameOverride or EnumTSNameOverride", name, who)
	}
	if prev, dup := c.owner[name]; dup {
		return fmt.Errorf("wiregen: OpenAPI component %s is named by both %s and %s; rename one through TSNameOverride or EnumTSNameOverride", name, prev, who)
	}
	c.owner[name] = who
	c.schemas[name] = schema
	return nil
}

// componentDirections returns the forms of type name the document carries:
// none when it is used in neither direction, one when its schemas agree,
// else each direction it is used in.
func (b *docBuilder) componentDirections(name string) []direction {
	used := b.used[name]
	switch {
	case len(used) == 0:
		return nil
	case !b.differs[name]:
		return []direction{dirResponse}
	}
	var dirs []direction
	for _, d := range []direction{dirResponse, dirRequest} {
		if used[d] {
			dirs = append(dirs, d)
		}
	}
	return dirs
}

// componentName is the component of registered type goName in direction d:
// its TS name, suffixed Input for a request form that differs.
func (b *docBuilder) componentName(goName string, d direction) string {
	name := b.g.tsName(goName)
	if d == dirRequest && b.differs[goName] {
		name += "Input"
	}
	return name
}

func (b *docBuilder) ref(goName string, d direction) map[string]any {
	return map[string]any{kwRef: componentsRef + b.componentName(goName, d)}
}

// bodyRef is the schema of a body of type goName: its ref, admitting null
// for a named map, which encoding/json writes as null when nil. A struct body
// is never null, and a field or element of a map type gets its null from
// fieldSchema and elemSchema.
func (b *docBuilder) bodyRef(goName string, d direction) map[string]any {
	if ti := b.engine.byName[goName]; ti != nil && ti.Map != nil {
		return nullable(b.ref(goName, d))
	}
	return b.ref(goName, d)
}

func (b *docBuilder) typeSchemas(ti *typeInfo, d direction) map[string]any {
	name := b.componentName(ti.Name, d)
	if ti.Map != nil {
		// A named map's component is an object of the value's schema. It
		// admits no null, as a struct's does not: a body, field or element of
		// it adds null where encoding/json writes a nil map.
		return map[string]any{name: b.valueSchema(ti.Map, d)}
	}
	if ti.Union == nil {
		fields := make([]*fieldInfo, 0, len(ti.Fields))
		for i := range ti.Fields {
			fields = append(fields, &ti.Fields[i])
		}
		return map[string]any{name: b.objectSchema(fields, d, nil)}
	}
	out := map[string]any{}
	refs := make([]any, 0, len(ti.Union.cases))
	mapping := map[string]any{}
	for i := range ti.Union.cases {
		uc := &ti.Union.cases[i]
		caseName := name + "." + uc.value
		out[caseName] = b.objectSchema(ti.caseFields(uc), d, map[string]any{ti.Union.tag: map[string]any{kwConst: uc.value}})
		refs = append(refs, map[string]any{kwRef: componentsRef + caseName})
		mapping[uc.value] = componentsRef + caseName
	}
	out[name] = map[string]any{
		"oneOf":         refs,
		"discriminator": map[string]any{"propertyName": ti.Union.tag, "mapping": mapping},
	}
	return out
}

// objectSchema is the closed object schema of fields in direction d,
// override replacing a property's schema by wire name. Required follows
// optional in a response and optionalIn in a request (presence.go). It states
// additionalProperties false because JSON Schema 2020-12 section 10.3.2.3
// reads an omitted one as open, while httpwire's binder and its detail
// decoder refuse a member the struct lacks.
func (b *docBuilder) objectSchema(fields []*fieldInfo, d direction, override map[string]any) map[string]any {
	props := map[string]any{}
	required := []any{}
	for _, f := range fields {
		props[f.WireName] = b.fieldSchema(f, d)
		if s, ok := override[f.WireName]; ok {
			props[f.WireName] = s
		}
		if (d == dirResponse && !f.optional()) || (d == dirRequest && !f.optionalIn()) {
			required = append(required, f.WireName)
		}
	}
	s := map[string]any{kwType: schemaObject, "properties": props, kwAddlProps: false}
	if len(required) > 0 {
		s[kwRequired] = required
	}
	return s
}

// fieldSchema is f's value schema in direction d. A pointer, slice, map or
// []byte is nullable: in a request always, since null decodes to nil, and in
// a response unless omitempty or omitzero, since nil encodes as null. A typed
// union payload is nullable in a response even with an omit option, since its
// bytes can be JSON null. A Count lower bound of 1 or more, or a union
// case's Required, makes it never nullable.
func (b *docBuilder) fieldSchema(f *fieldInfo, d direction) any {
	s := b.valueSchema(f, d)
	null := f.nullIn()
	if d == dirResponse {
		null = f.nullOut()
	}
	if !null || f.refusesNull() {
		return s
	}
	return nullable(s)
}

// elemSchema is a collection element's schema; a nilable element is
// nullable in both directions, as the decoders accept null for it.
func (b *docBuilder) elemSchema(f *fieldInfo, d direction) any {
	s := b.valueSchema(f, d)
	if f.nullIn() && !f.refusesNull() {
		return nullable(s)
	}
	return s
}

// valueSchema is the schema of f's non-null values.
func (b *docBuilder) valueSchema(f *fieldInfo, d direction) map[string]any {
	if f.Const != "" {
		return map[string]any{kwType: schemaString, kwConst: f.Const}
	}
	var s map[string]any
	switch f.Kind {
	case kindRaw:
		return map[string]any{}
	case kindMapped:
		return maps.Clone(f.Mapping.Schema)
	case kindEnum:
		return map[string]any{kwRef: componentsRef + b.g.tsEnumName(f.GoTypeName)}
	case kindStruct:
		return b.ref(f.GoTypeName, d)
	case kindBytes:
		return map[string]any{kwType: schemaString, "contentEncoding": "base64"}
	case kindTime:
		return map[string]any{kwType: schemaString, "format": "date-time"}
	case kindSlice:
		s = map[string]any{kwType: schemaArray, kwItems: b.elemSchema(f.Elem, d)}
	case kindMap:
		if f.mapRef() {
			return b.ref(f.GoTypeName, d)
		}
		s = map[string]any{kwType: schemaObject, kwAddlProps: b.elemSchema(f.Elem, d)}
		if r := f.KeyRange; r != nil {
			// encoding/json writes an integer key as its decimal text, and
			// reads back only that.
			pattern := httpwire.PatternJSONUint
			if r[0] < 0 {
				pattern = httpwire.PatternJSONInt
			}
			s["propertyNames"] = map[string]any{kwPattern: pattern}
		}
	default:
		s = map[string]any{kwType: scalarTypes[f.Kind]}
	}
	f.checkedBounds().addKeywords(s)
	return s
}

var scalarTypes = map[wireKind]string{
	kindString: schemaString, kindQuoted: schemaString, kindBool: "boolean",
	kindNumber: "number", kindInt: "integer", kindUint: "integer",
}

// nullable widens s to admit null: a plain type keyword becomes a type list,
// anything else is wrapped in anyOf.
func nullable(s map[string]any) map[string]any {
	if t, ok := s[kwType].(string); ok && s["enum"] == nil && s[kwConst] == nil {
		out := maps.Clone(s)
		out[kwType] = []any{t, schemaNull}
		return out
	}
	return map[string]any{"anyOf": []any{s, map[string]any{kwType: schemaNull}}}
}

// operation renders e's operation object.
func (b *docBuilder) operation(e *endpoint) map[string]any {
	op := omitEmpty(map[string]any{"operationId": e.Name, "summary": e.Summary, kwDescription: e.Description})
	if params := b.parameters(e); len(params) > 0 {
		op[kwParameters] = params
	}
	if e.Request != (Type{}) {
		op["requestBody"] = map[string]any{
			kwRequired: true,
			kwContent:  map[string]any{mediaJSON: map[string]any{kwSchema: b.bodyRef(e.Request.Name, dirRequest)}},
		}
	}
	responses := map[string]any{}
	for i, s := range e.successes() {
		responses[strconv.Itoa(s.Status)] = b.successResponse(e, s, i == 0)
	}
	if e.conditional {
		responses[strconv.Itoa(http.StatusNotModified)] = map[string]any{kwDescription: http.StatusText(http.StatusNotModified)}
	}
	maps.Copy(responses, b.errorResponses(e))
	op["responses"] = responses
	op["security"] = securityValue(e.Security)
	maps.Copy(op, e.Extensions)
	return op
}

// securityValue renders an operation's security: one requirement object per
// alternative, in order, a nil role list as [].
func securityValue(reqs []securityRequirement) []any {
	out := make([]any, 0, len(reqs))
	for _, req := range reqs {
		alt := make(map[string]any, len(req))
		for name, roles := range req {
			alt[name] = append([]string{}, roles...)
		}
		out = append(out, alt)
	}
	return out
}

// securitySchemes is the Table's typed schemes by name, the ones
// httpwire.New finds in the document; a SchemeNone scheme has none.
func (g *generator) securitySchemes() map[string]any {
	sec := map[string]any{}
	if g.Table == nil {
		return sec
	}
	for _, s := range g.Table.Schemes {
		if d, ok := schemeDocument(s); ok {
			sec[s.Name] = d
		}
	}
	return sec
}

// serversValue renders an operation's servers.
func serversValue(servers []Server) []any {
	out := make([]any, 0, len(servers))
	for _, sv := range servers {
		srv := omitEmpty(map[string]any{"url": sv.URL, kwDescription: sv.Description})
		if len(sv.Variables) > 0 {
			vars := make(map[string]any, len(sv.Variables))
			for name, v := range sv.Variables {
				vv := omitEmpty(map[string]any{"default": v.Default, kwDescription: v.Description})
				if len(v.Enum) > 0 {
					vv["enum"] = append([]string{}, v.Enum...)
				}
				vars[name] = vv
			}
			srv["variables"] = vars
		}
		out = append(out, srv)
	}
	return out
}

// parameters renders e's path, query and header parameters in that order.
func (b *docBuilder) parameters(e *endpoint) []any {
	var out []any
	if e.Params != (Type{}) {
		ti := b.engine.byName[e.Params.Name]
		for _, name := range pathParams(e.Path) {
			out = append(out, map[string]any{kwName: name, "in": "path", kwRequired: true, kwSchema: b.valueSchema(ti.field(name), dirRequest)})
		}
	}
	if e.Query != (Type{}) {
		ti := b.engine.byName[e.Query.Name]
		for i := range ti.Fields {
			f := &ti.Fields[i]
			p := map[string]any{kwName: f.WireName, "in": "query", kwRequired: !f.optionalIn(), kwSchema: b.valueSchema(f, dirRequest)}
			if f.Kind == kindSlice {
				// The client sends a list as one name=value per element,
				// which httpwire.New requires the parameter to state.
				p["style"], p["explode"] = "form", true
			}
			out = append(out, p)
		}
	}
	for _, h := range e.wireHeaders {
		out = append(out, map[string]any{kwName: h.name, "in": inHeader, kwRequired: h.required, kwSchema: h.schema})
	}
	return out
}

// successResponse renders one of e's 2xx or redirect responses: a JSON body,
// the primary's raw body or stream, a redirect's Location, or a description
// alone for a bodiless status.
func (b *docBuilder) successResponse(e *endpoint, s success, primary bool) map[string]any {
	resp := map[string]any{kwDescription: http.StatusText(s.Status)}
	switch {
	case e.Kind == endpointJSON:
		b.addJSONBody(resp, s)
	case e.Kind == endpointRaw && primary:
		content := map[string]any{}
		for _, ct := range e.ContentTypes {
			content[ct] = map[string]any{}
		}
		resp[kwContent] = content
	case e.Kind == endpointEventStream && primary:
		media := map[string]any{kwSchema: map[string]any{kwType: schemaString}}
		if evs := b.g.eventsOf(e); len(evs) > 0 {
			events := map[string]any{}
			for _, ev := range evs {
				events[ev.Name] = b.bodyRef(ev.Data.Name, dirResponse)
			}
			media["x-events"] = events
		}
		resp[kwContent] = map[string]any{"text/event-stream": media}
	case e.Kind == endpointRedirect:
		resp["headers"] = locationHeader()
	}
	return resp
}

// addJSONBody sets resp's JSON content to s's Response, or to an array of it
// when s.Array is set; a zero Response leaves resp without content.
func (b *docBuilder) addJSONBody(resp map[string]any, s success) {
	if s.Response == (Type{}) {
		return
	}
	schema := b.bodyRef(s.Response.Name, dirResponse)
	if s.Array {
		items := schema
		if s.NullElem {
			items = nullable(items)
		}
		// encoding/json writes a nil slice as null.
		schema = nullable(map[string]any{kwType: schemaArray, kwItems: items})
	}
	resp[kwContent] = map[string]any{mediaJSON: map[string]any{kwSchema: schema}}
}

// locationHeader renders a redirect response's required Location header.
func locationHeader() map[string]any {
	return map[string]any{"Location": map[string]any{kwRequired: true, kwSchema: map[string]any{kwType: schemaString, "format": "uri-reference"}}}
}

// errorResponses renders e's errors grouped by status, each code's
// extensions under x-error-codes.
func (b *docBuilder) errorResponses(e *endpoint) map[string]any {
	byStatus := map[int][]errorRef{}
	for _, er := range e.Errors {
		byStatus[er.Status] = append(byStatus[er.Status], er)
	}
	out := map[string]any{}
	for status, refs := range byStatus {
		codes := map[string]any{}
		names := make([]string, 0, len(refs))
		for _, er := range refs {
			ext := map[string]any{}
			maps.Copy(ext, er.entry)
			codes[er.Code] = ext
			names = append(names, er.Code)
		}
		resp := map[string]any{
			kwDescription:   http.StatusText(status) + ": " + strings.Join(names, ", "),
			"x-error-codes": codes,
		}
		if b.g.errorEnvelope != (Type{}) {
			resp[kwContent] = map[string]any{mediaJSON: map[string]any{kwSchema: b.bodyRef(b.g.errorEnvelope.Name, dirResponse)}}
		}
		out[strconv.Itoa(status)] = resp
	}
	return out
}
