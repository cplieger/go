package api

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/doc"
	"go/parser"
	"go/token"
	"maps"
	"os/exec"
	"reflect"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
)

type m = map[string]any

// Describe writes the OpenAPI 3.1 description. It needs the Go source of the
// types, for their comments, so it runs when an app is built, not in it.
func (a *API) Describe() ([]byte, error) {
	d := &describer{schemas: m{}, comments: map[string]map[string]string{}}
	paths := m{}
	codes := map[string]Code{}
	for i := range a.Calls {
		c := &a.Calls[i]
		p, _ := paths[c.Path].(m)
		if p == nil {
			p = m{}
			paths[c.Path] = p
		}
		p[strings.ToLower(c.Method)] = d.call(c)
		for _, k := range c.codes {
			codes[k.Name] = k
		}
	}
	errorSchema, err := (&reader{seen: map[reflect.Type]*schema{}}).of(reflect.TypeFor[envelope]())
	if err != nil {
		return nil, err
	}
	d.schemas["Error"] = d.object(errorSchema)
	perms := m{}
	for _, p := range a.Permissions {
		perms[p.Name] = m{"about": p.About, "grave": p.Grave, "people_only": p.PeopleOnly}
	}
	table := []Code{}
	for _, n := range slices.Sorted(maps.Keys(codes)) {
		table = append(table, codes[n])
	}
	doc := m{
		"openapi": "3.1.0", "info": m{"title": a.Title, "version": a.Version},
		"paths": paths, "x-permissions": perms, "x-codes": table,
		"components": m{
			"schemas": d.schemas,
			"responses": m{"Error": m{"description": "A refusal. x-codes lists every code; new codes may come, so treat an unknown one by its status.",
				"content": m{"application/json": m{"schema": m{"$ref": "#/components/schemas/Error"}}}}},
			"securitySchemes": m{"key": m{"type": "http", "scheme": "bearer"}, "session": m{"type": "apiKey", "in": "cookie", "name": "session"}},
		},
	}
	if d.err != nil {
		return nil, d.err
	}
	return json.MarshalIndent(doc, "", "  ")
}

type describer struct {
	schemas  m
	comments map[string]map[string]string // package path, then Type or Type.Field
	err      error
}

func (d *describer) call(c *Call) m {
	names := []string{}
	for _, k := range c.codes {
		names = append(names, k.Name)
	}
	op := m{"operationId": c.Name, "tags": []string{strings.Split(c.Name, ".")[0]}, "description": c.About, "x-codes": names, "x-permission": c.Needs, "security": []m{}}
	if c.Needs != Public {
		op["security"] = []m{{"key": []string{}}, {"session": []string{}}}
	}
	params := []m{}
	for where, list := range map[string][]*field{"path": c.in.path, "query": c.in.query, "header": c.in.header} {
		for _, f := range list {
			params = append(params, m{"name": f.name, "in": where, "required": !f.optional, "schema": d.of(f.schema), "description": d.comment(f.owner, f.goName)})
		}
	}
	extra := func(on bool, name, about string) {
		if on {
			params = append(params, m{"name": name, "in": "header", "required": true, "schema": m{"type": "string"}, "description": about})
		}
	}
	extra(c.in.match != nil, "If-Match", "The ETag of your last read.")
	slices.SortFunc(params, func(x, y m) int {
		return strings.Compare(x["in"].(string)+x["name"].(string), y["in"].(string)+y["name"].(string))
	})
	op["parameters"] = params
	if c.in.body != nil {
		op["requestBody"] = m{"required": true, "content": m{"application/json": m{"schema": d.of(c.in.body)}}}
	}
	ok := m{"description": "Done."}
	if c.out != nil {
		ok["content"] = m{"application/json": m{"schema": d.of(c.out)}}
	}
	op["responses"] = m{strconv.Itoa(c.Status): ok, "default": m{"$ref": "#/components/responses/Error"}}
	return op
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
	if s.kind == "any" {
		return m{}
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
		out["type"], out["additionalProperties"] = "object", d.of(s.items)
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
	for _, f := range s.fields {
		p := d.of(f.schema)
		if text := d.comment(f.owner, f.goName); text != "" {
			p["description"] = text
		}
		props[f.name] = p
		if !f.optional {
			required = append(required, f.name)
		}
	}
	return m{"type": "object", "properties": props, "required": required, "description": d.comment(s.goType, "")}
}

// comment is the Go comment of a type, or of one of its fields.
func (d *describer) comment(t reflect.Type, fieldName string) string {
	pkg := t.PkgPath()
	if pkg == "" || d.err != nil {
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
