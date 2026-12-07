package httpwire_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// A discriminator establishes oneOf only when each mapped case requires the
// tag and fixes it to its mapped value; otherwise one body matches two
// cases, which JSON Schema refuses and the binder would accept.
func TestParseSchemaRefusesADiscriminatorThatDoesNotFixItsTag(t *testing.T) {
	union := func(a, b string) string {
		return schemaDoc(`{"Root":{"oneOf":[{"$ref":"#/components/schemas/A"},{"$ref":"#/components/schemas/B"}],
"discriminator":{"propertyName":"kind","mapping":{"a":"#/components/schemas/A","b":"#/components/schemas/B"}}},
"A":` + a + `,"B":` + b + `}`)
	}
	fixed := func(v string) string {
		return `{"type":"object","additionalProperties":false,"required":["kind"],"properties":{"kind":{"const":"` + v + `"}}}`
	}
	if _, err := httpwire.ParseSchema([]byte(union(fixed("a"), fixed("b")))); err != nil {
		t.Fatalf("ParseSchema of a union fixing its tag: %v", err)
	}
	loose := `{"type":"object","additionalProperties":false,"required":["kind"],"properties":{"kind":{"type":"string"}}}`
	optional := `{"type":"object","additionalProperties":false,"properties":{"kind":{"const":"b"}}}`
	for name, doc := range map[string]string{
		"a tag of any string":          union(fixed("a"), loose),
		"a tag not required":           union(fixed("a"), optional),
		"a tag fixed to another value": union(fixed("a"), fixed("a")),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := httpwire.ParseSchema([]byte(doc)); err == nil || !strings.Contains(err.Error(), "discriminator") {
				t.Errorf("ParseSchema = %v, want the discriminator refused", err)
			}
		})
	}
}

// ParseSchema refuses what OpenAPI 3.1 or JSON Schema refuse: a server
// with no url, an openapi field that is not a 3.1 version, and an
// additionalProperties of null.
func TestParseSchemaRefusesInvalidOpenAPI(t *testing.T) {
	base := func() map[string]any {
		var m map[string]any
		if err := json.Unmarshal([]byte(schemaDoc(`{"Root":{"type":"object","additionalProperties":false,"properties":{"a":{"type":"integer"}}}}`)), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	for name, edit := range map[string]func(map[string]any){
		"a server with no url":       func(m map[string]any) { m["servers"] = []any{map[string]any{}} },
		"an openapi version off 3.1": func(m map[string]any) { m["openapi"] = "3.1.invalid" },
		"an additionalProperties null": func(m map[string]any) {
			m["components"].(map[string]any)["schemas"].(map[string]any)["Root"].(map[string]any)["additionalProperties"] = nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := base()
			edit(m)
			if _, err := httpwire.ParseSchema(mustJSON(t, m)); err == nil {
				t.Error("ParseSchema accepted the document")
			}
		})
	}
	m := base()
	m["servers"] = []any{map[string]any{"url": "https://example.com/v1"}}
	if _, err := httpwire.ParseSchema(mustJSON(t, m)); err != nil {
		t.Errorf("ParseSchema of a server with a url: %v", err)
	}
}

// Equal decimals get one verdict: zero is zero at any exponent, and a
// mantissa's trailing zeros cancel its exponent before the exponent is
// bounded.
func TestEqualDecimalsGetOneVerdict(t *testing.T) {
	s, err := httpwire.ParseSchema([]byte(schemaDoc(`{"Root":{"type":"number","minimum":0,"maximum":1}}`)))
	if err != nil {
		t.Fatalf("ParseSchema: %v", err)
	}
	for _, body := range []string{"0", "0e1101", "0.0e-99999", "1", "1000e-3", "10000000000000000000e-19"} {
		if got := codes(s.CheckBody("op", 200, []byte(body))); len(got) != 0 {
			t.Errorf("CheckBody(%s) = %v, want it accepted", body, got)
		}
	}
	if got := codes(s.CheckBody("op", 200, []byte("1e-99999"))); len(got) != 0 {
		t.Errorf("CheckBody(1e-99999) = %v, want it accepted: it is above 0 and below 1", got)
	}
}

// A schema-only count range keeps its safe bound when the other is past a
// safe integer, and a type whose Refusal is "range" keeps its bounds.
func TestARangeKeepsItsSafeBound(t *testing.T) {
	var doc map[string]any
	if err := json.Unmarshal(decodeDoc(t), &doc); err != nil {
		t.Fatal(err)
	}
	props := doc["components"].(map[string]any)["schemas"].(map[string]any)["ItemBody"].(map[string]any)["properties"].(map[string]any)
	name := props["name"].(map[string]any)
	name["minLength"], name["maxLength"] = 2, int64(9007199254740992)
	d := newDecodeAPI(t, mustJSON(t, doc))
	rec := serve(d.api, http.MethodPost, "/api/items", withItem(t, "name", `"a"`))
	for _, f := range envelopeOf(t, rec).Fields {
		if f.Path == "name" {
			if f.Range == nil || f.Range.Min == nil || *f.Range.Min != 2 || f.Range.Max != nil {
				t.Errorf("field %+v range %+v, want a minimum of 2 and no maximum", f, f.Range)
			}
			return
		}
	}
	t.Errorf("answered %d %s, no field name", rec.Code, rec.Body)
}

// A uint64 header publishes its exact maximum, so the document refuses
// what the binder refuses.
func TestAUint64HeaderPublishesItsMaximum(t *testing.T) {
	type h struct {
		N uint64 `header:"X-N"`
	}
	fields, err := httpwire.HeaderFields(reflectTypeFor[h](), "")
	if err != nil || len(fields) != 1 {
		t.Fatalf("HeaderFields = %v, %v", fields, err)
	}
	b, _ := json.Marshal(fields[0].Schema)
	if !strings.Contains(string(b), `"maximum":18446744073709551615`) {
		t.Errorf("schema %s, want maximum 18446744073709551615", b)
	}
}

// Derive refuses a Range its type cannot hold on a response type too, whose
// schema a generator publishes.
func TestDeriveRefusesARangePastItsTypeInAnAnswer(t *testing.T) {
	type answer struct {
		Count tinyCount `json:"count"`
	}
	tb := fixtureTable(t)
	row(tb, "jobs.get").Response = reflectTypeFor[answer]()
	if _, err := httpwire.Derive(tb, guardCodes); err == nil || !strings.Contains(err.Error(), "Range") {
		t.Errorf("Derive = %v, want the answer's Range past int8 refused", err)
	}
}

func reflectTypeFor[T any]() reflect.Type { return reflect.TypeFor[T]() }
