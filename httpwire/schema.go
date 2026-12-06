package httpwire

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/textproto"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Schema is a parsed OpenAPI 3.1 document: the request and response schemas
// of each operation, by operationId. A nil *Schema declares no operation.
type Schema struct {
	ops map[string]*operation
	// schemes are components.securitySchemes by name.
	schemes map[string]docScheme
	// security is the document's own requirements, which an operation
	// without its own inherits.
	security []requirement
}

type operation struct {
	request   *requestBody
	responses map[int]*response
	params    map[paramKey]*param
	// idempotency is the x-idempotency value, nil when absent.
	idempotency any
	method      string
	path        string
	security    []requirement
	// ownSecurity says the operation declares security, so it does not
	// inherit the document's.
	ownSecurity bool
}

// paramKey names a parameter; a header's name is canonical, since header
// names are case-insensitive (RFC 9110 section 5.1).
type paramKey struct{ in, name string }

func paramKeyOf(in, name string) paramKey {
	if in == inHeader {
		name = textproto.CanonicalMIMEHeaderKey(name)
	}
	return paramKey{in, name}
}

type param struct {
	schema   *node
	required bool
	// form is style form with explode true, stated: a repeated query
	// parameter's one value per occurrence (OpenAPI 3.1 section 4.8.12.4).
	form bool
}

// requestBody's schema is nil when the body has no application/json media.
type requestBody struct {
	schema   *node
	media    []string
	required bool
}

// response's schema is nil when it has no application/json media; content
// reports whether it declares any media at all.
type response struct {
	schema *node
	// codes are x-error-codes' entries by code, as the document wrote them.
	codes map[string]map[string]any
	// media are the media types its content declares, lower case.
	media []string
}

const mediaJSON = "application/json"

// ParseSchema parses the OpenAPI 3.1 document wiregen writes. It refuses a
// schema keyword outside the closed set the validator reads (the README lists
// it), a pattern [IsWirePattern] rejects, an unresolved $ref, a $ref cycle
// with no object between, and an OpenAPI member wiregen never writes, naming
// each in the joined error. An object schema with no additionalProperties
// admits any other member (JSON Schema 2020-12 section 10.3.2.3), so a
// closed type's schema states additionalProperties false.
func ParseSchema(doc []byte) (*Schema, error) {
	root, ok := decodeJSON(doc)
	if !ok {
		return nil, errors.New("httpwire: ParseSchema: the document is not one JSON value")
	}
	p := &parser{components: map[string]*node{}, ops: map[string]*operation{}, schemes: map[string]docScheme{}}
	p.document(root)
	if len(p.errs) == 0 {
		p.resolve()
	}
	if len(p.errs) == 0 {
		p.refuseCycles()
	}
	if len(p.errs) == 0 {
		p.unionNames()
	}
	if err := errors.Join(p.errs...); err != nil {
		return nil, err
	}
	return &Schema{ops: p.ops, schemes: p.schemes, security: p.security}, nil
}

// decodeJSON reads b as exactly one JSON value, numbers kept as their text.
// empty reports a body holding only whitespace.
func decodeJSON(b []byte) (v any, ok bool) {
	v, empty, ok := decodeBody(b)
	return v, ok && !empty
}

func decodeBody(b []byte) (v any, empty, ok bool) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	switch err := dec.Decode(&v); {
	case errors.Is(err, io.EOF):
		return nil, true, true
	case err != nil:
		return nil, false, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, false, false
	}
	return v, false, true
}

type parser struct {
	components map[string]*node
	ops        map[string]*operation
	schemes    map[string]docScheme
	security   []requirement
	refs       []*node
	unions     []*union
	errs       []error
}

func (p *parser) fail(at, format string, args ...any) {
	p.errs = append(p.errs, fmt.Errorf("httpwire: ParseSchema: %s: %s", cmp.Or(at, "/"), fmt.Sprintf(format, args...)))
}

