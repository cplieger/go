package httpwire

import (
	"encoding/hex"
	"testing"
)

// A query that parses keeps the fingerprint the binder has always given it,
// and one url.ParseQuery refuses is its raw bytes as one field: each digest
// is SHA-256 over the length-prefixed parts fingerprint documents, worked
// out apart from the binder.
func TestTheFingerprintOfAQuery(t *testing.T) {
	for name, tc := range map[string]struct {
		want string
		sent sent
	}{
		"a query that parses":            {"4a242abf4e8157dfc7b4d60e9a221e18838e47a4d0f84a491325470d02815de6", sent{query: map[string][]string{"mode": {"a"}}}},
		"a query url.ParseQuery refuses": {"5e01ed9b9962f34826348f371429eaefaafcc95bf600fab79d91ae94850bc951", sent{rawQuery: "mode=a&%zz"}},
	} {
		if got := fingerprint("jobs.retry", &decoded{sent: tc.sent}, nil); hex.EncodeToString(got[:]) != tc.want {
			t.Errorf("%s: fingerprint %x, want %s", name, got, tc.want)
		}
	}
}
