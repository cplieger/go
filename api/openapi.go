package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
)

type m = map[string]any

// errorType is the type every refusal has in the description.
const errorType = "Error"

// within is the object that stands in doc under these names, one in the other,
// or nil.
func within(doc any, names ...string) m {
	out, _ := doc.(m)
	for _, name := range names {
		out, _ = out[name].(m)
	}
	return out
}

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
			a.outdated = sync.OnceFunc(func() {
				a.Log.Warn("Config.Description is not of these calls, so it goes out without the comments: run what writes it again")
			})
		}
	}
	var small bytes.Buffer
	err = json.Compact(&small, b)
	if err != nil {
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
		for k, v := range now {
			is, said := file[k]
			ok = ok && said && (fits(is, v) || k == "description" && endsWith(is, v))
		}
		for k, v := range file {
			_, said := now[k]
			_, text := v.(string)
			ok = ok && (said || k == "description" && text)
		}
		return ok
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
	d := &describer{api: a, schemas: m{}, comments: source}
	paths := m{}
	for i := range a.Calls {
		c := &a.Calls[i]
		p := within(paths, c.Path)
		if p == nil {
			p = m{}
			paths[c.Path] = p
		}
		p[strings.ToLower(c.Method)] = d.call(c)
	}
	errorSchema, err := newReader().of(reflect.TypeFor[envelope]())
	if err != nil {
		return nil, err
	}
	d.schemas[errorType] = d.object(errorSchema)
	perms := m{}
	for _, p := range a.Permissions {
		perms[p.Name] = m{"about": p.About, "grave": p.Grave, "fresh": p.Fresh, "people_only": p.PeopleOnly}
	}
	table := slices.SortedFunc(maps.Values(a.allCodes()), func(x, y Code) int { return strings.Compare(x.Name, y.Name) })
	out := m{
		"openapi": "3.1.0", "info": about(m{"title": a.Title, "version": a.Version}, guide),
		"paths": paths, "x-permissions": perms, "x-codes": table, "x-common-codes": namesOf(common), "x-field-codes": a.FieldCodes,
		"components": m{
			"schemas": d.schemas,
			"responses": m{"Error": about(m{"content": m{mediaJSON: m{"schema": ref("schemas/Error")}}},
				"A refusal. x-codes lists every code; new codes may come, so treat an unknown one by its status.")},
			"securitySchemes": json.RawMessage(signInWays),
		},
	}
	if d.err != nil {
		return nil, d.err
	}
	return json.MarshalIndent(out, "", "  ")
}

// signInWays have names no type of an app has: some generators make types of
// them.
const signInWays = `{"bearerKey":{"scheme":"bearer","type":"http"},"sessionCookie":{"in":"cookie","name":"session","type":"apiKey"}}`

// allCodes are the refusals of all calls, by name.
func (a *API) allCodes() map[string]Code {
	out := map[string]Code{}
	for i := range a.Calls {
		for _, k := range a.Calls[i].codes {
			out[k.Name] = k
		}
	}
	return out
}

func namesOf(codes []Code) []string { return each(codes, func(k Code) string { return k.Name }) }