// pointer appends key to the JSON pointer at (RFC 6901 section 3).
func pointer(at, key string) string {
	return at + "/" + strings.NewReplacer("~", "~0", "/", "~1").Replace(key)
}

func sortedKeys(m map[string]any) []string {
	return slices.Sorted(maps.Keys(m))
}

// object reads v at at as a JSON object whose members are all in allowed,
// or start with "x-" when extensions is set.
func (p *parser) object(v any, at string, extensions bool, allowed ...string) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		p.fail(at, "not an object")
		return nil, false
	}
	for _, k := range sortedKeys(m) {
		if !slices.Contains(allowed, k) && (!extensions || !strings.HasPrefix(k, "x-")) {
			p.fail(at, "member %q is not one wiregen writes", k)
		}
	}
	return m, true
}

func (p *parser) document(root any) {
	m, ok := p.object(root, "", true, "openapi", "info", "paths", "components", "servers", "security", "tags", "externalDocs")
	if !ok {
		return
	}
	if v, _ := m["openapi"].(string); !openapiVersion.MatchString(v) {
		p.fail("/openapi", "openapi %q is not a 3.1 version", m["openapi"])
	}
	p.info(m["info"])
	if v, has := m["servers"]; has {
		p.servers(v, "/servers")
	}
	if c, has := m["components"]; has {
		p.componentSchemas(c)
	}
	if v, has := m["security"]; has {
		p.security = p.requirements(v, "/security")
	}
	paths, ok := m["paths"].(map[string]any)
	if !ok {
		p.fail("/paths", "not an object")
		return
	}
	for _, path := range sortedKeys(paths) {
		p.pathItem(path, paths[path], pointer("/paths", path))
	}
}

// openapiVersion is an OpenAPI 3.1 version, 3.1.patch.
var openapiVersion = regexp.MustCompile(`^3\.1\.(?:0|[1-9]\d*)$`)

// servers requires each Server Object's url string (OpenAPI 3.1 section
// 4.8.5).
func (p *parser) servers(v any, at string) {
	list, ok := v.([]any)
	if !ok {
		p.fail(at, "not an array")
		return
	}
	for i, e := range list {
		sat := pointer(at, strconv.Itoa(i))
		m, ok := p.object(e, sat, true, "url", "description", "variables")
		if _, isString := m["url"].(string); ok && !isString {
			p.fail(sat, "a server has a url string (OpenAPI 3.1 section 4.8.5)")
		}
	}
}

// info requires the info object's title and version strings (OpenAPI 3.1
// sections 4.8.1 and 4.8.2).
func (p *parser) info(v any) {
	m, ok := v.(map[string]any)
	if !ok {
		p.fail("/info", "the document has no info object")
		return
	}
	for _, k := range []string{"title", "version"} {
		if _, ok := m[k].(string); !ok {
			p.fail("/info", "info has no %s string", k)
		}
	}
}

func (p *parser) componentSchemas(v any) {
	m, ok := p.object(v, "/components", false, "schemas", "securitySchemes")
	if !ok {
		return
	}
	if v, has := m["securitySchemes"]; has {
		p.securitySchemes(v)
	}
	raw, ok := m["schemas"]
	if !ok {
		return
	}
	schemas, ok := raw.(map[string]any)
	if !ok {
		p.fail("/components/schemas", "not an object")
		return
	}
	for _, name := range sortedKeys(schemas) {
		p.components[name] = p.schema(schemas[name], pointer("/components/schemas", name))
	}
}

var methods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}

func (p *parser) pathItem(path string, v any, at string) {
	m, ok := p.object(v, at, false, methods...)
	if !ok {
		return
	}
	for _, method := range sortedKeys(m) {
		p.operation(path, method, m[method], pointer(at, method))
	}
}

