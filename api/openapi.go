package api

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/doc"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"os/exec"
	"reflect"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
)

type m = map[string]any

// Generate writes the OpenAPI 3.1 description and the page's code, one file
// without any foreign package. It reads the comments of the types from the Go
// source, so it runs when an app is built, not in it.
func (a *API) Generate() (description, pageCode []byte, err error) {
	source := map[string]map[string]string{}
	if description, err = a.describe(source); err != nil {
		return nil, nil, err
	}
	pageCode, err = a.typeScript(source)
	return description, pageCode, err
}

// Describe gives the description the running app hands out.
func (a *API) Describe() []byte { return slices.Clone(a.description) }

func (a *API) describeItself() error {
	b, err := a.describe(nil)
	if err != nil {
		return err
	}
	if len(a.Description) > 0 {
		var file, now any
		_ = json.Unmarshal(b, &now)
		if json.Unmarshal(a.Description, &file) == nil && fits(file, now) {
			b = a.Description
		} else {
			a.Log.Warn("Config.Description is not of these calls; run what writes it again")
		}
	}
	var small bytes.Buffer
	if err = json.Compact(&small, b); err != nil {
		return err
	}
	a.description = small.Bytes()
	a.reference, err = Reference(b)
	return err
}

// fits reports that file says what now says, and beside it only comments.
func fits(file, now any) bool {
	switch now := now.(type) {
	case m:
		file, ok := file.(m)
		if !ok {
			return false
		}
		for k, v := range now {
			if is, ok := file[k]; !ok || !fits(is, v) && !(k == "description" && endsWith(is, v)) {
				return false
			}
		}
		for k, v := range file {
			_, said := now[k]
			if _, text := v.(string); !said && !(k == "description" && text) {
				return false
			}
		}
		return true
	case []any:
		file, ok := file.([]any)
		return ok && slices.EqualFunc(file, now, fits)
	}
	return file == now
}

// endsWith: a comment stands before what we say ourselves.
func endsWith(file, now any) bool {
	f, ok1 := file.(string)
	n, ok2 := now.(string)
	return ok1 && ok2 && strings.HasSuffix(f, n)
}

func (a *API) describe(source map[string]map[string]string) ([]byte, error) {
	d := &describer{schemas: m{}, comments: source}
	paths := m{}
	codes := map[string]Code{}
	for i := range a.Calls {
		c := &a.Calls[i]
		p, _ := paths[c.Path].(m)
		if p == nil {
			p = m{}
			paths[c.Path] = p
		}
		op := d.call(c, a.taggedAt(c.Path), cmp.Or(c.MaxBody, a.MaxBody))
		if slices.ContainsFunc(a.Permissions, func(p Permission) bool { return p.Name == c.Needs && p.PeopleOnly }) {
			op["security"] = []m{{"sessionCookie": []string{}}}
		}
		p[strings.ToLower(c.Method)] = op
		for _, k := range c.codes {
			codes[k.Name] = k
		}
	}
	errorSchema, err := newReader().of(reflect.TypeFor[envelope]())
	if err != nil {
		return nil, err
	}
	d.schemas["Error"] = d.object(errorSchema)
	perms := m{}
	for _, p := range a.Permissions {
		perms[p.Name] = m{"about": p.About, "grave": p.Grave, "fresh": p.Fresh, "people_only": p.PeopleOnly}
	}
	everywhere := []string{}
	for _, k := range common {
		everywhere = append(everywhere, k.Name)
	}
	table := []Code{}
	for _, n := range slices.Sorted(maps.Keys(codes)) {
		table = append(table, codes[n])
	}
	doc := m{
		"openapi": "3.1.0", "info": m{"title": a.Title, "version": a.Version, "description": guide},
		"paths": paths, "x-permissions": perms, "x-codes": table, "x-common-codes": everywhere, "x-field-codes": a.FieldCodes,
		"components": m{
			"schemas": d.schemas,
			"responses": m{"Error": m{"description": "A refusal. x-codes lists every code; new codes may come, so treat an unknown one by its status.",
				"content": m{"application/json": m{"schema": m{"$ref": "#/components/schemas/Error"}}}}},
			"securitySchemes": m{ // names no type of an app has: some generators make types of them
				"bearerKey": m{"type": "http", "scheme": "bearer"}, "sessionCookie": m{"type": "apiKey", "in": "cookie", "name": "session"}},
		},
	}
	if d.err != nil {
		return nil, d.err
	}
	return json.MarshalIndent(doc, "", "  ")
}