type describer struct {
	api      *API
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
func (c *Call) tagged() bool {
	return c.Handle.out != nil && c.Handle.out.Implements(reflect.TypeFor[Tagged]())
}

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

func (d *describer) call(c *Call) m {
	area, _, _ := strings.Cut(c.Name, ".")
	shared := namesOf(common)
	own := slices.DeleteFunc(namesOf(c.codes), func(name string) bool { return slices.Contains(shared, name) })
	ways := []m{{"bearerKey": []string{}}, {"sessionCookie": []string{}}}
	switch {
	case c.Needs == Public:
		ways = []m{}
	case slices.ContainsFunc(d.api.Permissions, func(p Permission) bool { return p.Name == c.Needs && p.PeopleOnly }):
		ways = ways[1:] // no key opens it
	}
	op := about(m{
		"operationId": c.Name, "tags": []string{area}, "x-codes": own, "x-permission": c.Needs, "security": ways, "parameters": d.parameters(c),
		"responses": m{strconv.Itoa(c.Status): d.answer(c), "default": ref("responses/Error")},
	}, c.About)
	if c.in.body != nil || c.in.upload {
		content, text := anything(c.in.types), "The content itself, not in JSON."
		if c.in.body != nil {
			content, text = m{mediaJSON: d.value(c.in.body, "")}, ""
		}
		op["requestBody"] = about(m{"required": true, "content": content}, text)
		op["x-max-bytes"] = cmp.Or(c.MaxBody, d.api.MaxBody)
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
	if more := slices.DeleteFunc(slices.Clone(c.MayNeed), func(p string) bool { return p == c.Needs }); len(more) > 0 {
		op["x-may-need"] = more
	}
	return op
}

// parameters are what c takes beside a body.
func (d *describer) parameters(c *Call) []m {
	params := []m{}
	add := func(in string, f *field, text string) {
		p := d.value(f.schema, text)
		p["in"], p["name"], p["required"] = in, f.name, !f.optional
		params = append(params, p)
	}
	for _, p := range c.in.parts() {
		for _, f := range *p.fields {
			add(p.tag, f, d.comment(f.owner, f.goName))
		}
	}
	if c.in.match != nil {
		add("header", &field{name: "If-Match", schema: plainText}, "The "+d.api.tagOf(c))
	}
	if c.in.once != nil {
		short := &schema{kind: kindString, max: new(int64(onceMax))}
		add("header", &field{name: onceHeader, schema: short, optional: true}, "A new random value for each request. When no answer came, send the same request with the same value again: within ten minutes you get the first answer, and nothing runs twice.")
	}
	if c.in.after != nil {
		add("query", &field{name: "after", schema: plainText, optional: true}, "The id of the last message you have; you get what came after it. The header Last-Event-ID says the same.")
	}
	slices.SortFunc(params, func(x, y m) int {
		return strings.Compare(fmt.Sprint(x["in"], x["name"]), fmt.Sprint(y["in"], y["name"]))
	})
	return params
}

// answer is the good answer of c.
func (d *describer) answer(c *Call) m {
	out, head, text := m{}, m{}, "Done."
	switch c.kind {
	case answerJSON:
		out["content"] = m{mediaJSON: d.value(c.out, "")}
	case answerFile:
		out["content"] = anything(c.Types)
	case answerStream:
		out["content"] = m{"text/event-stream": d.value(c.out, "")}
		text = "Server-sent events until you leave. The data of each is one JSON value of this schema."
		if c.in.after != nil {
			text = "Server-sent events until you leave. The data of each is one JSON value of this schema; its id goes into after when you come back."
		}
	case answerSocket:
		text = "The connection becomes a WebSocket."
	case answerForm:
		out["content"] = anything([]string{"text/html"})
		text = "A page for a person, most often with one button that leads to another site. Give the person this address; do not send the form yourself."
	case answerRedirect:
		text = "Go to the page Location names."
		head["Location"] = d.value(plainText, "")
	}
	if c.tagged() {
		head["ETag"] = d.value(plainText, "Changes with every save. Send it as If-Match when you save.")
	}
	if len(head) > 0 {
		out["headers"] = head
	}
	return about(out, text)
}

func about(what m, text string) m {
	if text != "" {
		what["description"] = text
	}
	return what
}

// ref points to what stands under components.
func ref(to string) m { return m{"$ref": "#/components/" + to} }

// value is a parameter, a header or a content: a schema and what it means.
func (d *describer) value(s *schema, text string) m { return about(m{"schema": d.of(s)}, text) }

var plainText = &schema{kind: kindString}

// typed begins the description of a schema.
func typed(kind string) m { return m{"type": kind} }

// kindNull is the type of null. Only the description needs it.
const kindNull = "null"

func (d *describer) of(s *schema) m {
	if s.name != "" {
		d.component(s)
		if s.nullable {
			return m{"anyOf": []m{ref("schemas/" + s.name), typed(kindNull)}}
		}
		return ref("schemas/" + s.name)
	}
	out := typed(s.kind)
	switch s.kind {
	case kindAny:
		return m{}
	case kindObject: // without a name
		out = d.object(s)
	case kindArray:
		out["items"] = d.of(s.items)
	case kindMap:
		out["type"], out["additionalProperties"] = kindObject, d.of(s.items)
		if s.keys != nil {
			out["propertyNames"] = m{"enum": s.keys}
		}
	}
	least, most := limitWords(s.kind)
	if s.min != nil {
		out[least] = *s.min
	}
	if s.max != nil {
		out[most] = *s.max
	}
	if s.format != "" {
		out["format"] = s.format
	}
	if s.nullable {
		out["type"] = []any{out["type"], kindNull}
	}
	return out
}

// limitWords are the words of OpenAPI for the least and the most of a kind.
func limitWords(kind string) (least, most string) {
	switch kind {
	case kindString:
		return "minLength", "maxLength"
	case kindArray:
		return "minItems", "maxItems"
	case kindMap:
		return "minProperties", "maxProperties"
	}
	return "minimum", "maximum"
}

// component describes a type that has a name, once for all who refer to it.
func (d *describer) component(s *schema) {
	if _, ok := d.schemas[s.name]; ok {
		return
	}
	d.schemas[s.name] = m{} // ends a type that holds itself
	if s.kind == kindObject {
		d.schemas[s.name] = d.object(s)
		return
	}
	words := typed(s.kind)
	words["enum"] = s.enum
	d.schemas[s.name] = about(words, strings.TrimSpace(d.comment(s.goType, "")+" In answers new words may come."))
}

func (d *describer) object(s *schema) m {
	out, props, required := typed(kindObject), m{}, []string{}
	for _, f := range *s.fields {
		props[f.name] = about(d.of(f.schema), d.comment(f.owner, f.goName))
		if !f.optional {
			required = append(required, f.name)
		}
	}
	out["properties"], out["required"] = props, required
	return about(out, d.comment(s.goType, ""))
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

// comments reads the source of pkg.
func comments(pkg string) (map[string]string, error) {
	from := pkg
	if pkg == "main" { // its import path is only in the build facts
		if b, ok := debug.ReadBuildInfo(); ok {
			from = b.Path
		}
	}
	b, err := exec.CommandContext(context.Background(), "go", "list", "-f", "{{.Dir}}", from).Output()
	if err != nil {
		return nil, fmt.Errorf("the source of %s: %w", pkg, err)
	}
	dir := strings.TrimSpace(string(b))
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, file := range files {
		if file.IsDir() || !strings.HasSuffix(file.Name(), ".go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, file.Name()), nil, parser.ParseComments)
		if err != nil {
			return nil, err
		}
		if !strings.HasSuffix(f.Name.Name, "_test") { // that is another package, which may use the same names
			addComments(out, f)
		}
	}
	return out, nil
}

func addComments(out map[string]string, f *ast.File) {
	for _, d := range f.Decls {
		if d, ok := d.(*ast.GenDecl); ok {
			addTypes(out, d)
		}
	}
}

// forReaders is the first paragraph of a comment. What follows an empty line is
// for whoever writes the app.
func forReaders(comment string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(comment), "\n\n")
	return first
}

// addTypes notes the comments of the types d declares, and of their fields.
func addTypes(out map[string]string, d *ast.GenDecl) {
	for _, spec := range d.Specs {
		t, ok := spec.(*ast.TypeSpec)
		if !ok {
			continue
		}
		name := t.Name.Name
		out[name] = forReaders(cmp.Or(t.Doc, d.Doc).Text())
		st, ok := t.Type.(*ast.StructType)
		if !ok {
			continue
		}
		for _, f := range st.Fields.List {
			text := forReaders(f.Doc.Text() + f.Comment.Text())
			for _, n := range f.Names {
				out[name+"."+n.Name] = text
			}
		}
	}
}