func (p *parser) operation(path, method string, v any, at string) {
	m, ok := p.object(v, at, true, "operationId", "summary", "description", "parameters", "requestBody",
		"responses", "security", "servers", "tags", "deprecated", "externalDocs")
	if !ok {
		return
	}
	op := &operation{method: strings.ToUpper(method), path: path, responses: map[int]*response{}, params: map[paramKey]*param{}, idempotency: m["x-idempotency"]}
	id, _ := m["operationId"].(string)
	switch {
	case id == "":
		p.fail(at, "has no operationId")
	case p.ops[id] != nil:
		p.fail(at, "operationId %q names two operations", id)
	default:
		p.ops[id] = op
	}
	if v, ok := m["parameters"]; ok {
		p.parameters(op, v, pointer(at, "parameters"))
	}
	if v, ok := m["requestBody"]; ok {
		op.request = p.requestBody(v, pointer(at, "requestBody"))
	}
	if v, ok := m["security"]; ok {
		op.security, op.ownSecurity = p.requirements(v, pointer(at, "security")), true
	}
	if v, ok := m["servers"]; ok {
		p.servers(v, pointer(at, "servers"))
	}
	p.responses(op, m["responses"], pointer(at, "responses"))
}

var schemeTypes = []string{typeAPIKey, typeHTTP, typeMutualTLS}

// securitySchemes reads the scheme types wiregen writes: an apiKey in a
// cookie or a header, an http scheme, and mutualTLS.
func (p *parser) securitySchemes(v any) {
	const at = "/components/securitySchemes"
	m, ok := v.(map[string]any)
	if !ok {
		p.fail(at, "not an object")
		return
	}
	for _, name := range sortedKeys(m) {
		sat := pointer(at, name)
		s, ok := p.object(m[name], sat, true, "type", "description", "name", "in", "scheme", "bearerFormat")
		if !ok {
			continue
		}
		var d docScheme
		d.typ, _ = s["type"].(string)
		d.in, _ = s["in"].(string)
		d.name, _ = s["name"].(string)
		d.scheme, _ = s["scheme"].(string)
		switch {
		case !slices.Contains(schemeTypes, d.typ):
			p.fail(sat, "type %q is not apiKey, http or mutualTLS", d.typ)
		case d.typ == typeAPIKey && (d.name == "" || d.in != inCookie && d.in != inHeader):
			p.fail(sat, "an apiKey names the cookie or header it travels in")
		case d.typ == typeHTTP && d.scheme == "":
			p.fail(sat, "an http scheme names its scheme")
		}
		p.schemes[name] = d
	}
}

// requirements reads a security requirement list; each name must be a
// declared scheme (OpenAPI 3.1 section 4.8.30). components is read first,
// so the schemes are known.
func (p *parser) requirements(v any, at string) []requirement {
	list, ok := v.([]any)
	if !ok {
		p.fail(at, "not an array")
		return nil
	}
	out := make([]requirement, 0, len(list))
	for i, e := range list {
		rat := pointer(at, strconv.Itoa(i))
		m, ok := e.(map[string]any)
		if !ok {
			p.fail(rat, "not an object")
			continue
		}
		r := requirement{}
		for _, name := range sortedKeys(m) {
			if _, ok := p.schemes[name]; !ok {
				p.fail(rat, "names security scheme %q, which components.securitySchemes does not declare", name)
			}
			r[name] = p.scopes(m[name], pointer(rat, name))
		}
		out = append(out, r)
	}
	return out
}

func (p *parser) scopes(v any, at string) []string {
	list, ok := v.([]any)
	if !ok {
		p.fail(at, "not an array")
		return nil
	}
	out := make([]string, 0, len(list))
	for _, e := range list {
		s, ok := e.(string)
		if !ok {
			p.fail(at, "a scope is not a string")
			continue
		}
		out = append(out, s)
	}
	return out
}

var paramPlaces = []string{inPath, inQuery, inHeader, inCookie}