type describer struct {
	schemas  m
	comments map[string]map[string]string // package path, then Type or Type.Field; nil without the source
	err      error
}

// taggedAt names the call that reads what is at path and gives its tag.
func (a *API) taggedAt(path string) string {
	for i := range a.Calls {
		if c := &a.Calls[i]; c.Path == path && c.Method == http.MethodGet && c.tagged() {
			return c.Name
		}
	}
	return ""
}

// tagged reports an answer that carries an ETag to save it again with.
func (c *Call) tagged() bool { return c.Handle.out.Implements(reflect.TypeFor[Tagged]()) }

// anything is a body or an answer that is no JSON, for each of types.
func anything(types []string) m {
	out := m{}
	for _, t := range types {
		out[t] = m{}
	}
	if len(types) == 0 {
		out["*/*"] = m{}
	}
	return out
}

func (d *describer) call(c *Call, readBy string, most int64) m {
	names := []string{}
	for _, k := range c.codes {
		if !slices.ContainsFunc(common, func(o Code) bool { return o.Name == k.Name }) {
			names = append(names, k.Name)
		}
	}
	op := m{"operationId": c.Name, "tags": []string{strings.Split(c.Name, ".")[0]}, "description": c.About, "x-codes": names, "x-permission": c.Needs, "security": []m{}}
	if c.Needs != Public {
		op["security"] = []m{{"bearerKey": []string{}}, {"sessionCookie": []string{}}}
	}
	params := []m{}
	for where, list := range map[string][]*field{"path": c.in.path, "query": c.in.query, "header": c.in.header} {
		for _, f := range list {
			params = append(params, about(m{"name": f.name, "in": where, "required": !f.optional, "schema": d.of(f.schema)}, d.comment(f.owner, f.goName)))
		}
	}
	extra := func(on bool, name, about string) {
		if on {
			params = append(params, m{"name": name, "in": "header", "required": true, "schema": m{"type": "string"}, "description": about})
		}
	}
	from := "The ETag header of the answer to " + readBy + ", as it came."
	if readBy == "" {
		from = "The " + c.in.matchFrom + " of what you last read, in double quotes."
	}
	extra(c.in.match != nil, "If-Match", from+" It keeps you from overwriting what somebody else saved since.")
	if c.in.once != nil {
		params = append(params, m{"name": onceHeader, "in": "header", "required": false, "schema": m{"type": "string", "maxLength": 200}, "description": "A new random value for each request. When no answer came, send the same request with the same value again: within ten minutes you get the first answer, and nothing runs twice."})
	}
	if c.in.after != nil {
		params = append(params, m{"name": "after", "in": "query", "required": false, "schema": m{"type": "string"}, "description": "The id of the last message you have; you get what came after it. The header Last-Event-ID says the same."})
	}
	slices.SortFunc(params, func(x, y m) int {
		return strings.Compare(x["in"].(string)+x["name"].(string), y["in"].(string)+y["name"].(string))
	})
	op["parameters"] = params
	if c.in.body != nil {
		op["requestBody"] = m{"required": true, "content": m{"application/json": m{"schema": d.of(c.in.body)}}}
	}
	if c.in.upload {
		op["requestBody"] = m{"required": true, "description": "The content itself, not in JSON.", "content": anything(c.in.types)}
	}
	if c.in.body != nil || c.in.upload {
		op["x-max-bytes"] = most
	}
	if len(c.Shows) > 0 {
		op["x-shows"] = c.Shows
	}
	if c.in.any != nil {
		op["x-any-query"] = true
	}
	if c.Hold > 0 {
		op["x-hold-ms"] = c.Hold.Milliseconds()
	}
	if len(c.MayNeed) > 0 {
		op["x-may-need"] = c.MayNeed
	}
	ok, head := m{"description": "Done."}, m{}
	switch c.kind {
	case "json":
		ok["content"] = m{"application/json": m{"schema": d.of(c.out)}}
	case "file":
		ok["content"] = anything(c.Types)
	case "stream":
		ok["description"] = "Server-sent events until you leave. The data of each is one JSON value of this schema."
		if c.in.after != nil {
			ok["description"] = "Server-sent events until you leave. The data of each is one JSON value of this schema; its id goes into after when you come back."
		}
		ok["content"] = m{"text/event-stream": m{"schema": d.of(c.out)}}
	case "socket":
		ok["description"] = "The connection becomes a WebSocket."
	case "redirect":
		ok["description"] = "Go to the page Location names."
		head["Location"] = m{"schema": m{"type": "string"}}
	}
	if c.tagged() {
		head["ETag"] = m{"schema": m{"type": "string"}, "description": "Changes with every save. Send it as If-Match when you save."}
	}
	if len(head) > 0 {
		ok["headers"] = head
	}
	op["responses"] = m{strconv.Itoa(c.Status): ok, "default": m{"$ref": "#/components/responses/Error"}}
	return op
}

