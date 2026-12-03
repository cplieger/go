package wiregen_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3/testdata/generics"
)

// The generics goldens hold what these tests pin from httpwire's source, the
// Go spec and ECMA-262, so a golden regenerated over a wrong render fails
// here and not only against itself.

// safeInt is Number.MAX_SAFE_INTEGER (ECMA-262 21.1.2.6), the clip of an int
// field with no bound of its own.
const safeInt = "9007199254740991"

// pageBody is a Page with total and its one peer's id set.
func pageBody(total, id string) string {
	return `{"items":[{"name":"a","id":` + id + `}],"total":` + total + `}`
}

// Page's total and Peer's id are ints with no bound, so the decoder and the
// schema both admit ±(2^53-1) and refuse one past it, through the embedded
// List[Peer] too.
func TestGenericEmbedBounds(t *testing.T) {
	cases := []struct{ name, body, want string }{
		{"in range", pageBody(safeInt, "-"+safeInt), "ok"},
		{"total past 2^53-1", pageBody("9007199254740992", "1"), "$.page.total"},
		{"total below -(2^53-1)", pageBody("-9007199254740992", "1"), "$.page.total"},
		{"id past 2^53-1", pageBody("1", "9007199254740992"), "$.peer.id"},
		{"id below -(2^53-1)", pageBody("1", "-9007199254740992"), "$.peer.id"},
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
		r := withRows(t, embedReg(), httpwire.Endpoint{Name: "pages.read", Method: http.MethodGet, Path: "/api/page", Response: typ[generics.Page]()})
		s, err := httpwire.ParseSchema([]byte(mustGen(t, r.openapiFile)))
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cases {
			refused := s.CheckBody("pages.read", http.StatusOK, []byte(c.body))
			if ok := c.want == "ok"; ok != (len(refused) == 0) {
				t.Errorf("%s: CheckBody = %v, want ok %v", c.name, refused, ok)
			}
		}
	})
}

// The generics row is Public and lists internal_error, so its operation has
// no security requirement, a public x-access, and a 500 answering the
// envelope with the catalog's entry; the document's schemes are the
// fixture's two in OAS 3.1.0's Security Scheme form.
func TestGenericsDocument(t *testing.T) {
	doc := decodeDoc(t, mustGen(t, genericsReg(t).openapiFile))
	op := obj(obj(obj(doc["paths"])["/api/peers"])["get"])
	if got, ok := op["security"].([]any); !ok || len(got) != 0 {
		t.Errorf("security = %v, want []", op["security"])
	}
	if got, want := op["x-access"], map[string]any{"class": "public"}; !reflect.DeepEqual(got, want) {
		t.Errorf("x-access = %v, want %v", got, want)
	}
	spec, ok := rowsCatalog(t).Lookup(httpserver.ErrorCode("internal_error"))
	if !ok {
		t.Fatal("the catalog has no internal_error")
	}
	want := map[string]any{
		"content":     map[string]any{"application/json": map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/Envelope"}}},
		"description": http.StatusText(http.StatusInternalServerError) + ": internal_error",
		"x-error-codes": map[string]any{"internal_error": map[string]any{
			"status": float64(spec.Status), "no_effect": spec.NoEffect, "remediation": spec.Remediation,
		}},
	}
	if got := obj(op["responses"])["500"]; !reflect.DeepEqual(got, want) {
		t.Errorf("500 = %v, want %v", got, want)
	}
	schemes := map[string]any{
		"session": map[string]any{"type": "apiKey", "in": "cookie", "name": "fixture_session"},
		"key":     map[string]any{"type": "http", "scheme": "bearer"},
	}
	if got := obj(doc["components"])["securitySchemes"]; !reflect.DeepEqual(got, schemes) {
		t.Errorf("securitySchemes = %v, want %v", got, schemes)
	}
	// httpwire.Envelope's members without omitempty, in its declaration order.
	required := []any{"code", "message", "remediation", "request_id"}
	if got := obj(obj(obj(doc["components"])["schemas"])["Envelope"])["required"]; !reflect.DeepEqual(got, required) {
		t.Errorf("Envelope required = %v, want %v", got, required)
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
