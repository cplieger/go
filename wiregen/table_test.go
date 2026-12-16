package wiregen_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/generics"
	"github.com/cplieger/go/wiregen/v3/testdata/integers"
	"github.com/cplieger/go/wiregen/v3/testdata/namesakes"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
)

// The expected values in this file come from the fixture table's rows, the
// catalog's Lookup and encoding/json's rules for the rows' Go types, never
// from wiregen's output.

func derivedTable(t *testing.T, edit ...func(*httpwire.Table)) *httpwire.Table {
	t.Helper()
	tbl := table.Table()
	for _, f := range edit {
		f(tbl)
	}
	d, err := httpwire.Derive(described(tbl), table.GuardCodes)
	if err != nil {
		t.Fatalf("Derive: %v", err)
	}
	return d
}

// derive is tbl as Derive answers it under the fixture guard's codes.
func derive(t *testing.T, tbl *httpwire.Table) *httpwire.Table {
	t.Helper()
	d, err := httpwire.Derive(described(tbl), table.GuardCodes)
	if err != nil {
		t.Fatalf("Derive: %v", err)
	}
	return d
}

// fixtureInfo is the fixture document's info.
func fixtureInfo() wiregen.OpenAPIInfo {
	return wiregen.OpenAPIInfo{Title: "Fixture", Version: "1.0.0"}
}

// refFiles writes a table's reference pages under dir.
func refFiles(dir string) wiregen.Option {
	return wiregen.WithReferenceFiles(filepath.Join(dir, "api-reference.html"), filepath.Join(dir, "api-reference.md"))
}

// tableRegistry writes its document under a temporary directory, so a
// Generate a test expected to fail never leaves one in the module.
func tableRegistry(t testing.TB, d *httpwire.Table) *testRegistry {
	dir := t.TempDir()
	r := newTestRegistry(wiregen.WithOpenAPIFiles(filepath.Join(dir, "openapi.json")), refFiles(dir))
	r.Table = d
	r.OpenAPI = fixtureInfo()
	return r
}

// tableRows is every row of d, as Derive left them.
func tableRows(d *httpwire.Table) []httpwire.Endpoint {
	return slices.Clone(d.Endpoints)
}

func decodeDoc(t *testing.T, doc string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(doc), &m); err != nil {
		t.Fatalf("the document does not parse: %v", err)
	}
	return m
}

func tableDoc(t *testing.T, d *httpwire.Table) map[string]any {
	t.Helper()
	return decodeDoc(t, mustGen(t, tableRegistry(t, d).openapiFile))
}

func obj(v any) map[string]any { m, _ := v.(map[string]any); return m }

// operationOf is the operation whose operationId is ep's name.
func operationOf(doc map[string]any, ep *httpwire.Endpoint) map[string]any {
	_, op := operationAt(doc, ep)
	return op
}

// operationAt is the path and operation whose operationId is ep's name,
// under ep's method.
func operationAt(doc map[string]any, ep *httpwire.Endpoint) (string, map[string]any) {
	for path, item := range obj(doc["paths"]) {
		if op := obj(obj(item)[strings.ToLower(ep.Method)]); op != nil && op["operationId"] == ep.Name {
			return path, op
		}
	}
	return "", nil
}

// deref follows a schema's $ref inside doc.
func deref(doc, schema map[string]any) map[string]any {
	ref, ok := schema["$ref"].(string)
	if !ok {
		return schema
	}
	name, _ := strings.CutPrefix(ref, "#/components/schemas/")
	return obj(obj(obj(doc["components"])["schemas"])[name])
}

func refName(schema map[string]any) string {
	ref, _ := schema["$ref"].(string)
	name, _ := strings.CutPrefix(ref, "#/components/schemas/")
	return name
}

// primaryStatus is the row's primary status by httpwire.Endpoint.Status's
// documented rule.
func primaryStatus(ep *httpwire.Endpoint) int {
	switch {
	case ep.Status != 0:
		return ep.Status
	case ep.Kind == httpwire.Redirect:
		return http.StatusFound
	case ep.Kind == httpwire.JSON && ep.Response == nil:
		return http.StatusNoContent
	}
	return http.StatusOK
}

type wantParam struct {
	name     string
	required bool
}

// jsonFields lists t's fields by encoding/json's rules: an embedded struct's
// fields as t's own, the tag's name, optional with omitempty.
func jsonFields(t reflect.Type) []wantParam {
	var out []wantParam
	for f := range t.Fields() {
		if f.Anonymous && f.Type.Kind() == reflect.Struct {
			out = append(out, jsonFields(f.Type)...)
			continue
		}
		name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
		out = append(out, wantParam{name: name, required: !strings.Contains(opts, "omitempty")})
	}
	return out
}

func paramsIn(op map[string]any, in string) []wantParam {
	var out []wantParam
	params, _ := op["parameters"].([]any)
	for _, p := range params {
		if obj(p)["in"] == in {
			out = append(out, wantParam{name: obj(p)["name"].(string), required: obj(p)["required"] == true})
		}
	}
	return out
}

func paramNamed(op map[string]any, name string) map[string]any {
	params, _ := op["parameters"].([]any)
	for _, p := range params {
		if obj(p)["name"] == name {
			return obj(p)
		}
	}
	return nil
}

// errorCodesOf is each code an operation's error responses list, by status.
func errorCodesOf(op map[string]any) map[string]int {
	codes := map[string]int{}
	for key, resp := range obj(op["responses"]) {
		status, _ := strconv.Atoi(key)
		for code := range obj(obj(resp)["x-error-codes"]) {
			codes[code] = status
		}
	}
	return codes
}

// camel is a row name's TS name: its parts split on '.' and '_', joined in
// camel case.
func camel(name string) string {
	parts := strings.FieldsFunc(name, func(r rune) bool { return r == '.' || r == '_' })
	for i := 1; i < len(parts); i++ {
		parts[i] = strings.ToUpper(parts[i][:1]) + parts[i][1:]
	}
	return strings.Join(parts, "")
}