func (p *parser) parameters(op *operation, v any, at string) {
	list, ok := v.([]any)
	if !ok {
		p.fail(at, "not an array")
		return
	}
	for i, e := range list {
		pat := pointer(at, strconv.Itoa(i))
		m, ok := p.object(e, pat, true, "name", "in", "required", "schema", "description", "deprecated", "style", "explode")
		if !ok {
			continue
		}
		name, _ := m["name"].(string)
		in, _ := m["in"].(string)
		switch {
		case name == "":
			p.fail(pat, "parameter has no name")
		case !slices.Contains(paramPlaces, in):
			p.fail(pat, "parameter in %q is not path, query, header or cookie", m["in"])
		case m["schema"] == nil:
			p.fail(pat, "parameter has no schema")
		case op.params[paramKeyOf(in, name)] != nil:
			p.fail(pat, "parameter %s %q declared twice", in, name)
		case in == inPath && m["required"] != true:
			p.fail(pat, "a path parameter is required (OpenAPI 3.1 section 4.8.12.2)")
		default:
			required, _ := m["required"].(bool)
			op.params[paramKeyOf(in, name)] = &param{schema: p.schema(m["schema"], pointer(pat, "schema")), required: required, form: p.form(m, pat)}
		}
	}
}

// form reads a parameter's style and explode: only form, and a boolean
// explode, are ones wiregen writes.
func (p *parser) form(m map[string]any, at string) bool {
	style, hasStyle := m["style"]
	explode, hasExplode := m["explode"]
	if hasStyle && style != "form" {
		p.fail(pointer(at, "style"), "style %v is not form", style)
	}
	if _, isBool := explode.(bool); hasExplode && !isBool {
		p.fail(pointer(at, "explode"), "explode is not a boolean")
	}
	return style == "form" && explode == true
}

func (p *parser) requestBody(v any, at string) *requestBody {
	m, ok := p.object(v, at, true, "required", "content", "description")
	if !ok {
		return nil
	}
	if m["content"] == nil {
		p.fail(at, "a request body has content (OpenAPI 3.1 section 4.8.13)")
		return nil
	}
	required, _ := m["required"].(bool)
	rb := &requestBody{required: required}
	rb.schema, rb.media = p.content(m["content"], pointer(at, "content"))
	return rb
}

func (p *parser) responses(op *operation, v any, at string) {
	m, ok := v.(map[string]any)
	if !ok {
		p.fail(at, "not an object")
		return
	}
	for _, key := range sortedKeys(m) {
		rat := pointer(at, key)
		status, err := strconv.Atoi(key)
		if err != nil || len(key) != 3 || status < 100 || status > 599 {
			p.fail(rat, "response key %q is not a status from 100 to 599", key)
			continue
		}
		r, ok := p.object(m[key], rat, true, "description", "content", "headers")
		if !ok {
			continue
		}
		if _, ok := r["description"].(string); !ok {
			p.fail(rat, "a response has a description string (OpenAPI 3.1 section 4.8.17)")
		}
		resp := &response{}
		if c, ok := r["content"]; ok {
			resp.schema, resp.media = p.content(c, pointer(rat, "content"))
		}
		if h, ok := r["headers"]; ok {
			p.headers(h, pointer(rat, "headers"))
		}
		resp.codes = p.errorCodes(r["x-error-codes"], pointer(rat, "x-error-codes"))
		op.responses[status] = resp
	}
}

// errorCodes reads x-error-codes, each code's entry an object.
func (p *parser) errorCodes(v any, at string) map[string]map[string]any {
	if v == nil {
		return nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		p.fail(at, "not an object")
		return nil
	}
	out := map[string]map[string]any{}
	for _, code := range sortedKeys(m) {
		e, ok := m[code].(map[string]any)
		if !ok {
			p.fail(pointer(at, code), "not an object")
			continue
		}
		out[code] = e
	}
	return out
}

