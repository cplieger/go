package wiregen_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/generics"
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
	d, err := httpwire.Derive(tbl, table.GuardCodes)
	if err != nil {
		t.Fatalf("Derive: %v", err)
	}
	return d
}

// fixtureInfo is the fixture document's info.
func fixtureInfo() wiregen.OpenAPIInfo {
	return wiregen.OpenAPIInfo{Title: "Fixture", Version: "1.0.0"}
}

// tableRegistry writes its document under a temporary directory, so a
// Generate a test expected to fail never leaves one in the module.
func tableRegistry(t testing.TB, d *httpwire.Table) *testRegistry {
	r := newTestRegistry(wiregen.WithOpenAPIFiles(filepath.Join(t.TempDir(), "openapi.json")))
	r.Table = d
	r.OpenAPI = fixtureInfo()
	return r
}

// tableRows is every row of d, mount rows last, as Derive left them.
func tableRows(d *httpwire.Table) []httpwire.Endpoint {
	rows := slices.Clone(d.Endpoints)
	for _, m := range d.Mounts {
		rows = append(rows, m.Rows...)
	}
	return rows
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

// codeStrings is codes as the strings a client's union holds.
func codeStrings(codes []httpserver.ErrorCode) []string {
	out := make([]string, len(codes))
	for i, c := range codes {
		out[i] = string(c)
	}
	return out
}

// camel is a row name's TS name: the camel join of its dot-separated parts.
func camel(name string) string {
	parts := strings.Split(name, ".")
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
	d := derivedTable(t)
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
			var codes []string
			if err := json.Unmarshal([]byte("["+m[1]+"]"), &codes); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(codes, codeStrings(ep.Errors)) {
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
				s, ok := d.Catalog.Lookup(httpserver.ErrorCode(code))
				want := map[string]any{"status": float64(s.Status), "no_effect": s.NoEffect, "remediation": s.Remediation}
				if d.Catalog.PreLookup(httpserver.ErrorCode(code)) {
					want["pre_lookup"] = true
				}
				if !ok || !reflect.DeepEqual(entry, want) {
					t.Errorf("%s %s x-error-codes[%s] = %v, want %v", ep.Name, key, code, entry, want)
				}
			}
		}
	}
	start := operationOf(doc, &d.Endpoints[slices.IndexFunc(d.Endpoints, func(e httpwire.Endpoint) bool { return e.Name == "jobs.start" })])
	entry := obj(obj(obj(start["responses"])["409"])["x-error-codes"])["job_busy"]
	if want := map[string]any{"status": float64(409), "no_effect": true, "remediation": table.JobBusyRemediation}; !reflect.DeepEqual(entry, want) {
		t.Errorf("jobs.start 409 job_busy = %v, want %v", entry, want)
	}
	// The guard's code is the fixture's PreLookup one (table.Catalog).
	entry = obj(obj(obj(start["responses"])["401"])["x-error-codes"])["auth_required"]
	if want := map[string]any{"status": float64(401), "no_effect": true, "pre_lookup": true, "remediation": "Sign in, then retry."}; !reflect.DeepEqual(entry, want) {
		t.Errorf("jobs.start 401 auth_required = %v, want %v", entry, want)
	}
}

