package wiregen_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// The generics goldens hold what these tests pin from httpwire's source, the
// Go spec and ECMA-262, so a golden regenerated over a wrong render fails
// here and not only against itself.

// pageBody is a Page with total and its one peer's id set.
func pageBody(total, id string) string {
	return `{"items":[{"name":"a","id":` + id + `}],"total":` + total + `}`
}

// Page's total and Peer's id are ints with no bound, so the types-only
// document's decoder and schema both admit the target's int range
// (±(2^53-1) on a 64-bit target) and refuse one past it, through the
// embedded List[Peer] too.
func TestGenericEmbedBounds(t *testing.T) {
	lo, hi := nativeIntBounds()
	cases := []struct{ name, body, want string }{
		{"in range", pageBody(itoa(hi), itoa(lo)), "ok"},
		{"total past the top", pageBody(itoa(hi+1), "1"), "$.page.total"},
		{"total below the bottom", pageBody(itoa(lo-1), "1"), "$.page.total"},
		{"id past the top", pageBody("1", itoa(hi+1)), "$.peer.id"},
		{"id below the bottom", pageBody("1", itoa(lo-1)), "$.peer.id"},
	}
	t.Run("decoder", func(t *testing.T) {
		bodies := make([]string, 0, len(cases))
		for _, c := range cases {
			bodies = append(bodies, c.body)
		}
		got := decodeVerdicts(t, embedReg(), "decodePage", bodies)
		for i, c := range cases {
			if ok := c.want == "ok"; ok && got[i] != "ok" || !ok && !strings.Contains(got[i], c.want) {
				t.Errorf("%s: verdict %q, want %q", c.name, got[i], c.want)
			}
		}
	})
	t.Run("schema", func(t *testing.T) {
		s := componentChecker(t, mustGen(t, embedReg().openapiFile), "Page")
		for _, c := range cases {
			refused := s.CheckBody(checkedComponent, http.StatusOK, []byte(c.body))
			if ok := c.want == "ok"; ok != (len(refused) == 0) {
				t.Errorf("%s: CheckBody = %v, want ok %v", c.name, refused, ok)
			}
		}
	})
}

// checkedComponent is the operationId componentChecker gives its probe.
const checkedComponent = "component.check"