func about(what m, text string) m {
	if text != "" {
		what["description"] = text
	}
	return what
}

func (d *describer) of(s *schema) m {
	if s.name != "" {
		if _, ok := d.schemas[s.name]; !ok {
			d.schemas[s.name] = m{} // ends a type that holds itself
			if s.kind == "object" {
				d.schemas[s.name] = d.object(s)
			} else {
				d.schemas[s.name] = m{"type": s.kind, "enum": s.enum, "description": strings.TrimSpace(d.comment(s.goType, "") + " In answers new words may come.")}
			}
		}
		ref := m{"$ref": "#/components/schemas/" + s.name}
		if s.nullable {
			return m{"anyOf": []m{ref, {"type": "null"}}}
		}
		return ref
	}
	switch s.kind {
	case "any":
		return m{}
	case "object": // without a name
		out := d.object(s)
		if s.nullable {
			out["type"] = []any{"object", "null"}
		}
		return out
	}
	out := m{"type": s.kind}
	low, high := "minimum", "maximum"
	switch s.kind {
	case "string":
		low, high = "minLength", "maxLength"
	case "array":
		low, high = "minItems", "maxItems"
		out["items"] = d.of(s.items)
	case "map":
		low, high = "minProperties", "maxProperties"
		out["type"], out["additionalProperties"] = "object", d.of(s.items)
		if s.keys != nil {
			out["propertyNames"] = m{"enum": s.keys}
		}
	}
	if s.min != nil {
		out[low] = *s.min
	}
	if s.max != nil {
		out[high] = *s.max
	}
	if s.format != "" {
		out["format"] = s.format
	}
	if s.nullable {
		out["type"] = []any{out["type"], "null"}
	}
	return out
}

func (d *describer) object(s *schema) m {
	props, required := m{}, []string{}
	for _, f := range *s.fields {
		props[f.name] = about(d.of(f.schema), d.comment(f.owner, f.goName))
		if !f.optional {
			required = append(required, f.name)
		}
	}
	return about(m{"type": "object", "properties": props, "required": required}, d.comment(s.goType, ""))
}

// comment is the Go comment of a type, or of one of its fields.
func (d *describer) comment(t reflect.Type, fieldName string) string {
	pkg := t.PkgPath()
	if pkg == "" || d.comments == nil || d.err != nil {
		return ""
	}
	if d.comments[pkg] == nil {
		d.comments[pkg], d.err = comments(pkg)
	}
	name, _, _ := strings.Cut(t.Name(), "[")
	if fieldName != "" {
		name += "." + fieldName
	}
	return d.comments[pkg][name]
}

func comments(pkg string) (map[string]string, error) {
	from := pkg
	if pkg == "main" { // its import path is only in the build facts
		if b, ok := debug.ReadBuildInfo(); ok {
			from = b.Path
		}
	}
	dir, err := exec.Command("go", "list", "-f", "{{.Dir}}", from).Output()
	if err != nil {
		return nil, fmt.Errorf("the source of %s: %w", pkg, err)
	}
	pkgs, err := parser.ParseDir(token.NewFileSet(), strings.TrimSpace(string(dir)), nil, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, p := range pkgs {
		for _, t := range doc.New(p, pkg, doc.AllDecls).Types {
			out[t.Name] = strings.TrimSpace(t.Doc)
			for _, spec := range t.Decl.Specs {
				st, ok := spec.(*ast.TypeSpec).Type.(*ast.StructType)
				if !ok {
					continue
				}
				for _, f := range st.Fields.List {
					text := strings.TrimSpace(f.Doc.Text() + f.Comment.Text())
					for _, n := range f.Names {
						out[t.Name+"."+n.Name] = text
					}
				}
			}
		}
	}
	return out, nil
}
