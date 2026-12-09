package wiregen_test

import (
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/cplieger/go/httpserver/v2"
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
	byStatus := map[int][]string{}
	for _, code := range row.Errors {
		spec, _ := d.Catalog.Lookup(code)
		byStatus[spec.Status] = append(byStatus[spec.Status], string(code))
	}
	for _, c := range []string{"arr_failure", "arr_timeout", "job_lost", "arr_down"} {
		if !slices.Contains(byStatus[http.StatusBadGateway], c) {
			t.Fatalf("jobs.start's 502 codes are %v, want %s among them", byStatus[http.StatusBadGateway], c)
		}
	}
	schemas := obj(obj(doc["components"])["schemas"])
	envelope := plainEnvelope(t, doc)
	responses := obj(operationOf(doc, row)["responses"])
	for status, codes := range byStatus {
		schema := obj(obj(obj(obj(responses[strconv.Itoa(status)])["content"])["application/json"])["schema"])
		detailed := slices.ContainsFunc(codes, func(c string) bool {
			_, ok := d.Catalog.Detail(httpserver.ErrorCode(c))
			return ok
		})
		if !detailed {
			if schema["oneOf"] != nil || schema["type"] != "object" {
				t.Errorf("%d: schema %v, want the envelope inline, which TestEnvelopePerStatus holds", status, schema)
			}
			continue
		}
		mapping := map[string]any{}
		var refs []any
		for _, c := range codes {
			mapping[c] = "#/components/schemas/Envelope." + c
			refs = append(refs, map[string]any{"$ref": "#/components/schemas/Envelope." + c})
		}
		if got := obj(schema["discriminator"]); got["propertyName"] != "code" || !maps.EqualFunc(obj(got["mapping"]), mapping, func(a, b any) bool { return a == b }) {
			t.Errorf("%d: discriminator %v, want code mapped to %v", status, got, mapping)
		}
		if got, _ := schema["oneOf"].([]any); len(got) != len(refs) {
			t.Errorf("%d: oneOf %v, want %v", status, got, refs)
		}
		for _, c := range codes {
			variant := obj(schemas["Envelope."+c])
			props := obj(variant["properties"])
			if got := obj(props["code"]); got["const"] != c || !slices.Contains(variant["required"].([]any), any("code")) {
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
			switch typ, has := d.Catalog.Detail(httpserver.ErrorCode(c)); {
			case has && obj(props["detail"])["$ref"] != "#/components/schemas/"+typ.Name():
				t.Errorf("Envelope.%s.detail = %v, want %s", c, props["detail"], typ.Name())
			case !has && mustJSON(t, props["detail"]) != `{"enum":[]}`:
				t.Errorf("Envelope.%s.detail = %v, want an empty enum: the code declares no detail type", c, props["detail"])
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
	added := []httpserver.ErrorCode{"arr_timeout", "job_lost", "arr_down"}
	for _, code := range added {
		if err := tbl.Catalog.Add(code, httpserver.CodeSpec{Status: http.StatusBadGateway, Remediation: "Retry later."}); err != nil {
			t.Fatal(err)
		}
	}
	if err := httpwire.SetDetail[table.ArrFailure](tbl.Catalog, "arr_timeout"); err != nil {
		t.Fatal(err)
	}
	if err := httpwire.SetDetail[table.Job](tbl.Catalog, "job_lost"); err != nil {
		t.Fatal(err)
	}
	for i := range tbl.Endpoints {
		ep := &tbl.Endpoints[i]
		if ep.Name != row {
			continue
		}
		for _, code := range append([]httpserver.ErrorCode{"arr_failure"}, added...) {
			if !slices.Contains(ep.Codes, code) {
				ep.Codes = append(ep.Codes, code)
			}
		}
	}
}

// detailedStatus reports whether a code of ep's union at status declares a
// detail type in d's catalog.
func detailedStatus(d *httpwire.Table, ep *httpwire.Endpoint, status int) bool {
	return slices.ContainsFunc(ep.Errors, func(c httpserver.ErrorCode) bool {
		spec, _ := d.Catalog.Lookup(c)
		_, ok := d.Catalog.Detail(c)
		return ok && spec.Status == status
	})
}