func TestTableRowsOneToOne(t *testing.T) {
	d := derivedTable(t)
	doc := tableDoc(t, d)
	for _, ep := range tableRows(d) {
		t.Run(ep.Name, func(t *testing.T) {
			path, op := operationAt(doc, &ep)
			if op == nil {
				t.Fatalf("no %s operation %s", ep.Method, ep.Name)
			}
			// A row's Path is relative to the table's Prefix, which New
			// prepends.
			if path != d.Prefix+ep.Path {
				t.Errorf("the operation's path = %s, want %s", path, d.Prefix+ep.Path)
			}
			if op["operationId"] != ep.Name || op["summary"] != ep.Summary || op["description"] != ep.Description {
				t.Errorf("operationId, summary, description = %v, %v, %v; want %s, %s, %s", op["operationId"], op["summary"], op["description"], ep.Name, ep.Summary, ep.Description)
			}
			var wantPath, wantQuery []wantParam
			if ep.Params != nil {
				wantPath = jsonFields(ep.Params)
			}
			if ep.Query != nil {
				wantQuery = jsonFields(ep.Query)
			}
			if got := paramsIn(op, "path"); !slices.Equal(got, wantPath) {
				t.Errorf("path parameters = %v, want %v", got, wantPath)
			}
			if got := paramsIn(op, "query"); !slices.Equal(got, wantQuery) {
				t.Errorf("query parameters = %v, want %v", got, wantQuery)
			}
			body := obj(obj(obj(obj(op["requestBody"])["content"])["application/json"])["schema"])
			switch {
			case ep.Request == nil && op["requestBody"] != nil:
				t.Errorf("requestBody = %v, want none", op["requestBody"])
			case ep.Request != nil && (refName(body) != ep.Request.Name() || obj(op["requestBody"])["required"] != true):
				t.Errorf("requestBody = %v, want a required %s", op["requestBody"], ep.Request.Name())
			}
			want := map[int]reflect.Type{primaryStatus(&ep): ep.Response}
			for _, s := range ep.Successes {
				want[s.Status] = s.Response
			}
			got := map[int]bool{}
			for key, resp := range obj(op["responses"]) {
				status, _ := strconv.Atoi(key)
				// TestConditionalRow holds a Conditional row's 304.
				if status >= 400 || (ep.Conditional && status == http.StatusNotModified) {
					continue
				}
				got[status] = true
				rt, ok := want[status]
				if !ok {
					t.Errorf("response %d is not one the row answers", status)
					continue
				}
				checkSuccessBody(t, doc, &ep, status, obj(resp), rt)
			}
			for status := range want {
				if !got[status] {
					t.Errorf("response %d is missing", status)
				}
			}
		})
	}
}

func checkSuccessBody(t *testing.T, doc map[string]any, ep *httpwire.Endpoint, status int, resp map[string]any, rt reflect.Type) {
	t.Helper()
	content := obj(resp["content"])
	switch {
	case ep.Kind == httpwire.Raw && status == primaryStatus(ep):
		if got := slices.Sorted(maps.Keys(content)); !slices.Equal(got, slices.Sorted(slices.Values(ep.ContentTypes))) {
			t.Errorf("%d content = %v, want one entry per ContentTypes value %v", status, got, ep.ContentTypes)
		}
	case ep.Kind == httpwire.Stream && status == primaryStatus(ep):
		if _, ok := content["text/event-stream"]; !ok {
			t.Errorf("%d content = %v, want text/event-stream", status, content)
		}
	case ep.Kind == httpwire.Redirect:
		if obj(resp["headers"])["Location"] == nil {
			t.Errorf("%d has no Location header", status)
		}
	case rt == nil:
		if content != nil {
			t.Errorf("%d content = %v, want none", status, content)
		}
	default:
		schema := obj(obj(content["application/json"])["schema"])
		if rt.Kind() == reflect.Slice {
			if items := obj(schema["items"]); refName(items) != rt.Elem().Name() {
				t.Errorf("%d schema = %v, want an array of %s", status, schema, rt.Elem().Name())
			}
			return
		}
		if deref(doc, schema) == nil || !strings.HasPrefix(refName(schema), strings.SplitN(rt.Name(), "[", 2)[0]) {
			t.Errorf("%d schema = %v, want %s", status, schema, rt.Name())
		}
	}
}

func TestTableUnionIsDerives(t *testing.T) {
	d := derivedTable(t, func(tbl *httpwire.Table) {
		tbl.Endpoints = append(tbl.Endpoints, httpwire.Endpoint{
			Name: "session.sign_in", Method: http.MethodGet, Path: "/session", Summary: "Read the session", Description: "Reads the session.",
			Response: reflect.TypeFor[table.Note](), Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{table.SchemeSession}},
		})
	})
	r := tableRegistry(t, d)
	doc := decodeDoc(t, mustGen(t, r.openapiFile))
	client := mustGen(t, r.clientFile)
	cat := d.Catalog
	for _, ep := range tableRows(d) {
		t.Run(ep.Name, func(t *testing.T) {
			got := errorCodesOf(operationOf(doc, &ep))
			want := map[string]int{}
			for _, code := range ep.Errors {
				s, _ := cat.Lookup(code)
				want[string(code)] = s.Status
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("error codes by status = %v, want %v", got, want)
			}
			if ep.Request != nil && got["unsupported_media_type"] != http.StatusUnsupportedMediaType {
				t.Errorf("a JSON body row's union has unsupported_media_type at %d, want 415", got["unsupported_media_type"])
			}
			m := regexp.MustCompile(`const ` + camel(ep.Name) + `Codes = \[(.*)\] as const;`).FindStringSubmatch(client)
			if m == nil {
				t.Fatalf("the client has no %sCodes", camel(ep.Name))
			}
			var codes []errcode.Code
			if err := json.Unmarshal([]byte("["+m[1]+"]"), &codes); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(codes, ep.Errors) {
				t.Errorf("%sCodes = %v, want Derive's %v", camel(ep.Name), codes, ep.Errors)
			}
		})
	}
}

