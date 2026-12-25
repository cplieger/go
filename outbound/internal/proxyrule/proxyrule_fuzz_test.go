package proxyrule_test

import (
	"net/url"
	"testing"

	"github.com/cplieger/go/outbound/internal/proxyrule"
)

// A refused value gives a reason and no URL, an accepted one the URL url.Parse
// reads; a part the rules forbid, added to an accepted URL, gives its reason.
func FuzzParseURL(f *testing.F) {
	for _, seed := range []string{
		"", "http://u:p@proxy.example:3128", "https://proxy.example/", "proxy.example:3128",
		"socks5://proxy.example", "http://:3128", "http://proxy.example:0", "http://proxy.example/p",
		"http://proxy.example?q", "http://proxy.example#", "http://[::1]:3128", "HTTP://Proxy.Example",
		"socks5h://u:p@proxy.example:1080", "socks4://proxy.example", "http://-proxy.example",
		"http://proxy.2130706433", "http://[fe80::1%25eth0]:3128", "http://us%3Aer:p@proxy.example",
		"socks5://:p@proxy.example", "http://u%01:p@proxy.example", "http://u:secret@proxy.example/%zz",
		"socks5://2001:db8::12:1080",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, value string) {
		u, refused := proxyrule.ParseURL(value)
		parsed, perr := url.Parse(value)
		if refused != 0 {
			if u != nil || refused.String() == "" {
				t.Fatalf("ParseURL(%q) = (%v, %d), want no URL and a named reason", value, u, refused)
			}
			return
		}
		if perr != nil || u.String() != parsed.String() {
			t.Fatalf("ParseURL(%q) accepted %v, url.Parse reads (%v, %v)", value, u, parsed, perr)
		}
		for _, add := range []struct {
			part   func(v *url.URL)
			reason string
		}{
			{func(v *url.URL) { v.Scheme = "ftp" }, "unsupported_scheme"},
			{func(v *url.URL) { v.Host = "" }, "no_host"},
			{func(v *url.URL) { v.Path, v.RawPath = "/p", "" }, "has_path"},
			{func(v *url.URL) { v.RawQuery = "q" }, "has_query"},
			{func(v *url.URL) { v.Fragment = "f" }, "has_fragment"},
		} {
			v := *u
			add.part(&v)
			if got := proxyrule.CheckURL(&v); got.String() != add.reason {
				t.Fatalf("CheckURL(%v) = %v, want %s", &v, got, add.reason)
			}
		}
	})
}