// content parses a media-type map, answering its application/json schema
// and the media types it declares.
func (p *parser) content(v any, at string) (jsonSchema *node, media []string) {
	m, ok := v.(map[string]any)
	if !ok {
		p.fail(at, "not an object")
		return nil, nil
	}
	for _, key := range sortedKeys(m) {
		media = append(media, mediaOf(key))
		mat := pointer(at, key)
		mm, ok := p.object(m[key], mat, false, "schema", "x-events")
		if !ok {
			continue
		}
		if s, ok := mm["schema"]; ok {
			n := p.schema(s, pointer(mat, "schema"))
			if key == mediaJSON {
				jsonSchema = n
			}
		}
		if ev, ok := mm["x-events"]; ok {
			p.schemaMap(ev, pointer(mat, "x-events"))
		}
	}
	return jsonSchema, media
}

func (p *parser) headers(v any, at string) {
	m, ok := v.(map[string]any)
	if !ok {
		p.fail(at, "not an object")
		return
	}
	for _, name := range sortedKeys(m) {
		hat := pointer(at, name)
		h, ok := p.object(m[name], hat, true, "required", "schema", "description", "deprecated")
		if ok && h["schema"] != nil {
			p.schema(h["schema"], pointer(hat, "schema"))
		}
	}
}

func (p *parser) schemaMap(v any, at string) {
	m, ok := v.(map[string]any)
	if !ok {
		p.fail(at, "not an object")
		return
	}
	for _, name := range sortedKeys(m) {
		p.schema(m[name], pointer(at, name))
	}
}

const componentsRef = "#/components/schemas/"

// resolve points every $ref at its component.
func (p *parser) resolve() {
	for _, n := range p.refs {
		name, ok := strings.CutPrefix(n.ref, componentsRef)
		if ok {
			name = strings.NewReplacer("~1", "/", "~0", "~").Replace(name)
		}
		target := p.components[name]
		if !ok || target == nil {
			p.fail(n.at, "$ref %q names no schema under %s", n.ref, componentsRef)
			continue
		}
		n.target = target
	}
}

// unionNames fills each union's member names, which follow its cases'
// $refs, so it runs once refuseCycles proved they end.
// It also requires each case to establish oneOf: to require the tag and fix
// it to its mapped value, so no body matches two cases (JSON Schema 2020-12
// section 10.2.1.3).
func (p *parser) unionNames() {
	for _, u := range p.unions {
		u.names = map[string]bool{}
		for _, value := range slices.Sorted(maps.Keys(u.cases)) {
			c := u.cases[value]
			n := c.final()
			for k := range n.props {
				u.names[k] = true
			}
			if !fixesTag(n, u.tag, value) {
				p.fail(c.at, "the discriminator's case %q does not require %q fixed to %q, so a body could match two cases", c.ref, u.tag, value)
			}
		}
	}
}

// fixesTag reports whether case n requires tag and fixes it to value.
func fixesTag(n *node, tag, value string) bool {
	t := n.props[tag]
	if t == nil || !slices.Contains(n.required, tag) {
		return false
	}
	t = t.final()
	return t.hasConst && jsonEqual(t.constant, value) || t.hasEnum && len(t.enum) == 1 && jsonEqual(t.enum[0], value)
}

// refuseCycles refuses a component reached from itself through $ref, anyOf
// and oneOf alone: validating it would never reach a member or an element.
func (p *parser) refuseCycles() {
	const (
		_ = iota
		visiting
		done
	)
	state := map[*node]int{}
	var visit func(n *node, trail []string) bool
	visit = func(n *node, trail []string) bool {
		switch state[n] {
		case visiting:
			p.fail(n.at, "$ref cycle with no object between: %s", strings.Join(trail, " -> "))
			return false
		case done:
			return true
		}
		state[n] = visiting
		for _, next := range n.immediate() {
			if !visit(next.target, append(trail, next.ref)) {
				return false
			}
		}
		state[n] = done
		return true
	}
	names := slices.Sorted(maps.Keys(p.components))
	for _, name := range names {
		if !visit(p.components[name], []string{componentsRef + name}) {
			return
		}
	}
}