func TestTableErrorCodesEntries(t *testing.T) {
	d := derivedTable(t)
	doc := tableDoc(t, d)
	for _, ep := range tableRows(d) {
		for key, resp := range obj(operationOf(doc, &ep)["responses"]) {
			for code, entry := range obj(obj(resp)["x-error-codes"]) {
				s, ok := d.Catalog.Lookup(errcode.Code(code))
				want := map[string]any{"status": float64(s.Status), "no_effect": s.NoEffect, "remediation": s.Remediation}
				if d.Catalog.PreLookup(errcode.Code(code)) {
					want["pre_lookup"] = true
				}
				if !ok || !reflect.DeepEqual(entry, want) {
					t.Errorf("%s %s x-error-codes[%s] = %v, want %v", ep.Name, key, code, entry, want)
				}
			}
		}
	}
	start := operationOf(doc, &d.Endpoints[slices.IndexFunc(d.Endpoints, func(e httpwire.Endpoint) bool { return e.Name == "jobs.start" })])
	entry := obj(obj(obj(start["responses"])["409"])["x-error-codes"])["job_running"]
	if want := map[string]any{"status": float64(409), "no_effect": true, "remediation": table.JobRunningRemediation}; !reflect.DeepEqual(entry, want) {
		t.Errorf("jobs.start 409 job_running = %v, want %v", entry, want)
	}
	// The guard's code is the fixture's PreLookup one (table.Catalog).
	entry = obj(obj(obj(start["responses"])["401"])["x-error-codes"])["auth_required"]
	if want := map[string]any{"status": float64(401), "no_effect": true, "pre_lookup": true, "remediation": "Sign in, then retry."}; !reflect.DeepEqual(entry, want) {
		t.Errorf("jobs.start 401 auth_required = %v, want %v", entry, want)
	}
}

func TestTableStreamEvents(t *testing.T) {
	t.Run("one stream", func(t *testing.T) {
		d := derivedTable(t)
		doc := tableDoc(t, d)
		row := &d.Endpoints[slices.IndexFunc(d.Endpoints, func(e httpwire.Endpoint) bool { return e.Name == "events.stream" })]
		events := obj(obj(obj(obj(obj(operationOf(doc, row)["responses"])["200"])["content"])["text/event-stream"])["x-events"])
		got := map[string]string{}
		for ev, s := range events {
			got[ev] = refName(obj(s))
		}
		if want := map[string]string{"note_changed": "NoteChanged", "job_done": "Job", "heartbeat": "NoteChanged"}; !reflect.DeepEqual(got, want) {
			t.Errorf("x-events = %v, want %v", got, want)
		}
	})
	t.Run("each stream its own events", func(t *testing.T) {
		d := derivedTable(t, func(tbl *httpwire.Table) {
			tbl.Endpoints = append(tbl.Endpoints, httpwire.Endpoint{
				Name: "jobs.stream", Method: http.MethodGet, Path: "/jobs/events", Summary: "Job events", Description: "Streams job events.",
				Kind: httpwire.Stream, Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{table.SchemeSession}},
				Events: []httpwire.Event{{Name: "job_progress", Data: reflect.TypeFor[table.Job]()}},
			})
		})
		doc := tableDoc(t, d)
		for name, want := range map[string]map[string]string{
			"events.stream": {"note_changed": "NoteChanged", "job_done": "Job", "heartbeat": "NoteChanged"},
			"jobs.stream":   {"job_progress": "Job"},
		} {
			row := &d.Endpoints[slices.IndexFunc(d.Endpoints, func(e httpwire.Endpoint) bool { return e.Name == name })]
			events := obj(obj(obj(obj(obj(operationOf(doc, row)["responses"])["200"])["content"])["text/event-stream"])["x-events"])
			got := map[string]string{}
			for ev, s := range events {
				got[ev] = refName(obj(s))
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s x-events = %v, want %v", name, got, want)
			}
		}
	})
	// A generic event's x-events entry names the component its instance is
	// registered under, which the document must hold.
	t.Run("a generic event", func(t *testing.T) {
		d := derivedTable(t, func(tbl *httpwire.Table) {
			tbl.Endpoints = append(tbl.Endpoints, httpwire.Endpoint{
				Name: "jobs.stream", Method: http.MethodGet, Path: "/jobs/events", Summary: "Job events", Description: "Streams job events.",
				Kind: httpwire.Stream, Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{table.SchemeSession}},
				Events: []httpwire.Event{{Name: "job_list", Data: reflect.TypeFor[generics.List[table.Job]]()}},
			})
		})
		doc := tableDoc(t, d)
		row := &d.Endpoints[slices.IndexFunc(d.Endpoints, func(e httpwire.Endpoint) bool { return e.Name == "jobs.stream" })]
		ev := obj(obj(obj(obj(obj(obj(operationOf(doc, row)["responses"])["200"])["content"])["text/event-stream"])["x-events"])["job_list"])
		name := refName(ev)
		if _, ok := obj(obj(doc["components"])["schemas"])[name]; !ok || strings.ContainsAny(name, "[]") {
			t.Errorf("job_list's x-events entry names %q, which is no component", name)
		}
	})
	t.Run("the events file", func(t *testing.T) {
		events := mustGen(t, tableRegistry(t, derivedTable(t)).eventsFile)
		if !strings.Contains(events, `"note_changed"`) {
			t.Errorf("events.gen.ts names no note_changed:\n%s", events)
		}
	})
}

// plainEnvelope is the first inline error envelope of doc's operations, by
// path and status.
func plainEnvelope(t *testing.T, doc map[string]any) map[string]any {
	t.Helper()
	paths := obj(doc["paths"])
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		for _, op := range obj(paths[path]) {
			responses := obj(obj(op)["responses"])
			for _, status := range slices.Sorted(maps.Keys(responses)) {
				s := obj(obj(obj(obj(responses[status])["content"])["application/json"])["schema"])
				if status >= "400" && s["type"] == "object" {
					return s
				}
			}
		}
	}
	t.Fatal("no operation answers an inline error envelope")
	return nil
}

