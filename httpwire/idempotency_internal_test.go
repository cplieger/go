package httpwire

import (
	"encoding/hex"
	"testing"
)

// A query that parses is its names and values, and one url.ParseQuery
// refuses its raw bytes as one field, after the row and the Major: each digest
// is SHA-256 over the length-prefixed parts fingerprint documents, worked
// out apart from the binder.
func TestTheFingerprintOfAQuery(t *testing.T) {
	for name, tc := range map[string]struct {
		want string
		sent sent
	}{
		"a query that parses":            {"834ae2a3dca1b87eba07ee9fc70c533e4752010cbcedc1b65f2d37029afeb85d", sent{query: map[string][]string{"mode": {"a"}}}},
		"a query url.ParseQuery refuses": {"e1c78b6d25f9f6e11ce82c3d2c7350a846e810d6eec4beb2d1c64862d862bb70", sent{rawQuery: "mode=a&%zz"}},
	} {
		if got := fingerprint("jobs.retry", 3, &decoded{sent: tc.sent}, nil); hex.EncodeToString(got[:]) != tc.want {
			t.Errorf("%s: fingerprint %x, want %s", name, got, tc.want)
		}
	}
}
