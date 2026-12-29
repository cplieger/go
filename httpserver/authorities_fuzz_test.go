package httpserver

import (
	"slices"
	"testing"

	"github.com/cplieger/go/core/urlform"
)

// FuzzNewAuthorities holds the stored origin to the grammar's fixed point: fed
// back, it is admitted and stored unchanged, and it reads as a browser writes it.
func FuzzNewAuthorities(f *testing.F) {
	for _, s := range []string{
		"https://name", "https://NAME:443", "https://name:8443/x?y", "https://[2001:DB8::0001]",
		"https://127.0.0.1", "https://127.1", "https://user@name", "https://name#f", "http://name",
		"https://[::ffff:1.2.3.4]", "https://[fe80::1%25eth0]", "https://a.0x", "https://xn--a.b",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, entry string) {
		a, r := NewAuthorities([]string{entry}, nil)
		origins := a.originList()
		if len(r.PublicURLs) != 0 {
			if len(origins) != 0 {
				t.Fatalf("%q refused yet stored %v", entry, origins)
			}
			return
		}
		if len(origins) == 0 {
			return // a blank entry
		}
		stored := origins[0]
		again, r2 := NewAuthorities(nil, []string{stored})
		if len(r2.Aliases) != 0 || !slices.Equal(again.originList(), []string{stored}) {
			t.Fatalf("%q stored %q, which fed back as an alias gives %v refused %v", entry, stored, again.originList(), r2.Aliases)
		}
		if o, err := urlform.ParseOrigin(stored); err != nil || o.String() != stored {
			t.Fatalf("ParseOrigin(%q) = %v, %v, want the same text", stored, o, err)
		}
	})
}
