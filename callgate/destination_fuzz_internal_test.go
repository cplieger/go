package callgate

import (
	"net/url"
	"slices"
	"strings"
	"testing"
)

// FuzzParseDestinations_everyEntryAccounted splits its input into entries at newlines: the
// refused positions ascend inside the list, nil when there are none, they
// and the kept entries account for every entry, and each kept entry, in
// order, admits its own URL.
func FuzzParseDestinations_everyEntryAccounted(f *testing.F) {
	for _, seed := range []string{
		"",
		"http://upstream.test/",
		"http://upstream.test\nhttps://api.github.com/\nhttps://GHE.example:8443/api/v3/\nhttps://ghe.example/api/graphql",
		"ftp://upstream.test/\nhttp://upstream.test/\nhttp://upstream.test/?q\nhttps://dl.test/files/",
		"/api/v3\nupstream.test/api\nhttp:opaque\nhttp:///api",
		"http://user:hunter2@upstream.test/\nhttp://upstream.test/?\nhttp://upstream.test/#hunter2",
		"http://upstream.test/api/../hunter2\nhttp://upstream.test/api/./v3\nhttp://upstream.test/api/%2e%2e/hunter2\nhttp://upstream.test/%zz",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, joined string) {
		entries := strings.Split(joined, "\n")
		d, refused := ParseDestinations(entries)
		if len(d.list)+len(refused) != len(entries) {
			t.Fatalf("kept %d and refused %v of %d entries", len(d.list), refused, len(entries))
		}
		if refused != nil && len(refused) == 0 {
			t.Fatal("refused is empty, want nil")
		}
		prev := -1
		for _, i := range refused {
			if i <= prev || i >= len(entries) {
				t.Fatalf("refused %v is not ascending inside %d entries", refused, len(entries))
			}
			prev = i
		}
		k := 0
		for i, raw := range entries {
			if slices.Contains(refused, i) {
				continue
			}
			u, err := url.Parse(raw)
			if err != nil {
				t.Fatalf("kept entry %d %q does not parse: %v", i, raw, err)
			}
			if !inside(d.list[k:k+1], u) {
				t.Fatalf("kept entry %d %q does not admit its own URL", i, raw)
			}
			k++
		}
	})
}
