package wiregen_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
)

// The expected schemas follow httpwire's Catalog.Detail and its schema
// reader's discriminator rule (each case requires the tag and fixes it to
// its one value), never wiregen's output.

// TestErrorDetailDocument: a status whose codes include one with a
// Catalog.Detail type answers a oneOf of one envelope variant per code,
// discriminated by code; the detailed code's variant carries detail as its
// type, every other variant's detail admits no value, and a status without
// a detailed code keeps the envelope inline.
func TestErrorDetailDocument(t *testing.T) {
	d := derivedTable(t, func(tbl *httpwire.Table) { detailCodes(t, tbl, "jobs.start") })
	doc := tableDoc(t, d)
	var row *httpwire.Endpoint
	for i := range d.Endpoints {
		if d.Endpoints[i].Name == "jobs.start" {
			row = &d.Endpoints[i]
		}
	}
	if row == nil {
		t.Fatal("the fixture has no jobs.start row")
	}
	byStatus := map[int][]errcode.Code{}
	for _, code := range row.Errors {
		spec, _ := d.Catalog.Lookup(code)
		byStatus[spec.Status] = append(byStatus[spec.Status], code)
	}
	for _, c := range []errcode.Code{"arr_failure", "arr_timeout", "job_lost", "arr_down"} {
		if !slices.Contains(byStatus[http.StatusBadGateway], c) {
			t.Fatalf("jobs.start's 502 codes are %v, want %s among them", byStatus[http.StatusBadGateway], c)
		}
	}
	schemas := obj(obj(doc["components"])["schemas"])
	envelope := plainEnvelope(t, doc)
	responses := obj(operationOf(doc, row)["responses"])
	for status, codes := range byStatus {
		schema := obj(obj(obj(obj(responses[strconv.Itoa(status)])["content"])["application/json"])["schema"])
		detailed := slices.ContainsFunc(codes, func(c errcode.Code) bool {
			_, ok := d.Catalog.Detail(c)
			return ok
		})
		if !detailed {
			if schema["oneOf"] != nil || schema["$ref"] != "#/components/schemas/Envelope" {
				t.Errorf("%d: schema %v, want the envelope with the status's codes", status, schema)
			}
			continue
		}
		mapping := map[string]any{}
		var refs []any
		for _, c := range codes {
			mapping[string(c)] = "#/components/schemas/Envelope." + string(c)
			refs = append(refs, map[string]any{"$ref": "#/components/schemas/Envelope." + string(c)})
		}
		if got := obj(schema["discriminator"]); got["propertyName"] != "code" || !maps.EqualFunc(obj(got["mapping"]), mapping, func(a, b any) bool { return a == b }) {
			t.Errorf("%d: discriminator %v, want code mapped to %v", status, got, mapping)
		}
		if got, _ := schema["oneOf"].([]any); len(got) != len(refs) {
			t.Errorf("%d: oneOf %v, want %v", status, got, refs)
		}
		for _, c := range codes {
			variant := obj(schemas["Envelope."+string(c)])
			props := obj(variant["properties"])
			if got := obj(props["code"]); got["const"] != string(c) || !slices.Contains(variant["required"].([]any), any("code")) {
				t.Errorf("Envelope.%s: code %v, required %v; want the code required and fixed to %q", c, got, variant["required"], c)
			}
			if variant["additionalProperties"] != envelope["additionalProperties"] {
				t.Errorf("Envelope.%s: additionalProperties %v, want the envelope's %v", c, variant["additionalProperties"], envelope["additionalProperties"])
			}
			for name, s := range obj(envelope["properties"]) {
				if name == "code" || name == "detail" {
					continue
				}
				if !reflect.DeepEqual(props[name], s) {
					t.Errorf("Envelope.%s.%s = %v, want the envelope's %v", c, name, props[name], s)
				}
			}
			switch typ, has := d.Catalog.Detail(c); {
			case has && obj(props["detail"])["$ref"] != "#/components/schemas/"+typ.Name():
				t.Errorf("Envelope.%s.detail = %v, want %s", c, props["detail"], typ.Name())
			case !has && mustJSON(t, props["detail"]) != `{"not":{}}`:
				t.Errorf("Envelope.%s.detail = %v, want the schema no value fits: the code declares no detail type", c, props["detail"])
			}
		}
	}
	if got := obj(obj(schemas["ArrFailure"])["properties"]); got["app"] == nil || got["transient"] == nil {
		t.Errorf("components.schemas.ArrFailure = %v, want table.ArrFailure's members", schemas["ArrFailure"])
	}
}