// componentChecker parses doc, a types-only document, with one GET added
// whose 200 answers the named component, so httpwire's validator judges
// payloads against the components the document itself holds.
func componentChecker(t *testing.T, doc, component string) *httpwire.Schema {
	t.Helper()
	d := decodeDoc(t, doc)
	d["paths"] = map[string]any{"/component": map[string]any{"get": map[string]any{
		"operationId": checkedComponent,
		"responses": map[string]any{"200": map[string]any{
			"description": "OK",
			"content":     map[string]any{"application/json": map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/" + component}}},
		}},
	}}}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	s, err := httpwire.ParseSchema(b)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// schemeObject is s as OAS 3.1.0 section 4.8.27 writes it, by httpwire's
// SchemeKind docs; false on SchemeNone, which has no type.
func schemeObject(s httpwire.Scheme) (map[string]any, bool) {
	switch s.Kind {
	case httpwire.SchemeAPIKeyCookie:
		return map[string]any{"type": "apiKey", "in": "cookie", "name": s.Param}, true
	case httpwire.SchemeAPIKeyHeader:
		return map[string]any{"type": "apiKey", "in": "header", "name": s.Param}, true
	case httpwire.SchemeBearer:
		return map[string]any{"type": "http", "scheme": "bearer"}, true
	case httpwire.SchemeMutualTLS:
		return map[string]any{"type": "mutualTLS"}, true
	}
	return nil, false
}

// envelopeBody is an envelope holding httpwire.Envelope's members without
// omitempty, minus drop.
func envelopeBody(t *testing.T, code, drop string) []byte {
	t.Helper()
	values := map[string]any{"code": code, "message": "m", "remediation": "r", "request_id": "r-1"}
	body := map[string]any{}
	for _, name := range envelopeRequired() {
		if name != drop {
			body[name] = values[name]
		}
	}
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// envelopeRequired is httpwire.Envelope's JSON names without omitempty.
func envelopeRequired() []string {
	var names []string
	for f := range reflect.TypeFor[httpwire.Envelope]().Fields() {
		name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
		if !strings.Contains(opts, "omitempty") {
			names = append(names, name)
		}
	}
	return names
}

// The generics row is Public and lists the fixture catalog's codes, so its
// operation has no security requirement and a public x-access, each code
// sits at its catalog status with the catalog's entry and answers an
// envelope httpwire's validator holds to httpwire.Envelope, and the
// document's schemes are the table's own declarations.
func TestGenericsDocument(t *testing.T) {
	r := genericsReg(t)
	doc := mustGen(t, r.openapiFile)
	d := decodeDoc(t, doc)
	row := r.Table.Endpoints[0]
	op := obj(obj(obj(d["paths"])["/api/peers"])["get"])
	if got, ok := op["security"].([]any); !ok || len(got) != 0 {
		t.Errorf("security = %v, want []", op["security"])
	}
	if got := obj(op["x-access"])["class"]; got != "public" {
		t.Errorf("x-access class = %v, want public", got)
	}
	s, err := httpwire.ParseSchema([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for status, resp := range obj(op["responses"]) {
		for code := range obj(obj(resp)["x-error-codes"]) {
			listed[code+" at "+status] = true
		}
	}
	for _, code := range row.Errors {
		spec, ok := r.Table.Catalog.Lookup(code)
		if !ok {
			t.Fatalf("the catalog has no %s", code)
		}
		status := strconv.Itoa(spec.Status)
		where := string(code) + " at " + status
		if !listed[where] {
			t.Errorf("x-error-codes lists no %s", where)
			continue
		}
		delete(listed, where)
		entry := obj(obj(obj(op["responses"])[status])["x-error-codes"])[string(code)]
		want := map[string]any{"status": float64(spec.Status), "no_effect": spec.NoEffect, "remediation": spec.Remediation}
		if r.Table.Catalog.PreLookup(code) {
			want["pre_lookup"] = true
		}
		if !reflect.DeepEqual(entry, want) {
			t.Errorf("%s x-error-codes entry = %v, want %v", where, entry, want)
		}
		if refused := s.CheckBody(row.Name, spec.Status, envelopeBody(t, string(code), "")); len(refused) != 0 {
			t.Errorf("%s: a whole envelope is refused: %v", where, refused)
		}
		for _, member := range envelopeRequired() {
			if refused := s.CheckBody(row.Name, spec.Status, envelopeBody(t, string(code), member)); len(refused) == 0 {
				t.Errorf("%s: an envelope without %s is accepted", where, member)
			}
		}
	}
	for where := range listed {
		t.Errorf("x-error-codes lists %s, which the row does not", where)
	}
	declared := map[string]httpwire.Scheme{}
	for _, sc := range r.Table.Schemes {
		declared[sc.Name] = sc
	}
	schemes := map[string]any{}
	for _, ep := range tableRows(r.Table) {
		for _, name := range ep.Access.Schemes {
			if o, ok := schemeObject(declared[name]); ok {
				schemes[name] = o
			}
		}
	}
	var want any = schemes
	if len(schemes) == 0 {
		want = nil // the document omits an empty securitySchemes
	}
	if got := obj(d["components"])["securitySchemes"]; !reflect.DeepEqual(got, want) {
		t.Errorf("securitySchemes = %v, want %v", got, want)
	}
}

// The generated decodeEnvelope reads an envelope with every member as
// httpwire.DecodeEnvelope does, and both refuse one without request_id.
func TestGenericsEnvelopeDecodes(t *testing.T) {
	full := `{"code":"internal_error","message":"internal error","remediation":"Retry.","request_id":"r-1",` +
		`"reason":"disk_full","fields":[{"path":"$.name","code":"required","message":"name is required"}],` +
		`"retry_after_ms":1500,"upstream":{"service":"arr","message":"timed out","status":504}}`
	partial := `{"code":"internal_error","message":"internal error","remediation":"Retry."}`
	got := decodeResults(t, genericsReg(t), "decodeEnvelope", []string{full, partial})
	want, err := httpwire.DecodeEnvelope([]byte(full))
	if err != nil {
		t.Fatalf("httpwire.DecodeEnvelope: %v", err)
	}
	var decoded httpwire.Envelope
	if err := json.Unmarshal([]byte(got[0]), &decoded); err != nil {
		t.Fatalf("decodeEnvelope answered %q: %v", got[0], err)
	}
	if !reflect.DeepEqual(decoded, want) {
		t.Errorf("decodeEnvelope = %+v, want %+v", decoded, want)
	}
	if _, err := httpwire.DecodeEnvelope([]byte(partial)); err == nil {
		t.Error("httpwire.DecodeEnvelope accepted an envelope without request_id")
	}
	if !strings.Contains(got[1], "request_id") {
		t.Errorf("decodeEnvelope without request_id answered %q, want a refusal naming it", got[1])
	}
}