func TestTableMountRows(t *testing.T) {
	d := derivedTable(t)
	r := tableRegistry(t, d)
	doc := decodeDoc(t, mustGen(t, r.openapiFile))
	row := &d.Mounts[0].Rows[0]
	op := operationOf(doc, row)
	if op == nil || op["operationId"] != "files.get" {
		t.Fatalf("files.get operation = %v", op)
	}
	if got := paramsIn(op, "path"); !slices.Equal(got, []wantParam{{"name", true}}) {
		t.Errorf("path parameters = %v, want name, required", got)
	}
	if _, ok := obj(obj(obj(op["responses"])["200"])["content"])["application/octet-stream"]; !ok {
		t.Errorf("200 = %v, want application/octet-stream", obj(op["responses"])["200"])
	}
	client := mustGen(t, r.clientFile)
	if !strings.Contains(client, "export function filesGet(") || !strings.Contains(client, `name: "files.get"`) {
		t.Errorf("the client has no filesGet function or descriptor:\n%s", client)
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
	t.Run("the events file", func(t *testing.T) {
		events := mustGen(t, tableRegistry(t, derivedTable(t)).eventsFile)
		if !strings.Contains(events, `"note_changed"`) {
			t.Errorf("events.gen.ts names no note_changed:\n%s", events)
		}
	})
}

func TestTableEnvelopeSchema(t *testing.T) {
	d := derivedTable(t)
	doc := tableDoc(t, d)
	for _, ep := range tableRows(d) {
		for key, resp := range obj(operationOf(doc, &ep)["responses"]) {
			if status, _ := strconv.Atoi(key); status < 400 {
				continue
			}
			if got := refName(obj(obj(obj(obj(resp)["content"])["application/json"])["schema"])); got != "Envelope" {
				t.Errorf("%s %s body = %q, want Envelope", ep.Name, key, got)
			}
		}
	}
	schemas := obj(obj(doc["components"])["schemas"])
	env := obj(schemas["Envelope"])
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
	// fields[].range is httpwire.FieldRange (ruling 2): of always, one of
	// the RangeUnit values, min and max optional within Bounds.
	fe := obj(schemas["FieldError"])
	if r := obj(obj(fe["properties"])["range"]); refName(r) != "FieldRange" && refName(firstAlt(r)) != "FieldRange" {
		t.Errorf("FieldError range = %v, want a FieldRange reference", r)
	}
	if got := required(fe); slices.Contains(got, "range") {
		t.Errorf("FieldError required = %v, want range optional", got)
	}
	fr := obj(schemas["FieldRange"])
	if got, want := required(fr), []string{"of"}; !slices.Equal(got, want) {
		t.Errorf("FieldRange required = %v, want %v", got, want)
	}
	if got := refName(obj(obj(fr["properties"])["of"])); got != "RangeUnit" {
		t.Errorf("FieldRange of = %q, want RangeUnit", got)
	}
	var units []string
	for _, u := range obj(schemas["RangeUnit"])["enum"].([]any) {
		units = append(units, u.(string))
	}
	slices.Sort(units)
	if want := []string{string(httpwire.RangeBytes), string(httpwire.RangeCharacters), string(httpwire.RangeItems), string(httpwire.RangeValue)}; !slices.Equal(units, want) {
		t.Errorf("RangeUnit enum = %v, want %v", units, want)
	}
	bounds, _ := httpwire.Bounds(reflect.TypeFor[httpwire.FieldRange]())
	for _, m := range []string{"min", "max"} {
		p := obj(obj(fr["properties"])[m])
		if p["type"] != "integer" || p["minimum"] != float64(bounds[m].Min) || p["maximum"] != float64(bounds[m].Max) {
			t.Errorf("FieldRange %s = %v, want an integer within %v", m, p, bounds[m])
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
	d := derivedTable(t)
	doc := tableDoc(t, d)
	op := operationOf(doc, &d.Endpoints[0])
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
	for _, n := range []string{"offset", "total"} {
		if s := obj(obj(list["properties"])[n]); s["type"] != "integer" {
			t.Errorf("%s = %v, want an integer", n, s)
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
		{name: "a code the catalog lacks", want: `row notes.read: code "note_missing" is not in the table's Catalog`, edit: func(r *wiregen.Registry) {
			tbl := *r.Table
			tbl.Catalog = httpwire.NewCatalog()
			for _, code := range []httpserver.ErrorCode{"job_busy", "auth_required", "auth_forbidden"} {
				s, _ := table.Catalog().Lookup(code)
				if err := tbl.Catalog.Add(code, s); err != nil {
					t.Fatal(err)
				}
			}
			r.Table = &tbl
		}},
		{name: "an event of two data types", want: `event "note_changed" is events.stream's NoteChanged and jobs.stream's Job`, edit: func(r *wiregen.Registry) {
			r.Table = derivedTable(t, func(tbl *httpwire.Table) {
				tbl.Endpoints = append(tbl.Endpoints, httpwire.Endpoint{
					Name: "jobs.stream", Method: http.MethodGet, Path: "/jobs/events", Summary: "Job events", Description: "Streams job events.",
					Kind: httpwire.Stream, Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{table.SchemeSession}},
					Events: []httpwire.Event{{Name: "note_changed", Data: reflect.TypeFor[table.Job]()}},
				})
			})
		}},
		{name: "a scheme name outside the component grammar", want: `the Table's scheme "bad/name": the name holds a character outside ASCII letters, digits, '.', '-' and '_'`, edit: func(r *wiregen.Registry) {
			r.Table.Schemes[0].Name = "bad/name"
		}},
		{name: "a scheme of no kind httpwire defines", want: `the Table's scheme "key" has Kind 99, which httpwire does not define`, edit: func(r *wiregen.Registry) {
			r.Table.Schemes[1].Kind = 99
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

type traceHeaders struct {
	Trace bool `header:"Fixture-Trace"`
}

// httpwire.New refuses a document that leaves out a row's Headers
// parameters, so Generate must refuse what it cannot write rather than
// write a document New rejects.
func TestUnsupportedRowsRefused(t *testing.T) {
	for _, c := range []struct {
		edit func(*httpwire.Table)
		name string
		want string
	}{
		{name: "Headers", want: "row notes.read declares Headers", edit: func(tbl *httpwire.Table) {
			tbl.Endpoints[slices.IndexFunc(tbl.Endpoints, func(ep httpwire.Endpoint) bool { return ep.Name == "notes.read" })].Headers = reflect.TypeFor[traceHeaders]()
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := tableRegistry(t, derivedTable(t, c.edit))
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
		if err := r.Generate(t.Context(), wiregen.WithTSDir(dir), wiregen.WithOpenAPIFiles(doc)); err != nil {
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
		{name: "an app Envelope", typ: wiregen.TypeRef[namesakes.Envelope](), want: `name "Envelope" is registered from two packages`},
		{name: "an app FieldError", typ: wiregen.TypeRef[namesakes.FieldError](), want: `name "FieldError" is registered from two packages`},
		{name: "an app Upstream", typ: wiregen.TypeRef[namesakes.Upstream](), want: `name "Upstream" is registered from two packages`},
		{name: "an app List of the same element", typ: wiregen.TypeRef[generics.List[table.Note]](), want: "both take the name List_Note"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := tableRegistry(t, derivedTable(t))
			r.Types = []wiregen.Type{c.typ}
			_, err := r.openapiFile(t.Context())
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Generate = %v, want an error naming %q", err, c.want)
			}
		})
	}
}

func TestTableDeadsetEdges(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("testdata", "table"))
	if err != nil {
		t.Fatal(err)
	}
	mirror := t.TempDir()
	if err := os.Mkdir(filepath.Join(mirror, "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(mirror, "web", "package.json"), `{"name": "app"}`)
	r := &wiregen.Registry{Table: derivedTable(t), OpenAPI: fixtureInfo()}
	err = r.Generate(t.Context(), wiregen.WithTSDir(filepath.Join(mirror, "web", "src", "wire")),
		wiregen.WithOpenAPIFiles(filepath.Join(mirror, "openapi.json")),
		wiregen.WithDeadsetEdges(root), wiregen.WithDeadsetEdgesFile(filepath.Join(mirror, "deadset-edges.json")))
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(mirror, "deadset-edges.json"))
	if err != nil {
		t.Fatal(err)
	}
	_, edges := readEdges(t, string(b))
	const pkg = "github.com/cplieger/go/wiregen/v3/testdata/table"
	for _, name := range []string{"Note", "NoteBody", "Job", "JobStart", "User", "Registration", "NoteChanged", "NoteParams", "FileParams"} {
		id := "wiregen/" + name
		want := edgeSides{Provides: fmt.Sprintf("go://%s#%s", pkg, name), UsedBy: "ts://app/src/wire/types.gen.ts#" + name}
		if got := edges[id]; got.Provides != want.Provides || got.UsedBy != want.UsedBy {
			t.Errorf("%s = %+v, want %+v", id, got, want)
		}
	}
}

// TestGolden_Table pins every file one Generate writes for the fixture table
// in one directory, so the golden client imports the decoders, validators
// and types generated beside it and the set type-checks as a module.
func TestGolden_Table(t *testing.T) {
	pinGoldenTarget(t)
	r := tableRegistry(t, derivedTable(t))
	out := t.TempDir()
	// The document is the one this Generate wrote, so a written file that
	// differs from a fresh render shows here.
	r.opts = append(r.opts, wiregen.WithOpenAPIFiles(filepath.Join(out, "openapi.json")))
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

// A DocumentOnly row keeps its operation in the document New checks and
// leaves every TS file: its descriptor, function, ENDPOINTS entry, the
// ERROR_CODES entries no client row answers, the types only it reaches and
// a stream's events no client stream carries. Its TS name claims nothing.
func TestDocumentOnlyRows(t *testing.T) {
	d := derivedTable(t, withHiddenRows)
	only := []string{"client.request", "events.mirror", "files.get", "foo.bar.baz", "jobs.start"}
	// The baseline hides only the rows whose TS names a visible row or the
	// client module already binds.
	full := tableRegistry(t, d)
	full.DocumentOnly = []string{"client.request", "foo.bar.baz"}
	r := tableRegistry(t, d)
	r.DocumentOnly = only
	fullDoc, doc := mustGen(t, full.openapiFile), mustGen(t, r.openapiFile)
	if doc != fullDoc {
		t.Errorf("the document changed with DocumentOnly %v", only)
	}
	for _, name := range []string{"files.get", "events.mirror", "foo.bar.baz", "client.request"} {
		if !strings.Contains(doc, `"operationId": "`+name+`"`) {
			t.Errorf("the document lacks %s", name)
		}
	}
	if !strings.Contains(doc, `"mirror_tick"`) {
		t.Error("the document lacks events.mirror's own event mirror_tick")
	}
	client := mustGen(t, r.clientFile)
	for _, s := range []string{`"files.get"`, "filesGet", "FilesGet", `"jobs.start"`, "jobsStart", "JobsStart", `"foo.bar.baz"`, `"client.request"`, `"events.mirror"`} {
		if strings.Contains(client, s) {
			t.Errorf("the client carries %s", s)
		}
	}
	if !strings.Contains(client, "export function fooBarBaz(") {
		t.Error("the client lacks the visible foo.barBaz's function")
	}
	for _, f := range []struct {
		name string
		gen  func(context.Context) (string, error)
	}{{"types", r.typesFile}, {"decoders", r.decodersFile}, {"events", r.eventsFile}} {
		out := mustGen(t, f.gen)
		if strings.Contains(out, "FileParams") {
			t.Errorf("the %s module carries FileParams, which only the hidden files.get reaches", f.name)
		}
		if strings.Contains(out, "mirror_tick") {
			t.Errorf("the %s module carries mirror_tick, which only the hidden events.mirror streams", f.name)
		}
	}
	for _, s := range []string{"export interface Job ", "export interface JobStart "} {
		if !strings.Contains(mustGen(t, r.typesFile), s) {
			t.Errorf("the types module lacks %q, which visible jobs.import shares with hidden jobs.start", s)
		}
	}
	if !strings.Contains(mustGen(t, r.eventsFile), `"note_changed"`) {
		t.Error("the events module lacks note_changed, which the visible events.stream shares with the hidden events.mirror")
	}
	var want []string
	for _, ep := range tableRows(d) {
		if !slices.Contains(only, ep.Name) {
			want = append(want, codeStrings(ep.Errors)...)
		}
	}
	slices.Sort(want)
	want = slices.Compact(want)
	block := client[strings.Index(client, "export const ERROR_CODES = {"):]
	block = block[:strings.Index(block, "} as const;")]
	var got []string
	for _, m := range regexp.MustCompile(`(?m)^  "([a-z0-9_]+)": \{`).FindAllStringSubmatch(block, -1) {
		got = append(got, m[1])
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("ERROR_CODES keys = %v, want the client rows' codes %v", got, want)
	}
	t.Run("a hidden feed row writes no FEED_VERSION", func(t *testing.T) {
		r := tableRegistry(t, derivedTable(t, withHiddenRows))
		r.DocumentOnly = []string{"client.request", "events.stream", "foo.bar.baz"}
		if client := mustGen(t, r.clientFile); strings.Contains(client, "FEED_VERSION") {
			t.Error("the client exports FEED_VERSION with the feed row hidden")
		}
	})
	t.Run("New starts from the document", func(t *testing.T) {
		r := tableRegistry(t, derivedTable(t, table.Unkeyed))
		r.DocumentOnly = []string{"files.get", "users.register"}
		opts := append(productOptions(t), httpwire.WithSchema([]byte(mustGen(t, r.openapiFile))))
		if _, err := httpwire.New(servedTable(), productBindings(), opts...); err != nil {
			t.Fatalf("New refused the document: %v", err)
		}
	})
	t.Run("a type only a hidden row reaches claims no TS name", func(t *testing.T) {
		r := tableRegistry(t, derivedTable(t))
		r.DocumentOnly = []string{"files.get"}
		r.TSNameOverride = map[string]string{"FileParams": "ClientOpts"}
		client := mustGen(t, r.clientFile)
		if n := strings.Count(client, "export interface ClientOpts "); n != 1 {
			t.Errorf("the client declares ClientOpts %d times, want the client module's own once", n)
		}
		if !strings.Contains(mustGen(t, r.openapiFile), `"operationId": "files.get"`) {
			t.Error("the document lacks the hidden files.get")
		}
	})
	t.Run("a hidden row's arguments are not flattened", func(t *testing.T) {
		// The document keeps a query parameter named body apart from the
		// request body; only a client function would merge them.
		r := tableRegistry(t, derivedTable(t, withBodyQuery))
		r.DocumentOnly = []string{"notes.annotate"}
		doc := decodeDoc(t, mustGen(t, r.openapiFile))
		op := doc["paths"].(map[string]any)["/api/notes/annotate"].(map[string]any)["post"].(map[string]any)
		var query []string
		for _, p := range op["parameters"].([]any) {
			if p := p.(map[string]any); p["in"] == "query" {
				query = append(query, p["name"].(string))
			}
		}
		if !slices.Equal(query, []string{"body"}) || op["requestBody"] == nil {
			t.Errorf("notes.annotate has query %v and requestBody %v, want query [body] beside a request body", query, op["requestBody"])
		}
		if client := mustGen(t, r.clientFile); strings.Contains(client, "notesAnnotate") {
			t.Error("the client carries the hidden notes.annotate")
		}
		visible := tableRegistry(t, derivedTable(t, withBodyQuery))
		requireGenerateError(t, visible, "endpoint notes.annotate has argument body from both Query and Request")
	})
	t.Run("a hidden row's query names need not be TS identifiers", func(t *testing.T) {
		r := tableRegistry(t, derivedTable(t, withSpelledQuery))
		r.DocumentOnly = []string{"notes.sorted"}
		doc := decodeDoc(t, mustGen(t, r.openapiFile))
		op := doc["paths"].(map[string]any)["/api/sorted"].(map[string]any)["get"].(map[string]any)
		var query []string
		for _, p := range op["parameters"].([]any) {
			if p := p.(map[string]any); p["in"] == "query" {
				query = append(query, p["name"].(string))
			}
		}
		if want := []string{"sort-by", "include-old"}; !slices.Equal(query, want) {
			t.Errorf("notes.sorted has query %v, want %v", query, want)
		}
		client := mustGen(t, r.clientFile)
		if strings.Contains(client, "notesSorted") {
			t.Error("the client carries the hidden notes.sorted")
		}
		if !strings.Contains(client, "export function notesList(") {
			t.Error("the client lacks the visible notes.list beside the hidden row")
		}
		visible := tableRegistry(t, derivedTable(t, withSpelledQuery))
		requireGenerateError(t, visible, `endpoint notes.sorted Query field SpelledQuery.SortBy has wire name "sort-by", which is not a valid TS identifier`)
	})
	for _, c := range []struct {
		name string
		only []string
		want string
	}{
		{"a name that is no row", []string{"notes.list", "nope", "files.gte"}, `DocumentOnly names no row "files.gte", "nope"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := tableRegistry(t, derivedTable(t))
			r.DocumentOnly = c.only
			_, err := r.openapiFile(t.Context())
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Generate = %v, want an error containing %q", err, c.want)
			}
		})
	}
}

// withBodyQuery adds a write whose query field and request body would both
// be the client argument body.
func withBodyQuery(tbl *httpwire.Table) {
	tbl.Endpoints = append(tbl.Endpoints, httpwire.Endpoint{
		Name: "notes.annotate", Method: http.MethodPost, Path: "/notes/annotate", Summary: "Annotate", Description: "Annotates a note.",
		Query: reflect.TypeFor[table.BodyQuery](), Request: reflect.TypeFor[table.NoteBody](), Response: reflect.TypeFor[table.Note](),
		Access: tbl.Endpoints[0].Access,
	})
}

// withSpelledQuery adds a read whose query names a document carries but no
// TS identifier spells.
func withSpelledQuery(tbl *httpwire.Table) {
	tbl.Endpoints = append(tbl.Endpoints, httpwire.Endpoint{
		Name: "notes.sorted", Method: http.MethodGet, Path: "/sorted", Summary: "Sorted", Description: "Lists the notes sorted.",
		Query: reflect.TypeFor[table.SpelledQuery](), Response: reflect.TypeFor[[]table.Note](),
		Access: tbl.Endpoints[0].Access,
	})
}

// withHiddenRows adds rows a client cannot carry beside the fixture's own: a
// TS name a visible row takes, one the client module binds itself, and a
// second stream sharing an event with events.stream beside one of its own.
func withHiddenRows(tbl *httpwire.Table) {
	access := tbl.Endpoints[0].Access
	note := reflect.TypeFor[table.Note]()
	changed := reflect.TypeFor[table.NoteChanged]()
	tbl.Endpoints = append(tbl.Endpoints,
		httpwire.Endpoint{Name: "foo.bar.baz", Method: http.MethodGet, Path: "/foo/a", Summary: "A", Description: "A.", Response: note, Access: access},
		httpwire.Endpoint{Name: "foo.barBaz", Method: http.MethodGet, Path: "/foo/b", Summary: "B", Description: "B.", Response: note, Access: access},
		httpwire.Endpoint{Name: "client.request", Method: http.MethodGet, Path: "/client", Summary: "C", Description: "C.", Response: note, Access: access},
		httpwire.Endpoint{
			Name: "events.mirror", Method: http.MethodGet, Path: "/events/mirror", Summary: "Mirror", Description: "Mirrors the events.",
			Kind: httpwire.Stream, Access: access,
			Events: []httpwire.Event{{Name: "note_changed", Data: changed}, {Name: "mirror_tick", Data: changed}},
		},
	)
}