// TestTableEnvelopeSchema: each error response carries the envelope inline,
// which no component repeats, with httpwire's own types as components.
func TestTableEnvelopeSchema(t *testing.T) {
	doc := tableDoc(t, derivedTable(t))
	schemas := obj(obj(doc["components"])["schemas"])
	if schemas["Envelope"] != nil {
		t.Errorf("components.schemas.Envelope = %v, want none: no schema references it", schemas["Envelope"])
	}
	env := plainEnvelope(t, doc)
	required := func(s map[string]any) []string {
		var out []string
		vals, _ := s["required"].([]any)
		for _, v := range vals {
			out = append(out, v.(string))
		}
		slices.Sort(out)
		return out
	}
	if got, want := required(env), []string{"code", "message", "remediation", "request_id"}; !slices.Equal(got, want) {
		t.Errorf("Envelope required = %v, want %v", got, want)
	}
	if refName(obj(obj(env["properties"])["upstream"])) != "Upstream" && refName(firstAlt(obj(obj(env["properties"])["upstream"]))) != "Upstream" {
		t.Errorf("Envelope upstream = %v, want an Upstream reference", obj(env["properties"])["upstream"])
	}
	up := obj(schemas["Upstream"])
	if got, want := required(up), []string{"message", "service"}; !slices.Equal(got, want) {
		t.Errorf("Upstream required = %v, want %v", got, want)
	}
	for _, p := range []string{"service", "status", "message"} {
		if obj(up["properties"])[p] == nil {
			t.Errorf("Upstream has no %s", p)
		}
	}
	// fields[].range is httpwire.EnvelopeRange: of always, one of
	// errcode's RangeUnit values, min and max optional within Bounds.
	fe := obj(schemas["EnvelopeField"])
	if r := obj(obj(fe["properties"])["range"]); refName(r) != "EnvelopeRange" && refName(firstAlt(r)) != "EnvelopeRange" {
		t.Errorf("EnvelopeField range = %v, want an EnvelopeRange reference", r)
	}
	if got := required(fe); slices.Contains(got, "range") {
		t.Errorf("EnvelopeField required = %v, want range optional", got)
	}
	fr := obj(schemas["EnvelopeRange"])
	if got, want := required(fr), []string{"of"}; !slices.Equal(got, want) {
		t.Errorf("EnvelopeRange required = %v, want %v", got, want)
	}
	if got := refName(obj(obj(fr["properties"])["of"])); got != "RangeUnit" {
		t.Errorf("EnvelopeRange of = %q, want RangeUnit", got)
	}
	var units []string
	for _, u := range obj(schemas["RangeUnit"])["enum"].([]any) {
		units = append(units, u.(string))
	}
	slices.Sort(units)
	if want := []string{string(errcode.RangeBytes), string(errcode.RangeCharacters), string(errcode.RangeItems), string(errcode.RangeValue)}; !slices.Equal(units, want) {
		t.Errorf("RangeUnit enum = %v, want %v", units, want)
	}
	// Each integer member of httpwire's own types states httpwire.Bounds.
	schemas["Envelope"] = env
	for _, tc := range []struct {
		component string
		typ       reflect.Type
		members   []string
	}{
		{"EnvelopeRange", reflect.TypeFor[httpwire.EnvelopeRange](), []string{"min", "max"}},
		{"Envelope", reflect.TypeFor[httpwire.Envelope](), []string{"retry_after_ms"}},
		{"Upstream", reflect.TypeFor[httpwire.Upstream](), []string{"status"}},
	} {
		bounds, _ := httpwire.Bounds(tc.typ)
		for _, m := range tc.members {
			p := obj(obj(obj(schemas[tc.component])["properties"])[m])
			if p["type"] != "integer" || p["minimum"] != float64(bounds[m].Min) || p["maximum"] != float64(bounds[m].Max) {
				t.Errorf("%s %s = %v, want an integer within %v", tc.component, m, p, bounds[m])
			}
		}
	}
}

// firstAlt is the non-null alternative of an anyOf or oneOf schema.
func firstAlt(s map[string]any) map[string]any {
	for _, k := range []string{"anyOf", "oneOf"} {
		alts, _ := s[k].([]any)
		for _, a := range alts {
			if obj(a)["type"] != "null" {
				return obj(a)
			}
		}
	}
	return nil
}

func TestPageAndListSchemas(t *testing.T) {
	d := derivedTable(t, withRowsNamed("notes.list"))
	doc := tableDoc(t, d)
	op := operationOf(doc, rowNamed(t, d, "notes.list"))
	cursor, limit := paramNamed(op, "cursor"), paramNamed(op, "limit")
	if cursor == nil || cursor["required"] != false {
		t.Fatalf("cursor = %v, want an optional parameter", cursor)
	}
	cs := obj(cursor["schema"])
	if cs["type"] != "string" || cs["maxLength"] != float64(1416) || cs["x-max-bytes"] != float64(1416) || cs["pattern"] != nil {
		t.Errorf("cursor schema = %v, want a string of at most 1416 bytes with no pattern", cs)
	}
	if limit == nil || limit["required"] != false {
		t.Fatalf("limit = %v, want an optional parameter", limit)
	}
	if ls := obj(limit["schema"]); ls["type"] != "integer" || ls["minimum"] != float64(1) || ls["maximum"] != float64(200) {
		t.Errorf("limit schema = %v, want an integer from 1 to 200", ls)
	}
	list := deref(doc, obj(obj(obj(obj(obj(op["responses"])["200"])["content"])["application/json"])["schema"]))
	var req []string
	vals, _ := list["required"].([]any)
	for _, v := range vals {
		req = append(req, v.(string))
	}
	slices.Sort(req)
	if want := []string{"items", "offset", "total"}; !slices.Equal(req, want) {
		t.Errorf("the list's required = %v, want %v", req, want)
	}
	for _, c := range []string{"next_cursor", "prev_cursor"} {
		if s := obj(obj(list["properties"])[c]); s["type"] != "string" {
			t.Errorf("%s = %v, want an optional string", c, s)
		}
	}
	bounds, _ := httpwire.Bounds(reflect.TypeFor[httpwire.List[table.Note]]())
	for _, n := range []string{"offset", "total"} {
		if s := obj(obj(list["properties"])[n]); s["type"] != "integer" || s["minimum"] != float64(bounds[n].Min) || s["maximum"] != float64(bounds[n].Max) {
			t.Errorf("%s = %v, want an integer within %v", n, s, bounds[n])
		}
	}
}

