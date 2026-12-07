package httpwire_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// A number's range is judged on its exact decimal value, never a rounded
// one: 1.00000000000000001 is over a maximum of 1.
func TestARangeComparesTheExactDecimal(t *testing.T) {
	s, err := httpwire.ParseSchema([]byte(schemaDoc(`{"Root":{"type":"number","minimum":0,"maximum":1}}`)))
	if err != nil {
		t.Fatalf("ParseSchema: %v", err)
	}
	for body, want := range map[string][]string{
		"1":                      {},
		"1.0e0":                  {},
		"0.99999999999999999":    {},
		"1.00000000000000001":    {"=range"},
		"-0.00000000000000001":   {"=range"},
		"100000000000000001e-17": {"=range"},
	} {
		if got := codes(s.CheckBody("op", 200, []byte(body))); !slices.Equal(got, want) {
			t.Errorf("CheckBody(%s) = %v, want %v", body, got, want)
		}
	}
}

// An envelope's range bound is a whole number by its exact value, so a
// spelling a float64 rounds to an integer is refused.
func TestAnEnvelopeRangeBoundIsExactlyWhole(t *testing.T) {
	env := func(min string) []byte {
		return []byte(`{"code":"invalid_body","message":"m","remediation":"r","request_id":"0123456789abcdef0123456789abcdef",` +
			`"fields":[{"path":"a","code":"range","message":"m","range":{"min":` + min + `,"max":8,"of":"value"}}]}`)
	}
	if _, err := httpwire.DecodeEnvelope(env("0.5e1")); err != nil {
		t.Fatalf("DecodeEnvelope of a whole exponent spelling: %v", err)
	}
	if _, err := httpwire.DecodeEnvelope(env("1.00000000000000001")); err == nil {
		t.Error("DecodeEnvelope accepted a bound that is not a whole number")
	}
}

// A body refused only by its schema keeps the range the schema names.
func TestASchemaOnlyRefusalKeepsItsRange(t *testing.T) {
	var doc map[string]any
	if err := json.Unmarshal(decodeDoc(t), &doc); err != nil {
		t.Fatal(err)
	}
	props := doc["components"].(map[string]any)["schemas"].(map[string]any)["ItemBody"].(map[string]any)["properties"].(map[string]any)
	props["name"].(map[string]any)["minLength"] = 2
	d := newDecodeAPI(t, mustJSON(t, doc))
	rec := serve(d.api, http.MethodPost, "/api/items", withItem(t, "name", `"a"`))
	for _, f := range envelopeOf(t, rec).Fields {
		if f.Path == "name" {
			if f.Code != "range" || f.Range == nil || f.Range.Min == nil || *f.Range.Min != 2 {
				t.Errorf("field %+v range %+v, want range from 2", f, f.Range)
			}
			return
		}
	}
	t.Errorf("answered %d %s, no field name", rec.Code, rec.Body)
}

// A request carrying two Content-Type field lines is refused before any
// handler runs, whichever comes first.
func TestTwoContentTypesAreRefused(t *testing.T) {
	for name, order := range map[string][]string{
		"JSON first":  {"application/json", "text/plain"},
		"JSON second": {"text/plain", "application/json"},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDecodeAPI(t, decodeDoc(t))
			r := request(http.MethodPost, "/api/items", validItem, "Content-Type", order[0])
			r.Header.Add("Content-Type", order[1])
			rec := answer(d.api, r)
			if rec.Code != http.StatusUnsupportedMediaType || d.body != nil {
				t.Errorf("answered %d %s, handler ran %v; want 415 and no run", rec.Code, rec.Body, d.body != nil)
			}
		})
	}
	t.Run("an upload", func(t *testing.T) {
		f := newRequestKinds(t)
		r := request(http.MethodPost, "/api/snapshot", "data", "Content-Type", "application/octet-stream", "Content-Type", "text/plain")
		rec := answer(f.api, r)
		if rec.Code != http.StatusUnsupportedMediaType || f.runs() != 0 {
			t.Errorf("answered %d %s after %d runs, want 415 and no run", rec.Code, rec.Body, f.runs())
		}
	})
}
