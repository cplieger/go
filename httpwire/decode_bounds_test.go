package httpwire_test

import (
	"net/http"
	"testing"

	"github.com/cplieger/go/httpwire"
)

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

// A request carrying two Content-Type field lines is refused before any
// handler runs, whichever comes first.
func TestTwoContentTypesAreRefused(t *testing.T) {
	for name, order := range map[string][]string{
		"JSON first":  {"application/json", "text/plain"},
		"JSON second": {"text/plain", "application/json"},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDecodeAPI(t, decodeDoc(t))
			r := request(http.MethodPost, "/api/items/put", validItem, hNoExp, "1", "Content-Type", order[0])
			r.Header.Add("Content-Type", order[1])
			rec := answer(d.api, r)
			if rec.Code != http.StatusUnsupportedMediaType || d.body != nil {
				t.Errorf("answered %d %s, handler ran %v; want 415 and no run", rec.Code, rec.Body, d.body != nil)
			}
		})
	}
	t.Run("an upload", func(t *testing.T) {
		f := newRequestKinds(t)
		r := request(http.MethodPost, "/api/snapshot/import", "data", "Content-Type", "application/octet-stream", "Content-Type", "text/plain")
		rec := answer(f.api, r)
		if rec.Code != http.StatusUnsupportedMediaType || f.runs() != 0 {
			t.Errorf("answered %d %s after %d runs, want 415 and no run", rec.Code, rec.Body, f.runs())
		}
	})
}