func TestTagFieldIsPlainString(t *testing.T) {
	doc := tableDoc(t, derivedTable(t))
	note := obj(obj(obj(doc["components"])["schemas"])["Note"])
	tag := obj(obj(note["properties"])["tag"])
	if tag["type"] != "string" || tag["pattern"] != nil {
		t.Errorf("Note.tag = %v, want a string with no pattern", tag)
	}
}

func TestJobStartIsKeyed202(t *testing.T) {
	d := derivedTable(t)
	r := tableRegistry(t, d)
	doc := decodeDoc(t, mustGen(t, r.openapiFile))
	row := &d.Endpoints[slices.IndexFunc(d.Endpoints, func(e httpwire.Endpoint) bool { return e.Name == "jobs.start" })]
	if !row.Keyed {
		t.Fatal("the fixture's jobs.start is not Keyed")
	}
	var success []string
	for key := range obj(operationOf(doc, row)["responses"]) {
		if key < "400" {
			success = append(success, key)
		}
	}
	if !slices.Equal(success, []string{"202"}) {
		t.Errorf("jobs.start success responses = %v, want 202 alone", success)
	}
	if client := mustGen(t, r.clientFile); !strings.Contains(client, "statuses: [202]") {
		t.Errorf("jobsStartEndpoint's statuses are not [202]:\n%s", client)
	}
}

func TestTableRefusals(t *testing.T) {
	for _, c := range []struct {
		edit func(*wiregen.Registry)
		name string
		want string
		opts []wiregen.Option
	}{
		{name: "beside Events", want: "takes its events from the Table's stream rows, but it sets Events", edit: func(r *wiregen.Registry) {
			r.Events = []wiregen.Event{{Name: "x", Data: wiregen.TypeRef[table.Job]()}}
		}},
		{name: "an underived table", want: "pass the table through httpwire.Derive", edit: func(r *wiregen.Registry) {
			r.Table = table.Table()
		}},
		{name: "an event of two data types", want: `event "note_changed" is events.stream's table.NoteChanged and jobs.stream's table.Job`, edit: func(r *wiregen.Registry) {
			r.Table = derivedTable(t, func(tbl *httpwire.Table) {
				tbl.Endpoints = append(tbl.Endpoints, httpwire.Endpoint{
					Name: "jobs.stream", Method: http.MethodGet, Path: "/jobs/events", Summary: "Job events", Description: "Streams job events.",
					Kind: httpwire.Stream, Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{table.SchemeSession}},
					Events: []httpwire.Event{{Name: "note_changed", Data: reflect.TypeFor[table.Job]()}},
				})
			})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := tableRegistry(t, derivedTable(t))
			c.edit(&r.Registry)
			_, err := r.openapiFile(t.Context())
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Generate = %v, want an error naming %q", err, c.want)
			}
		})
	}
	t.Run("no OpenAPI file", func(t *testing.T) {
		r := &wiregen.Registry{Table: derivedTable(t), OpenAPI: fixtureInfo()}
		err := r.Generate(t.Context(), wiregen.WithTSDir(t.TempDir()))
		if err == nil || !strings.Contains(err.Error(), "a Table needs WithOpenAPIFiles") {
			t.Errorf("Generate = %v, want WithOpenAPIFiles required", err)
		}
	})
}

// TestRowHeaders holds a row's Headers to httpwire.HeaderFields (headers.go):
// one header parameter per field, by its canonical name (the fixture's
// lower-case fixture-trace tag is written Fixture-Trace), required unless
// the field is a pointer, omitempty or omitzero, with the schema of the
// value the binder parses. A name the transport sets, in a row's Headers or
// as the ClientHeader, a field naming no header, and a name that spells no
// TS argument or one another argument takes are refused.
func TestRowHeaders(t *testing.T) {
	audit := withRowsNamed("notes.audit")
	t.Run("parameters", func(t *testing.T) {
		d := derivedTable(t, audit)
		op := operationOf(tableDoc(t, d), &httpwire.Endpoint{Name: "notes.audit", Method: http.MethodGet})
		for name, want := range map[string]string{
			"Fixture-As":    `{"in":"header","name":"Fixture-As","required":true,"schema":{"pattern":"^[\\x20-\\x7E]*$","type":"string","x-max-bytes":64}}`,
			"Fixture-Trace": `{"in":"header","name":"Fixture-Trace","required":false,"schema":{"type":"boolean"}}`,
		} {
			got, err := json.Marshal(headerParam(op, name))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != want {
				t.Errorf("%s = %s, want %s", name, got, want)
			}
		}
	})
	typedHeader := func(typ reflect.Type, tag string) func(*httpwire.Table) {
		return func(tbl *httpwire.Table) {
			i := slices.IndexFunc(tbl.Endpoints, func(ep httpwire.Endpoint) bool { return ep.Name == "notes.audit" })
			tbl.Endpoints[i].Headers = reflect.StructOf([]reflect.StructField{{Name: "V", Type: typ, Tag: reflect.StructTag(tag)}})
		}
	}
	headers := func(tag string) func(*httpwire.Table) { return typedHeader(reflect.TypeFor[bool](), tag) }
	type refusal struct {
		edit       func(*httpwire.Table)
		name, want string
	}
	var cases []refusal
	for _, name := range []string{"Accept", "Content-Type", "If-None-Match", "Idempotency-Key", "Wire-Version", "Account-Expect", "Authorization", "Proxy-Authorization", "Cookie"} {
		cases = append(cases,
			refusal{name: "row header " + name, want: name, edit: headers(`header:"` + strings.ToLower(name) + `"`)},
			refusal{name: "ClientHeader " + name, want: "ClientHeader", edit: func(tbl *httpwire.Table) { tbl.ClientHeader = name }})
	}
	cases = append(cases,
		refusal{name: "Accept as a transport header", want: `"Accept" names a header the transport sets`, edit: headers(`header:"Accept"`)},
		refusal{name: "ClientHeader Accept as a transport header", want: `ClientHeader "Accept" is a header the transport sets`, edit: func(tbl *httpwire.Table) { tbl.ClientHeader = "Accept" }},
		refusal{name: "no header tag", want: "Headers field V names no header", edit: headers(`json:"v"`)},
		refusal{name: "no TS argument", want: `Headers field "2fa" spells no TS argument`, edit: headers(`header:"2fa"`)},
		refusal{name: "an argument twice", want: "argument id from both Params and Headers", edit: headers(`header:"Id"`)},
		refusal{name: "a uint64 header", want: `Headers field "X-Count" is uint64, outside the types a header value parses into`, edit: typedHeader(reflect.TypeFor[uint64](), `header:"X-Count"`)},
		refusal{name: "a wide integer header", want: `Headers field "X-Wide" is integers.Wide, whose Range 0 to 9223372036854775807 passes the ±(2^53 - 1)`, edit: typedHeader(reflect.TypeFor[integers.Wide](), `header:"X-Wide"`)},
	)
	// The Fetch standard's forbidden request-header names and prefixes
	// (https://fetch.spec.whatwg.org/#forbidden-request-header): a browser
	// sends its own value or none, so no argument can set one.
	for _, name := range []string{"Accept-Encoding", "accept-charset", "Date", "DNT", "Expect", "Origin", "Referer", "Set-Cookie", "Via", "Sec-Fetch-Site", "Proxy-Trace"} {
		cases = append(cases, refusal{name: "forbidden " + name, want: "row notes.audit Headers: Headers field \"" + textproto.CanonicalMIMEHeaderKey(name) + "\" names a header a browser's Fetch forbids a script to set", edit: headers(`header:"` + name + `"`)})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := derivedTable(t, audit)
			c.edit(d)
			r := tableRegistry(t, d)
			err := r.Generate(t.Context(), append(slices.Clone(r.opts), wiregen.WithTSDir(t.TempDir()))...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Generate = %v, want an error naming %q", err, c.want)
			}
		})
	}
}

