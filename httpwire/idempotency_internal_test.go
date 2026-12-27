package httpwire

import (
	"encoding/hex"
	"testing"
)

// A query that parses is its names and values, and one url.ParseQuery
// refuses its raw bytes as one field, after the row and the version: each digest
// is SHA-256 over the length-prefixed parts fingerprint documents, worked
// out apart from the binder.
func TestTheFingerprintOfAQuery(t *testing.T) {
	for name, tc := range map[string]struct {
		want string
		sent sent
	}{
		"a query that parses":            {"f61ad5d602f11020eb8bf6a5d9971afb5e983d6f4312bf5b266f406739972713", sent{query: map[string][]string{"mode": {"a"}}}},
		"a query url.ParseQuery refuses": {"a25b70ecc3db0e19214c0525e6a36dfd1b29a0eb039e639ff4c66a51a219944c", sent{rawQuery: "mode=a&%zz"}},
	} {
		if got := fingerprint("jobs.retry", APIVersion{Major: 3, Minor: 4}, &decoded{sent: tc.sent}, nil); hex.EncodeToString(got[:]) != tc.want {
			t.Errorf("%s: fingerprint %x, want %s", name, got, tc.want)
		}
	}
}