// detailCodes adds to tbl's catalog, at arr_failure's status, arr_timeout
// sharing its detail type, job_lost declaring table.Job and the plain
// arr_down, and puts arr_failure and those three on row.
func detailCodes(t testing.TB, tbl *httpwire.Table, row string) {
	t.Helper()
	added := []errcode.Code{"arr_timeout", "job_lost", "arr_down"}
	tbl.Catalog = table.Catalog(map[errcode.Code]httpwire.Spec{
		"arr_timeout": {Status: http.StatusBadGateway, Remediation: "Retry later.", Detail: reflect.TypeFor[table.ArrFailure]()},
		"job_lost":    {Status: http.StatusBadGateway, Remediation: "Retry later.", Detail: reflect.TypeFor[table.Job]()},
		"arr_down":    {Status: http.StatusBadGateway, Remediation: "Retry later."},
	})
	for i := range tbl.Endpoints {
		ep := &tbl.Endpoints[i]
		if ep.Name != row {
			continue
		}
		for _, code := range append([]errcode.Code{"arr_failure"}, added...) {
			if !slices.Contains(ep.Codes, code) {
				ep.Codes = append(ep.Codes, code)
			}
		}
	}
}

// detailedStatus reports whether a code of ep's union at status declares a
// detail type in d's catalog.
func detailedStatus(d *httpwire.Table, ep *httpwire.Endpoint, status int) bool {
	return slices.ContainsFunc(ep.Errors, func(c errcode.Code) bool {
		spec, _ := d.Catalog.Lookup(c)
		_, ok := d.Catalog.Detail(c)
		return ok && spec.Status == status
	})
}

// TestActionUnresolvedDetail: a row listing httpwire's action_unresolved
// answers it at 409 with the catalog's detail type, which the client
// decodes by that type's decoder; its since is an instant, stated and
// checked as one.
func TestActionUnresolvedDetail(t *testing.T) {
	d := derivedTable(t, func(tbl *httpwire.Table) {
		for i := range tbl.Endpoints {
			if ep := &tbl.Endpoints[i]; ep.Name == "jobs.start" {
				ep.Codes = append(ep.Codes, httpwire.CodeActionUnresolved)
			}
		}
	})
	typ, ok := d.Catalog.Detail(httpwire.CodeActionUnresolved)
	if !ok {
		t.Fatalf("the catalog declares no detail for %s", httpwire.CodeActionUnresolved)
	}
	doc := tableDoc(t, d)
	variant := obj(obj(obj(doc["components"])["schemas"])["Envelope."+string(httpwire.CodeActionUnresolved)])
	if got := obj(obj(variant["properties"])["detail"])["$ref"]; got != "#/components/schemas/"+typ.Name() {
		t.Errorf("Envelope.%s.detail = %v, want a $ref to %s", httpwire.CodeActionUnresolved, got, typ.Name())
	}
	conflict := obj(obj(obj(obj(obj(obj(obj(doc["paths"])["/api/jobs"])["post"])["responses"])["409"])["content"])["application/json"])["schema"]
	if got := obj(obj(conflict)["discriminator"])["mapping"]; obj(got)[string(httpwire.CodeActionUnresolved)] == nil {
		t.Errorf("jobs.start's 409 maps %v, want %s among them", got, httpwire.CodeActionUnresolved)
	}
	since := obj(obj(obj(obj(doc["components"])["schemas"])[typ.Name()])["properties"])["since"]
	if want := map[string]any{"type": "string", "format": "date-time", "maxLength": float64(httpwire.MaxInstantBytes), "pattern": httpwire.PatternInstant}; !reflect.DeepEqual(since, want) {
		t.Errorf("%s.since's schema is %v, want %v", typ.Name(), since, want)
	}
	const nine, ten = "2026-12-23T11:34:56.123456789Z", "2026-12-23T11:34:56.1234567890Z"
	got := decodeResults(t, tableRegistry(t, d), "decode"+typ.Name(), []string{
		`{"action_id":"a","since":"` + nine + `"}`, `{"action_id":"a","since":"` + ten + `"}`,
	})
	var kept struct {
		ActionID string `json:"action_id"`
		Since    string `json:"since"`
	}
	if err := json.Unmarshal([]byte(got[0]), &kept); err != nil || kept.ActionID != "a" || kept.Since != nine {
		t.Errorf("decode%s answered %s, want action_id a and since %s whole", typ.Name(), got[0], nine)
	}
	if want := "$.action_unresolved.since: expected an RFC 3339 date-time as a Go server writes it"; got[1] != want {
		t.Errorf("decode%s refused ten digits with %q, want %q", typ.Name(), got[1], want)
	}
	entry := `  "` + string(httpwire.CodeActionUnresolved) + `": {`
	for line := range strings.Lines(mustGen(t, tableRegistry(t, d).clientFile)) {
		if strings.HasPrefix(line, entry) {
			if want := "detail: decode" + typ.Name() + " },\n"; !strings.HasSuffix(line, want) {
				t.Errorf("ERROR_CODES entry %q, want it to end %q", line, want)
			}
			return
		}
	}
	t.Errorf("ERROR_CODES has no %s entry", httpwire.CodeActionUnresolved)
}