// httpwire.New holds a Conditional row's operation to a bodiless 304 and an
// optional If-None-Match header parameter, and any other row's to neither
// (its conditionalParts); the header's schema is the printable-ASCII one
// every header parameter takes.
func TestConditionalRow(t *testing.T) {
	d := derivedTable(t)
	doc := tableDoc(t, d)
	conditional := 0
	for _, ep := range tableRows(d) {
		op := operationOf(doc, &ep)
		got304, has304 := obj(op["responses"])["304"]
		inm := headerParam(op, "If-None-Match")
		if !ep.Conditional {
			if has304 || inm != nil {
				t.Errorf("%s is not Conditional, but has 304 %v and If-None-Match %v", ep.Name, got304, inm)
			}
			continue
		}
		conditional++
		if want := map[string]any{"description": "Not Modified"}; !reflect.DeepEqual(got304, want) {
			t.Errorf("%s 304 = %v, want %v", ep.Name, got304, want)
		}
		want := map[string]any{
			"name": "If-None-Match", "in": "header", "required": false,
			"schema": map[string]any{"type": "string", "pattern": httpwire.PatternHeader},
		}
		if !reflect.DeepEqual(inm, want) {
			t.Errorf("%s If-None-Match = %v, want %v", ep.Name, inm, want)
		}
	}
	if conditional == 0 {
		t.Fatal("the fixture table has no Conditional row")
	}
}

// A Conditional row's handler must set an ETag on each 200 (httpwire's
// conditionalProblem, RFC 9110 section 13.1.2), so the document declares it
// required there and on no other Raw, Stream or Redirect row's response;
// TestStatusHeaders holds a JSON row's optional one.
func TestConditionalETag(t *testing.T) {
	t.Run("fixture", func(t *testing.T) { checkConditionalETag(t, derivedTable(t), 1) })
	// A range download's primary 206 carries no required ETag.
	t.Run("206 primary", func(t *testing.T) {
		checkConditionalETag(t, derivedTable(t, func(tbl *httpwire.Table) {
			i := slices.IndexFunc(tbl.Endpoints, func(ep httpwire.Endpoint) bool { return ep.Name == "covers.get" })
			tbl.Endpoints[i].Status = http.StatusPartialContent
		}), 0)
	})
}

// checkConditionalETag requires ETag on exactly the Conditional rows' 200s,
// of which d holds want.
func checkConditionalETag(t *testing.T, d *httpwire.Table, want200s int) {
	t.Helper()
	doc := tableDoc(t, d)
	want := map[string]any{"required": true, "schema": map[string]any{"type": "string"}}
	conditional := 0
	for _, ep := range tableRows(d) {
		for status, resp := range obj(operationOf(doc, &ep)["responses"]) {
			etag, has := obj(obj(resp)["headers"])["ETag"]
			switch {
			case ep.Conditional && status == "200":
				conditional++
				if !reflect.DeepEqual(etag, want) {
					t.Errorf("%s 200 ETag = %v, want %v", ep.Name, etag, want)
				}
			case has && ep.Kind != httpwire.JSON:
				t.Errorf("%s %s declares ETag %v, but only a Conditional row's 200 carries one", ep.Name, status, etag)
			}
		}
	}
	if conditional != want200s {
		t.Fatalf("the table has %d Conditional rows with a 200, want %d", conditional, want200s)
	}
}

// httpwire's Status[T] may set Location and ETag on any of a JSON row's
// successes and on no Raw row's, so the document declares both, optional,
// on exactly the JSON rows' successes.
func TestStatusHeaders(t *testing.T) {
	want := map[string]any{
		"Location": map[string]any{"schema": map[string]any{"type": "string", "format": "uri-reference"}},
		"ETag":     map[string]any{"schema": map[string]any{"type": "string"}},
	}
	d := derivedTable(t)
	doc := tableDoc(t, d)
	kinds := map[httpwire.Kind]int{}
	for _, ep := range tableRows(d) {
		if ep.Kind != httpwire.JSON && ep.Kind != httpwire.Raw {
			continue
		}
		for status, resp := range obj(operationOf(doc, &ep)["responses"]) {
			if !strings.HasPrefix(status, "2") {
				continue
			}
			kinds[ep.Kind]++
			headers := obj(obj(resp)["headers"])
			if ep.Kind == httpwire.JSON {
				if !reflect.DeepEqual(headers, want) {
					t.Errorf("%s %s headers = %v, want %v", ep.Name, status, headers, want)
				}
				continue
			}
			if _, has := headers["Location"]; has {
				t.Errorf("%s %s declares Location, but a Raw row's answer carries none of Status[T]'s", ep.Name, status)
			}
			if _, has := headers["ETag"]; has && (!ep.Conditional || status != "200") {
				t.Errorf("%s %s declares ETag, but only a Conditional Raw row's 200 carries one", ep.Name, status)
			}
		}
	}
	if kinds[httpwire.JSON] == 0 || kinds[httpwire.Raw] == 0 {
		t.Fatalf("successes seen per kind = %v, want JSON and Raw rows", kinds)
	}
}

// snapshotRows copies every slice and map a row holds, so a write through
// the generator's copy shows as a difference.
func snapshotRows(rows []httpwire.Endpoint) []httpwire.Endpoint {
	out := slices.Clone(rows)
	for i := range out {
		ep := &out[i]
		ep.Successes = slices.Clone(ep.Successes)
		ep.Codes = slices.Clone(ep.Codes)
		ep.Changes = slices.Clone(ep.Changes)
		ep.Events = slices.Clone(ep.Events)
		ep.PersonActions = slices.Clone(ep.PersonActions)
		ep.Errors = slices.Clone(ep.Errors)
		ep.Reasons = maps.Clone(ep.Reasons)
		for code, set := range ep.Reasons {
			set.Listed = slices.Clone(set.Listed)
			ep.Reasons[code] = set
		}
	}
	return out
}

func TestTableLeavesTableUnchanged(t *testing.T) {
	d := derivedTable(t)
	before := snapshotRows(tableRows(d))
	dir := t.TempDir()
	r := &wiregen.Registry{Table: d, OpenAPI: fixtureInfo()}
	doc := filepath.Join(dir, "openapi.json")
	for range 2 {
		if err := r.Generate(t.Context(), wiregen.WithTSDir(dir), wiregen.WithOpenAPIFiles(doc), refFiles(dir)); err != nil {
			t.Fatalf("Generate: %v", err)
		}
	}
	if after := tableRows(d); !reflect.DeepEqual(after, before) {
		t.Errorf("Generate changed the table's rows:\n%+v\nwant:\n%+v", after, before)
	}
	if r.Events != nil || r.Types != nil {
		t.Errorf("Generate filled the caller's Registry: %d events, %d types", len(r.Events), len(r.Types))
	}
	b, err := os.ReadFile(doc)
	if err != nil {
		t.Fatal(err)
	}
	ops := 0
	for _, item := range obj(decodeDoc(t, string(b))["paths"]) {
		ops += len(obj(item))
	}
	if ops != len(before) {
		t.Errorf("the document holds %d operations, want one per row: %d", ops, len(before))
	}
}

func TestHTTPWireTypesTakeBareNames(t *testing.T) {
	for _, c := range []struct {
		name string
		typ  wiregen.Type
		want string
	}{
		{name: "an app Envelope", typ: wiregen.TypeRef[namesakes.Envelope](), want: "type github.com/cplieger/go/httpwire.Envelope and type github.com/cplieger/go/wiregen/v3/testdata/namesakes.Envelope both emit the TS identifier Envelope"},
		{name: "an app EnvelopeField", typ: wiregen.TypeRef[namesakes.EnvelopeField](), want: "type github.com/cplieger/go/httpwire.EnvelopeField and type github.com/cplieger/go/wiregen/v3/testdata/namesakes.EnvelopeField both emit the TS identifier EnvelopeField"},
		{name: "an app Upstream", typ: wiregen.TypeRef[namesakes.Upstream](), want: "type github.com/cplieger/go/httpwire.Upstream and type github.com/cplieger/go/wiregen/v3/testdata/namesakes.Upstream both emit the TS identifier Upstream"},
		{name: "an app List of the same element", typ: wiregen.TypeRef[generics.List[table.Note]](), want: "type github.com/cplieger/go/httpwire.List[github.com/cplieger/go/wiregen/v3/testdata/table.Note] and type github.com/cplieger/go/wiregen/v3/testdata/generics.List[github.com/cplieger/go/wiregen/v3/testdata/table.Note] both emit the TS identifier List_Note"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := tableRegistry(t, derivedTable(t, withRowsNamed("notes.list")))
			r.Types = []wiregen.Type{c.typ}
			_, err := r.openapiFile(t.Context())
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Generate = %v, want an error naming %q", err, c.want)
			}
		})
	}
}

// TestGolden_Table pins every file one Generate writes for the fixture table
// in one directory, so the golden client imports the decoders, validators
// and types generated beside it and the set type-checks as a module. The
// table gains the API catalog row, which the document and client name at
// the path served, outside the Prefix.
func TestGolden_Table(t *testing.T) {
	pinGoldenTarget(t)
	r := tableRegistry(t, derivedTable(t, withRowsNamed("document.api_catalog")))
	out := t.TempDir()
	// The document is the one this Generate wrote, so a written file that
	// differs from a fresh render shows here.
	r.opts = append(r.opts, wiregen.WithOpenAPIFiles(filepath.Join(out, "openapi.json")), refFiles(out))
	if err := r.generate(t.Context(), out); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	const dir = "testdata/golden/table"
	got := map[string]string{}
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(out, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		got[e.Name()] = string(b)
	}
	write, err := goldenWriteMode()
	if err != nil {
		t.Fatal(err)
	}
	if write {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range got {
		goldenCompare(t, filepath.Join(dir, name), content)
	}
	kept, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range kept {
		if _, ok := got[e.Name()]; !ok {
			t.Errorf("%s/%s is no longer generated; run go test -run TestGolden -update", dir, e.Name())
		}
	}
}

// TestGolden_Prose pins the reference pages of the fixture table with prose
// using every construct of the subset, which TestReferenceLint lints.
func TestGolden_Prose(t *testing.T) {
	pinGoldenTarget(t)
	d := derivedTable(t, func(tbl *httpwire.Table) {
		for i := range tbl.Areas {
			switch tbl.Areas[i].Name {
			case "jobs":
				tbl.Areas[i].Description = "Background jobs.\n\n# Examples\n\nStart one with [the start row](#opJobsStart)."
			case "notes":
				tbl.Areas[i].Description = "Notes, each read by its id.\n\n# Examples\n\nRead one with [the read row](#opNotesRead)."
			}
		}
		i := slices.IndexFunc(tbl.Endpoints, func(ep httpwire.Endpoint) bool { return ep.Name == "notes.read" })
		tbl.Endpoints[i].Description = "Reads one note, keyed by its `id`.\n\n" +
			"- by its id, as **JSON**\n- with its _cover_,\n  when it has one\n\n" +
			"```json\n{\"id\": \"n1\"}\n```\n\n" +
			"A snake_case name stays literal, and \\* and \\_ are escaped. See [the notes guide](https://example.com/notes)."
	})
	r := tableRegistry(t, d)
	r.OpenAPI.Description = "The fixture's prose, using every construct the subset accepts.\n\n" +
		"# Getting started\n\nRead [the error envelope](#conceptEnvelope) first, then <https://example.com/guide?a=1&b=2>.\n\n" +
		"## Paging\n\n1. Read the first page.\n2. Follow _next_ with **its cursor**,\n   until there is none.\n\n" +
		"```sh\necho fenced\n```"
	out := t.TempDir()
	html, md := filepath.Join(out, "api-reference.html"), filepath.Join(out, "api-reference.md")
	r.opts = append(r.opts, wiregen.WithReferenceFiles(html, md))
	if err := r.Generate(t.Context(), r.opts...); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	for _, f := range []string{html, md} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		goldenCompare(t, filepath.Join("testdata/golden/prose", filepath.Base(f)), string(b))
	}
}

// Every row's Query wire names must spell TS identifiers, since each row's
// client function takes them as its arguments object's members.
func TestQueryWireNamesSpellTSIdentifiers(t *testing.T) {
	r := tableRegistry(t, derivedTable(t, withSpelledQuery))
	requireGenerateError(t, r, `endpoint notes.sorted Query field SpelledQuery.SortBy has wire name "sort-by", which is not a valid TS identifier`)
}

// TestDocumentOnlySkipsTSNames: a run writing only the document makes no
// TS, so it refuses no wire name for spelling no TS identifier: a query
// sort-by and a header 2fa are both valid OpenAPI parameter names.
func TestDocumentOnlySkipsTSNames(t *testing.T) {
	d := derivedTable(t, withSpelledQuery, withRowsNamed("notes.audit"), func(tbl *httpwire.Table) {
		i := slices.IndexFunc(tbl.Endpoints, func(ep httpwire.Endpoint) bool { return ep.Name == "notes.audit" })
		tbl.Endpoints[i].Headers = reflect.StructOf([]reflect.StructField{{Name: "V", Type: reflect.TypeFor[bool](), Tag: `header:"2fa"`}})
	})
	dir := t.TempDir()
	path := filepath.Join(dir, "openapi.json")
	if err := tableRegistry(t, d).Generate(t.Context(), wiregen.WithOpenAPIFiles(path), refFiles(dir)); err != nil {
		t.Fatalf("Generate without WithTSDir = %v, want the document written", err)
	}
	doc, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	op := operationOf(decodeDoc(t, string(doc)), &httpwire.Endpoint{Name: "notes.sorted", Method: http.MethodGet})
	if p := paramNamed(op, "sort-by"); p == nil {
		t.Errorf("notes.sorted declares no sort-by parameter: %v", op["parameters"])
	}
}

// withSpelledQuery adds a read whose query names no TS identifier spells.
func withSpelledQuery(tbl *httpwire.Table) {
	tbl.Endpoints = append(tbl.Endpoints, httpwire.Endpoint{
		Name: "notes.sorted", Method: http.MethodGet, Path: "/sorted", Summary: "Sorted", Description: "Lists the notes sorted.",
		Query: reflect.TypeFor[table.SpelledQuery](), Response: reflect.TypeFor[[]table.Note](),
		Access: tbl.Endpoints[0].Access,
	})
}

// TestAccountExpectParam: httpwire's accountExpected reads Account-Expect, an
// RFC 9651 String, on every write, refusing a SetsCredential row's write
// without one, a session's write without one and any field from another
// principal (api.go), so the document declares it on each write, required
// on a SetsCredential write, stating when httpwire reads it, and on no read.
func TestAccountExpectParam(t *testing.T) {
	d := derivedTable(t, withRowsNamed("notes.delete", "session.sign_in", "session.ticket"))
	doc := tableDoc(t, d)
	for _, ep := range tableRows(d) {
		p := headerParam(operationOf(doc, &ep), "Account-Expect")
		if ep.Method == http.MethodGet || ep.Method == http.MethodHead {
			if p != nil {
				t.Errorf("%s is a read, but declares Account-Expect %v", ep.Name, p)
			}
			continue
		}
		if p == nil {
			t.Errorf("%s is a write, but declares no Account-Expect", ep.Name)
			continue
		}
		if got, want := p["required"], ep.SetsCredential; got != want {
			t.Errorf("%s Account-Expect required = %v, want %v", ep.Name, got, want)
		}
		if want := map[string]any{"type": "string", "minLength": float64(2), "pattern": httpwire.PatternHeader}; !reflect.DeepEqual(p["schema"], want) {
			t.Errorf("%s Account-Expect schema = %v, want %v", ep.Name, p["schema"], want)
		}
		desc, _ := p["description"].(string)
		if !strings.Contains(desc, "account_mismatch") {
			t.Errorf("%s Account-Expect description = %q, want it to say when httpwire refuses", ep.Name, desc)
		}
		// accountExpected refuses any field from a principal neither a
		// session nor none, and a SetsCredential row answers only those two.
		want := "A request authenticated by anything but a session must omit it."
		if ep.SetsCredential {
			want = "Only a session or a request with no credential may call this row."
		}
		if !strings.Contains(desc, want) {
			t.Errorf("%s Account-Expect description = %q, want it to say %q", ep.Name, desc, want)
		}
	}
}
